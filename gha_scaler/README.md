# cue-gha-scaler

Runs GitHub Actions jobs on idle render farm capacity. `cue-gha-scaler` watches GitHub runner
scale sets and launches one ephemeral just-in-time (JIT) runner per queued job as a
single-frame, low-priority OpenCue job. It is an external client of GitHub and Cuebot; it
doesn't change Cuebot, RQD or the protos.

The design, and the reasoning behind it, is in [docs/spec.html](docs/spec.html).

## How it works

- Each **profile** in the configuration is a GitHub runner scale set, whose name is the
  `runs-on` label, and a resource shape (cores, memory, host tags).
- The scaler long-polls each scale set. The assigned job count, capped at `maxRunners`, is the
  desired runner count.
- Below it, the scaler generates JIT configs and launches runner jobs (priority 1, no retries)
  in the configured show. Above it, it kills the newest jobs that are still waiting.
- Every minute a janitor kills dead jobs, runners that never came online, and runners idle
  above demand, and removes registrations left without a job.
- On a render host, the frame runs [runner/entrypoint.sh](runner/entrypoint.sh): rootless
  Podman starts a Docker-in-Docker daemon and the runner container next to it. The runner
  takes one job, exits, and the frame ends.

All state comes from GitHub and Cuebot, so the scaler can restart at any time. Run a single
replica: a scale set has one message session.

## Prerequisites

**GitHub**

- A GitHub App installed on the organization, with organization permission *Self-hosted
  runners: Read & write* and repository permission *Metadata: Read*.
- A runner group (e.g. `farm-ci`) restricted to the repositories allowed to use the farm.
  Don't allow public repositories or workflows from forks.

**OpenCue**

- A show for the runner jobs, e.g. `gha` (Cuebot show names need at least 3 characters),
  subscribed to the allocations CI may use. Its `burst` on each subscription caps how much of
  that allocation CI can hold; `size` doesn't affect dispatch order, so set it to 0. For
  example:

  ```bash
  cueadmin -create-show gha
  cueadmin -create-sub gha local.general 0 40
  ```

- Optionally, a host tag (e.g. `gha`) on the hosts prepared for runners, set as the profiles'
  `tags`.

**Render hosts**

- A dedicated user (e.g. `ci-runner`) with the same uid on every host, matching
  `cuebot.user` and `cuebot.uid`, with `/etc/subuid` and `/etc/subgid` ranges and lingering
  enabled (`loginctl enable-linger ci-runner`).
- cgroup v2, Podman 4 or newer, and the entrypoint installed at the profiles' `entrypoint`
  (e.g. `/opt/gha-runner/entrypoint.sh`).
- Recommended: RQD with frame cgroups (the Rust RQD's `runner.frame_cgroups`), so that
  killing a frame kills its containers with it. The Python RQD kills only the frame's process
  group, which the containers aren't in; the entrypoint's reaper (below) removes them then.
- The runner image (based on `ghcr.io/actions/actions-runner`) and `docker:dind` reachable,
  ideally from a registry mirror. Set `GHA_DIND_IMAGE` in the host environment RQD passes to
  frames to use a mirror.
- Outbound HTTPS to GitHub and the mirrors.

The entrypoint keeps its containers in the frame's cgroup with `--cgroups=split` and logs the
cgroup they land in. It caps each container at the frame's cores (`CUE_THREADS`) and memory
(`CUE_MEMORY`) when the frame cgroup has the `cpu` and `memory` controllers, and logs a warning
otherwise. Check both lines in a frame log when preparing a host.

The entrypoint removes its containers and scratch dir on exit, SIGINT and SIGTERM. For a
SIGKILL, which skips that, it starts a reaper in its own session that waits for the
entrypoint to exit and then removes whatever is left. After a normal exit the reaper finds
nothing to do.

## Configuration

See [config.example.yaml](config.example.yaml). In short:

| Section | Holds |
|---|---|
| `github` | Organization URL, GitHub App credentials, runner group, optional extra CA file |
| `cuebot` | Cuebot hosts, facility, show, and the user and uid runner jobs run as |
| `defaults` | Runner settings every profile inherits: image, entrypoint, tags, timeouts, `maxSubmitPerTick` |
| `profiles` | One per scale set: `name`, `cores`, `memory`, `maxRunners`, and any `defaults` field to override |
| `server` | Listen address for metrics and health checks (default `:9090`) |

`timeout` and `timeoutLLU` become the OpenCue layer timeouts and must be whole minutes.
`startupTimeout` and `idleTimeout` are enforced by the janitor and must be shorter than
`timeout`.

## Running

```bash
cue-gha-scaler -config /etc/cue-gha-scaler/config.yaml [-log-level info] [-log-format json]
```

Or as a container, built from the repository root:

```bash
docker build -f gha_scaler/Dockerfile --build-arg VERSION=0.1.0 -t cue-gha-scaler .
docker run -p 9090:9090 \
  -v /path/to/config.yaml:/etc/cue-gha-scaler/config.yaml:ro \
  -v /path/to/gha-app.pem:/run/secrets/gha-app.pem:ro \
  cue-gha-scaler
```

On SIGINT or SIGTERM the scaler closes its sessions and exits, leaving runner jobs to finish.

## Endpoints

| Path | Returns |
|---|---|
| `/metrics` | Prometheus metrics |
| `/healthz` | 200 while the process is up |
| `/readyz` | 200 while every profile's listener holds a session, 503 otherwise |

## Metrics

| Metric | Type | Labels |
|---|---|---|
| `gha_scaler_desired_runners` | gauge | `profile` |
| `gha_scaler_inflight_runners` | gauge | `profile`, `state` (`waiting`, `running`, `launching`) |
| `gha_scaler_runners_submitted_total` | counter | `profile`, `result` (`ok`, `jit_error`, `render_error`, `launch_error`) |
| `gha_scaler_runners_killed_total` | counter | `profile`, `reason` (`surplus`, `idle`, `startup`, `dead`, `orphan`) |
| `gha_scaler_dispatch_latency_seconds` | histogram | `profile` |
| `gha_scaler_job_wait_seconds` | histogram | `profile` |
| `gha_scaler_api_errors_total` | counter | `target` (`github`, `cuebot`), `op` |
| `gha_scaler_listener_restarts_total` | counter | `profile`, `reason` (`error`, `session_conflict`) |
| `gha_scaler_build_info` | gauge | `version` |

Go runtime and process metrics are exported too.

## Limitations

- **No preemption.** A runner frame keeps its cores until it exits. The layer timeout and the
  subscription burst are the only bounds on how long and how much CI holds.
- **The JIT config is in the job's environment.** Anyone who can inspect the job in Cuebot
  can read it while the frame waits, and use it to receive a job and its secrets. Limit who
  can view the show, and keep the runner group to trusted repositories.
- **A killed job fails its GitHub job.** The JIT config is single-use, so runner jobs never
  retry; rerun the workflow.
- **No label fallback.** A job queued on a farm label waits for the farm; GitHub doesn't fall
  back to other runners.
- **One replica.** A second scaler fails with a session conflict after five minutes.
- **A rejected JIT config looks like success.** The runner's `run.sh` exits 0 when the
  runner rejects its config, so such a frame shows SUCCEEDED in OpenCue. Check the frame log
  and the janitor's metrics, not the frame state.
- **A SIGKILL takes up to a second to clean up.** The reaper polls for the entrypoint every
  second. If the reaper is killed too (e.g. a host reboot), prune the frame user's leftovers
  with `podman container prune`.
- **Linux only**, and the Docker-in-Docker daemon runs unprivileged, so workflows can't load
  kernel modules or use host devices.

## Development

Needs Go (see `go.mod`) and `protoc`.

```bash
go install tool          # protoc plugins, at the versions go.mod pins
./generate_proto.sh      # Go stubs from ../proto/src into gen/
go vet ./...
go test -race ./...
shellcheck runner/entrypoint.sh
```

The entrypoint's tests (`runner/entrypoint_test.go`) run it against a fake `podman`, so they
need bash but not Podman.
