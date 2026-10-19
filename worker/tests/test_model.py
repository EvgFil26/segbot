"""Обёртка Sam3Segmenter на подменённых torch, модели и процессоре.

Проверяет склейку: признаки изображения считаются один раз, модель вызывается
на каждый концепт, пороги доходят до постобработки, маски превращаются в Detection.
Настоящие веса проверяет test_sam3_gpu.py (маркер gpu).
"""

from __future__ import annotations

import contextlib
import sys
import types

import numpy as np
import pytest
from PIL import Image

from segworker.config import Settings


class _Tensor:
    def __init__(self, arr):
        self.arr = np.asarray(arr)

    def detach(self):
        return self

    def float(self):
        return self

    def cpu(self):
        return self

    def numpy(self):
        return self.arr

    def tolist(self):
        return self.arr.tolist()

    def __len__(self):
        return len(self.arr)


class _Batch(dict):
    def to(self, device):
        self["moved_to"] = device
        return self

    def __getattr__(self, name):
        return self[name]


@pytest.fixture
def fake_torch(monkeypatch):
    calls = {"threads": None}
    torch = types.ModuleType("torch")
    torch.cuda = types.SimpleNamespace(is_available=lambda: False, empty_cache=lambda: None)
    torch.inference_mode = contextlib.nullcontext
    torch.set_num_threads = lambda n: calls.__setitem__("threads", n)
    monkeypatch.setitem(sys.modules, "torch", torch)
    return calls


class FakeProcessor:
    def __init__(self):
        self.post_calls = []

    def __call__(self, images=None, text=None, return_tensors=None):
        if images is not None:
            return _Batch(
                pixel_values="PIXELS", original_sizes=_Tensor([[images.height, images.width]])
            )
        return _Batch(input_ids=f"IDS:{text}", attention_mask="MASK")

    def post_process_instance_segmentation(self, outputs, threshold, mask_threshold, target_sizes):
        self.post_calls.append((outputs["concept"], threshold, mask_threshold, target_sizes))
        h, w = target_sizes[0]
        if outputs["concept"] == "nothing":
            return [{"masks": _Tensor(np.zeros((0, h, w))), "scores": _Tensor([])}]
        masks = np.zeros((2, h, w), dtype=np.float32)
        masks[0, :2, :2] = 1
        masks[1, -2:, -2:] = 1
        return [{"masks": _Tensor(masks), "scores": _Tensor([0.91234, 0.7])}]


class FakeModel:
    def __init__(self):
        self.vision_calls = 0
        self.forward_calls = []
        self.device = None

    def to(self, device):
        self.device = device
        return self

    def eval(self):
        return self

    def get_vision_features(self, pixel_values):
        self.vision_calls += 1
        assert pixel_values == "PIXELS"
        return "VISION_EMBEDS"

    def __call__(self, vision_embeds, input_ids, attention_mask, **_):
        assert vision_embeds == "VISION_EMBEDS"
        assert attention_mask == "MASK"
        concept = input_ids.removeprefix("IDS:")
        self.forward_calls.append(concept)
        return {"concept": concept}


def _segmenter(settings=None):
    from segworker.model import Sam3Segmenter

    model, proc = FakeModel(), FakeProcessor()
    seg = Sam3Segmenter(settings or Settings(worker_fake=False), model=model, processor=proc)
    return seg, model, proc


def test_segment_reuses_vision_features(fake_torch):
    seg, model, proc = _segmenter()
    img = Image.new("RGB", (8, 6))
    res = seg.segment(
        img, ["car", "nothing", "person"], score_threshold=0.4, mask_threshold=0.6, seed="j"
    )

    assert model.vision_calls == 1, "признаки изображения считаются один раз"
    assert model.forward_calls == ["car", "nothing", "person"]
    assert [len(r) for r in res] == [2, 0, 2]
    d = res[0][0]
    assert d.mask.shape == (6, 8) and d.mask.dtype == bool
    assert d.mask[:2, :2].all() and d.mask.sum() == 4
    assert d.score == 0.9123
    assert proc.post_calls[0] == ("car", 0.4, 0.6, [[6, 8]])


def test_device_cpu_and_threads(fake_torch):
    seg, model, _ = _segmenter(Settings(worker_fake=False, sam3_device="auto", torch_threads=4))
    assert seg.device == "cpu" and model.device == "cpu"
    assert fake_torch["threads"] == 4


def test_cuda_requested_but_missing(fake_torch):
    from segworker.model import Sam3Segmenter

    with pytest.raises(RuntimeError, match="CUDA is not available"):
        Sam3Segmenter(
            Settings(worker_fake=False, sam3_device="cuda"),
            model=FakeModel(),
            processor=FakeProcessor(),
        )


def test_warmup(fake_torch):
    seg, model, _ = _segmenter()
    seg.warmup()
    assert model.forward_calls == ["object"]


def test_load_segmenter_fake_does_not_import_torch(monkeypatch):
    monkeypatch.setitem(sys.modules, "torch", None)  # импорт torch упадёт
    from segworker.model import load_segmenter

    assert load_segmenter(Settings(worker_fake=True)).model_id == "fake"
