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

# Removes what runner frames leave behind on a render node when they die without cleaning up
# (SIGKILL, crash, reboot). Run it periodically as the runner user, e.g. from
# gha-runner-gc.timer. Every step is best effort; one failing doesn't stop the others.
#
#   - containers and networks labeled by entrypoint.sh whose owner process is gone;
#   - frame dirs whose owner process is gone;
#   - sphub job dirs older than the retention period;
#   - Docker images and build cache unused for longer than the prune age.
#
# Optional environment:
#   GHA_RUNNER_ROOT       frame dirs (default /home/ci-user/.gha/frames)
#   GHA_SPHUB_JOBS_DIR    sphub job dirs (default /home/ci-user/.sphub/v1/jobs)
#   GHA_JOBS_RETENTION    days to keep sphub job dirs (default 2)
#   GHA_PRUNE_UNTIL       docker prune age filter (default 168h)

set -uo pipefail

readonly ROOT="${GHA_RUNNER_ROOT:-/home/ci-user/.gha/frames}"
readonly JOBS_DIR="${GHA_SPHUB_JOBS_DIR:-/home/ci-user/.sphub/v1/jobs}"
readonly RETENTION="${GHA_JOBS_RETENTION:-2}"
readonly PRUNE_UNTIL="${GHA_PRUNE_UNTIL:-168h}"
readonly OWNER_LABEL=org.opencue.gha.owner
# A frame dir without an owner file this old was abandoned before its owner was written.
readonly UNOWNED_MINUTES=60

log() { printf '%s cue-gha-gc: %s\n' "$(date -u +%FT%TZ)" "$*" >&2; }

# Reports whether owner, "<pid>:<start time>" as written by entrypoint.sh, is a live process.
alive() {
  local pid="${1%%:*}" start="${1#*:}" stat fields
  [[ "${pid}" =~ ^[0-9]+$ ]] || return 1
  stat="$(< "/proc/${pid}/stat")" 2> /dev/null || return 1
  read -ra fields <<< "${stat##*) }"
  [[ "${fields[19]}" == "${start}" ]]
}

# Removes the containers, then the networks, whose owner label names a dead process.
gc_docker() {
  local kind id owner
  for kind in container network; do
    while read -r id owner; do
      if [[ -z "${id}" ]] || alive "${owner}"; then
        continue
      fi
      log "removing ${kind} ${id} of dead owner ${owner}"
      if [[ "${kind}" == container ]]; then
        docker rm -f "${id}" > /dev/null || true
      else
        docker network rm "${id}" > /dev/null || true
      fi
    done < <(list "${kind}")
  done
}

# Prints "<id> <owner>" for every container or network with an owner label.
list() {
  local all=()
  [[ "$1" == container ]] && all=(-a)
  docker "$1" ls "${all[@]}" --filter "label=${OWNER_LABEL}" \
    --format "{{.ID}} {{.Label \"${OWNER_LABEL}\"}}" || log "listing ${1}s failed"
}

gc_frame_dirs() {
  local dir owner
  [[ -d "${ROOT}" ]] || return 0
  for dir in "${ROOT}"/*/; do
    dir="${dir%/}"
    [[ -d "${dir}" ]] || continue
    if [[ -f "${dir}/.gha-owner" ]]; then
      owner="$(< "${dir}/.gha-owner")"
      alive "${owner}" && continue
    elif [[ -z "$(find "${dir}" -maxdepth 0 -mmin +"${UNOWNED_MINUTES}")" ]]; then
      continue
    fi
    log "removing frame dir ${dir}"
    rm -rf "${dir}" || log "could not remove ${dir} completely"
  done
}

gc_sphub_jobs() {
  [[ -d "${JOBS_DIR}" ]] || return 0
  find "${JOBS_DIR}" -mindepth 1 -maxdepth 1 -mtime +"${RETENTION}" -print0 |
    while IFS= read -r -d '' dir; do
      log "removing sphub job dir ${dir}"
      rm -rf "${dir}" || log "could not remove ${dir} completely"
    done
}

gc_images() {
  docker image prune -af --filter "until=${PRUNE_UNTIL}" > /dev/null || log "image prune failed"
  docker builder prune -af --filter "until=${PRUNE_UNTIL}" > /dev/null || log "builder prune failed"
}

main() {
  [[ "${RETENTION}" =~ ^[0-9]+$ ]] || { log "GHA_JOBS_RETENTION must be a number of days"; exit 1; }
  gc_docker
  gc_frame_dirs
  gc_sphub_jobs
  gc_images
}

main "$@"
