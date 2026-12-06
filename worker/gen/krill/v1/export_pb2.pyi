import datetime

from google.protobuf import timestamp_pb2 as _timestamp_pb2
from krill.v1 import annotation_pb2 as _annotation_pb2
from google.protobuf.internal import containers as _containers
from google.protobuf.internal import enum_type_wrapper as _enum_type_wrapper
from google.protobuf import descriptor as _descriptor
from google.protobuf import message as _message
from collections.abc import Iterable as _Iterable, Mapping as _Mapping
from typing import ClassVar as _ClassVar, Optional as _Optional, Union as _Union

DESCRIPTOR: _descriptor.FileDescriptor

class ExportStatus(int, metaclass=_enum_type_wrapper.EnumTypeWrapper):
    __slots__ = ()
    EXPORT_STATUS_UNSPECIFIED: _ClassVar[ExportStatus]
    EXPORT_STATUS_QUEUED: _ClassVar[ExportStatus]
    EXPORT_STATUS_RUNNING: _ClassVar[ExportStatus]
    EXPORT_STATUS_READY: _ClassVar[ExportStatus]
    EXPORT_STATUS_FAILED: _ClassVar[ExportStatus]
EXPORT_STATUS_UNSPECIFIED: ExportStatus
EXPORT_STATUS_QUEUED: ExportStatus
EXPORT_STATUS_RUNNING: ExportStatus
EXPORT_STATUS_READY: ExportStatus
EXPORT_STATUS_FAILED: ExportStatus

class ExportOptions(_message.Message):
    __slots__ = ("val_fraction", "stride", "dedup", "dedup_distance", "thin_still", "still_seconds", "video_ids", "augmented_copies", "augmentation", "right_eye", "drop_blurry")
    VAL_FRACTION_FIELD_NUMBER: _ClassVar[int]
    STRIDE_FIELD_NUMBER: _ClassVar[int]
    DEDUP_FIELD_NUMBER: _ClassVar[int]
    DEDUP_DISTANCE_FIELD_NUMBER: _ClassVar[int]
    THIN_STILL_FIELD_NUMBER: _ClassVar[int]
    STILL_SECONDS_FIELD_NUMBER: _ClassVar[int]
    VIDEO_IDS_FIELD_NUMBER: _ClassVar[int]
    AUGMENTED_COPIES_FIELD_NUMBER: _ClassVar[int]
    AUGMENTATION_FIELD_NUMBER: _ClassVar[int]
    RIGHT_EYE_FIELD_NUMBER: _ClassVar[int]
    DROP_BLURRY_FIELD_NUMBER: _ClassVar[int]
    val_fraction: float
    stride: int
    dedup: bool
    dedup_distance: int
    thin_still: bool
    still_seconds: float
    video_ids: _containers.RepeatedScalarFieldContainer[int]
    augmented_copies: int
    augmentation: Augmentation
    right_eye: bool
    drop_blurry: bool
    def __init__(self, val_fraction: _Optional[float] = ..., stride: _Optional[int] = ..., dedup: _Optional[bool] = ..., dedup_distance: _Optional[int] = ..., thin_still: _Optional[bool] = ..., still_seconds: _Optional[float] = ..., video_ids: _Optional[_Iterable[int]] = ..., augmented_copies: _Optional[int] = ..., augmentation: _Optional[_Union[Augmentation, _Mapping]] = ..., right_eye: _Optional[bool] = ..., drop_blurry: _Optional[bool] = ...) -> None: ...

class Augmentation(_message.Message):
    __slots__ = ("degrees", "translate", "scale", "shear", "perspective", "hsv_h", "hsv_s", "hsv_v", "fliplr", "flipud", "mosaic", "aspect", "underwater", "shadows", "noise", "distractors", "water_attenuation_b", "water_attenuation_g", "water_attenuation_r", "water_backscatter_b", "water_backscatter_g", "water_backscatter_r", "water_veiling_light_b", "water_veiling_light_g", "water_veiling_light_r", "water_distance_min", "water_distance_max", "water_farther_max", "water_by_depth")
    DEGREES_FIELD_NUMBER: _ClassVar[int]
    TRANSLATE_FIELD_NUMBER: _ClassVar[int]
    SCALE_FIELD_NUMBER: _ClassVar[int]
    SHEAR_FIELD_NUMBER: _ClassVar[int]
    PERSPECTIVE_FIELD_NUMBER: _ClassVar[int]
    HSV_H_FIELD_NUMBER: _ClassVar[int]
    HSV_S_FIELD_NUMBER: _ClassVar[int]
    HSV_V_FIELD_NUMBER: _ClassVar[int]
    FLIPLR_FIELD_NUMBER: _ClassVar[int]
    FLIPUD_FIELD_NUMBER: _ClassVar[int]
    MOSAIC_FIELD_NUMBER: _ClassVar[int]
    ASPECT_FIELD_NUMBER: _ClassVar[int]
    UNDERWATER_FIELD_NUMBER: _ClassVar[int]
    SHADOWS_FIELD_NUMBER: _ClassVar[int]
    NOISE_FIELD_NUMBER: _ClassVar[int]
    DISTRACTORS_FIELD_NUMBER: _ClassVar[int]
    WATER_ATTENUATION_B_FIELD_NUMBER: _ClassVar[int]
    WATER_ATTENUATION_G_FIELD_NUMBER: _ClassVar[int]
    WATER_ATTENUATION_R_FIELD_NUMBER: _ClassVar[int]
    WATER_BACKSCATTER_B_FIELD_NUMBER: _ClassVar[int]
    WATER_BACKSCATTER_G_FIELD_NUMBER: _ClassVar[int]
    WATER_BACKSCATTER_R_FIELD_NUMBER: _ClassVar[int]
    WATER_VEILING_LIGHT_B_FIELD_NUMBER: _ClassVar[int]
    WATER_VEILING_LIGHT_G_FIELD_NUMBER: _ClassVar[int]
    WATER_VEILING_LIGHT_R_FIELD_NUMBER: _ClassVar[int]
    WATER_DISTANCE_MIN_FIELD_NUMBER: _ClassVar[int]
    WATER_DISTANCE_MAX_FIELD_NUMBER: _ClassVar[int]
    WATER_FARTHER_MAX_FIELD_NUMBER: _ClassVar[int]
    WATER_BY_DEPTH_FIELD_NUMBER: _ClassVar[int]
    degrees: float
    translate: float
    scale: float
    shear: float
    perspective: float
    hsv_h: float
    hsv_s: float
    hsv_v: float
    fliplr: float
    flipud: float
    mosaic: float
    aspect: float
    underwater: float
    shadows: float
    noise: float
    distractors: float
    water_attenuation_b: float
    water_attenuation_g: float
    water_attenuation_r: float
    water_backscatter_b: float
    water_backscatter_g: float
    water_backscatter_r: float
    water_veiling_light_b: float
    water_veiling_light_g: float
    water_veiling_light_r: float
    water_distance_min: float
    water_distance_max: float
    water_farther_max: float
    water_by_depth: float
    def __init__(self, degrees: _Optional[float] = ..., translate: _Optional[float] = ..., scale: _Optional[float] = ..., shear: _Optional[float] = ..., perspective: _Optional[float] = ..., hsv_h: _Optional[float] = ..., hsv_s: _Optional[float] = ..., hsv_v: _Optional[float] = ..., fliplr: _Optional[float] = ..., flipud: _Optional[float] = ..., mosaic: _Optional[float] = ..., aspect: _Optional[float] = ..., underwater: _Optional[float] = ..., shadows: _Optional[float] = ..., noise: _Optional[float] = ..., distractors: _Optional[float] = ..., water_attenuation_b: _Optional[float] = ..., water_attenuation_g: _Optional[float] = ..., water_attenuation_r: _Optional[float] = ..., water_backscatter_b: _Optional[float] = ..., water_backscatter_g: _Optional[float] = ..., water_backscatter_r: _Optional[float] = ..., water_veiling_light_b: _Optional[float] = ..., water_veiling_light_g: _Optional[float] = ..., water_veiling_light_r: _Optional[float] = ..., water_distance_min: _Optional[float] = ..., water_distance_max: _Optional[float] = ..., water_farther_max: _Optional[float] = ..., water_by_depth: _Optional[float] = ...) -> None: ...

class ExportClassStats(_message.Message):
    __slots__ = ("id", "name", "train_boxes", "val_boxes", "clips", "videos", "test_boxes")
    ID_FIELD_NUMBER: _ClassVar[int]
    NAME_FIELD_NUMBER: _ClassVar[int]
    TRAIN_BOXES_FIELD_NUMBER: _ClassVar[int]
    VAL_BOXES_FIELD_NUMBER: _ClassVar[int]
    CLIPS_FIELD_NUMBER: _ClassVar[int]
    VIDEOS_FIELD_NUMBER: _ClassVar[int]
    TEST_BOXES_FIELD_NUMBER: _ClassVar[int]
    id: int
    name: str
    train_boxes: int
    val_boxes: int
    clips: int
    videos: int
    test_boxes: int
    def __init__(self, id: _Optional[int] = ..., name: _Optional[str] = ..., train_boxes: _Optional[int] = ..., val_boxes: _Optional[int] = ..., clips: _Optional[int] = ..., videos: _Optional[int] = ..., test_boxes: _Optional[int] = ...) -> None: ...

class ExportVideoStats(_message.Message):
    __slots__ = ("video_id", "name", "split", "pinned", "images", "boxes")
    VIDEO_ID_FIELD_NUMBER: _ClassVar[int]
    NAME_FIELD_NUMBER: _ClassVar[int]
    SPLIT_FIELD_NUMBER: _ClassVar[int]
    PINNED_FIELD_NUMBER: _ClassVar[int]
    IMAGES_FIELD_NUMBER: _ClassVar[int]
    BOXES_FIELD_NUMBER: _ClassVar[int]
    video_id: int
    name: str
    split: str
    pinned: bool
    images: int
    boxes: int
    def __init__(self, video_id: _Optional[int] = ..., name: _Optional[str] = ..., split: _Optional[str] = ..., pinned: _Optional[bool] = ..., images: _Optional[int] = ..., boxes: _Optional[int] = ...) -> None: ...

class ExportStats(_message.Message):
    __slots__ = ("train_images", "val_images", "train_boxes", "val_boxes", "negative_images", "unlabeled_frames", "incomplete_frames", "unverified_frames", "stride_skipped", "duplicate_skipped", "still_skipped", "classes", "videos", "test_images", "test_boxes", "oriented", "augmented_images", "keypoints", "right_images", "right_boxes", "right_dropped", "right_pending", "blurry_skipped")
    TRAIN_IMAGES_FIELD_NUMBER: _ClassVar[int]
    VAL_IMAGES_FIELD_NUMBER: _ClassVar[int]
    TRAIN_BOXES_FIELD_NUMBER: _ClassVar[int]
    VAL_BOXES_FIELD_NUMBER: _ClassVar[int]
    NEGATIVE_IMAGES_FIELD_NUMBER: _ClassVar[int]
    UNLABELED_FRAMES_FIELD_NUMBER: _ClassVar[int]
    INCOMPLETE_FRAMES_FIELD_NUMBER: _ClassVar[int]
    UNVERIFIED_FRAMES_FIELD_NUMBER: _ClassVar[int]
    STRIDE_SKIPPED_FIELD_NUMBER: _ClassVar[int]
    DUPLICATE_SKIPPED_FIELD_NUMBER: _ClassVar[int]
    STILL_SKIPPED_FIELD_NUMBER: _ClassVar[int]
    CLASSES_FIELD_NUMBER: _ClassVar[int]
    VIDEOS_FIELD_NUMBER: _ClassVar[int]
    TEST_IMAGES_FIELD_NUMBER: _ClassVar[int]
    TEST_BOXES_FIELD_NUMBER: _ClassVar[int]
    ORIENTED_FIELD_NUMBER: _ClassVar[int]
    AUGMENTED_IMAGES_FIELD_NUMBER: _ClassVar[int]
    KEYPOINTS_FIELD_NUMBER: _ClassVar[int]
    RIGHT_IMAGES_FIELD_NUMBER: _ClassVar[int]
    RIGHT_BOXES_FIELD_NUMBER: _ClassVar[int]
    RIGHT_DROPPED_FIELD_NUMBER: _ClassVar[int]
    RIGHT_PENDING_FIELD_NUMBER: _ClassVar[int]
    BLURRY_SKIPPED_FIELD_NUMBER: _ClassVar[int]
    train_images: int
    val_images: int
    train_boxes: int
    val_boxes: int
    negative_images: int
    unlabeled_frames: int
    incomplete_frames: int
    unverified_frames: int
    stride_skipped: int
    duplicate_skipped: int
    still_skipped: int
    classes: _containers.RepeatedCompositeFieldContainer[ExportClassStats]
    videos: _containers.RepeatedCompositeFieldContainer[ExportVideoStats]
    test_images: int
    test_boxes: int
    oriented: bool
    augmented_images: int
    keypoints: int
    right_images: int
    right_boxes: int
    right_dropped: int
    right_pending: int
    blurry_skipped: int
    def __init__(self, train_images: _Optional[int] = ..., val_images: _Optional[int] = ..., train_boxes: _Optional[int] = ..., val_boxes: _Optional[int] = ..., negative_images: _Optional[int] = ..., unlabeled_frames: _Optional[int] = ..., incomplete_frames: _Optional[int] = ..., unverified_frames: _Optional[int] = ..., stride_skipped: _Optional[int] = ..., duplicate_skipped: _Optional[int] = ..., still_skipped: _Optional[int] = ..., classes: _Optional[_Iterable[_Union[ExportClassStats, _Mapping]]] = ..., videos: _Optional[_Iterable[_Union[ExportVideoStats, _Mapping]]] = ..., test_images: _Optional[int] = ..., test_boxes: _Optional[int] = ..., oriented: _Optional[bool] = ..., augmented_images: _Optional[int] = ..., keypoints: _Optional[int] = ..., right_images: _Optional[int] = ..., right_boxes: _Optional[int] = ..., right_dropped: _Optional[int] = ..., right_pending: _Optional[int] = ..., blurry_skipped: _Optional[int] = ...) -> None: ...

class Export(_message.Message):
    __slots__ = ("id", "name", "status", "error", "progress", "options", "stats", "size_bytes", "download_url", "created_at", "finished_at")
    ID_FIELD_NUMBER: _ClassVar[int]
    NAME_FIELD_NUMBER: _ClassVar[int]
    STATUS_FIELD_NUMBER: _ClassVar[int]
    ERROR_FIELD_NUMBER: _ClassVar[int]
    PROGRESS_FIELD_NUMBER: _ClassVar[int]
    OPTIONS_FIELD_NUMBER: _ClassVar[int]
    STATS_FIELD_NUMBER: _ClassVar[int]
    SIZE_BYTES_FIELD_NUMBER: _ClassVar[int]
    DOWNLOAD_URL_FIELD_NUMBER: _ClassVar[int]
    CREATED_AT_FIELD_NUMBER: _ClassVar[int]
    FINISHED_AT_FIELD_NUMBER: _ClassVar[int]
    id: int
    name: str
    status: ExportStatus
    error: str
    progress: float
    options: ExportOptions
    stats: ExportStats
    size_bytes: int
    download_url: str
    created_at: _timestamp_pb2.Timestamp
    finished_at: _timestamp_pb2.Timestamp
    def __init__(self, id: _Optional[int] = ..., name: _Optional[str] = ..., status: _Optional[_Union[ExportStatus, str]] = ..., error: _Optional[str] = ..., progress: _Optional[float] = ..., options: _Optional[_Union[ExportOptions, _Mapping]] = ..., stats: _Optional[_Union[ExportStats, _Mapping]] = ..., size_bytes: _Optional[int] = ..., download_url: _Optional[str] = ..., created_at: _Optional[_Union[datetime.datetime, _timestamp_pb2.Timestamp, _Mapping]] = ..., finished_at: _Optional[_Union[datetime.datetime, _timestamp_pb2.Timestamp, _Mapping]] = ...) -> None: ...

class PreviewExportRequest(_message.Message):
    __slots__ = ("options",)
    OPTIONS_FIELD_NUMBER: _ClassVar[int]
    options: ExportOptions
    def __init__(self, options: _Optional[_Union[ExportOptions, _Mapping]] = ...) -> None: ...

class PreviewExportResponse(_message.Message):
    __slots__ = ("stats",)
    STATS_FIELD_NUMBER: _ClassVar[int]
    stats: ExportStats
    def __init__(self, stats: _Optional[_Union[ExportStats, _Mapping]] = ...) -> None: ...

class CreateExportRequest(_message.Message):
    __slots__ = ("name", "options")
    NAME_FIELD_NUMBER: _ClassVar[int]
    OPTIONS_FIELD_NUMBER: _ClassVar[int]
    name: str
    options: ExportOptions
    def __init__(self, name: _Optional[str] = ..., options: _Optional[_Union[ExportOptions, _Mapping]] = ...) -> None: ...

class CreateExportResponse(_message.Message):
    __slots__ = ("export",)
    EXPORT_FIELD_NUMBER: _ClassVar[int]
    export: Export
    def __init__(self, export: _Optional[_Union[Export, _Mapping]] = ...) -> None: ...

class ListExportsRequest(_message.Message):
    __slots__ = ()
    def __init__(self) -> None: ...

class ListExportsResponse(_message.Message):
    __slots__ = ("exports",)
    EXPORTS_FIELD_NUMBER: _ClassVar[int]
    exports: _containers.RepeatedCompositeFieldContainer[Export]
    def __init__(self, exports: _Optional[_Iterable[_Union[Export, _Mapping]]] = ...) -> None: ...

class DeleteExportRequest(_message.Message):
    __slots__ = ("id",)
    ID_FIELD_NUMBER: _ClassVar[int]
    id: int
    def __init__(self, id: _Optional[int] = ...) -> None: ...

class DeleteExportResponse(_message.Message):
    __slots__ = ()
    def __init__(self) -> None: ...

class GetExportDefaultsRequest(_message.Message):
    __slots__ = ()
    def __init__(self) -> None: ...

class GetExportDefaultsResponse(_message.Message):
    __slots__ = ("options",)
    OPTIONS_FIELD_NUMBER: _ClassVar[int]
    options: ExportOptions
    def __init__(self, options: _Optional[_Union[ExportOptions, _Mapping]] = ...) -> None: ...

class PreviewAugmentationRequest(_message.Message):
    __slots__ = ("options", "frame_ids", "count")
    OPTIONS_FIELD_NUMBER: _ClassVar[int]
    FRAME_IDS_FIELD_NUMBER: _ClassVar[int]
    COUNT_FIELD_NUMBER: _ClassVar[int]
    options: ExportOptions
    frame_ids: _containers.RepeatedScalarFieldContainer[int]
    count: int
    def __init__(self, options: _Optional[_Union[ExportOptions, _Mapping]] = ..., frame_ids: _Optional[_Iterable[int]] = ..., count: _Optional[int] = ...) -> None: ...

class AugmentedBox(_message.Message):
    __slots__ = ("class_name", "color", "box")
    CLASS_NAME_FIELD_NUMBER: _ClassVar[int]
    COLOR_FIELD_NUMBER: _ClassVar[int]
    BOX_FIELD_NUMBER: _ClassVar[int]
    class_name: str
    color: str
    box: _annotation_pb2.Box
    def __init__(self, class_name: _Optional[str] = ..., color: _Optional[str] = ..., box: _Optional[_Union[_annotation_pb2.Box, _Mapping]] = ...) -> None: ...

class AugmentedSample(_message.Message):
    __slots__ = ("frame_id", "video_id", "video_name", "frame_index", "image", "boxes")
    FRAME_ID_FIELD_NUMBER: _ClassVar[int]
    VIDEO_ID_FIELD_NUMBER: _ClassVar[int]
    VIDEO_NAME_FIELD_NUMBER: _ClassVar[int]
    FRAME_INDEX_FIELD_NUMBER: _ClassVar[int]
    IMAGE_FIELD_NUMBER: _ClassVar[int]
    BOXES_FIELD_NUMBER: _ClassVar[int]
    frame_id: int
    video_id: int
    video_name: str
    frame_index: int
    image: bytes
    boxes: _containers.RepeatedCompositeFieldContainer[AugmentedBox]
    def __init__(self, frame_id: _Optional[int] = ..., video_id: _Optional[int] = ..., video_name: _Optional[str] = ..., frame_index: _Optional[int] = ..., image: _Optional[bytes] = ..., boxes: _Optional[_Iterable[_Union[AugmentedBox, _Mapping]]] = ...) -> None: ...

class PreviewAugmentationResponse(_message.Message):
    __slots__ = ("samples",)
    SAMPLES_FIELD_NUMBER: _ClassVar[int]
    samples: _containers.RepeatedCompositeFieldContainer[AugmentedSample]
    def __init__(self, samples: _Optional[_Iterable[_Union[AugmentedSample, _Mapping]]] = ...) -> None: ...
