"""Общие фикстуры: S3 на moto-сервере и воркер в fake-режиме на случайном порту."""

import io
import socket

import boto3
import grpc
import pytest
from moto.server import ThreadedMotoServer
from PIL import Image

from segworker.config import Settings
from segworker.main import build_server

BUCKET = "segbot"


def _free_port() -> int:
    with socket.socket() as s:
        s.bind(("127.0.0.1", 0))
        return s.getsockname()[1]


@pytest.fixture(scope="session")
def s3_endpoint():
    port = _free_port()
    srv = ThreadedMotoServer(ip_address="127.0.0.1", port=port)
    srv.start()
    endpoint = f"127.0.0.1:{port}"
    client = boto3.client(
        "s3",
        endpoint_url=f"http://{endpoint}",
        aws_access_key_id="test",
        aws_secret_access_key="test",
        region_name="us-east-1",
    )
    client.create_bucket(Bucket=BUCKET)
    yield endpoint, client
    srv.stop()


@pytest.fixture(scope="session")
def settings(s3_endpoint):
    endpoint, _ = s3_endpoint
    return Settings(
        worker_fake=True,
        s3_endpoint=endpoint,
        s3_access_key="test",
        s3_secret_key="test",
        s3_bucket=BUCKET,
    )


@pytest.fixture(scope="session")
def channel(settings):
    server, port = build_server(settings, port=0)
    server.start()
    ch = grpc.insecure_channel(f"127.0.0.1:{port}")
    yield ch
    ch.close()
    server.stop(grace=None)


def put_jpeg(client, key: str, size=(640, 480), color=(120, 130, 140), exif_rotate=False):
    img = Image.new("RGB", size, color)
    buf = io.BytesIO()
    if exif_rotate:
        exif = Image.Exif()
        exif[0x0112] = 6  # Orientation: повернуть на 90° по часовой
        img.save(buf, format="JPEG", exif=exif)
    else:
        img.save(buf, format="JPEG")
    client.put_object(Bucket=BUCKET, Key=key, Body=buf.getvalue())
