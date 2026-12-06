"""Constants for the underwater augmentation's water model,

    I = J·exp(-β_attn·d) + B_inf·(1 - exp(-β_bs·d)),

applied to each channel of a frame decoded from sRGB to linear light, in B, G,
R order as OpenCV loads it. d is meters of water added between the camera and
the scene.

Picked for our pool from the ZED footage, starting from pure water (Pope & Fry
1997 absorption, Smith & Baker 1981 scattering, projected onto sRGB channels
as in Akkaynak & Treibitz 2018); scripts/water/README.md has the numbers and
how they were checked.
"""

import numpy as np

# β_attn, per meter. Green and red are blue plus how fast each fell against
# blue on our pool floor, in the ZED's own output: red faster than pure water
# would make it, as the camera's color matrix and tone curve drive red to zero
# within a few meters.
ATTENUATION = np.array([0.03, 0.10, 0.70])
# β_bs, per meter: β_attn scaled by pure water's β^B/β^D.
BACKSCATTER = np.array([0.028, 0.073, 0.17])
# B_inf, linear 0-1: the deep blue far pool water fades to on the ZED, about
# half a white tile's blue and a tenth of its green.
VEILING_LIGHT = np.array([0.40, 0.08, 0.0])
# Range of d. Images with no object of known size draw it uniformly.
DISTANCE = (0.0, 5.0)
# An image whose nearest object's distance z is known from its size is shown
# as if that object were k·z away, k drawn uniformly from 1 to FARTHER: a
# 2.5 m object, in the middle of the 1 to 5 m we film them at, then gets up
# to DISTANCE's 5 m more.
FARTHER = 3.0
# Probability that an image with stereo depth is instead shown with each
# pixel k times as far by its own distance, so the water in front of it grows
# with that distance rather than being the same in front of near and far.
BY_DEPTH = 1.0
