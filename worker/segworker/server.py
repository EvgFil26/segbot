"""gRPC SegmentationService: скачать → сегментировать → отрисовать → загрузить."""

from __future__ import annotations

import io
import logging
import threading
import time

import grpc
import numpy as np
from PIL import Image, ImageOps, UnidentifiedImageError
from prometheus_client import Counter, Histogram

from segworker import render
from segworker.config import Settings
from segworker.gen.segmentation.v1 import segmentation_pb2 as pb
from segworker.gen.segmentation.v1 import segmentation_pb2_grpc as pb_grpc
from segworker.model import Detection, Segmenter
from segworker.storage import ObjectNotFoundError, Storage

log = logging.getLogger(__name__)

MAX_IMAGES = 10
MAX_CONCEPTS = 5
OOM_RETRY_SIDE = 1024

INFERENCE_SECONDS = Histogram(
    "segbot_worker_inference_seconds",
    "Время инференса одного изображения",
    buckets=(0.05, 0.1, 0.25, 0.5, 1, 2, 4, 8, 16, 32),
)
OOM_TOTAL = Counter("segbot_worker_oom_total", "CUDA OOM во время инференса")


class _Abort(Exception):
    def __init__(self, code: grpc.StatusCode, message: str) -> None:
        super().__init__(message)
        self.code = code
        self.message = message


def _is_oom(e: BaseException) -> bool:
    return type(e).__name__ == "OutOfMemoryError"


def _fit(image: Image.Image, max_side: int) -> Image.Image:
    if max(image.size) <= max_side:
        return image
    scale = max_side / max(image.size)
    size = (max(1, round(image.width * scale)), max(1, round(image.height * scale)))
    return image.resize(size, Image.LANCZOS)


def load_image(data: bytes, max_side: int) -> Image.Image:
    """Открыть, развернуть по EXIF, перевести в RGB, ограничить размер."""
    try:
        img = Image.open(io.BytesIO(data))
        img = ImageOps.exif_transpose(img)
        img = img.convert("RGB")
    except (UnidentifiedImageError, OSError, Image.DecompressionBombError) as e:
        raise _Abort(grpc.StatusCode.INVALID_ARGUMENT, f"cannot decode image: {e}") from e
    return _fit(img, max_side)


class SegmentationService(pb_grpc.SegmentationServiceServicer):
    def __init__(self, settings: Settings, segmenter: Segmenter, storage: Storage) -> None:
        self._s = settings
        self._seg = segmenter
        self._storage = storage
        self._lock = threading.Lock()  # на GPU всегда одна задача

    # --- gRPC ---------------------------------------------------------------

    def Segment(self, request: pb.SegmentRequest, context: grpc.ServicerContext):  # noqa: N802
        started = time.monotonic()
        try:
            self._validate(request)
            images = [self._process(request, i, key) for i, key in enumerate(request.input_keys)]
        except _Abort as e:
            log.warning("segment rejected job_id=%s code=%s: %s", request.job_id, e.code, e.message)
            context.abort(e.code, e.message)
        except Exception as e:  # noqa: BLE001 — граница сервиса
            log.exception("segment failed job_id=%s", request.job_id)
            context.abort(grpc.StatusCode.INTERNAL, f"internal error: {type(e).__name__}")
        return pb.SegmentResponse(
            images=images,
            inference_ms=int((time.monotonic() - started) * 1000),
            model_id=self._seg.model_id,
        )

    # --- internals ----------------------------------------------------------

    @staticmethod
    def _validate(req: pb.SegmentRequest) -> None:
        bad = grpc.StatusCode.INVALID_ARGUMENT
        if not req.job_id:
            raise _Abort(bad, "job_id is required")
        if not 1 <= len(req.input_keys) <= MAX_IMAGES:
            raise _Abort(bad, f"input_keys: expected 1..{MAX_IMAGES}, got {len(req.input_keys)}")
        if not 1 <= len(req.concepts) <= MAX_CONCEPTS:
            raise _Abort(bad, f"concepts: expected 1..{MAX_CONCEPTS}, got {len(req.concepts)}")
        if any(not c.text_en.strip() for c in req.concepts):
            raise _Abort(bad, "concepts: text_en must not be empty")

    def _segment(self, req: pb.SegmentRequest, image: Image.Image) -> list[list[Detection]]:
        concepts = [c.text_en.strip() for c in req.concepts]
        score_t = req.score_threshold or self._s.score_threshold
        mask_t = req.mask_threshold or self._s.mask_threshold
        with self._lock, INFERENCE_SECONDS.time():
            try:
                return self._seg.segment(
                    image,
                    concepts,
                    score_threshold=score_t,
                    mask_threshold=mask_t,
                    seed=req.job_id,
                )
            except Exception as e:
                if not _is_oom(e):
                    raise
                OOM_TOTAL.inc()
                free = getattr(self._seg, "free_memory", None)
                if free:
                    free()
                log.warning("OOM job_id=%s, retrying at %dpx", req.job_id, OOM_RETRY_SIDE)
            small = _fit(image, OOM_RETRY_SIDE)
            try:
                dets = self._seg.segment(
                    small,
                    concepts,
                    score_threshold=score_t,
                    mask_threshold=mask_t,
                    seed=req.job_id,
                )
            except Exception as e:
                if _is_oom(e):
                    OOM_TOTAL.inc()
                    raise _Abort(grpc.StatusCode.RESOURCE_EXHAUSTED, "GPU out of memory") from e
                raise
        return [[_upscale(d, image.size) for d in per] for per in dets]

    def _process(self, req: pb.SegmentRequest, index: int, key: str) -> pb.ImageResult:
        try:
            data = self._storage.get(key)
        except ObjectNotFoundError as e:
            raise _Abort(grpc.StatusCode.NOT_FOUND, f"object not found: {key}") from e
        image = load_image(data, self._s.max_image_side)

        detections = self._segment(req, image)
        min_px = self._s.min_mask_area * image.width * image.height
        detections = [[d for d in per if int(d.mask.sum()) >= min_px] for per in detections]

        concept_masks = [[d.mask for d in per] for per in detections]
        all_masks = [m for per in concept_masks for m in per]
        prefix = f"outputs/{req.job_id}/{index}"

        overlay_key = f"{prefix}/overlay.jpg"
        self._storage.put(overlay_key, render.render_overlay(image, concept_masks), "image/jpeg")

        cutout_key = ""
        cutout = render.render_cutout(image, all_masks)
        if cutout is not None:
            cutout_key = f"{prefix}/cutout.png"
            self._storage.put(cutout_key, cutout, "image/png")

        product_key = ""
        if req.mode == pb.MODE_PRODUCT:
            opts = req.product
            product = render.render_product(
                image,
                all_masks,
                canvas_width=opts.canvas_width or 900,
                canvas_height=opts.canvas_height or 1200,
                padding=opts.padding or 0.08,
            )
            if product is not None:
                product_key = f"{prefix}/product.jpg"
                self._storage.put(product_key, product, "image/jpeg")

        return pb.ImageResult(
            input_key=key,
            concepts=[
                pb.ConceptResult(
                    text_en=c.text_en,
                    label_ru=c.label_ru,
                    count=len(per),
                    scores=[d.score for d in per],
                )
                for c, per in zip(req.concepts, detections, strict=True)
            ],
            overlay_key=overlay_key,
            cutout_key=cutout_key,
            product_key=product_key,
            width=image.width,
            height=image.height,
        )


def _upscale(d: Detection, size: tuple[int, int]) -> Detection:
    """Маска, посчитанная на уменьшенной картинке, → исходный размер."""
    if d.mask.shape[::-1] == size:
        return d
    m = Image.fromarray(d.mask.astype(np.uint8) * 255).resize(size, Image.NEAREST)
    return Detection(mask=np.asarray(m) > 127, score=d.score)
