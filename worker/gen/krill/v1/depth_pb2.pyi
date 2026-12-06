from google.protobuf.internal import containers as _containers
from google.protobuf.internal import enum_type_wrapper as _enum_type_wrapper
from google.protobuf import descriptor as _descriptor
from google.protobuf import message as _message
from collections.abc import Iterable as _Iterable, Mapping as _Mapping
from typing import ClassVar as _ClassVar, Optional as _Optional, Union as _Union

DESCRIPTOR: _descriptor.FileDescriptor

class DepthInvalid(int, metaclass=_enum_type_wrapper.EnumTypeWrapper):
    __slots__ = ()
    DEPTH_INVALID_UNSPECIFIED: _ClassVar[DepthInvalid]
    DEPTH_INVALID_STRIP: _ClassVar[DepthInvalid]
    DEPTH_INVALID_HOUSING: _ClassVar[DepthInvalid]
    DEPTH_INVALID_LOW_CONFIDENCE: _ClassVar[DepthInvalid]
    DEPTH_INVALID_NO_MATCH: _ClassVar[DepthInvalid]
DEPTH_INVALID_UNSPECIFIED: DepthInvalid
DEPTH_INVALID_STRIP: DepthInvalid
DEPTH_INVALID_HOUSING: DepthInvalid
DEPTH_INVALID_LOW_CONFIDENCE: DepthInvalid
DEPTH_INVALID_NO_MATCH: DepthInvalid

class GetDepthRequest(_message.Message):
    __slots__ = ("video_id", "frame_indexes")
    VIDEO_ID_FIELD_NUMBER: _ClassVar[int]
    FRAME_INDEXES_FIELD_NUMBER: _ClassVar[int]
    video_id: int
    frame_indexes: _containers.RepeatedScalarFieldContainer[int]
    def __init__(self, video_id: _Optional[int] = ..., frame_indexes: _Optional[_Iterable[int]] = ...) -> None: ...

class GetDepthResponse(_message.Message):
    __slots__ = ("ready", "stale", "computing", "unavailable", "geometry", "frames")
    READY_FIELD_NUMBER: _ClassVar[int]
    STALE_FIELD_NUMBER: _ClassVar[int]
    COMPUTING_FIELD_NUMBER: _ClassVar[int]
    UNAVAILABLE_FIELD_NUMBER: _ClassVar[int]
    GEOMETRY_FIELD_NUMBER: _ClassVar[int]
    FRAMES_FIELD_NUMBER: _ClassVar[int]
    ready: bool
    stale: bool
    computing: bool
    unavailable: str
    geometry: DepthGeometry
    frames: _containers.RepeatedCompositeFieldContainer[FrameDepth]
    def __init__(self, ready: _Optional[bool] = ..., stale: _Optional[bool] = ..., computing: _Optional[bool] = ..., unavailable: _Optional[str] = ..., geometry: _Optional[_Union[DepthGeometry, _Mapping]] = ..., frames: _Optional[_Iterable[_Union[FrameDepth, _Mapping]]] = ...) -> None: ...

class DepthGeometry(_message.Message):
    __slots__ = ("width", "height", "scale", "focal_length", "baseline_m", "profile_version", "current_profile_version")
    WIDTH_FIELD_NUMBER: _ClassVar[int]
    HEIGHT_FIELD_NUMBER: _ClassVar[int]
    SCALE_FIELD_NUMBER: _ClassVar[int]
    FOCAL_LENGTH_FIELD_NUMBER: _ClassVar[int]
    BASELINE_M_FIELD_NUMBER: _ClassVar[int]
    PROFILE_VERSION_FIELD_NUMBER: _ClassVar[int]
    CURRENT_PROFILE_VERSION_FIELD_NUMBER: _ClassVar[int]
    width: int
    height: int
    scale: float
    focal_length: float
    baseline_m: float
    profile_version: int
    current_profile_version: int
    def __init__(self, width: _Optional[int] = ..., height: _Optional[int] = ..., scale: _Optional[float] = ..., focal_length: _Optional[float] = ..., baseline_m: _Optional[float] = ..., profile_version: _Optional[int] = ..., current_profile_version: _Optional[int] = ...) -> None: ...

class FrameDepth(_message.Message):
    __slots__ = ("index", "depth_url", "mask_url")
    INDEX_FIELD_NUMBER: _ClassVar[int]
    DEPTH_URL_FIELD_NUMBER: _ClassVar[int]
    MASK_URL_FIELD_NUMBER: _ClassVar[int]
    index: int
    depth_url: str
    mask_url: str
    def __init__(self, index: _Optional[int] = ..., depth_url: _Optional[str] = ..., mask_url: _Optional[str] = ...) -> None: ...
