# A runner image with a Go toolchain and the job simulator, on top of a real one. The
# entrypoint stays the production one; only run.sh is replaced, because the test's JIT
# credentials cannot drive the real runner.
ARG BASE
ARG GO_IMAGE
FROM ${GO_IMAGE} AS go
FROM ${BASE}
COPY --from=go /usr/local/go /usr/local/go
COPY --chmod=0755 run.sh /actions-runner/run.sh
COPY --chmod=0755 simjob.sh /usr/local/bin/simjob
COPY --chown=1001:1001 sample /sample
