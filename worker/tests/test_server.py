import io

import grpc
import pytest
from grpc_health.v1 import health_pb2, health_pb2_grpc
from PIL import Image

from segworker.gen.segmentation.v1 import segmentation_pb2 as pb
from segworker.gen.segmentation.v1 import segmentation_pb2_grpc as pb_grpc
from tests.conftest import BUCKET, put_jpeg


def _stub(channel):
    return pb_grpc.SegmentationServiceStub(channel)


def _concepts(*pairs):
    return [pb.Concept(text_en=en, label_ru=ru) for en, ru in pairs]


def test_health_serving(channel):
    stub = health_pb2_grpc.HealthStub(channel)
    resp = stub.Check(health_pb2.HealthCheckRequest(service="segmentation.v1.SegmentationService"))
    assert resp.status == health_pb2.HealthCheckResponse.SERVING


def test_segment_general(channel, s3_endpoint):
    _, s3 = s3_endpoint
    put_jpeg(s3, "inputs/2026-10-19/a.jpg")
    resp = _stub(channel).Segment(
        pb.SegmentRequest(
            job_id="job-general",
            input_keys=["inputs/2026-10-19/a.jpg"],
            concepts=_concepts(("car", "машины"), ("nothing", "ничего")),
            mode=pb.MODE_GENERAL,
        ),
        timeout=30,
    )
    assert resp.model_id == "fake"
    img = resp.images[0]
    assert (img.width, img.height) == (640, 480)
    assert img.concepts[0].label_ru == "машины" and img.concepts[0].count >= 1
    assert len(img.concepts[0].scores) == img.concepts[0].count
    assert img.concepts[1].count == 0
    assert img.overlay_key == "outputs/job-general/0/overlay.jpg"
    assert img.cutout_key == "outputs/job-general/0/cutout.png"
    assert img.product_key == ""

    overlay = s3.get_object(Bucket=BUCKET, Key=img.overlay_key)["Body"].read()
    assert Image.open(io.BytesIO(overlay)).format == "JPEG"
    cutout = s3.get_object(Bucket=BUCKET, Key=img.cutout_key)["Body"].read()
    assert Image.open(io.BytesIO(cutout)).mode == "RGBA"


def test_segment_empty_has_no_cutout(channel, s3_endpoint):
    _, s3 = s3_endpoint
    put_jpeg(s3, "inputs/2026-10-19/empty.jpg")
    resp = _stub(channel).Segment(
        pb.SegmentRequest(
            job_id="job-empty",
            input_keys=["inputs/2026-10-19/empty.jpg"],
            concepts=_concepts(("nothing", "ничего")),
        ),
        timeout=30,
    )
    img = resp.images[0]
    assert img.concepts[0].count == 0
    assert img.overlay_key and img.cutout_key == ""


def test_segment_product_album_and_exif(channel, s3_endpoint):
    _, s3 = s3_endpoint
    put_jpeg(s3, "inputs/p/1.jpg", size=(400, 300), exif_rotate=True)
    put_jpeg(s3, "inputs/p/2.jpg", size=(400, 300))
    resp = _stub(channel).Segment(
        pb.SegmentRequest(
            job_id="job-product",
            input_keys=["inputs/p/1.jpg", "inputs/p/2.jpg"],
            concepts=_concepts(("bag", "сумка")),
            mode=pb.MODE_PRODUCT,
            product=pb.ProductOptions(canvas_width=600, canvas_height=800, padding=0.05),
        ),
        timeout=30,
    )
    assert [i.input_key for i in resp.images] == ["inputs/p/1.jpg", "inputs/p/2.jpg"]
    assert (resp.images[0].width, resp.images[0].height) == (300, 400)  # развёрнуто по EXIF
    assert resp.images[1].product_key == "outputs/job-product/1/product.jpg"
    product = s3.get_object(Bucket=BUCKET, Key=resp.images[1].product_key)["Body"].read()
    assert Image.open(io.BytesIO(product)).size == (600, 800)


@pytest.mark.parametrize(
    ("req", "code"),
    [
        (pb.SegmentRequest(job_id="j", input_keys=["x"]), grpc.StatusCode.INVALID_ARGUMENT),
        (
            pb.SegmentRequest(job_id="j", input_keys=["x"], concepts=_concepts(*[("a", "")] * 6)),
            grpc.StatusCode.INVALID_ARGUMENT,
        ),
        (
            pb.SegmentRequest(job_id="", input_keys=["x"], concepts=_concepts(("a", ""))),
            grpc.StatusCode.INVALID_ARGUMENT,
        ),
        (
            pb.SegmentRequest(
                job_id="j", input_keys=["missing.jpg"], concepts=_concepts(("a", ""))
            ),
            grpc.StatusCode.NOT_FOUND,
        ),
    ],
)
def test_segment_errors(channel, req, code):
    with pytest.raises(grpc.RpcError) as e:
        _stub(channel).Segment(req, timeout=30)
    assert e.value.code() == code


def test_segment_broken_image(channel, s3_endpoint):
    _, s3 = s3_endpoint
    s3.put_object(Bucket=BUCKET, Key="inputs/broken.jpg", Body=b"not an image")
    with pytest.raises(grpc.RpcError) as e:
        _stub(channel).Segment(
            pb.SegmentRequest(
                job_id="j", input_keys=["inputs/broken.jpg"], concepts=_concepts(("a", ""))
            ),
            timeout=30,
        )
    assert e.value.code() == grpc.StatusCode.INVALID_ARGUMENT
