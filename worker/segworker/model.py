"""Интерфейс сегментатора и выбор реализации.

Тяжёлые импорты (torch, transformers) допустимы только в этом файле
и только внутри Sam3Segmenter — fake-режим их не загружает.
"""

from __future__ import annotations

from dataclasses import dataclass
from typing import Protocol

import numpy as np
from PIL import Image

from segworker.config import Settings


@dataclass(frozen=True)
class Detection:
    """Один найденный объект: бинарная маска HxW и уверенность."""

    mask: np.ndarray  # bool, shape (H, W)
    score: float


class Segmenter(Protocol):
    model_id: str

    def warmup(self) -> None: ...

    def segment(
        self,
        image: Image.Image,
        concepts: list[str],
        *,
        score_threshold: float,
        mask_threshold: float,
        seed: str,
    ) -> list[list[Detection]]:
        """Возвращает детекции по каждому концепту, в порядке concepts."""
        ...


class Sam3Segmenter:
    """Настоящая модель SAM3. Реализуется в майлстоуне M4."""

    def __init__(self, settings: Settings) -> None:
        self.model_id = settings.sam3_model_id
        raise NotImplementedError("Sam3Segmenter is implemented in milestone M4; set WORKER_FAKE=1")

    def warmup(self) -> None:  # pragma: no cover
        raise NotImplementedError

    def segment(self, *args, **kwargs):  # pragma: no cover
        raise NotImplementedError


def load_segmenter(settings: Settings) -> Segmenter:
    if settings.worker_fake:
        from segworker.fake import FakeSegmenter

        return FakeSegmenter()
    return Sam3Segmenter(settings)
