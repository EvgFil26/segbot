"""Отрисовка результатов. Чистые функции на numpy/PIL, без модели и S3."""

from __future__ import annotations

import io
from importlib import resources

import cv2
import numpy as np
from PIL import Image, ImageDraw, ImageFont

# 8 цветов, хорошо различимых на фото (RGB).
PALETTE: list[tuple[int, int, int]] = [
    (230, 57, 70),
    (29, 161, 242),
    (46, 204, 113),
    (255, 159, 28),
    (155, 89, 182),
    (26, 188, 156),
    (241, 196, 15),
    (236, 64, 122),
]
FILL_ALPHA = 0.45
CONTOUR_PX = 2


def _font(size: int) -> ImageFont.FreeTypeFont:
    path = resources.files("segworker") / "fonts" / "DejaVuSans-Bold.ttf"
    with resources.as_file(path) as p:
        return ImageFont.truetype(str(p), size)


def _bbox(mask: np.ndarray) -> tuple[int, int, int, int] | None:
    ys, xs = np.nonzero(mask)
    if len(xs) == 0:
        return None
    return int(xs.min()), int(ys.min()), int(xs.max()), int(ys.max())


def render_overlay(image: Image.Image, concept_masks: list[list[np.ndarray]]) -> bytes:
    """Оверлей: заливка и контур цветом концепта, номер объекта у угла бокса. JPEG q90."""
    base = np.asarray(image.convert("RGB"), dtype=np.float32)
    out = base.copy()
    h, w = base.shape[:2]

    for ci, masks in enumerate(concept_masks):
        color = np.array(PALETTE[ci % len(PALETTE)], dtype=np.float32)
        for m in masks:
            out[m] = out[m] * (1 - FILL_ALPHA) + color * FILL_ALPHA

    canvas = np.clip(out, 0, 255).astype(np.uint8)
    for ci, masks in enumerate(concept_masks):
        color = PALETTE[ci % len(PALETTE)]
        for m in masks:
            contours, _ = cv2.findContours(
                m.astype(np.uint8), cv2.RETR_EXTERNAL, cv2.CHAIN_APPROX_SIMPLE
            )
            cv2.drawContours(canvas, contours, -1, color, CONTOUR_PX)

    pil = Image.fromarray(canvas)
    draw = ImageDraw.Draw(pil)
    font = _font(max(14, h // 60))
    pad = 3
    for ci, masks in enumerate(concept_masks):
        color = PALETTE[ci % len(PALETTE)]
        for oi, m in enumerate(masks, start=1):
            box = _bbox(m)
            if box is None:
                continue
            label = str(oi)
            left, top, right, bottom = draw.textbbox((0, 0), label, font=font)
            tw, th = right - left, bottom - top
            x = min(max(box[0], 0), max(w - tw - 2 * pad, 0))
            y = min(max(box[1], 0), max(h - th - 2 * pad, 0))
            draw.rectangle([x, y, x + tw + 2 * pad, y + th + 2 * pad], fill=color)
            draw.text((x + pad - left, y + pad - top), label, fill=(255, 255, 255), font=font)

    buf = io.BytesIO()
    pil.save(buf, format="JPEG", quality=90)
    return buf.getvalue()


def _union(masks: list[np.ndarray], shape: tuple[int, int]) -> np.ndarray:
    union = np.zeros(shape, dtype=bool)
    for m in masks:
        union |= m
    return union


def _cutout_rgba(image: Image.Image, masks: list[np.ndarray]) -> Image.Image | None:
    rgb = image.convert("RGB")
    union = _union(masks, (rgb.height, rgb.width))
    box = _bbox(union)
    if box is None:
        return None
    rgba = rgb.convert("RGBA")
    rgba.putalpha(Image.fromarray((union * 255).astype(np.uint8)))
    margin_x = round(0.02 * rgb.width)
    margin_y = round(0.02 * rgb.height)
    x0, y0, x1, y1 = box
    crop = (
        max(x0 - margin_x, 0),
        max(y0 - margin_y, 0),
        min(x1 + 1 + margin_x, rgb.width),
        min(y1 + 1 + margin_y, rgb.height),
    )
    return rgba.crop(crop)


def render_cutout(image: Image.Image, all_masks: list[np.ndarray]) -> bytes | None:
    """PNG с прозрачным фоном по объединению масок; None, если масок нет."""
    cut = _cutout_rgba(image, all_masks)
    if cut is None:
        return None
    buf = io.BytesIO()
    cut.save(buf, format="PNG", optimize=True)
    return buf.getvalue()


def render_product(
    image: Image.Image,
    all_masks: list[np.ndarray],
    canvas_width: int = 900,
    canvas_height: int = 1200,
    padding: float = 0.08,
) -> bytes | None:
    """Карточка товара: вырезка по центру белого холста. JPEG q95; None, если масок нет."""
    cut = _cutout_rgba(image, all_masks)
    if cut is None:
        return None
    avail_w = canvas_width * (1 - 2 * padding)
    avail_h = canvas_height * (1 - 2 * padding)
    scale = min(avail_w / cut.width, avail_h / cut.height)
    new_size = (max(1, round(cut.width * scale)), max(1, round(cut.height * scale)))
    cut = cut.resize(new_size, Image.LANCZOS)

    canvas = Image.new("RGB", (canvas_width, canvas_height), (255, 255, 255))
    offset = ((canvas_width - cut.width) // 2, (canvas_height - cut.height) // 2)
    canvas.paste(cut, offset, mask=cut)
    buf = io.BytesIO()
    canvas.save(buf, format="JPEG", quality=95)
    return buf.getvalue()
