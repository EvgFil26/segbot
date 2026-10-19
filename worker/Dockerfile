# Воркер с GPU (CUDA 12.x). Используется docker-compose.gpu.yml. Боевой режим включается в M4.
FROM nvidia/cuda:12.8.1-cudnn-runtime-ubuntu24.04
ENV DEBIAN_FRONTEND=noninteractive PYTHONDONTWRITEBYTECODE=1 PYTHONUNBUFFERED=1 \
    HF_HOME=/models/hf WORKER_FAKE=0
RUN apt-get update && apt-get install -y --no-install-recommends python3 python3-venv \
    && rm -rf /var/lib/apt/lists/*
RUN python3 -m venv /venv
ENV PATH=/venv/bin:$PATH
WORKDIR /app
COPY pyproject.toml ./
COPY segworker ./segworker
RUN pip install --no-cache-dir --index-url https://download.pytorch.org/whl/cu128 torch torchvision \
    && pip install --no-cache-dir ".[model]"
RUN useradd -r -u 10001 worker && mkdir -p /models && chown worker /models
USER worker
EXPOSE 50051 9100
CMD ["python", "-m", "segworker.main"]
