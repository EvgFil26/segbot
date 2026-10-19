#!/usr/bin/env bash
# Генерирует Python-код из proto в worker/segworker/gen.
# Требует: pip install grpcio-tools
set -euo pipefail
cd "$(dirname "$0")/.."

OUT=worker/segworker/gen
rm -rf "$OUT" && mkdir -p "$OUT"

python3 -m grpc_tools.protoc \
  -I api/proto \
  --python_out="$OUT" \
  --pyi_out="$OUT" \
  --grpc_python_out="$OUT" \
  segmentation/v1/segmentation.proto

# Пакеты и абсолютный импорт внутри segworker.gen
touch "$OUT/__init__.py" "$OUT/segmentation/__init__.py" "$OUT/segmentation/v1/__init__.py"
sed -i 's/^from segmentation\.v1 import/from segworker.gen.segmentation.v1 import/' \
  "$OUT/segmentation/v1/segmentation_pb2_grpc.py"
echo "python stubs -> $OUT"
