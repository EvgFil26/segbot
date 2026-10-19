"""Fake-сегментатор: детерминированные эллипсы вместо SAM3.

Нужен, чтобы весь пайплайн работал без GPU. Правила:
- число объектов на концепт — 1..3, зависит от хэша (seed, концепт);
- концепт "nothing" всегда даёт 0 объектов (для проверки пустого результата);
- одинаковые входы дают одинаковые маски.
"""

from __future__ import annotations

import hashlib
import random

import numpy as np
from PIL import Image

from segworker.model import Detection

EMPTY_CONCEPT = "nothing"


class FakeSegmenter:
    model_id = "fake"

    def warmup(self) -> None:
        self.segment(
            Image.new("RGB", (64, 64)), ["warmup"], score_threshold=0.5, mask_threshold=0.5, seed=""
        )

    def segment(
        self,
        image: Image.Image,
        concepts: list[str],
        *,
        score_threshold: float,
        mask_threshold: float,
        seed: str,
    ) -> list[list[Detection]]:
        w, h = image.size
        yy, xx = np.mgrid[0:h, 0:w]
        result: list[list[Detection]] = []
        for concept in concepts:
            if concept == EMPTY_CONCEPT:
                result.append([])
                continue
            digest = hashlib.sha256(f"{seed}|{concept}".encode()).digest()
            rng = random.Random(digest)
            detections = []
            for _ in range(rng.randint(1, 3)):
                cx, cy = rng.uniform(0.2, 0.8) * w, rng.uniform(0.2, 0.8) * h
                rx, ry = rng.uniform(0.06, 0.18) * w, rng.uniform(0.06, 0.18) * h
                mask = ((xx - cx) / rx) ** 2 + ((yy - cy) / ry) ** 2 <= 1.0
                score = round(rng.uniform(max(score_threshold, 0.55), 0.99), 3)
                detections.append(Detection(mask=mask, score=score))
            result.append(detections)
        return result
