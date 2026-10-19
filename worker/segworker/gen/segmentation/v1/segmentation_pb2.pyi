from google.protobuf.internal import containers as _containers
from google.protobuf.internal import enum_type_wrapper as _enum_type_wrapper
from google.protobuf import descriptor as _descriptor
from google.protobuf import message as _message
from collections.abc import Iterable as _Iterable, Mapping as _Mapping
from typing import ClassVar as _ClassVar, Optional as _Optional, Union as _Union

DESCRIPTOR: _descriptor.FileDescriptor

class Mode(int, metaclass=_enum_type_wrapper.EnumTypeWrapper):
    __slots__ = ()
    MODE_UNSPECIFIED: _ClassVar[Mode]
    MODE_GENERAL: _ClassVar[Mode]
    MODE_PRODUCT: _ClassVar[Mode]
MODE_UNSPECIFIED: Mode
MODE_GENERAL: Mode
MODE_PRODUCT: Mode

class Concept(_message.Message):
    __slots__ = ("text_en", "label_ru")
    TEXT_EN_FIELD_NUMBER: _ClassVar[int]
    LABEL_RU_FIELD_NUMBER: _ClassVar[int]
    text_en: str
    label_ru: str
    def __init__(self, text_en: _Optional[str] = ..., label_ru: _Optional[str] = ...) -> None: ...

class ProductOptions(_message.Message):
    __slots__ = ("canvas_width", "canvas_height", "padding")
    CANVAS_WIDTH_FIELD_NUMBER: _ClassVar[int]
    CANVAS_HEIGHT_FIELD_NUMBER: _ClassVar[int]
    PADDING_FIELD_NUMBER: _ClassVar[int]
    canvas_width: int
    canvas_height: int
    padding: float
    def __init__(self, canvas_width: _Optional[int] = ..., canvas_height: _Optional[int] = ..., padding: _Optional[float] = ...) -> None: ...

class SegmentRequest(_message.Message):
    __slots__ = ("job_id", "input_keys", "concepts", "mode", "score_threshold", "mask_threshold", "product")
    JOB_ID_FIELD_NUMBER: _ClassVar[int]
    INPUT_KEYS_FIELD_NUMBER: _ClassVar[int]
    CONCEPTS_FIELD_NUMBER: _ClassVar[int]
    MODE_FIELD_NUMBER: _ClassVar[int]
    SCORE_THRESHOLD_FIELD_NUMBER: _ClassVar[int]
    MASK_THRESHOLD_FIELD_NUMBER: _ClassVar[int]
    PRODUCT_FIELD_NUMBER: _ClassVar[int]
    job_id: str
    input_keys: _containers.RepeatedScalarFieldContainer[str]
    concepts: _containers.RepeatedCompositeFieldContainer[Concept]
    mode: Mode
    score_threshold: float
    mask_threshold: float
    product: ProductOptions
    def __init__(self, job_id: _Optional[str] = ..., input_keys: _Optional[_Iterable[str]] = ..., concepts: _Optional[_Iterable[_Union[Concept, _Mapping]]] = ..., mode: _Optional[_Union[Mode, str]] = ..., score_threshold: _Optional[float] = ..., mask_threshold: _Optional[float] = ..., product: _Optional[_Union[ProductOptions, _Mapping]] = ...) -> None: ...

class ConceptResult(_message.Message):
    __slots__ = ("text_en", "label_ru", "count", "scores")
    TEXT_EN_FIELD_NUMBER: _ClassVar[int]
    LABEL_RU_FIELD_NUMBER: _ClassVar[int]
    COUNT_FIELD_NUMBER: _ClassVar[int]
    SCORES_FIELD_NUMBER: _ClassVar[int]
    text_en: str
    label_ru: str
    count: int
    scores: _containers.RepeatedScalarFieldContainer[float]
    def __init__(self, text_en: _Optional[str] = ..., label_ru: _Optional[str] = ..., count: _Optional[int] = ..., scores: _Optional[_Iterable[float]] = ...) -> None: ...

class ImageResult(_message.Message):
    __slots__ = ("input_key", "concepts", "overlay_key", "cutout_key", "product_key", "width", "height")
    INPUT_KEY_FIELD_NUMBER: _ClassVar[int]
    CONCEPTS_FIELD_NUMBER: _ClassVar[int]
    OVERLAY_KEY_FIELD_NUMBER: _ClassVar[int]
    CUTOUT_KEY_FIELD_NUMBER: _ClassVar[int]
    PRODUCT_KEY_FIELD_NUMBER: _ClassVar[int]
    WIDTH_FIELD_NUMBER: _ClassVar[int]
    HEIGHT_FIELD_NUMBER: _ClassVar[int]
    input_key: str
    concepts: _containers.RepeatedCompositeFieldContainer[ConceptResult]
    overlay_key: str
    cutout_key: str
    product_key: str
    width: int
    height: int
    def __init__(self, input_key: _Optional[str] = ..., concepts: _Optional[_Iterable[_Union[ConceptResult, _Mapping]]] = ..., overlay_key: _Optional[str] = ..., cutout_key: _Optional[str] = ..., product_key: _Optional[str] = ..., width: _Optional[int] = ..., height: _Optional[int] = ...) -> None: ...

class SegmentResponse(_message.Message):
    __slots__ = ("images", "inference_ms", "model_id")
    IMAGES_FIELD_NUMBER: _ClassVar[int]
    INFERENCE_MS_FIELD_NUMBER: _ClassVar[int]
    MODEL_ID_FIELD_NUMBER: _ClassVar[int]
    images: _containers.RepeatedCompositeFieldContainer[ImageResult]
    inference_ms: int
    model_id: str
    def __init__(self, images: _Optional[_Iterable[_Union[ImageResult, _Mapping]]] = ..., inference_ms: _Optional[int] = ..., model_id: _Optional[str] = ...) -> None: ...
