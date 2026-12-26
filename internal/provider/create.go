package provider

import (
	"context"
	"crypto/rand"
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/url"
	"slices"
	"sort"
	"strings"
	"time"

	cerrdefs "github.com/containerd/errdefs"

	"github.com/cloudbase/garm-provider-common/params"
	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/image"

	"github.com/TzuH-Hsu/garm-provider-docker/internal/config"
	"github.com/TzuH-Hsu/garm-provider-docker/internal/extraspecs"
	"github.com/TzuH-Hsu/garm-provider-docker/internal/metadata"
	"github.com/TzuH-Hsu/garm-provider-docker/internal/spec"
)

// credentialFetchDeadline bounds fetching all credential files, the metadata client's
// retries included. JIT configuration stays valid for about an hour.
const credentialFetchDeadline = 60 * time.Second

// cleanupTimeout bounds a rollback or removal that runs under a context detached from
// the caller's, so a cancellation cannot abort it and it cannot hang.
const cleanupTimeout = 30 * time.Second

// credentialDeliverCmd extracts the streamed credential tar into the credential tmpfs.
// -p keeps the archive's 0600 file modes.
var credentialDeliverCmd = []string{"tar", "-x", "-p", "-C", spec.CredentialDir}

// CreateInstance provisions one runner's allocation (job network, volumes, caches,
// runner and, in a DinD mode, a sidecar) and delivers its credentials into the running
// container's tmpfs, so they never reach its environment or writable layer (ADR-001,
// ADR-002). It returns the instance name as provider_id.
//
// An instance name that is already claimed returns the duplicate error (exit 31). Any
// later failure rolls back this attempt's resources, selected by its nonce, and leaves
// cache volumes and a concurrent peer's resources alone (ADR-004).
func (p *Provider) CreateInstance(ctx context.Context, bootstrap params.BootstrapInstance) (params.ProviderInstance, error) {
	began := time.Now()
	instanceName := bootstrap.Name
	if instanceName == "" {
		return params.ProviderInstance{}, fmt.Errorf("bootstrap instance name is empty")
	}

	if err := validatePlatform(bootstrap); err != nil {
		return params.ProviderInstance{}, err
	}
	// A read-only version query, before anything that changes the daemon's state.
	if err := p.checkHostArch(ctx, bootstrap); err != nil {
		return params.ProviderInstance{}, err
	}

	// extra_specs comes from stdin, never GARM_POOL_EXTRASPECS (docs/garm-contract.md).
	// Resolving it first means a payload beyond the operator's limits fails before any
	// Docker operation (ADR-005).
	specs, err := extraspecs.Parse(bootstrap.ExtraSpecs)
	if err != nil {
		return params.ProviderInstance{}, fmt.Errorf("invalid extra_specs for %q: %w", instanceName, err)
	}
	resolved, err := specs.Resolve(p.cfg)
	if err != nil {
		return params.ProviderInstance{}, fmt.Errorf("invalid extra_specs for %q: %w", instanceName, err)
	}
	dindMode := resolved.DindMode

	// config.Load requires dind_image only when the config's own dind_mode is a DinD
	// mode. A config with dind_mode "none" and a wider allowed_dind_modes can still get
	// a pool that selects one, so check before the first Docker call.
	if dindMode != config.DindModeNone && p.cfg.DindImage == "" {
		return params.ProviderInstance{}, fmt.Errorf(
			"instance %q requests dind_mode %q but no dind_image is configured: set dind_image in the provider config, or narrow allowed_dind_modes so this pool cannot select a DinD mode",
			instanceName, dindMode)
	}

	// A stale allocation of this instance name must go first: its network would make
	// this create a duplicate. A peer's create in progress is protected by the
	// in-flight deadline (ADR-004, Orphan sweep).
	if err := p.topo.SweepOrphans(ctx); err != nil {
		slog.WarnContext(ctx, "CreateInstance: pre-create orphan sweep failed (continuing)",
			"instance", instanceName, "error", err)
	}

	// Best-effort and, unlike the sweep above, throttled: with host GC on, it starts a
	// detached round instead of running the housekeeping in this call (ADR-007).
	p.housekeep(ctx, callCreate)

	// With hard_pressure_action = "refuse", a host under hard pressure that a round has
	// already tried to reclaim takes no new runner (ADR-007, Q3). Unknown readings
	// never refuse.
	if err := p.refuseUnderHardPressure(ctx, instanceName); err != nil {
		return params.ProviderInstance{}, err
	}

	// enable_job_network=false is reserved and not honored: the network is both the
	// isolation boundary and the claim marker, so it is always created.
	if !p.cfg.Network.EnableJobNetwork {
		slog.WarnContext(ctx, "CreateInstance: [network].enable_job_network=false is reserved and not yet honored; creating the isolated per-job network anyway",
			"instance", instanceName)
	}
	p.warnUnknownConfigKeys(ctx, "CreateInstance")

	nonce, err := newCreateNonce()
	if err != nil {
		return params.ProviderInstance{}, fmt.Errorf("failed to generate create nonce for %q: %w", instanceName, err)
	}

	// Reject a name whose derived volume names would pass the 255-byte limit now,
	// not as an opaque daemon error after the claim network exists.
	if err := spec.ValidateAllocationNames(instanceName, nonce); err != nil {
		return params.ProviderInstance{}, fmt.Errorf("instance name %q produces an invalid Docker resource name: %w", instanceName, err)
	}

	identity := spec.AllocationIdentity{
		ControllerID: p.controllerID,
		PoolID:       bootstrap.PoolID,
		InstanceName: instanceName,
	}

	dindEnabled := dindMode == config.DindModePrivilegedSidecar || dindMode == config.DindModeSysboxRunc

	// The claim network comes first (ADR-004). A failure here needs no rollback:
	// CreateClaimNetwork removes a network it may have leaked, and reports if it could not.
	if _, dupErr, err := p.topo.CreateClaimNetwork(ctx, identity, nonce, p.cfg.Network.Internal); dupErr != nil {
		return params.ProviderInstance{}, dupErr
	} else if err != nil {
		return params.ProviderInstance{}, err
	}

	// From here any error rolls back this attempt's resources by nonce. A rollback
	// failure is joined onto the primary error.
	guarded := func(retErr error) (params.ProviderInstance, error) {
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
		defer cancel()
		if cerr := p.topo.Rollback(cleanupCtx, instanceName, nonce); cerr != nil {
			slog.ErrorContext(ctx, "CreateInstance: creation-guard rollback failed",
				"instance", instanceName, "nonce", nonce, "error", cerr)
			retErr = errors.Join(retErr, fmt.Errorf("creation-guard rollback for %q failed: %w", instanceName, cerr))
		}
		return params.ProviderInstance{}, retErr
	}

	// The credentials are fetched only after the image pulls. A URL that can never work
	// must not cost a pull first. The claim comes before this check, so a name that is
	// already claimed is still reported as a duplicate.
	if err := metadata.CheckMetadataURL(bootstrap.MetadataURL); err != nil {
		return guarded(fmt.Errorf("cannot fetch credentials for %q from GARM: %w", instanceName, err))
	}

	if err := p.topo.CreateWorkspaceVolume(ctx, identity, nonce); err != nil {
		return guarded(err)
	}

	// The socket volume shares dockerd's socket with the runner. The data root holds
	// /var/lib/docker: a per-allocation dind-state volume, or a leased and scrubbed slot
	// of the DinD image cache (ADR-006). The dind image is pulled first, since the slot
	// helpers run from it, and before the runner exists, so the pull does not eat into
	// the entrypoint's Docker readiness wait.
	var dindRoot dindDataRoot
	if dindEnabled {
		if err := p.topo.CreateSocketVolume(ctx, identity, nonce); err != nil {
			return guarded(err)
		}
		if err := p.ensureImage(ctx, p.cfg.DindImage); err != nil {
			return guarded(err)
		}
		root, err := p.prepareDindDataRoot(ctx, slotRequest{
			bootstrap:     bootstrap,
			identity:      identity,
			nonce:         nonce,
			dindMode:      dindMode,
			storageDriver: resolved.StorageDriver,
			optedIn:       resolved.DindCache,
			began:         began,
		})
		if err != nil {
			return guarded(err)
		}
		dindRoot = root
	}

	// Before the caches: the toolcache and pnpm volumes are keyed on the OS release
	// read from the image itself (ADR-003).
	runnerImage := resolved.RunnerImage
	if err := p.ensureImage(ctx, runnerImage); err != nil {
		return guarded(err)
	}

	// Cache volumes carry no instance name or nonce, so a rollback leaves them warm for
	// the next job.
	plan, err := p.planCaches(ctx, bootstrap, runnerImage, resolved.CacheTier)
	if err != nil {
		return guarded(err)
	}
	plan.allocNonce = nonce

	// The dependency cache is a cache volume like the others: the post-pin checks cover
	// it through cacheRefs (ADR-008).
	dep, err := p.planDepCache(ctx, depCacheRequest{
		bootstrap:   bootstrap,
		runnerImage: runnerImage,
		tools:       resolved.DepCacheTools,
		tier:        resolved.CacheTier,
		extraEnv:    resolved.ExtraEnv,
		nonce:       nonce,
	})
	if err != nil {
		return guarded(err)
	}
	plan.addCacheRef(dep.volume, dep.labels)
	plan.runnerImageID = dep.imageID

	// Fetched before the runner exists, so a slow fetch cannot outlive the entrypoint's
	// credential wait.
	creds, err := p.fetchCredentials(ctx, bootstrap)
	if err != nil {
		return guarded(fmt.Errorf("failed to fetch credentials for %q: %w", instanceName, err))
	}
	archive, err := metadata.TarArchive(withReadyMarker(withCABundle(ctx, creds, bootstrap.CACertBundle)))
	if err != nil {
		return guarded(fmt.Errorf("failed to build credential archive for %q: %w", instanceName, err))
	}

	// Every entity scope gets externals: they carry no repository data. A failed seed
	// fails the allocation, but the volume is a cache and is not rolled back.
	if p.cfg.Cache.Enabled {
		ext, err := p.planExternals(ctx, runnerImage)
		if err != nil {
			return guarded(fmt.Errorf("failed to prepare externals cache for %q: %w", instanceName, err))
		}
		plan.externalsVolume = ext.name
		plan.externalsWipeID = ext.wipeID
		plan.addCacheRef(ext.name, ext.labels)
	}

	// One timestamp for both containers' created-at labels.
	createdAt := time.Now()

	// The socket volume is the runner's only channel to the daemon: never a host
	// docker.sock, never TCP.
	dockerHost := ""
	socketVolumeName := ""
	if dindEnabled {
		dockerHost = spec.DindDockerHost
		socketVolumeName = spec.SocketVolumeName(instanceName, nonce)
	}

	labels := identity.ContainerLabels(spec.RoleRunner, createdAt)
	labels[spec.LabelOSType] = string(bootstrap.OSType)
	labels[spec.LabelOSArch] = string(bootstrap.OSArch)
	labels[spec.LabelCreateNonce] = nonce

	// The entrypoint blocks on this marker, so a half-seeded start is impossible
	// whatever the provider-side timing (ADR-003, Externals).
	externalsSeededMarker := ""
	if plan.externalsVolume != "" {
		externalsSeededMarker = spec.RunnerExternalsSeededMarkerPath
	}
	env, err := buildRunnerEnv(bootstrap, dockerHost, plan.toolcachePath, plan.pnpmPath, plan.diagDir, externalsSeededMarker, resolved.JobHooks, resolved.ExtraRunnerLabels, dep.env, resolved.ExtraEnv)
	if err != nil {
		return guarded(err)
	}

	cfg, hostCfg := spec.BuildRunnerContainer(spec.RunnerContainerSpec{
		Image:               runnerImage,
		Env:                 env,
		Labels:              labels,
		MemoryBytes:         resolved.RunnerMemoryBytes,
		NanoCPUs:            resolved.RunnerNanoCPUs,
		WorkspaceVolumeName: spec.WorkspaceVolumeName(instanceName, nonce),
		// The labels keep a volume that this create has to recreate, because its
		// allocation was torn down meanwhile, within reach of every teardown.
		WorkspaceVolumeLabels: withNonce(identity.WorkspaceVolumeLabels(createdAt), nonce),
		NetworkName:           spec.JobNetworkName(instanceName),
		SocketVolumeName:      socketVolumeName,
		SocketVolumeLabels:    withNonce(identity.SocketVolumeLabels(createdAt), nonce),
		// A cache-ineligible allocation has a path but no volume: RUNNER_TOOL_CACHE
		// points inside the container and nothing persistent is mounted.
		ToolcacheVolumeName: plan.toolcacheVolume,
		ToolcacheMountPath:  plan.toolcachePath,
		PnpmVolumeName:      plan.pnpmVolume,
		PnpmMountPath:       plan.pnpmPath,
		// Externals is mounted read-only. Both are empty with the cache disabled, and
		// diag also for an ineligible scope.
		ExternalsVolumeName: plan.externalsVolume,
		DiagVolumeName:      plan.diagVolume,
		// Both are empty unless the allocation is eligible for a dependency cache.
		DepCacheVolumeName: dep.volume,
		DepCacheMountPath:  dep.path,
	})

	// The entrypoint then blocks waiting for the delivery marker. The rollback also
	// removes a runner that was created but not started.
	runnerID, err := p.createAndStartRunner(ctx, cfg, hostCfg, instanceName, plan)
	if err != nil {
		return guarded(err)
	}

	// The sidecar starts after the runner: in privileged-sidecar mode it joins the
	// runner's network namespace, and the daemon refuses to join one whose owner is not
	// running. Any IPv6 sysctl retry has already happened, so it joins the runner that
	// serves the job.
	var dindID string
	if dindEnabled {
		id, derr := p.startDindSidecar(ctx, identity, nonce, dindMode, resolved.StorageDriver, resolved.DindMemoryBytes, resolved.DindNanoCPUs, createdAt, runnerID, plan.externalsVolume, dindRoot, runnerProxyEnv(bootstrap.ProxyConfig))
		if derr != nil {
			return guarded(derr)
		}
		dindID = id
	}

	// Before the credentials, so the request is in place before the runner can take a
	// job (ADR-006, Amendments, trusted refs).
	p.deliverSlotTrustRequest(ctx, runnerID, dindRoot, instanceName, nonce)

	// docker cp cannot write to a running container's user tmpfs, so the tar goes
	// through exec stdin and is never written to a file (ADR-002).
	code, err := p.cli.ExecStream(ctx, runnerID, credentialDeliverCmd, archive)
	if err != nil {
		return guarded(fmt.Errorf("failed to deliver credentials to %q: %w", instanceName, err))
	}
	if code != 0 {
		return guarded(fmt.Errorf("credential delivery exec for %q exited with code %d", instanceName, code))
	}

	// A container that exited during or right after delivery must not be reported
	// running.
	if err := p.verifyRunning(ctx, runnerID, "runner", instanceName); err != nil {
		return guarded(err)
	}
	if dindEnabled {
		if err := p.verifyRunning(ctx, dindID, "DinD sidecar", instanceName); err != nil {
			return guarded(err)
		}
		// A slot stays dirty until here, so a failed or rolled-back create on it gets
		// the slot wiped at its next lease (ADR-006, Amendments).
		p.clearSlotAttempts(ctx, dindID, dindRoot, instanceName)
	}

	// After every rollback point, so status reporting can never fail or tear down this
	// allocation.
	p.reportRunnerStatus(ctx, bootstrap, runnerID)

	// provider_id is the instance name, not the container ID: every allocation resource
	// carries that label, so DeleteInstance finds them all even when the runner is
	// already gone (ADR-004, Identity).
	return params.ProviderInstance{
		ProviderID: instanceName,
		Name:       instanceName,
		OSType:     bootstrap.OSType,
		OSArch:     bootstrap.OSArch,
		Status:     params.InstanceRunning,
	}, nil
}

// revalidateReferencedCaches confirms that every cache volume the created runner pins
// still has the identity it was ensured with. The daemon recreates a missing named
// volume empty and unlabelled, so a volume removed since the ensure would otherwise
// reach the runner. A mismatch or an inspect failure returns an error so the allocation
// fails closed. The volume is never deleted, and GARM's retry routes around it
// (ADR-003).
func (p *Provider) revalidateReferencedCaches(ctx context.Context, plan cachePlan) error {
	var bad []string
	for _, ref := range plan.cacheRefs {
		v, err := p.cli.VolumeInspect(ctx, ref.name)
		if err != nil {
			bad = append(bad, fmt.Sprintf("%s (inspect failed, not deleting: %v)", ref.name, err))
			continue
		}
		if verr := spec.ValidateAdoptedCacheVolume(ref.name, v.Labels, ref.want); verr != nil {
			slog.WarnContext(ctx, "CreateInstance: referenced cache volume is not our validated cache; leaving it in place as cruft and failing this allocation closed so GARM retries and reconciles around the slot",
				"resource", "cache-volume", "volume", ref.name, "error", verr)
			bad = append(bad, ref.name+" ("+verr.Error()+")")
			continue
		}
		// The same pin decides against a host GC wipe of the volume (ADR-007).
		kind := spec.CacheKind(ref.want[spec.LabelCacheKind])
		if terr := p.checkMountedTombstone(ctx, ref.name, kind, plan.externalsWipeID); terr != nil {
			slog.WarnContext(ctx, "CreateInstance: a referenced cache volume is claimed by a host GC wipe; failing this allocation closed",
				"resource", "cache-volume", "volume", ref.name, "error", terr)
			bad = append(bad, ref.name+" ("+terr.Error()+")")
		}
	}
	if len(bad) > 0 {
		return fmt.Errorf("cache volume(s) could not be confirmed as our seeded cache during create (a manual-purge/create race or a transient inspect failure); refusing to run the runner against an unverified cache: %s", strings.Join(bad, ", "))
	}
	return nil
}

// bestEffortRemoveContainer force-removes a container under a detached context,
// tolerating NotFound and only logging any other failure.
func (p *Provider) bestEffortRemoveContainer(ctx context.Context, id string) {
	rmCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
	defer cancel()
	// RemoveVolumes matches the teardown: anonymous volumes go, named caches stay.
	if err := p.cli.ContainerRemove(rmCtx, id, container.RemoveOptions{Force: true, RemoveVolumes: true}); err != nil && !cerrdefs.IsNotFound(err) {
		slog.WarnContext(rmCtx, "cache-revalidation rollback: failed to remove runner container (continuing)",
			"resource", "container", "container_id", id, "error", err)
	}
}

// withNonce returns labels with the create nonce added.
func withNonce(labels map[string]string, nonce string) map[string]string {
	out := maps.Clone(labels)
	out[spec.LabelCreateNonce] = nonce
	return out
}

// maxCABundleBytes bounds the CA bundle handed to a runner, which shares the small
// credential tmpfs. The public CAs of a whole Linux distribution take about 220 KiB.
const maxCABundleBytes = 1 << 20

// withCABundle appends the certificates of the CA bundle set in GARM, if any. The
// entrypoint installs them in the runner; an older runner image ignores the file.
func withCABundle(ctx context.Context, files []metadata.CredentialFileContent, bundle []byte) []metadata.CredentialFileContent {
	certs := certificatesOnly(bundle)
	switch {
	case len(bundle) == 0:
		return files
	case len(certs) == 0 || len(certs) > maxCABundleBytes:
		slog.WarnContext(ctx, "CreateInstance: the CA bundle set in GARM has no usable certificate or is too large; the runner does not get it",
			"certificate_bytes", len(certs), "max_bytes", maxCABundleBytes)
		return files
	}
	return append(slices.Clone(files), metadata.CredentialFileContent{Name: metadata.CABundleFile, Bytes: certs})
}

// certificatesOnly returns the valid certificates of a PEM bundle, encoded anew. Every
// job can read what the runner gets, so nothing else in the bundle, such as a private
// key, may pass; and one broken certificate can spoil the runner's whole system store.
func certificatesOnly(bundle []byte) []byte {
	var out []byte
	for block, rest := pem.Decode(bundle); block != nil; block, rest = pem.Decode(rest) {
		if block.Type != "CERTIFICATE" {
			continue
		}
		if _, err := x509.ParseCertificate(block.Bytes); err != nil {
			continue
		}
		out = append(out, pem.EncodeToMemory(&pem.Block{Type: block.Type, Bytes: block.Bytes})...)
	}
	return out
}

// withReadyMarker appends spec.ReadyMarker as the last entry, so tar creates it only
// after every credential file is written and the entrypoint never sees a partial set.
func withReadyMarker(files []metadata.CredentialFileContent) []metadata.CredentialFileContent {
	out := make([]metadata.CredentialFileContent, 0, len(files)+1)
	out = append(out, files...)
	out = append(out, metadata.CredentialFileContent{Name: spec.ReadyMarker, Bytes: nil})
	return out
}

// ensureImage pulls imageRef if it is not present locally, and then publishes this
// provider entry's protection record, which now can name it (ADR-007).
func (p *Provider) ensureImage(ctx context.Context, imageRef string) error {
	if _, _, err := p.cli.ImageInspectWithRaw(ctx, imageRef); err == nil {
		return nil // already present
	} else if !cerrdefs.IsNotFound(err) {
		return fmt.Errorf("failed to inspect image %q: %w", imageRef, err)
	}

	rc, err := p.cli.ImagePull(ctx, imageRef, image.PullOptions{})
	if err != nil {
		return fmt.Errorf("failed to pull image %q: %w", imageRef, err)
	}
	defer rc.Close()
	if err := waitForPull(rc); err != nil {
		return fmt.Errorf("failed to complete pull of image %q: %w", imageRef, err)
	}
	p.publishAfterPull(ctx)
	return nil
}

// fetchCredentials fetches the three JIT files, or the non-JIT registration token, from
// GARM's metadata service within credentialFetchDeadline.
func (p *Provider) fetchCredentials(ctx context.Context, b params.BootstrapInstance) ([]metadata.CredentialFileContent, error) {
	mc, err := metadata.NewClient(b.MetadataURL, b.InstanceToken, b.CACertBundle)
	if err != nil {
		return nil, err
	}

	fetchCtx, cancel := context.WithTimeout(ctx, credentialFetchDeadline)
	defer cancel()

	if b.JitConfigEnabled {
		return mc.FetchJITCredentials(fetchCtx)
	}
	tok, err := mc.FetchRegistrationToken(fetchCtx)
	if err != nil {
		return nil, err
	}
	return []metadata.CredentialFileContent{tok}, nil
}

// newCreateNonce returns a random hex nonce for one CreateInstance attempt. Rollback
// relies on it to tell this attempt's resources from a concurrent peer's.
func newCreateNonce() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

// supportedOSArches are the architectures the project ships binaries and images for.
// The provider passes no platform to a pull or a create, so the daemon resolves a
// multi-arch image to the host's platform; checkHostArch makes OSArch match it.
var supportedOSArches = []params.OSArch{params.Amd64, params.Arm64}

// validatePlatform rejects a bootstrap payload outside the supported platforms.
func validatePlatform(b params.BootstrapInstance) error {
	if b.OSType != params.Linux {
		return fmt.Errorf("unsupported OS type %q for instance %q: only %q is supported", b.OSType, b.Name, params.Linux)
	}
	if !slices.Contains(supportedOSArches, b.OSArch) {
		return fmt.Errorf("unsupported architecture %q for instance %q: only %v are supported", b.OSArch, b.Name, supportedOSArches)
	}
	return nil
}

// checkHostArch rejects a pool whose arch differs from the Docker host's. Created
// anyway, it would run a host-arch runner labeled with the pool's arch, so jobs that
// target one arch would silently run on the other. Cross-arch emulation is not
// supported. An unknown host arch fails closed.
func (p *Provider) checkHostArch(ctx context.Context, b params.BootstrapInstance) error {
	hostArch, err := p.dockerHostArch(ctx)
	if err != nil {
		return fmt.Errorf("cannot verify the architecture of instance %q: %w", b.Name, err)
	}
	if b.OSArch != hostArch {
		return fmt.Errorf("instance %q: pool arch %q does not match the Docker host arch %q", b.Name, b.OSArch, hostArch)
	}
	return nil
}

// dockerHostArch returns the daemon's arch in GOARCH naming, queried once per Provider.
// A failed query or an empty answer is an error and is not cached.
func (p *Provider) dockerHostArch(ctx context.Context) (params.OSArch, error) {
	p.hostArchMu.Lock()
	defer p.hostArchMu.Unlock()

	if p.hostArch != "" {
		return p.hostArch, nil
	}
	v, err := p.cli.ServerVersion(ctx)
	if err != nil {
		return "", fmt.Errorf("failed to query the Docker host version: %w", err)
	}
	if v.Arch == "" {
		return "", errors.New("the Docker host did not report its architecture")
	}
	p.hostArch = params.OSArch(v.Arch)
	return p.hostArch, nil
}

// buildRunnerEnv computes the runner's environment (ADR-002, Environment). An empty
// dockerHost, toolCacheDir, pnpmStoreDir, diagDir, externalsSeededMarker or jobHooks omits
// its variable. extraRunnerLabels only feed RUNNER_LABELS, which is emitted without JIT:
// with JIT, GARM bakes the labels into the runner configuration. depCacheEnv is the
// dependency cache's variables, which a pool cannot point elsewhere (ADR-008). The proxy
// set in GARM follows. extraEnv is merged last, and provider-injected values win a
// collision.
func buildRunnerEnv(b params.BootstrapInstance, dockerHost, toolCacheDir, pnpmStoreDir, diagDir, externalsSeededMarker, jobHooks string, extraRunnerLabels, depCacheEnv []string, extraEnv map[string]string) ([]string, error) {
	labels := b.Labels
	if len(extraRunnerLabels) > 0 {
		labels = append(append([]string{}, b.Labels...), extraRunnerLabels...)
	}
	opts := spec.RunnerEnvOptions{
		JITConfigEnabled: b.JitConfigEnabled,
		GitHubURL:        githubBaseURL(b.RepoURL),
		RunnerWorkDir:    spec.RunnerWorkDir,
		RunnerName:       b.Name,
		RunnerGroup:      b.GitHubRunnerGroup,
		Labels:           labels,
		DockerHost:       dockerHost,
		ToolCacheDir:     toolCacheDir,
		PnpmStoreDir:     pnpmStoreDir,
	}
	if !b.JitConfigEnabled {
		entity, err := spec.ParseEntity(b.RepoURL)
		if err != nil {
			return nil, fmt.Errorf("failed to parse repo_url for non-JIT runner env: %w", err)
		}
		opts.Entity = entity
	}
	env := spec.BuildRunnerEnv(opts)
	// Plain paths, never secrets. They stay out of spec.BuildRunnerEnv, which is
	// structured so that no secret can be emitted.
	if diagDir != "" {
		env = append(env, spec.RunnerDiagDirEnv+"="+diagDir)
	}
	if externalsSeededMarker != "" {
		env = append(env, spec.RunnerExternalsSeededMarkerEnv+"="+externalsSeededMarker)
	}
	if jobHooks != "" {
		env = append(env, spec.RunnerJobHooksEnv+"="+jobHooks)
	}
	env = append(env, depCacheEnv...)
	env = append(env, runnerProxyEnv(b.ProxyConfig)...)
	return mergeExtraEnv(env, extraEnv), nil
}

// runnerProxyEnv returns the variables of the proxy that GARM has set on the pool or
// scale set, in both cases, as GARM's own Linux template exports them: programs differ
// in the case they read. The URLs can hold a password, so they must not be logged.
// no_proxy alone means no proxy.
func runnerProxyEnv(c params.ProxyConfig) []string {
	if !c.HasProxy() {
		return nil
	}
	var env []string
	for _, v := range []struct{ name, value string }{
		{"HTTP_PROXY", c.HTTPProxy},
		{"HTTPS_PROXY", c.HTTPSProxy},
		{"NO_PROXY", noProxyWithLoopback(c.NoProxy)},
	} {
		if v.value != "" {
			env = append(env, v.name+"="+v.value, strings.ToLower(v.name)+"="+v.value)
		}
	}
	return env
}

// noProxyWithLoopback adds the loopback names to a no_proxy list, because a proxy cannot
// reach a service that a job or its DinD publishes on the runner's own localhost, and
// curl does not leave them out by itself. A lone "*" stays: curl reads it only then.
// "::1" is left out, since the GitHub runner splits it at the colons into a host "1".
func noProxyWithLoopback(list string) string {
	if strings.TrimSpace(list) == "*" {
		return list
	}
	var entries []string
	for e := range strings.SplitSeq(list, ",") {
		if e = strings.TrimSpace(e); e != "" {
			entries = append(entries, e)
		}
	}
	for _, host := range []string{"localhost", "127.0.0.1"} {
		if !slices.Contains(entries, host) {
			entries = append(entries, host)
		}
	}
	return strings.Join(entries, ",")
}

// mergeExtraEnv appends extra to env in sorted key order, dropping and logging any key
// env already sets: provider-injected environment always wins. extraspecs has already
// rejected reserved names and enforced allowed_env, so a collision is an allowlisted
// name the provider also injects, such as npm_config_store_dir.
func mergeExtraEnv(env []string, extra map[string]string) []string {
	if len(extra) == 0 {
		return env
	}
	present := make(map[string]bool, len(env))
	for _, e := range env {
		if i := strings.IndexByte(e, '='); i >= 0 {
			present[e[:i]] = true
		}
	}
	keys := make([]string, 0, len(extra))
	for k := range extra {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if present[k] {
			slog.Warn("CreateInstance: extra_specs.extra_env collides with a provider-injected variable; keeping the provider's value",
				"env_key", k)
			continue
		}
		env = append(env, k+"="+extra[k])
	}
	return env
}

// githubBaseURL returns the scheme and host of repoURL, or "" if it is malformed. It
// feeds the informational GITHUB_URL variable, so a bad URL is not an error here.
func githubBaseURL(repoURL string) string {
	u, err := url.Parse(repoURL)
	if err != nil || u.Host == "" {
		return ""
	}
	return u.Scheme + "://" + u.Host
}
