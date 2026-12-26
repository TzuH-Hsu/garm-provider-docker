#!/usr/bin/env bash
# Stands in for the runner: it keeps the environment and the user the real entrypoint
# started it with, which simjob.sh reads from PID 1.
exec sleep infinity
