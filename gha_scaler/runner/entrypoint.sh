#!/bin/bash
#  Copyright Contributors to the OpenCue Project
#
#  Licensed under the Apache License, Version 2.0 (the "License");
#  you may not use this file except in compliance with the License.
#  You may obtain a copy of the License at
#
#    http://www.apache.org/licenses/LICENSE-2.0
#
#  Unless required by applicable law or agreed to in writing, software
#  distributed under the License is distributed on an "AS IS" BASIS,
#  WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
#  See the License for the specific language governing permissions and
#  limitations under the License.

# Runs one ephemeral GitHub Actions JIT runner as an OpenCue frame in rootless Podman, next to a
# Docker-in-Docker daemon for the runner's jobs. Exits with the runner's exit code.
#
# Environment, from the job cue-gha-scaler launches:
#   GHA_JITCONFIG_COUNT, GHA_JITCONFIG_0..N-1   the JIT config, split into N chunks
#   GHA_RUNNER_IMAGE                             runner image, based on actions/actions-runner
# From RQD:
#   CUE_THREADS   cores reserved for the frame
#   CUE_MEMORY    memory reserved for the frame, in KB
# Optional:
#   GHA_DIND_IMAGE     Docker-in-Docker image (default docker.io/library/docker:dind)
#   GHA_DIND_TIMEOUT   seconds to wait for dockerd to come up (default 120)
#   TMPDIR             where the frame's scratch dir is created (default /tmp)

set -euo pipefail

readonly DIND_IMAGE="${GHA_DIND_IMAGE:-docker.io/library/docker:dind}"
readonly DIND_TIMEOUT="${GHA_DIND_TIMEOUT:-120}"
# dockerd's socket, in a dir both containers mount, and the group it grants access to.
readonly SOCK_DIR=/run/dind
readonly SOCK_GID=2375
# Where the runner image keeps its home; the work and externals dirs must have the same path in
# both containers, since the runner passes them to dockerd as bind mounts for container jobs.
readonly RUNNER_HOME=/home/runner

# --cgroups=split keeps conmon and the container payload in sub-cgroups of the frame's cgroup,
# so RQD accounts for them and its kill reaches them. Every other mode, and pods (whose infra
# container is always created through systemd), puts containers under the user's systemd slice,
# outside the frame.
readonly CGROUPS=--cgroups=split

log() { printf '%s cue-gha-runner: %s\n' "$(date -u +%FT%TZ)" "$*" >&2; }
die() { log "error: $*"; exit 1; }

# Concatenates GHA_JITCONFIG_0..N-1 into JIT_CONFIG and unsets the chunks, so that no child
# process inherits them.
read_jit_config() {
  local count="${GHA_JITCONFIG_COUNT:-}" i var
  [[ "${count}" =~ ^[1-9][0-9]*$ ]] || die "GHA_JITCONFIG_COUNT must be a positive integer, got '${count}'"
  JIT_CONFIG=""
  for ((i = 0; i < count; i++)); do
    var="GHA_JITCONFIG_${i}"
    [[ -n "${!var:-}" ]] || die "${var} is missing or empty (GHA_JITCONFIG_COUNT=${count})"
    JIT_CONFIG+="${!var}"
    unset "${var}"
  done
  unset GHA_JITCONFIG_COUNT
}

# Sets LIMITS to the podman flags that cap a container at the frame's reservation, for the
# cgroup controllers delegated to the frame's cgroup. Each container gets the whole reservation.
resource_limits() {
  local controllers
  controllers="$(cat "/sys/fs/cgroup${FRAME_CGROUP}/cgroup.controllers" 2>/dev/null || true)"
  LIMITS=()
  if [[ -n "${CUE_THREADS:-}" ]]; then
    if [[ " ${controllers} " == *" cpu "* ]]; then
      LIMITS+=(--cpus "${CUE_THREADS}")
    else
      log "warning: no cpu controller in cgroup ${FRAME_CGROUP}, not limiting cores"
    fi
  fi
  if [[ -n "${CUE_MEMORY:-}" ]]; then
    if [[ " ${controllers} " == *" memory "* ]]; then
      LIMITS+=(--memory "${CUE_MEMORY}k")
    else
      log "warning: no memory controller in cgroup ${FRAME_CGROUP}, not limiting memory"
    fi
  fi
}

# Logs the cgroup a container's processes landed in, warning when it is outside the frame's.
check_cgroup() {
  local container="$1" pid theirs
  pid="$(podman container inspect --format '{{.State.Pid}}' "${container}")"
  theirs="$(sed -n 's/^0:://p' "/proc/${pid}/cgroup" 2>/dev/null || true)"
  if [[ "${theirs}" == "${FRAME_CGROUP}" || "${theirs}" == "${FRAME_CGROUP}"/* ]]; then
    log "${container} runs in the frame cgroup: ${theirs}"
  else
    log "warning: ${container} runs outside the frame cgroup ${FRAME_CGROUP}: ${theirs:-unknown}"
  fi
}

wait_for_dockerd() {
  local deadline=$((SECONDS + DIND_TIMEOUT))
  until podman exec "${DIND}" docker --host "unix://${SOCK_DIR}/docker.sock" version >/dev/null 2>&1; do
    if [[ "$(podman container inspect --format '{{.State.Running}}' "${DIND}" 2>/dev/null)" != true ]]; then
      podman logs --tail 50 "${DIND}" >&2 || true
      die "dockerd exited before becoming ready"
    fi
    if ((SECONDS >= deadline)); then
      podman logs --tail 50 "${DIND}" >&2 || true
      die "dockerd not ready after ${DIND_TIMEOUT}s"
    fi
    sleep 1
  done
}

cleanup() {
  local rc=$?
  trap - EXIT INT TERM
  log "cleaning up"
  if [[ -n "${RUNNER:-}" ]]; then
    podman rm --force --time 10 --ignore "${RUNNER}" "${DIND}" >/dev/null 2>&1 || true
  fi
  if [[ -n "${SCRATCH:-}" ]]; then
    # Container-owned files belong to subordinate uids; only `podman unshare` can delete them.
    podman unshare rm -rf "${SCRATCH}" 2>/dev/null || rm -rf "${SCRATCH}" || true
  fi
  exit "${rc}"
}

# Starts a reaper outside the frame's process group that removes the containers and the scratch
# dir once this script is gone. RQDs that kill frames with SIGKILL to the process group skip the
# trap, and conmon, outside the group, would keep the containers running. After a normal exit
# the trap has already cleaned up, and the reaper finds no scratch dir and does nothing.
start_reaper() {
  # shellcheck disable=SC2016 # expanded by the reaper's shell
  setsid bash -c '
    while kill -0 "$1" 2>/dev/null; do sleep 1; done
    [[ -e "$4" ]] || exit 0
    podman rm --force --time 0 --ignore "$2" "$3"
    podman unshare rm -rf "$4" || rm -rf "$4"
  ' reaper "$$" "${RUNNER}" "${DIND}" "${SCRATCH}" </dev/null >/dev/null 2>&1 &
}

main() {
  read_jit_config
  [[ -n "${GHA_RUNNER_IMAGE:-}" ]] || die "GHA_RUNNER_IMAGE is not set"
  [[ "${DIND_TIMEOUT}" =~ ^[0-9]+$ ]] || die "GHA_DIND_TIMEOUT must be a number of seconds"

  # The cgroup v2 path RQD started the frame in.
  FRAME_CGROUP="$(sed -n 's/^0:://p' /proc/self/cgroup)"

  trap cleanup EXIT
  trap 'exit 130' INT
  trap 'exit 143' TERM

  SCRATCH="$(mktemp -d "${TMPDIR:-/tmp}/gha-runner.XXXXXXXX")"
  local name
  name="gha-runner-$(basename "${SCRATCH}" | cut -d. -f2 | tr '[:upper:]' '[:lower:]')"
  DIND="${name}-dind"
  RUNNER="${name}-runner"
  # The scratch dir itself stays private to the frame user; what's inside is shared by the
  # containers' users.
  mkdir -m 0755 "${SCRATCH}/sock" "${SCRATCH}/externals"
  mkdir -m 0777 "${SCRATCH}/work"
  mkdir "${SCRATCH}/docker"
  log "scratch dir ${SCRATCH}, containers ${name}-*"

  resource_limits
  start_reaper

  # Container jobs mount the runner's externals (node, etc.) from dockerd's filesystem, so give
  # dockerd a copy.
  podman run --rm "${CGROUPS}" --user 0 --entrypoint cp \
    -v "${SCRATCH}/externals:/mnt" \
    "${GHA_RUNNER_IMAGE}" -a "${RUNNER_HOME}/externals/." /mnt/

  # dockerd runs as root of the frame user's user namespace, i.e. as the frame user on the host,
  # and --privileged grants nothing beyond that namespace. A rootless dockerd (dind-rootless)
  # can't run here: it needs a nested user namespace with more ids than rootless Podman maps.
  podman run -d "${CGROUPS}" "${LIMITS[@]}" --name "${DIND}" --privileged \
    --env DOCKER_TLS_CERTDIR= \
    -v "${SCRATCH}/sock:${SOCK_DIR}" \
    -v "${SCRATCH}/docker:/var/lib/docker" \
    -v "${SCRATCH}/work:${RUNNER_HOME}/_work" \
    -v "${SCRATCH}/externals:${RUNNER_HOME}/externals" \
    "${DIND_IMAGE}" dockerd --host "unix://${SOCK_DIR}/docker.sock" --group "${SOCK_GID}" >/dev/null
  check_cgroup "${DIND}"
  wait_for_dockerd
  log "dockerd is ready"

  # The runner reads its JIT config from ACTIONS_RUNNER_INPUT_JITCONFIG and clears it before
  # running jobs. `--env NAME` copies the value from podman's environment, so the config is
  # never in a command line, on the host or in the container, and never written to disk by us.
  # The runner shares dockerd's network namespace, so ports published by jobs are on localhost.
  ACTIONS_RUNNER_INPUT_JITCONFIG="${JIT_CONFIG}" podman run --rm "${CGROUPS}" "${LIMITS[@]}" \
    --name "${RUNNER}" \
    --network "container:${DIND}" \
    --group-add "${SOCK_GID}" \
    --env ACTIONS_RUNNER_INPUT_JITCONFIG \
    --env "DOCKER_HOST=unix://${SOCK_DIR}/docker.sock" \
    -v "${SCRATCH}/sock:${SOCK_DIR}" \
    -v "${SCRATCH}/work:${RUNNER_HOME}/_work" \
    -v "${SCRATCH}/externals:${RUNNER_HOME}/externals" \
    "${GHA_RUNNER_IMAGE}" "${RUNNER_HOME}/run.sh" &
  local runner_pid=$! rc=0
  unset JIT_CONFIG
  # Bash runs traps only between commands; waiting on a background job lets INT and TERM
  # interrupt the wait and tear the containers down.
  wait "${runner_pid}" || rc=$?
  log "runner exited with ${rc}"
  return "${rc}"
}

main "$@"
