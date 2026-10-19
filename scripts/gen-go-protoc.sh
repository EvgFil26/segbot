#!/usr/bin/env bash
# Запасной путь генерации Go-кода без buf: protoc из grpcio-tools + локальные плагины.
# Основной путь — `make gen` (buf generate).
# Требует: pip install grpcio-tools; в PATH protoc-gen-go и protoc-gen-go-grpc:
#   go install google.golang.org/protobuf/cmd/protoc-gen-go@latest
#   go install google.golang.org/grpc/cmd/protoc-gen-go-grpc@latest
set -euo pipefail
cd "$(dirname "$0")/.."

mkdir -p gen/go
python3 -m grpc_tools.protoc \
  -I api/proto \
  --go_out=gen/go --go_opt=paths=source_relative \
  --go-grpc_out=gen/go --go-grpc_opt=paths=source_relative \
  segmentation/v1/segmentation.proto
echo "go stubs -> gen/go"
