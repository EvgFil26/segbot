"""Настройки воркера из переменных окружения."""

from pydantic import Field
from pydantic_settings import BaseSettings, SettingsConfigDict


class Settings(BaseSettings):
    model_config = SettingsConfigDict(env_prefix="", case_sensitive=False, extra="ignore")

    worker_fake: bool = Field(default=True, description="1 — синтетические маски без torch")
    hf_token: str = ""
    sam3_model_id: str = "facebook/sam3"
    sam3_device: str = Field(default="auto", description="auto | cuda | cpu")
    torch_threads: int = Field(
        default=0, ge=0, description="потоки CPU для torch; 0 — по умолчанию"
    )

    score_threshold: float = Field(default=0.5, gt=0, lt=1)
    mask_threshold: float = Field(default=0.5, gt=0, lt=1)
    max_image_side: int = Field(default=2048, ge=256)
    min_mask_area: float = Field(default=0.0005, ge=0, lt=1)

    s3_endpoint: str = "minio:9000"
    s3_access_key: str = ""
    s3_secret_key: str = ""
    s3_bucket: str = "segbot"
    s3_use_ssl: bool = False

    worker_grpc_port: int = 50051
    worker_metrics_port: int = 9100
    log_level: str = "info"
