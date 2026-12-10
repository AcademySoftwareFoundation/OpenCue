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

# Runs one ephemeral GitHub Actions JIT runner as an OpenCue frame, from a per-frame copy of the
# runner installed on the host. Container jobs use the host's Docker daemon, through a docker shim
# that labels their containers for cleanup and caps them at the frame's reservation. Exits with
# the runner's exit code.
#
# Environment, from the job cue-gha-scaler launches:
#   GHA_JITCONFIG_COUNT, GHA_JITCONFIG_0..N-1   the JIT config, split into N chunks
# From Cuebot, through RQD:
#   CUE_FRAME_ID  the frame's unique id, naming its dir and labeling its containers
#   CUE_THREADS   cores reserved for the frame
#   CUE_MEMORY    memory reserved for the frame, in KB
# Optional, from the host environment RQD passes to frames:
#   GHA_RUNNER_DIST    the runner install (default /opt/actions-runner)
#   GHA_RUNNER_ROOT    where frame dirs are created (default /home/ci-user/.gha/frames)
#   GHA_STOP_TIMEOUT   seconds the runner gets to stop on SIGINT or SIGTERM (default 10)

set -euo pipefail

readonly DIST="${GHA_RUNNER_DIST:-/opt/actions-runner}"
readonly ROOT="${GHA_RUNNER_ROOT:-/home/ci-user/.gha/frames}"
readonly STOP_TIMEOUT="${GHA_STOP_TIMEOUT:-10}"
# Container and network labels, shared with gc.sh.
readonly FRAME_LABEL=org.opencue.gha.frame
readonly OWNER_LABEL=org.opencue.gha.owner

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

# Prints "<pid>:<start time>" for this process. The start time (in clock ticks since boot) tells
# a live owner from a later process that reused its pid.
owner_id() {
  local stat fields
  stat="$(< "/proc/$$/stat")"
  # The command name, in parentheses, may contain spaces; the start time is the 20th field after it.
  read -ra fields <<< "${stat##*) }"
  printf '%s:%s' "$$" "${fields[19]}"
}

# Populates the frame dir from the runner install. The runner writes _work, _diag and a few
# files next to its binaries, so each frame needs its own root. Hard links make that instant,
# and the read-only install stays untouched: the runner replaces files rather than writing
# through them.
populate_frame_dir() {
  if cp -al "${DIST}/." "${FRAME_DIR}/" 2>/dev/null; then
    return
  fi
  # Hard links need the install on the same filesystem and, with fs.protected_hardlinks, owned
  # by the frame user.
  log "warning: cannot hard link ${DIST} into ${ROOT}, copying it"
  find "${FRAME_DIR}" -mindepth 1 ! -name .gha-owner -delete
  cp -a "${DIST}/." "${FRAME_DIR}/"
}

# Writes the docker shim the runner finds first on PATH. For container create and run it adds
# the frame's labels and resource limits; network create gets the labels. Anything else passes
# through untouched.
write_docker_shim() {
  local real limits=()
  real="$(command -v docker)" || die "docker not found on PATH"
  [[ -n "${CUE_THREADS:-}" ]] && limits+=(--cpus "${CUE_THREADS}")
  [[ -n "${CUE_MEMORY:-}" ]] && limits+=(--memory "${CUE_MEMORY}k")
  mkdir "${FRAME_DIR}/.gha-bin"
  {
    echo '#!/bin/bash'
    printf 'labels=(--label %q --label %q)\n' "${FRAME_LABEL}=${FRAME_ID}" "${OWNER_LABEL}=${OWNER}"
    printf 'limits=(%s)\n' "${limits[*]@Q}"
    printf 'real=%q\n' "${real}"
    cat << 'EOF'
case "$1 ${2:-}" in
  "container create"* | "container run"*) exec "$real" "$1" "$2" "${labels[@]}" "${limits[@]}" "${@:3}" ;;
  "network create"*) exec "$real" "$1" "$2" "${labels[@]}" "${@:3}" ;;
esac
case "$1" in
  create | run) exec "$real" "$1" "${labels[@]}" "${limits[@]}" "${@:2}" ;;
esac
exec "$real" "$@"
EOF
  } > "${FRAME_DIR}/.gha-bin/docker"
  chmod 0755 "${FRAME_DIR}/.gha-bin/docker"
  PATH="${FRAME_DIR}/.gha-bin:${PATH}"
}

# Removes the frame's containers and networks, by label.
remove_containers() {
  local ids
  ids="$(docker ps -aq --filter "label=${FRAME_LABEL}=${FRAME_ID}")" || return 0
  # shellcheck disable=SC2086 # one id per word
  [[ -z "${ids}" ]] || docker rm -f ${ids} > /dev/null || true
  ids="$(docker network ls -q --filter "label=${FRAME_LABEL}=${FRAME_ID}")" || return 0
  # shellcheck disable=SC2086
  [[ -z "${ids}" ]] || docker network rm ${ids} > /dev/null || true
}

# Gives the runner STOP_TIMEOUT seconds to stop, then kills it.
stop_runner() {
  kill -0 "${RUNNER_PID}" 2> /dev/null || return 0
  kill -TERM "${RUNNER_PID}" 2> /dev/null || true
  local deadline=$((SECONDS + STOP_TIMEOUT))
  while kill -0 "${RUNNER_PID}" 2> /dev/null && ((SECONDS < deadline)); do
    sleep 0.2
  done
  kill -KILL "${RUNNER_PID}" 2> /dev/null || true
}

# Containers belong to the host's dockerd, outside the frame's cgroup, so nothing else stops them
# when the frame ends. This runs within RQD's kill grace period; gc.sh catches what a SIGKILL
# leaves behind.
cleanup() {
  local rc=$?
  trap - EXIT INT TERM
  log "cleaning up"
  [[ -z "${RUNNER_PID:-}" ]] || stop_runner
  [[ -z "${FRAME_ID:-}" ]] || remove_containers
  if [[ -n "${FRAME_DIR:-}" ]]; then
    rm -rf "${FRAME_DIR}" || log "warning: could not remove ${FRAME_DIR}; gc.sh will retry"
  fi
  exit "${rc}"
}

main() {
  read_jit_config
  [[ "${STOP_TIMEOUT}" =~ ^[0-9]+$ ]] || die "GHA_STOP_TIMEOUT must be a number of seconds"
  [[ "${CUE_FRAME_ID:-}" =~ ^[A-Za-z0-9-]+$ ]] || die "CUE_FRAME_ID must be set to the frame id, got '${CUE_FRAME_ID:-}'"
  [[ -x "${DIST}/run.sh" ]] || die "no runner install at ${DIST}"
  readonly FRAME_ID="${CUE_FRAME_ID}"
  OWNER="$(owner_id)"

  trap cleanup EXIT
  trap 'exit 130' INT
  trap 'exit 143' TERM

  mkdir -p "${ROOT}"
  mkdir "${ROOT}/${FRAME_ID}"
  FRAME_DIR="${ROOT}/${FRAME_ID}"
  # gc.sh removes frame dirs whose owner is gone.
  printf '%s\n' "${OWNER}" > "${FRAME_DIR}/.gha-owner"
  populate_frame_dir
  write_docker_shim
  log "frame dir ${FRAME_DIR}, owner ${OWNER}"

  # The runner reads its JIT config from ACTIONS_RUNNER_INPUT_JITCONFIG and clears it before
  # running jobs, so the config is never in a command line and never written to disk by us.
  cd "${FRAME_DIR}"
  ACTIONS_RUNNER_INPUT_JITCONFIG="${JIT_CONFIG}" ./run.sh &
  RUNNER_PID=$!
  unset JIT_CONFIG
  local rc=0
  # Bash runs traps only between commands; waiting on a background job lets INT and TERM
  # interrupt the wait.
  wait "${RUNNER_PID}" || rc=$?
  log "runner exited with ${rc}"
  return "${rc}"
}

main "$@"
