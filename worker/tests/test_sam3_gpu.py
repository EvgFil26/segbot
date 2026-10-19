"""Проверка настоящей SAM3 на testdata/images (критерий приёмки M4).

Запуск (нужны веса facebook/sam3 и HF_TOKEN; на CPU работает, но медленно):

    WORKER_FAKE=0 HF_TOKEN=... pytest -m gpu -s

expected.json: {"файл.jpg": {"concept": ожидаемое_число, ...}, ...}. Допуск ±1.
"""

from __future__ import annotations

import json
import time
from pathlib import Path

import pytest
from PIL import Image

from segworker.config import Settings

pytestmark = pytest.mark.gpu

DATA = Path(__file__).resolve().parents[2] / "testdata" / "images"


@pytest.fixture(scope="module")
def segmenter():
    pytest.importorskip("torch")
    pytest.importorskip("transformers")
    from segworker.model import Sam3Segmenter

    seg = Sam3Segmenter(Settings(worker_fake=False))
    seg.warmup()
    return seg


def _cases():
    path = DATA / "expected.json"
    if not path.exists():
        return []
    data = json.loads(path.read_text(encoding="utf-8"))
    return [(k, v) for k, v in data.items() if not k.startswith("_")]


@pytest.mark.parametrize(
    ("name", "expected"),
    _cases() or [pytest.param("", {}, marks=pytest.mark.skip("no expected.json"))],
)
def test_counts(segmenter, name, expected):
    img = Image.open(DATA / name).convert("RGB")
    concepts = list(expected)
    start = time.monotonic()
    res = segmenter.segment(img, concepts, score_threshold=0.5, mask_threshold=0.5, seed=name)
    took = time.monotonic() - start
    counts = {c: len(r) for c, r in zip(concepts, res, strict=True)}
    print(f"\n{name}: {counts} за {took:.1f} с на {segmenter.device}")
    for c, want in expected.items():
        assert abs(counts[c] - want) <= 1, f"{name}/{c}: найдено {counts[c]}, ожидалось {want}±1"
