import datetime

from google.protobuf import timestamp_pb2 as _timestamp_pb2
from google.protobuf.internal import containers as _containers
from google.protobuf import descriptor as _descriptor
from google.protobuf import message as _message
from collections.abc import Iterable as _Iterable, Mapping as _Mapping
from typing import ClassVar as _ClassVar, Optional as _Optional, Union as _Union

DESCRIPTOR: _descriptor.FileDescriptor

class SnellCorrection(_message.Message):
    __slots__ = ("refractive_index", "focal_length", "center_x", "center_y")
    REFRACTIVE_INDEX_FIELD_NUMBER: _ClassVar[int]
    FOCAL_LENGTH_FIELD_NUMBER: _ClassVar[int]
    CENTER_X_FIELD_NUMBER: _ClassVar[int]
    CENTER_Y_FIELD_NUMBER: _ClassVar[int]
    refractive_index: float
    focal_length: float
    center_x: float
    center_y: float
    def __init__(self, refractive_index: _Optional[float] = ..., focal_length: _Optional[float] = ..., center_x: _Optional[float] = ..., center_y: _Optional[float] = ...) -> None: ...

class CameraProfileSettings(_message.Message):
    __slots__ = ("rectify", "snell")
    RECTIFY_FIELD_NUMBER: _ClassVar[int]
    SNELL_FIELD_NUMBER: _ClassVar[int]
    rectify: bool
    snell: SnellCorrection
    def __init__(self, rectify: _Optional[bool] = ..., snell: _Optional[_Union[SnellCorrection, _Mapping]] = ...) -> None: ...

class CameraOutput(_message.Message):
    __slots__ = ("resolution", "width", "height", "focal_length", "center_x", "center_y", "baseline_m", "horizontal_fov_deg", "vertical_fov_deg", "error")
    RESOLUTION_FIELD_NUMBER: _ClassVar[int]
    WIDTH_FIELD_NUMBER: _ClassVar[int]
    HEIGHT_FIELD_NUMBER: _ClassVar[int]
    FOCAL_LENGTH_FIELD_NUMBER: _ClassVar[int]
    CENTER_X_FIELD_NUMBER: _ClassVar[int]
    CENTER_Y_FIELD_NUMBER: _ClassVar[int]
    BASELINE_M_FIELD_NUMBER: _ClassVar[int]
    HORIZONTAL_FOV_DEG_FIELD_NUMBER: _ClassVar[int]
    VERTICAL_FOV_DEG_FIELD_NUMBER: _ClassVar[int]
    ERROR_FIELD_NUMBER: _ClassVar[int]
    resolution: str
    width: int
    height: int
    focal_length: float
    center_x: float
    center_y: float
    baseline_m: float
    horizontal_fov_deg: float
    vertical_fov_deg: float
    error: str
    def __init__(self, resolution: _Optional[str] = ..., width: _Optional[int] = ..., height: _Optional[int] = ..., focal_length: _Optional[float] = ..., center_x: _Optional[float] = ..., center_y: _Optional[float] = ..., baseline_m: _Optional[float] = ..., horizontal_fov_deg: _Optional[float] = ..., vertical_fov_deg: _Optional[float] = ..., error: _Optional[str] = ...) -> None: ...

class CameraProfile(_message.Message):
    __slots__ = ("serial", "version", "conf", "conf_filename", "settings", "updated_by", "updated_at", "video_count", "outputs", "housing_mask")
    SERIAL_FIELD_NUMBER: _ClassVar[int]
    VERSION_FIELD_NUMBER: _ClassVar[int]
    CONF_FIELD_NUMBER: _ClassVar[int]
    CONF_FILENAME_FIELD_NUMBER: _ClassVar[int]
    SETTINGS_FIELD_NUMBER: _ClassVar[int]
    UPDATED_BY_FIELD_NUMBER: _ClassVar[int]
    UPDATED_AT_FIELD_NUMBER: _ClassVar[int]
    VIDEO_COUNT_FIELD_NUMBER: _ClassVar[int]
    OUTPUTS_FIELD_NUMBER: _ClassVar[int]
    HOUSING_MASK_FIELD_NUMBER: _ClassVar[int]
    serial: str
    version: int
    conf: str
    conf_filename: str
    settings: CameraProfileSettings
    updated_by: str
    updated_at: _timestamp_pb2.Timestamp
    video_count: int
    outputs: _containers.RepeatedCompositeFieldContainer[CameraOutput]
    housing_mask: bytes
    def __init__(self, serial: _Optional[str] = ..., version: _Optional[int] = ..., conf: _Optional[str] = ..., conf_filename: _Optional[str] = ..., settings: _Optional[_Union[CameraProfileSettings, _Mapping]] = ..., updated_by: _Optional[str] = ..., updated_at: _Optional[_Union[datetime.datetime, _timestamp_pb2.Timestamp, _Mapping]] = ..., video_count: _Optional[int] = ..., outputs: _Optional[_Iterable[_Union[CameraOutput, _Mapping]]] = ..., housing_mask: _Optional[bytes] = ...) -> None: ...

class ListCameraProfilesRequest(_message.Message):
    __slots__ = ()
    def __init__(self) -> None: ...

class ListCameraProfilesResponse(_message.Message):
    __slots__ = ("profiles",)
    PROFILES_FIELD_NUMBER: _ClassVar[int]
    profiles: _containers.RepeatedCompositeFieldContainer[CameraProfile]
    def __init__(self, profiles: _Optional[_Iterable[_Union[CameraProfile, _Mapping]]] = ...) -> None: ...

class SaveCameraProfileRequest(_message.Message):
    __slots__ = ("serial", "conf", "conf_filename", "settings", "base_version", "housing_mask", "remove_housing_mask")
    SERIAL_FIELD_NUMBER: _ClassVar[int]
    CONF_FIELD_NUMBER: _ClassVar[int]
    CONF_FILENAME_FIELD_NUMBER: _ClassVar[int]
    SETTINGS_FIELD_NUMBER: _ClassVar[int]
    BASE_VERSION_FIELD_NUMBER: _ClassVar[int]
    HOUSING_MASK_FIELD_NUMBER: _ClassVar[int]
    REMOVE_HOUSING_MASK_FIELD_NUMBER: _ClassVar[int]
    serial: str
    conf: str
    conf_filename: str
    settings: CameraProfileSettings
    base_version: int
    housing_mask: bytes
    remove_housing_mask: bool
    def __init__(self, serial: _Optional[str] = ..., conf: _Optional[str] = ..., conf_filename: _Optional[str] = ..., settings: _Optional[_Union[CameraProfileSettings, _Mapping]] = ..., base_version: _Optional[int] = ..., housing_mask: _Optional[bytes] = ..., remove_housing_mask: _Optional[bool] = ...) -> None: ...

class SaveCameraProfileResponse(_message.Message):
    __slots__ = ("profile",)
    PROFILE_FIELD_NUMBER: _ClassVar[int]
    profile: CameraProfile
    def __init__(self, profile: _Optional[_Union[CameraProfile, _Mapping]] = ...) -> None: ...
