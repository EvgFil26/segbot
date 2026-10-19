import io

import numpy as np
from PIL import Image

from segworker import render


def _img(w=200, h=100, color=(10, 20, 30)):
    return Image.new("RGB", (w, h), color)


def _rect_mask(w, h, x0, y0, x1, y1):
    m = np.zeros((h, w), dtype=bool)
    m[y0:y1, x0:x1] = True
    return m


def test_overlay_is_jpeg_same_size_and_tinted():
    img = _img()
    m = _rect_mask(200, 100, 50, 20, 150, 80)
    data = render.render_overlay(img, [[m]])
    out = Image.open(io.BytesIO(data))
    assert out.format == "JPEG"
    assert out.size == img.size
    px_in = np.asarray(out)[50, 100].astype(int)
    px_out = np.asarray(out)[5, 5].astype(int)
    assert abs(px_out - np.array([10, 20, 30])).max() < 12  # вне маски почти без изменений
    assert px_in[0] > 80  # внутри маски подмешан красный первого концепта


def test_overlay_without_masks_keeps_image():
    data = render.render_overlay(_img(), [[], []])
    assert Image.open(io.BytesIO(data)).size == (200, 100)


def test_cutout_none_for_empty():
    assert render.render_cutout(_img(), []) is None
    assert render.render_cutout(_img(), [np.zeros((100, 200), bool)]) is None


def test_cutout_crop_and_alpha():
    m = _rect_mask(200, 100, 50, 20, 150, 80)  # 100x60
    data = render.render_cutout(_img(), [m])
    out = Image.open(io.BytesIO(data))
    assert out.mode == "RGBA"
    # поле 2%: 4 px по X, 2 px по Y с каждой стороны
    assert out.size == (100 + 8, 60 + 4)
    alpha = np.asarray(out)[..., 3]
    assert alpha[0, 0] == 0 and alpha[30, 50] == 255


def test_cutout_union_of_masks():
    a = _rect_mask(200, 100, 10, 10, 30, 30)
    b = _rect_mask(200, 100, 170, 60, 190, 90)
    out = Image.open(io.BytesIO(render.render_cutout(_img(), [a, b])))
    assert out.width > 150


def test_product_canvas():
    m = _rect_mask(200, 100, 50, 20, 150, 80)
    data = render.render_product(_img(), [m], canvas_width=300, canvas_height=400, padding=0.1)
    out = Image.open(io.BytesIO(data))
    assert out.size == (300, 400)
    arr = np.asarray(out)
    assert (arr[2, 2] > 245).all()  # белый фон
    assert arr[200, 150].max() < 60  # центр — тёмный товар
    assert render.render_product(_img(), []) is None
