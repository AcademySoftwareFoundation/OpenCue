#!/bin/bash

# Generates the scaler's Go protobuf messages and gRPC stubs from OpenCue's protos into gen/.
#
# Usage: generate_proto.sh [proto source dir]   (default: ../proto/src)
#
# Needs protoc and, on the PATH, the plugins go.mod lists as tools (`go install tool`).

set -euo pipefail

cd "$(dirname "$0")"
proto_dir="${1:-../proto/src}"
module="$(go list -m)"
go_pkg="${module}/gen/opencue"
out_dir="gen/opencue"

# The protos declare the rest gateway's go_package; remap every file into this module.
protos=()
mappings=()
for f in "${proto_dir}"/*.proto; do
  name="$(basename "${f}")"
  protos+=("${name}")
  mappings+=("M${name}=${go_pkg};opencue")
done
go_opts="$(IFS=,; echo "${mappings[*]}")"

rm -rf "${out_dir}"
mkdir -p "${out_dir}"
protoc -I "${proto_dir}" \
  --go_out "${out_dir}" \
  --go_opt "paths=source_relative,${go_opts}" \
  --go-grpc_out "${out_dir}" \
  --go-grpc_opt "paths=source_relative,${go_opts}" \
  "${protos[@]}"
