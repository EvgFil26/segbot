"""Доступ к S3/MinIO: скачать вход, загрузить результаты."""

from __future__ import annotations

import boto3
from botocore.client import Config
from botocore.exceptions import ClientError

from segworker.config import Settings


class ObjectNotFoundError(Exception):
    """Объекта нет в бакете."""


class Storage:
    def __init__(self, settings: Settings) -> None:
        scheme = "https" if settings.s3_use_ssl else "http"
        self._bucket = settings.s3_bucket
        self._client = boto3.client(
            "s3",
            endpoint_url=f"{scheme}://{settings.s3_endpoint}",
            aws_access_key_id=settings.s3_access_key,
            aws_secret_access_key=settings.s3_secret_key,
            region_name="us-east-1",
            config=Config(signature_version="s3v4", s3={"addressing_style": "path"}),
        )

    def get(self, key: str) -> bytes:
        try:
            obj = self._client.get_object(Bucket=self._bucket, Key=key)
        except ClientError as e:
            if e.response.get("Error", {}).get("Code") in ("NoSuchKey", "404", "NotFound"):
                raise ObjectNotFoundError(key) from e
            raise
        return obj["Body"].read()

    def put(self, key: str, data: bytes, content_type: str) -> None:
        self._client.put_object(Bucket=self._bucket, Key=key, Body=data, ContentType=content_type)

    def ping(self) -> None:
        self._client.head_bucket(Bucket=self._bucket)
