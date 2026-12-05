"""Wideband water constants for B, G, R from published pure-water spectra.

Projects pure water's absorption (Pope & Fry 1997, Appl. Opt. 36(33):8710,
integrating-cavity measurements) and scattering (Smith & Baker 1981, Appl.
Opt. 20(2):177, Table 1, pure freshwater, from Morel 1974) onto camera
channels with Akkaynak & Treibitz 2018 (CVPR, "A Revised Underwater Image
Formation Model"), Eq. 14 for β_attn (their β^D) and Eq. 18 for β_bs (β^B),
with the veiling light B∞(λ) = b·E/c of their Eq. 7.

The camera is the sRGB standard observer: CIE 1931 color matching functions
(the multi-lobe fit of Wyman, Sloan & Shirley 2013, JCGT 2(2)) turned into
linear sRGB. Its red channel goes negative over blue-green light, as a real
camera's red does after its color matrix, so `--clip` drops those lobes to
model a bare sensor instead. Light reaches the scene through --depth meters
of water from a blackbody of --kelvin.

    python3 scripts/water/published.py
    python3 scripts/water/published.py --kelvin 6500 --depth 4 --clip
"""

import argparse

import numpy as np
import numpy.typing as npt

Array = npt.NDArray[np.float64]

# Pope & Fry 1997, pure water absorption (1/m), every 10 nm.
POPE_FRY = {
    380: 0.0114, 390: 0.0085, 400: 0.0066, 410: 0.0047, 420: 0.0045, 430: 0.0049,
    440: 0.0063, 450: 0.0092, 460: 0.0098, 470: 0.0106, 480: 0.0127, 490: 0.0150,
    500: 0.0204, 510: 0.0325, 520: 0.0409, 530: 0.0434, 540: 0.0474, 550: 0.0565,
    560: 0.0619, 570: 0.0695, 580: 0.0896, 590: 0.1351, 600: 0.2224, 610: 0.2644,
    620: 0.2755, 630: 0.2916, 640: 0.3108, 650: 0.3400, 660: 0.4100, 670: 0.4390,
    680: 0.4650, 690: 0.5160, 700: 0.6240, 710: 0.8270, 720: 1.2310,
}  # fmt: skip

LAMBDA = np.arange(400.0, 720.5, 1.0)
XYZ_TO_SRGB = np.array(
    [[3.2406, -1.5372, -0.4986], [-0.9689, 1.8758, 0.0415], [0.0557, -0.2040, 1.0570]]
)


def absorption() -> Array:
    wl = np.array(sorted(POPE_FRY))
    return np.interp(LAMBDA, wl, [POPE_FRY[w] for w in wl])


def scattering() -> Array:
    """Pure freshwater, 0.0022/m at 500 nm falling as λ^-4.32."""
    return 0.0022 * (LAMBDA / 500) ** -4.32


def lobe(mu: float, s1: float, s2: float) -> Array:
    s = np.where(mu > LAMBDA, s1, s2)
    return np.exp(-0.5 * ((LAMBDA - mu) / s) ** 2)


def srgb_observer(clip: bool) -> Array:
    """Channel sensitivities in B, G, R order, one row each."""
    x = (
        1.056 * lobe(599.8, 37.9, 31.0)
        + 0.362 * lobe(442.0, 16.0, 26.7)
        - 0.065 * lobe(501.1, 20.4, 26.2)
    )
    y = 0.821 * lobe(568.8, 46.9, 40.5) + 0.286 * lobe(530.9, 16.3, 31.1)
    z = 1.217 * lobe(437.0, 11.8, 36.0) + 0.681 * lobe(459.0, 26.0, 13.8)
    rgb = XYZ_TO_SRGB @ np.stack([x, y, z])
    if clip:
        rgb = np.maximum(rgb, 0)
    return rgb[::-1]


def planck(kelvin: float) -> Array:
    m = LAMBDA * 1e-9
    return 1 / (m**5 * (np.exp(1.4388e-2 / (m * kelvin)) - 1))


def wideband(s: Array, light: Array, c: Array, b: Array, z: float) -> dict[str, Array]:
    """β_attn and β_bs over z meters, for a white surface."""
    j = s @ light
    d = s @ (light * np.exp(-c * z))
    veil = b * light / c
    bz = s @ (veil * (1 - np.exp(-c * z)))
    with np.errstate(invalid="ignore"):
        return {
            "beta_attn": np.log(j / d) / z,
            "beta_bs": -np.log(1 - bz / (s @ veil)) / z,
        }


def main() -> None:
    p = argparse.ArgumentParser(
        description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter
    )
    p.add_argument("--kelvin", type=float, default=4000, help="color temperature of the lights")
    p.add_argument("--depth", type=float, default=2.0, help="water above the scene, meters")
    p.add_argument("--clip", action="store_true", help="drop the observer's negative lobes")
    args = p.parse_args()

    a, b = absorption(), scattering()
    c = a + b
    s = srgb_observer(args.clip)
    light = planck(args.kelvin) * np.exp(-c * args.depth)
    print(
        f"pure water, sRGB observer{' (no negative lobes)' if args.clip else ''}, "
        f"{args.kelvin:g} K through {args.depth:g} m of water; columns B, G, R"
    )
    for z in (1.0, 2.0, 3.0, 5.0):
        w = wideband(s, light, c, b, z)
        print(
            f"  range {z:g} m: β_attn {np.round(w['beta_attn'], 3)}"
            f"  β_bs {np.round(w['beta_bs'], 3)}"
        )
    for wl in (475, 525, 600):
        i = int(np.argmin(np.abs(LAMBDA - wl)))
        print(f"  single wavelength {wl} nm: c = a + b = {c[i]:.4f}/m, b/c = {b[i] / c[i]:.3f}")


if __name__ == "__main__":
    main()
