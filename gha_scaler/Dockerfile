# cue-gha-scaler image. Build from the repository root:
#
#   docker build -f gha_scaler/Dockerfile --build-arg VERSION=<version> .
#
# Mount the configuration at /etc/cue-gha-scaler/config.yaml and the GitHub App key where its
# github.app.privateKeyFile points.

FROM golang:1.27-bookworm AS build

RUN apt-get update && \
    apt-get install -y --no-install-recommends protobuf-compiler && \
    rm -rf /var/lib/apt/lists/*

WORKDIR /app/gha_scaler
ENV PATH=$PATH:/root/go/bin

# Dependencies and the protoc plugins (go.mod's tool block)
COPY ./gha_scaler/go.mod ./gha_scaler/go.sum ./
RUN go mod download && go install tool

# Generate the gRPC stubs from the protos
COPY ./proto /app/proto
COPY ./gha_scaler/generate_proto.sh ./
RUN ./generate_proto.sh ../proto/src

# Only the Go sources: a gen/ left in the checkout must not replace the one generated above.
COPY ./gha_scaler/cmd ./cmd
COPY ./gha_scaler/internal ./internal

# Uncomment this to run the tests
# RUN go test ./...

ARG VERSION=dev
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" \
    -o /out/cue-gha-scaler ./cmd/cue-gha-scaler

# Static binary on a minimal base with CA certificates, as a non-root user.
FROM gcr.io/distroless/static-debian12:nonroot

COPY --from=build /out/cue-gha-scaler /usr/local/bin/cue-gha-scaler

# /metrics, /healthz and /readyz
EXPOSE 9090
ENTRYPOINT ["/usr/local/bin/cue-gha-scaler", "-config", "/etc/cue-gha-scaler/config.yaml"]
