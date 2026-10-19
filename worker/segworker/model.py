"""Интерфейс сегментатора и выбор реализации.

Тяжёлые импорты (torch, transformers) допустимы только в этом файле
и только внутри Sam3Segmenter — fake-режим их не загружает.
"""

from __future__ import annotations

import logging
import os
from dataclasses import dataclass
from typing import Any, Protocol

import numpy as np
from PIL import Image

from segworker.config import Settings

log = logging.getLogger(__name__)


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
    """Настоящая SAM3 через transformers (Sam3Model + Sam3Processor).

    Признаки изображения считаются один раз и переиспользуются для всех концептов.
    Устройство: SAM3_DEVICE=auto (CUDA, если есть, иначе CPU) | cuda | cpu.
    """

    def __init__(self, settings: Settings, model: Any = None, processor: Any = None) -> None:
        import torch

        self._torch = torch
        self.model_id = settings.sam3_model_id
        self.device = _pick_device(torch, settings.sam3_device)
        if self.device == "cpu" and settings.torch_threads > 0:
            torch.set_num_threads(settings.torch_threads)

        if model is None or processor is None:
            from transformers import Sam3Model, Sam3Processor

            token = settings.hf_token or os.environ.get("HF_TOKEN") or None
            log.info("loading %s on %s", self.model_id, self.device)
            processor = Sam3Processor.from_pretrained(self.model_id, token=token)
            model = Sam3Model.from_pretrained(self.model_id, token=token)
        self.processor = processor
        self.model = model.to(self.device).eval()

    def warmup(self) -> None:
        self.segment(
            Image.new("RGB", (64, 64), (128, 128, 128)),
            ["object"],
            score_threshold=0.5,
            mask_threshold=0.5,
            seed="warmup",
        )
        self.free_memory()

    def segment(
        self,
        image: Image.Image,
        concepts: list[str],
        *,
        score_threshold: float,
        mask_threshold: float,
        seed: str,  # noqa: ARG002 — модель детерминирована, seed нужен только fake
    ) -> list[list[Detection]]:
        torch = self._torch
        out: list[list[Detection]] = []
        with torch.inference_mode():
            img_inputs = self.processor(images=image, return_tensors="pt").to(self.device)
            vision_embeds = self.model.get_vision_features(pixel_values=img_inputs.pixel_values)
            target_sizes = img_inputs.get("original_sizes").tolist()
            for concept in concepts:
                text_inputs = self.processor(text=concept, return_tensors="pt").to(self.device)
                outputs = self.model(vision_embeds=vision_embeds, **text_inputs)
                res = self.processor.post_process_instance_segmentation(
                    outputs,
                    threshold=score_threshold,
                    mask_threshold=mask_threshold,
                    target_sizes=target_sizes,
                )[0]
                out.append(_to_detections(res))
        return out

    def free_memory(self) -> None:
        if self.device == "cuda":
            self._torch.cuda.empty_cache()


def _pick_device(torch: Any, wanted: str) -> str:
    wanted = (wanted or "auto").lower()
    if wanted == "cuda" and not torch.cuda.is_available():
        raise RuntimeError("SAM3_DEVICE=cuda, but CUDA is not available")
    if wanted in ("cpu", "cuda"):
        return wanted
    return "cuda" if torch.cuda.is_available() else "cpu"


def _to_detections(res: dict[str, Any]) -> list[Detection]:
    """Результат post_process_instance_segmentation → список Detection на CPU."""
    masks = res.get("masks")
    scores = res.get("scores")
    if masks is None or len(masks) == 0:
        return []
    masks_np = _as_numpy(masks) > 0.5
    scores_np = _as_numpy(scores).astype(float) if scores is not None else np.ones(len(masks_np))
    return [
        Detection(mask=masks_np[i], score=round(float(scores_np[i]), 4))
        for i in range(len(masks_np))
    ]


def _as_numpy(x: Any) -> np.ndarray:
    if hasattr(x, "detach"):
        x = x.detach().float().cpu().numpy()
    return np.asarray(x)


def load_segmenter(settings: Settings) -> Segmenter:
    if settings.worker_fake:
        from segworker.fake import FakeSegmenter

        return FakeSegmenter()
    return Sam3Segmenter(settings)
