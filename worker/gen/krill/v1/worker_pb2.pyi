import datetime

from google.protobuf import timestamp_pb2 as _timestamp_pb2
from krill.v1 import annotation_pb2 as _annotation_pb2
from krill.v1 import label_pb2 as _label_pb2
from krill.v1 import log_pb2 as _log_pb2
from krill.v1 import pipeline_pb2 as _pipeline_pb2
from krill.v1 import system_pb2 as _system_pb2
from google.protobuf.internal import containers as _containers
from google.protobuf.internal import enum_type_wrapper as _enum_type_wrapper
from google.protobuf import descriptor as _descriptor
from google.protobuf import message as _message
from collections.abc import Iterable as _Iterable, Mapping as _Mapping
from typing import ClassVar as _ClassVar, Optional as _Optional, Union as _Union

DESCRIPTOR: _descriptor.FileDescriptor

class ModelLoadState(int, metaclass=_enum_type_wrapper.EnumTypeWrapper):
    __slots__ = ()
    MODEL_LOAD_STATE_UNSPECIFIED: _ClassVar[ModelLoadState]
    MODEL_LOAD_STATE_UNLOADED: _ClassVar[ModelLoadState]
    MODEL_LOAD_STATE_LOADING: _ClassVar[ModelLoadState]
    MODEL_LOAD_STATE_READY: _ClassVar[ModelLoadState]
    MODEL_LOAD_STATE_ERROR: _ClassVar[ModelLoadState]

class WorkerAction(int, metaclass=_enum_type_wrapper.EnumTypeWrapper):
    __slots__ = ()
    WORKER_ACTION_UNSPECIFIED: _ClassVar[WorkerAction]
    WORKER_ACTION_WARM_UP: _ClassVar[WorkerAction]
    WORKER_ACTION_UNLOAD: _ClassVar[WorkerAction]
MODEL_LOAD_STATE_UNSPECIFIED: ModelLoadState
MODEL_LOAD_STATE_UNLOADED: ModelLoadState
MODEL_LOAD_STATE_LOADING: ModelLoadState
MODEL_LOAD_STATE_READY: ModelLoadState
MODEL_LOAD_STATE_ERROR: ModelLoadState
WORKER_ACTION_UNSPECIFIED: WorkerAction
WORKER_ACTION_WARM_UP: WorkerAction
WORKER_ACTION_UNLOAD: WorkerAction

class NextTaskRequest(_message.Message):
    __slots__ = ()
    def __init__(self) -> None: ...

class NextTaskResponse(_message.Message):
    __slots__ = ("track", "exemplar", "embed", "orient", "depth", "stereo", "train", "prelabel", "preview", "inspect")
    TRACK_FIELD_NUMBER: _ClassVar[int]
    EXEMPLAR_FIELD_NUMBER: _ClassVar[int]
    EMBED_FIELD_NUMBER: _ClassVar[int]
    ORIENT_FIELD_NUMBER: _ClassVar[int]
    DEPTH_FIELD_NUMBER: _ClassVar[int]
    STEREO_FIELD_NUMBER: _ClassVar[int]
    TRAIN_FIELD_NUMBER: _ClassVar[int]
    PRELABEL_FIELD_NUMBER: _ClassVar[int]
    PREVIEW_FIELD_NUMBER: _ClassVar[int]
    INSPECT_FIELD_NUMBER: _ClassVar[int]
    track: TrackTask
    exemplar: ExemplarTask
    embed: EmbedTask
    orient: OrientTask
    depth: DepthTask
    stereo: StereoTask
    train: _pipeline_pb2.TrainTask
    prelabel: _pipeline_pb2.PrelabelTask
    preview: _pipeline_pb2.PreviewTask
    inspect: _pipeline_pb2.InspectTask
    def __init__(self, track: _Optional[_Union[TrackTask, _Mapping]] = ..., exemplar: _Optional[_Union[ExemplarTask, _Mapping]] = ..., embed: _Optional[_Union[EmbedTask, _Mapping]] = ..., orient: _Optional[_Union[OrientTask, _Mapping]] = ..., depth: _Optional[_Union[DepthTask, _Mapping]] = ..., stereo: _Optional[_Union[StereoTask, _Mapping]] = ..., train: _Optional[_Union[_pipeline_pb2.TrainTask, _Mapping]] = ..., prelabel: _Optional[_Union[_pipeline_pb2.PrelabelTask, _Mapping]] = ..., preview: _Optional[_Union[_pipeline_pb2.PreviewTask, _Mapping]] = ..., inspect: _Optional[_Union[_pipeline_pb2.InspectTask, _Mapping]] = ...) -> None: ...

class TaskFrame(_message.Message):
    __slots__ = ("id", "url", "embedding_url", "keypoints", "turn", "depth_url", "depth_mask_url", "right_url")
    ID_FIELD_NUMBER: _ClassVar[int]
    URL_FIELD_NUMBER: _ClassVar[int]
    EMBEDDING_URL_FIELD_NUMBER: _ClassVar[int]
    KEYPOINTS_FIELD_NUMBER: _ClassVar[int]
    TURN_FIELD_NUMBER: _ClassVar[int]
    DEPTH_URL_FIELD_NUMBER: _ClassVar[int]
    DEPTH_MASK_URL_FIELD_NUMBER: _ClassVar[int]
    RIGHT_URL_FIELD_NUMBER: _ClassVar[int]
    id: int
    url: str
    embedding_url: str
    keypoints: _containers.RepeatedCompositeFieldContainer[_annotation_pb2.Keypoint]
    turn: CameraTurn
    depth_url: str
    depth_mask_url: str
    right_url: str
    def __init__(self, id: _Optional[int] = ..., url: _Optional[str] = ..., embedding_url: _Optional[str] = ..., keypoints: _Optional[_Iterable[_Union[_annotation_pb2.Keypoint, _Mapping]]] = ..., turn: _Optional[_Union[CameraTurn, _Mapping]] = ..., depth_url: _Optional[str] = ..., depth_mask_url: _Optional[str] = ..., right_url: _Optional[str] = ...) -> None: ...

class CameraTurn(_message.Message):
    __slots__ = ("w", "x", "y", "z", "fx", "fy", "cx", "cy")
    W_FIELD_NUMBER: _ClassVar[int]
    X_FIELD_NUMBER: _ClassVar[int]
    Y_FIELD_NUMBER: _ClassVar[int]
    Z_FIELD_NUMBER: _ClassVar[int]
    FX_FIELD_NUMBER: _ClassVar[int]
    FY_FIELD_NUMBER: _ClassVar[int]
    CX_FIELD_NUMBER: _ClassVar[int]
    CY_FIELD_NUMBER: _ClassVar[int]
    w: float
    x: float
    y: float
    z: float
    fx: float
    fy: float
    cx: float
    cy: float
    def __init__(self, w: _Optional[float] = ..., x: _Optional[float] = ..., y: _Optional[float] = ..., z: _Optional[float] = ..., fx: _Optional[float] = ..., fy: _Optional[float] = ..., cx: _Optional[float] = ..., cy: _Optional[float] = ...) -> None: ...

class TrackTask(_message.Message):
    __slots__ = ("id", "frames", "point", "box", "embedding_model", "oriented", "reference_url", "keypoint_count", "quads", "fill", "labeled_before", "stereo")
    ID_FIELD_NUMBER: _ClassVar[int]
    FRAMES_FIELD_NUMBER: _ClassVar[int]
    POINT_FIELD_NUMBER: _ClassVar[int]
    BOX_FIELD_NUMBER: _ClassVar[int]
    EMBEDDING_MODEL_FIELD_NUMBER: _ClassVar[int]
    ORIENTED_FIELD_NUMBER: _ClassVar[int]
    REFERENCE_URL_FIELD_NUMBER: _ClassVar[int]
    KEYPOINT_COUNT_FIELD_NUMBER: _ClassVar[int]
    QUADS_FIELD_NUMBER: _ClassVar[int]
    FILL_FIELD_NUMBER: _ClassVar[int]
    LABELED_BEFORE_FIELD_NUMBER: _ClassVar[int]
    STEREO_FIELD_NUMBER: _ClassVar[int]
    id: int
    frames: _containers.RepeatedCompositeFieldContainer[TaskFrame]
    point: _annotation_pb2.Point
    box: _annotation_pb2.Box
    embedding_model: str
    oriented: bool
    reference_url: str
    keypoint_count: int
    quads: _containers.RepeatedCompositeFieldContainer[_label_pb2.KeypointQuad]
    fill: _annotation_pb2.QuadPrompt
    labeled_before: _containers.RepeatedCompositeFieldContainer[KeypointSet]
    stereo: Stereo
    def __init__(self, id: _Optional[int] = ..., frames: _Optional[_Iterable[_Union[TaskFrame, _Mapping]]] = ..., point: _Optional[_Union[_annotation_pb2.Point, _Mapping]] = ..., box: _Optional[_Union[_annotation_pb2.Box, _Mapping]] = ..., embedding_model: _Optional[str] = ..., oriented: _Optional[bool] = ..., reference_url: _Optional[str] = ..., keypoint_count: _Optional[int] = ..., quads: _Optional[_Iterable[_Union[_label_pb2.KeypointQuad, _Mapping]]] = ..., fill: _Optional[_Union[_annotation_pb2.QuadPrompt, _Mapping]] = ..., labeled_before: _Optional[_Iterable[_Union[KeypointSet, _Mapping]]] = ..., stereo: _Optional[_Union[Stereo, _Mapping]] = ...) -> None: ...

class Stereo(_message.Message):
    __slots__ = ("focal_length", "baseline_m")
    FOCAL_LENGTH_FIELD_NUMBER: _ClassVar[int]
    BASELINE_M_FIELD_NUMBER: _ClassVar[int]
    focal_length: float
    baseline_m: float
    def __init__(self, focal_length: _Optional[float] = ..., baseline_m: _Optional[float] = ...) -> None: ...

class KeypointSet(_message.Message):
    __slots__ = ("keypoints",)
    KEYPOINTS_FIELD_NUMBER: _ClassVar[int]
    keypoints: _containers.RepeatedCompositeFieldContainer[_annotation_pb2.Keypoint]
    def __init__(self, keypoints: _Optional[_Iterable[_Union[_annotation_pb2.Keypoint, _Mapping]]] = ...) -> None: ...

class EmbedTask(_message.Message):
    __slots__ = ("id", "frames")
    ID_FIELD_NUMBER: _ClassVar[int]
    FRAMES_FIELD_NUMBER: _ClassVar[int]
    id: int
    frames: _containers.RepeatedCompositeFieldContainer[EmbedFrame]
    def __init__(self, id: _Optional[int] = ..., frames: _Optional[_Iterable[_Union[EmbedFrame, _Mapping]]] = ...) -> None: ...

class EmbedFrame(_message.Message):
    __slots__ = ("id", "url", "upload_url")
    ID_FIELD_NUMBER: _ClassVar[int]
    URL_FIELD_NUMBER: _ClassVar[int]
    UPLOAD_URL_FIELD_NUMBER: _ClassVar[int]
    id: int
    url: str
    upload_url: str
    def __init__(self, id: _Optional[int] = ..., url: _Optional[str] = ..., upload_url: _Optional[str] = ...) -> None: ...

class DepthTask(_message.Message):
    __slots__ = ("id", "frames", "settings", "focal_length", "baseline_m", "housing_left", "housing_right")
    ID_FIELD_NUMBER: _ClassVar[int]
    FRAMES_FIELD_NUMBER: _ClassVar[int]
    SETTINGS_FIELD_NUMBER: _ClassVar[int]
    FOCAL_LENGTH_FIELD_NUMBER: _ClassVar[int]
    BASELINE_M_FIELD_NUMBER: _ClassVar[int]
    HOUSING_LEFT_FIELD_NUMBER: _ClassVar[int]
    HOUSING_RIGHT_FIELD_NUMBER: _ClassVar[int]
    id: int
    frames: _containers.RepeatedCompositeFieldContainer[DepthFrame]
    settings: DepthSettings
    focal_length: float
    baseline_m: float
    housing_left: bytes
    housing_right: bytes
    def __init__(self, id: _Optional[int] = ..., frames: _Optional[_Iterable[_Union[DepthFrame, _Mapping]]] = ..., settings: _Optional[_Union[DepthSettings, _Mapping]] = ..., focal_length: _Optional[float] = ..., baseline_m: _Optional[float] = ..., housing_left: _Optional[bytes] = ..., housing_right: _Optional[bytes] = ...) -> None: ...

class DepthFrame(_message.Message):
    __slots__ = ("id", "left_url", "right_url", "depth_upload_url", "mask_upload_url")
    ID_FIELD_NUMBER: _ClassVar[int]
    LEFT_URL_FIELD_NUMBER: _ClassVar[int]
    RIGHT_URL_FIELD_NUMBER: _ClassVar[int]
    DEPTH_UPLOAD_URL_FIELD_NUMBER: _ClassVar[int]
    MASK_UPLOAD_URL_FIELD_NUMBER: _ClassVar[int]
    id: int
    left_url: str
    right_url: str
    depth_upload_url: str
    mask_upload_url: str
    def __init__(self, id: _Optional[int] = ..., left_url: _Optional[str] = ..., right_url: _Optional[str] = ..., depth_upload_url: _Optional[str] = ..., mask_upload_url: _Optional[str] = ...) -> None: ...

class DepthSettings(_message.Message):
    __slots__ = ("scale", "num_disparities", "block_size", "wls_lambda", "wls_sigma", "min_confidence")
    SCALE_FIELD_NUMBER: _ClassVar[int]
    NUM_DISPARITIES_FIELD_NUMBER: _ClassVar[int]
    BLOCK_SIZE_FIELD_NUMBER: _ClassVar[int]
    WLS_LAMBDA_FIELD_NUMBER: _ClassVar[int]
    WLS_SIGMA_FIELD_NUMBER: _ClassVar[int]
    MIN_CONFIDENCE_FIELD_NUMBER: _ClassVar[int]
    scale: float
    num_disparities: int
    block_size: int
    wls_lambda: float
    wls_sigma: float
    min_confidence: float
    def __init__(self, scale: _Optional[float] = ..., num_disparities: _Optional[int] = ..., block_size: _Optional[int] = ..., wls_lambda: _Optional[float] = ..., wls_sigma: _Optional[float] = ..., min_confidence: _Optional[float] = ...) -> None: ...

class ReportDepthRequest(_message.Message):
    __slots__ = ("task_id",)
    TASK_ID_FIELD_NUMBER: _ClassVar[int]
    task_id: int
    def __init__(self, task_id: _Optional[int] = ...) -> None: ...

class ReportDepthResponse(_message.Message):
    __slots__ = ()
    def __init__(self) -> None: ...

class ExemplarTask(_message.Message):
    __slots__ = ("id", "frame", "box")
    ID_FIELD_NUMBER: _ClassVar[int]
    FRAME_FIELD_NUMBER: _ClassVar[int]
    BOX_FIELD_NUMBER: _ClassVar[int]
    id: int
    frame: TaskFrame
    box: _annotation_pb2.Box
    def __init__(self, id: _Optional[int] = ..., frame: _Optional[_Union[TaskFrame, _Mapping]] = ..., box: _Optional[_Union[_annotation_pb2.Box, _Mapping]] = ...) -> None: ...

class OrientTask(_message.Message):
    __slots__ = ("id", "frames", "reference_url", "keypoint_count", "quads")
    ID_FIELD_NUMBER: _ClassVar[int]
    FRAMES_FIELD_NUMBER: _ClassVar[int]
    REFERENCE_URL_FIELD_NUMBER: _ClassVar[int]
    KEYPOINT_COUNT_FIELD_NUMBER: _ClassVar[int]
    QUADS_FIELD_NUMBER: _ClassVar[int]
    id: int
    frames: _containers.RepeatedCompositeFieldContainer[OrientFrame]
    reference_url: str
    keypoint_count: int
    quads: _containers.RepeatedCompositeFieldContainer[_label_pb2.KeypointQuad]
    def __init__(self, id: _Optional[int] = ..., frames: _Optional[_Iterable[_Union[OrientFrame, _Mapping]]] = ..., reference_url: _Optional[str] = ..., keypoint_count: _Optional[int] = ..., quads: _Optional[_Iterable[_Union[_label_pb2.KeypointQuad, _Mapping]]] = ...) -> None: ...

class OrientFrame(_message.Message):
    __slots__ = ("frame", "boxes", "gravity")
    FRAME_FIELD_NUMBER: _ClassVar[int]
    BOXES_FIELD_NUMBER: _ClassVar[int]
    GRAVITY_FIELD_NUMBER: _ClassVar[int]
    frame: TaskFrame
    boxes: _containers.RepeatedCompositeFieldContainer[OrientBox]
    gravity: Gravity
    def __init__(self, frame: _Optional[_Union[TaskFrame, _Mapping]] = ..., boxes: _Optional[_Iterable[_Union[OrientBox, _Mapping]]] = ..., gravity: _Optional[_Union[Gravity, _Mapping]] = ...) -> None: ...

class Gravity(_message.Message):
    __slots__ = ("x", "y", "z", "fx", "fy", "cx", "cy")
    X_FIELD_NUMBER: _ClassVar[int]
    Y_FIELD_NUMBER: _ClassVar[int]
    Z_FIELD_NUMBER: _ClassVar[int]
    FX_FIELD_NUMBER: _ClassVar[int]
    FY_FIELD_NUMBER: _ClassVar[int]
    CX_FIELD_NUMBER: _ClassVar[int]
    CY_FIELD_NUMBER: _ClassVar[int]
    x: float
    y: float
    z: float
    fx: float
    fy: float
    cx: float
    cy: float
    def __init__(self, x: _Optional[float] = ..., y: _Optional[float] = ..., z: _Optional[float] = ..., fx: _Optional[float] = ..., fy: _Optional[float] = ..., cx: _Optional[float] = ..., cy: _Optional[float] = ...) -> None: ...

class OrientBox(_message.Message):
    __slots__ = ("annotation_id", "box")
    ANNOTATION_ID_FIELD_NUMBER: _ClassVar[int]
    BOX_FIELD_NUMBER: _ClassVar[int]
    annotation_id: int
    box: _annotation_pb2.Box
    def __init__(self, annotation_id: _Optional[int] = ..., box: _Optional[_Union[_annotation_pb2.Box, _Mapping]] = ...) -> None: ...

class ReportOrientRequest(_message.Message):
    __slots__ = ("task_id", "boxes", "done")
    TASK_ID_FIELD_NUMBER: _ClassVar[int]
    BOXES_FIELD_NUMBER: _ClassVar[int]
    DONE_FIELD_NUMBER: _ClassVar[int]
    task_id: int
    boxes: _containers.RepeatedCompositeFieldContainer[OrientBox]
    done: bool
    def __init__(self, task_id: _Optional[int] = ..., boxes: _Optional[_Iterable[_Union[OrientBox, _Mapping]]] = ..., done: _Optional[bool] = ...) -> None: ...

class ReportOrientResponse(_message.Message):
    __slots__ = ()
    def __init__(self) -> None: ...

class StereoTask(_message.Message):
    __slots__ = ("id", "frames")
    ID_FIELD_NUMBER: _ClassVar[int]
    FRAMES_FIELD_NUMBER: _ClassVar[int]
    id: int
    frames: _containers.RepeatedCompositeFieldContainer[StereoFrame]
    def __init__(self, id: _Optional[int] = ..., frames: _Optional[_Iterable[_Union[StereoFrame, _Mapping]]] = ...) -> None: ...

class StereoFrame(_message.Message):
    __slots__ = ("frame_id", "left_url", "right_url", "boxes")
    FRAME_ID_FIELD_NUMBER: _ClassVar[int]
    LEFT_URL_FIELD_NUMBER: _ClassVar[int]
    RIGHT_URL_FIELD_NUMBER: _ClassVar[int]
    BOXES_FIELD_NUMBER: _ClassVar[int]
    frame_id: int
    left_url: str
    right_url: str
    boxes: _containers.RepeatedCompositeFieldContainer[OrientBox]
    def __init__(self, frame_id: _Optional[int] = ..., left_url: _Optional[str] = ..., right_url: _Optional[str] = ..., boxes: _Optional[_Iterable[_Union[OrientBox, _Mapping]]] = ...) -> None: ...

class StereoMatch(_message.Message):
    __slots__ = ("annotation_id", "box", "dropped", "disparity")
    ANNOTATION_ID_FIELD_NUMBER: _ClassVar[int]
    BOX_FIELD_NUMBER: _ClassVar[int]
    DROPPED_FIELD_NUMBER: _ClassVar[int]
    DISPARITY_FIELD_NUMBER: _ClassVar[int]
    annotation_id: int
    box: _annotation_pb2.Box
    dropped: str
    disparity: float
    def __init__(self, annotation_id: _Optional[int] = ..., box: _Optional[_Union[_annotation_pb2.Box, _Mapping]] = ..., dropped: _Optional[str] = ..., disparity: _Optional[float] = ...) -> None: ...

class ReportStereoRequest(_message.Message):
    __slots__ = ("task_id", "model", "matches", "done")
    TASK_ID_FIELD_NUMBER: _ClassVar[int]
    MODEL_FIELD_NUMBER: _ClassVar[int]
    MATCHES_FIELD_NUMBER: _ClassVar[int]
    DONE_FIELD_NUMBER: _ClassVar[int]
    task_id: int
    model: str
    matches: _containers.RepeatedCompositeFieldContainer[StereoMatch]
    done: bool
    def __init__(self, task_id: _Optional[int] = ..., model: _Optional[str] = ..., matches: _Optional[_Iterable[_Union[StereoMatch, _Mapping]]] = ..., done: _Optional[bool] = ...) -> None: ...

class ReportStereoResponse(_message.Message):
    __slots__ = ()
    def __init__(self) -> None: ...

class TrackedBox(_message.Message):
    __slots__ = ("frame_id", "box", "eyes")
    FRAME_ID_FIELD_NUMBER: _ClassVar[int]
    BOX_FIELD_NUMBER: _ClassVar[int]
    EYES_FIELD_NUMBER: _ClassVar[int]
    frame_id: int
    box: _annotation_pb2.Box
    eyes: _annotation_pb2.EyeCheck
    def __init__(self, frame_id: _Optional[int] = ..., box: _Optional[_Union[_annotation_pb2.Box, _Mapping]] = ..., eyes: _Optional[_Union[_annotation_pb2.EyeCheck, _Mapping]] = ...) -> None: ...

class ReportTrackRequest(_message.Message):
    __slots__ = ("task_id", "model", "boxes", "done")
    TASK_ID_FIELD_NUMBER: _ClassVar[int]
    MODEL_FIELD_NUMBER: _ClassVar[int]
    BOXES_FIELD_NUMBER: _ClassVar[int]
    DONE_FIELD_NUMBER: _ClassVar[int]
    task_id: int
    model: str
    boxes: _containers.RepeatedCompositeFieldContainer[TrackedBox]
    done: bool
    def __init__(self, task_id: _Optional[int] = ..., model: _Optional[str] = ..., boxes: _Optional[_Iterable[_Union[TrackedBox, _Mapping]]] = ..., done: _Optional[bool] = ...) -> None: ...

class ReportTrackResponse(_message.Message):
    __slots__ = ()
    def __init__(self) -> None: ...

class ReportExemplarsRequest(_message.Message):
    __slots__ = ("task_id", "model", "boxes")
    TASK_ID_FIELD_NUMBER: _ClassVar[int]
    MODEL_FIELD_NUMBER: _ClassVar[int]
    BOXES_FIELD_NUMBER: _ClassVar[int]
    task_id: int
    model: str
    boxes: _containers.RepeatedCompositeFieldContainer[_annotation_pb2.Box]
    def __init__(self, task_id: _Optional[int] = ..., model: _Optional[str] = ..., boxes: _Optional[_Iterable[_Union[_annotation_pb2.Box, _Mapping]]] = ...) -> None: ...

class ReportExemplarsResponse(_message.Message):
    __slots__ = ()
    def __init__(self) -> None: ...

class ReportEmbedRequest(_message.Message):
    __slots__ = ("task_id", "model")
    TASK_ID_FIELD_NUMBER: _ClassVar[int]
    MODEL_FIELD_NUMBER: _ClassVar[int]
    task_id: int
    model: str
    def __init__(self, task_id: _Optional[int] = ..., model: _Optional[str] = ...) -> None: ...

class ReportEmbedResponse(_message.Message):
    __slots__ = ()
    def __init__(self) -> None: ...

class FailTaskRequest(_message.Message):
    __slots__ = ("task_id", "error")
    TASK_ID_FIELD_NUMBER: _ClassVar[int]
    ERROR_FIELD_NUMBER: _ClassVar[int]
    task_id: int
    error: str
    def __init__(self, task_id: _Optional[int] = ..., error: _Optional[str] = ...) -> None: ...

class FailTaskResponse(_message.Message):
    __slots__ = ()
    def __init__(self) -> None: ...

class HeartbeatRequest(_message.Message):
    __slots__ = ("instance_id", "hostname", "version", "model", "accelerator", "started_at", "host", "gpus", "task_id", "logs", "model_state", "model_error", "model_memory_allocated_bytes", "model_memory_reserved_bytes", "pinned_model", "cached_models", "command_id", "supports_exemplars")
    INSTANCE_ID_FIELD_NUMBER: _ClassVar[int]
    HOSTNAME_FIELD_NUMBER: _ClassVar[int]
    VERSION_FIELD_NUMBER: _ClassVar[int]
    MODEL_FIELD_NUMBER: _ClassVar[int]
    ACCELERATOR_FIELD_NUMBER: _ClassVar[int]
    STARTED_AT_FIELD_NUMBER: _ClassVar[int]
    HOST_FIELD_NUMBER: _ClassVar[int]
    GPUS_FIELD_NUMBER: _ClassVar[int]
    TASK_ID_FIELD_NUMBER: _ClassVar[int]
    LOGS_FIELD_NUMBER: _ClassVar[int]
    MODEL_STATE_FIELD_NUMBER: _ClassVar[int]
    MODEL_ERROR_FIELD_NUMBER: _ClassVar[int]
    MODEL_MEMORY_ALLOCATED_BYTES_FIELD_NUMBER: _ClassVar[int]
    MODEL_MEMORY_RESERVED_BYTES_FIELD_NUMBER: _ClassVar[int]
    PINNED_MODEL_FIELD_NUMBER: _ClassVar[int]
    CACHED_MODELS_FIELD_NUMBER: _ClassVar[int]
    COMMAND_ID_FIELD_NUMBER: _ClassVar[int]
    SUPPORTS_EXEMPLARS_FIELD_NUMBER: _ClassVar[int]
    instance_id: str
    hostname: str
    version: str
    model: str
    accelerator: str
    started_at: _timestamp_pb2.Timestamp
    host: _system_pb2.HostStats
    gpus: _containers.RepeatedCompositeFieldContainer[_system_pb2.GpuStats]
    task_id: int
    logs: _containers.RepeatedCompositeFieldContainer[_log_pb2.LogRecord]
    model_state: ModelLoadState
    model_error: str
    model_memory_allocated_bytes: int
    model_memory_reserved_bytes: int
    pinned_model: str
    cached_models: _containers.RepeatedScalarFieldContainer[str]
    command_id: int
    supports_exemplars: bool
    def __init__(self, instance_id: _Optional[str] = ..., hostname: _Optional[str] = ..., version: _Optional[str] = ..., model: _Optional[str] = ..., accelerator: _Optional[str] = ..., started_at: _Optional[_Union[datetime.datetime, _timestamp_pb2.Timestamp, _Mapping]] = ..., host: _Optional[_Union[_system_pb2.HostStats, _Mapping]] = ..., gpus: _Optional[_Iterable[_Union[_system_pb2.GpuStats, _Mapping]]] = ..., task_id: _Optional[int] = ..., logs: _Optional[_Iterable[_Union[_log_pb2.LogRecord, _Mapping]]] = ..., model_state: _Optional[_Union[ModelLoadState, str]] = ..., model_error: _Optional[str] = ..., model_memory_allocated_bytes: _Optional[int] = ..., model_memory_reserved_bytes: _Optional[int] = ..., pinned_model: _Optional[str] = ..., cached_models: _Optional[_Iterable[str]] = ..., command_id: _Optional[int] = ..., supports_exemplars: _Optional[bool] = ...) -> None: ...

class HeartbeatResponse(_message.Message):
    __slots__ = ("model", "command", "cancel_task_id")
    MODEL_FIELD_NUMBER: _ClassVar[int]
    COMMAND_FIELD_NUMBER: _ClassVar[int]
    CANCEL_TASK_ID_FIELD_NUMBER: _ClassVar[int]
    model: str
    command: WorkerCommand
    cancel_task_id: int
    def __init__(self, model: _Optional[str] = ..., command: _Optional[_Union[WorkerCommand, _Mapping]] = ..., cancel_task_id: _Optional[int] = ...) -> None: ...

class WorkerCommand(_message.Message):
    __slots__ = ("id", "action")
    ID_FIELD_NUMBER: _ClassVar[int]
    ACTION_FIELD_NUMBER: _ClassVar[int]
    id: int
    action: WorkerAction
    def __init__(self, id: _Optional[int] = ..., action: _Optional[_Union[WorkerAction, str]] = ...) -> None: ...
