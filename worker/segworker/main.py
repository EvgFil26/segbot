"""Точка входа воркера: gRPC-сервер, health и /metrics."""

from __future__ import annotations

import logging
import signal
import threading
from concurrent import futures

import grpc
from grpc_health.v1 import health, health_pb2, health_pb2_grpc
from prometheus_client import start_http_server

from segworker.config import Settings
from segworker.gen.segmentation.v1 import segmentation_pb2_grpc as pb_grpc
from segworker.model import load_segmenter
from segworker.server import SegmentationService
from segworker.storage import Storage

SERVICE_NAME = "segmentation.v1.SegmentationService"
log = logging.getLogger("segworker")


def build_server(settings: Settings, port: int | None = None) -> tuple[grpc.Server, int]:
    """Собирает сервер; health = SERVING только после прогрева модели."""
    health_servicer = health.HealthServicer()
    for name in ("", SERVICE_NAME):
        health_servicer.set(name, health_pb2.HealthCheckResponse.NOT_SERVING)

    segmenter = load_segmenter(settings)
    storage = Storage(settings)

    server = grpc.server(futures.ThreadPoolExecutor(max_workers=2))
    pb_grpc.add_SegmentationServiceServicer_to_server(
        SegmentationService(settings, segmenter, storage), server
    )
    health_pb2_grpc.add_HealthServicer_to_server(health_servicer, server)
    bound = server.add_insecure_port(f"[::]:{settings.worker_grpc_port if port is None else port}")

    log.info("warming up model_id=%s", segmenter.model_id)
    segmenter.warmup()
    for name in ("", SERVICE_NAME):
        health_servicer.set(name, health_pb2.HealthCheckResponse.SERVING)
    return server, bound


def main() -> None:
    settings = Settings()
    logging.basicConfig(
        level=settings.log_level.upper(),
        format='{"ts":"%(asctime)s","level":"%(levelname)s","service":"worker",'
        '"logger":"%(name)s","msg":"%(message)s"}',
    )
    start_http_server(settings.worker_metrics_port)
    server, port = build_server(settings)
    server.start()
    log.info("worker listening on :%d (fake=%s)", port, settings.worker_fake)

    stop = threading.Event()
    for sig in (signal.SIGTERM, signal.SIGINT):
        signal.signal(sig, lambda *_: stop.set())
    stop.wait()
    log.info("shutting down")
    server.stop(grace=30).wait()


if __name__ == "__main__":
    main()
