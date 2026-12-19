"""Lite Any Stereo V2's model definition, for the S, M and L checkpoints.

Copied unchanged from https://github.com/TomTomTommi/LiteAnyStereo (core/, commit 9976f49),
MIT, see LICENSE here. The upstream repo isn't installable as a package. The H model's file
isn't copied, so model_size "h" fails on import.
"""

from .liteanystereov2 import LiteAnyStereoV2
from .submodule import context_upsample

__all__ = ["LiteAnyStereoV2", "context_upsample"]
