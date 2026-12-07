#!/bin/sh
# Lint and regenerate protobuf code (SPEC-007 REQ-007-1). Runs in Docker, so no local Go,
# buf or protoc is needed:
#   MSYS_NO_PATHCONV=1 docker run --rm -v "$PWD:/src" -v cv-gomod:/go/pkg/mod -w /src golang:1 sh scripts/gen-proto.sh
# Versions are pinned; protoc-gen-go must match google.golang.org/protobuf in go.mod.
# Generated: internal/gen/eventsv1 (SPEC-007) and internal/gen/inferencepb (KServe v2, SPEC-010).
set -eu
BUF_VERSION=v1.76.0
PROTOC_GEN_GO_VERSION=v1.36.12
PROTOC_GEN_GO_GRPC_VERSION=v1.6.2
GOBIN=/tmp/bin go install "github.com/bufbuild/buf/cmd/buf@${BUF_VERSION}"
GOBIN=/tmp/bin go install "google.golang.org/protobuf/cmd/protoc-gen-go@${PROTOC_GEN_GO_VERSION}"
GOBIN=/tmp/bin go install "google.golang.org/grpc/cmd/protoc-gen-go-grpc@${PROTOC_GEN_GO_GRPC_VERSION}"
export PATH="/tmp/bin:$PATH"
buf lint
buf format -d --exit-code api/proto
buf generate
echo "generated: $(find internal/gen -name '*.pb.go' | tr '\n' ' ')"
