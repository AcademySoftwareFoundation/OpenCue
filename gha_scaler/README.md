# cue-gha-scaler

Runs GitHub Actions jobs on idle render farm capacity. `cue-gha-scaler` watches GitHub runner
scale sets and launches one ephemeral just-in-time (JIT) runner per queued job as a
single-frame, low-priority OpenCue job. It is an external client of GitHub and Cuebot; it
doesn't change Cuebot, RQD or the protos.

The design, and the reasoning behind it, is in [docs/spec.html](docs/spec.html).

## How it works

- Each **profile** in the configuration is a GitHub runner scale set and a resource shape
  (cores, memory, GPUs, host tags). The scale set's labels are the profile name plus its
  `labels`, e.g. `self-hosted`.
- The scaler long-polls each scale set. A job offered to several profiles belongs to the one
  with the fewest labels that has all of the job's labels, so a plain `self-hosted` job never
  takes a GPU node.
- A profile without `overflowAfter` acquires its offers right away. The assigned job count,
  capped at `maxRunners`, is the desired runner count.
- A profile with `overflowAfter` is **overflow capacity** for the other runners with the same
  labels: it holds offers instead of acquiring them. An offer still queued after
  `overflowAfter` is one the other runners couldn't take, so the scaler launches a runner for
  it, and acquires it only once a farm runner is online and idle. If another runner took the
  job meanwhile, the offer is dropped and the idle farm runner is retired.
- Below the desired count, the scaler generates JIT configs and launches runner jobs
  (priority 1, no retries) in the configured show. Above it, it kills the newest jobs that
  are still waiting.
- Every minute a janitor kills dead jobs, runners that never came online, and runners idle
  above demand, and removes registrations left without a job.
- On a render node, the frame runs [runner/entrypoint.sh](runner/entrypoint.sh): it starts
  the runner installed on the node from a per-frame copy, with the node's Docker daemon for
  container jobs. The runner takes one job, exits, and the frame ends.

All state comes from GitHub and Cuebot, so the scaler can restart at any time. Run a single
replica: a scale set has one message session.

## Prerequisites

**GitHub**

- A GitHub App installed on the organization, with organization permission *Self-hosted
  runners: Read & write* and repository permission *Metadata: Read*.
- A runner group (e.g. `farm-ci`) restricted to the repositories allowed to use the farm.
  Don't allow public repositories or workflows from forks. Only these repositories overflow
  to the farm.
- GitHub support for extra scale set labels (github.com, or a GHES version that has it). The
  scaler fails at startup if GitHub drops a profile's `labels`.

**OpenCue**

- A show for the runner jobs, e.g. `gha` (Cuebot show names need at least 3 characters),
  subscribed to the allocations CI may use. Its `burst` on each subscription caps how much of
  that allocation CI can hold; `size` doesn't affect dispatch order, so set it to 0. For
  example:

  ```bash
  cueadmin -create-show gha
  cueadmin -create-sub gha local.general 0 40
  ```

- A host tag (e.g. `gha`) on the nodes prepared for runners, set as the profiles' `tags`,
  plus a tag per hardware profile (e.g. `ghagpu`, `ghahighmem`).

**Render nodes** (config management; see [docs/spec.html](docs/spec.html) for details)

- Docker CE, rootful, with the systemd cgroup driver, enabled at boot, and a `data-root`
  sized for the job images.
- The runner user, matching `cuebot.user` and `cuebot.uid` (e.g. `ci-user`, uid 18209, the
  uid baked into the job images), with a local home and in the group that owns
  `/var/run/docker.sock`.
- `/home/ci-user/.sphub/v1/{cargo/registry,cargo/install,jobs}` owned by the runner user, for
  sphub jobs.
- The [actions runner](https://github.com/actions/runner/releases) unpacked at
  `/opt/actions-runner` (or `GHA_RUNNER_DIST`), owned by the runner user and read-only, on
  the same filesystem as the frame dirs (`GHA_RUNNER_ROOT`, default
  `/home/ci-user/.gha/frames`). Frames hard link it, which needs both
  (`fs.protected_hardlinks`); otherwise they copy it. Scale sets disable runner self-update,
  so upgrade it within GitHub's support window (about 30 days after a new release).
- The entrypoint at the profiles' `entrypoint` (e.g. `/opt/gha-runner/entrypoint.sh`), and
  [runner/gc.sh](runner/gc.sh) with its systemd units
  ([service](runner/gha-runner-gc.service), [timer](runner/gha-runner-gc.timer)).
- GPU nodes: `nvidia-container-toolkit` registered as a Docker runtime
  (`nvidia-ctk runtime configure`). A GPU profile's `gpus` must equal the GPU count of its
  nodes: jobs get every GPU (`--gpus all`), so the frame books them all.
- Outbound HTTPS to GitHub and the registries, with the same proxy settings as other runners.

The entrypoint puts a `docker` shim first on the runner's `PATH`. For `docker create` and
`docker run` it adds `--cpus` and `--memory` from the frame's reservation (`CUE_THREADS`,
`CUE_MEMORY`) and labels naming the frame and the entrypoint process; networks get the labels
too. Limits are per container and cooperative: a privileged job can escape them.

Job containers belong to the node's Docker daemon, outside the frame's cgroup, so killing the
frame doesn't stop them. On exit, SIGINT or SIGTERM (RQD sends SIGTERM before SIGKILL), the
entrypoint stops the runner, removes the frame's containers and networks by label, and
deletes its frame dir. `gc.sh` cleans up after frames that were SIGKILLed or crashed: it
removes containers, networks and frame dirs whose entrypoint is gone, sphub job dirs older
than two days, and images and build cache unused for a week.

## Configuration

See [config.example.yaml](config.example.yaml). In short:

| Section | Holds |
|---|---|
| `github` | Organization URL, GitHub App credentials, runner group, optional extra CA file |
| `cuebot` | Cuebot hosts, facility, show, and the user and uid runner jobs run as |
| `defaults` | Runner settings every profile inherits: entrypoint, tags, timeouts, `maxSubmitPerTick`, `overflowAfter` |
| `profiles` | One per scale set: `name`, `labels`, `cores`, `memory`, `gpus`, `maxRunners`, and any `defaults` field to override |
| `server` | Listen address for metrics and health checks (default `:9090`) |

`timeout` and `timeoutLLU` become the OpenCue layer timeouts and must be whole minutes.
`startupTimeout` and `idleTimeout` are enforced by the janitor and must be shorter than
`timeout`. Keep `idleTimeout` short for overflow profiles: a runner whose job went elsewhere
sits idle until then. No two profiles may have the same `labels`.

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
| `gha_scaler_held_offers` | gauge | `profile` |
| `gha_scaler_offers_lost_total` | counter | `profile` |
| `gha_scaler_acquire_latency_seconds` | histogram | `profile` |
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
- **Overflow relies on unconfirmed GitHub behavior.** Holding offers assumes an unacquired
  job stays available to other runners and can still be acquired minutes later, and that
  `TotalAvailableJobs` drops when another runner takes a job (it caps the runners launched
  for held offers). Validate both before relying on overflow.
- **Held offers live in memory.** A restarted scaler forgets them until GitHub offers the
  jobs again.
- **One replica.** A second scaler fails with a session conflict after five minutes.
- **A rejected JIT config looks like success.** The runner's `run.sh` exits 0 when the
  runner rejects its config, so such a frame shows SUCCEEDED in OpenCue. Check the frame log
  and the janitor's metrics, not the frame state.
- **A SIGKILL leaves containers running until the next `gc.sh` run.** Containers keep running
  until the timer fires (every five minutes).
- **Root-owned files in a frame dir stay.** A privileged job that writes files as root in its
  workspace leaves them behind; the frame user can't delete them.
- **Farm runners are root on their node.** The runner user is in the docker group and jobs
  run `--privileged`. Restrict the runner group to trusted repositories.
- **Linux only.**

## Development

Needs Go (see `go.mod`) and `protoc`.

```bash
go install tool          # protoc plugins, at the versions go.mod pins
./generate_proto.sh      # Go stubs from ../proto/src into gen/
go vet ./...
go test -race ./...
shellcheck runner/entrypoint.sh runner/gc.sh
```

The entrypoint and GC tests (`runner/*_test.go`) run them against a fake `docker` and runner
install, so they need bash but not Docker.
