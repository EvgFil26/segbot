import numpy as np
from PIL import Image

from segworker.fake import EMPTY_CONCEPT, FakeSegmenter


def _run(seed, concepts):
    return FakeSegmenter().segment(
        Image.new("RGB", (320, 240)), concepts, score_threshold=0.5, mask_threshold=0.5, seed=seed
    )


def test_deterministic():
    a = _run("job-1", ["car", "person"])
    b = _run("job-1", ["car", "person"])
    assert [len(x) for x in a] == [len(x) for x in b]
    for da, db in zip(a[0], b[0], strict=True):
        assert np.array_equal(da.mask, db.mask) and da.score == db.score


def test_counts_and_shapes():
    res = _run("job-2", ["car", "dog", "cat"])
    assert len(res) == 3
    for per in res:
        assert 1 <= len(per) <= 3
        for d in per:
            assert d.mask.shape == (240, 320) and d.mask.dtype == bool and d.mask.any()
            assert 0.5 <= d.score <= 1


def test_empty_concept():
    assert _run("job-3", [EMPTY_CONCEPT, "car"])[0] == []


def test_warmup():
    FakeSegmenter().warmup()
