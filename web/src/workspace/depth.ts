import { DepthInvalid } from '@/gen/krill/v1/depth_pb'
import { decodeGrayPng } from '@/lib/png'

// One frame's stored depth, read the way the API's depth.Map reads it.
export interface DepthMap {
  width: number
  height: number
  // Depth pixels per frame pixel.
  scale: number
  // Row-major millimetres, 0 where invalid.
  mm: Uint16Array
  // Row-major DepthInvalid bits, 0 where valid.
  invalid: Uint8Array
}

export type DepthReading = { metres: number } | { invalid: number }

// x and y are in frame pixels. Undefined outside the frame.
export function depthAt(map: DepthMap, x: number, y: number): DepthReading | undefined {
  const i = Math.floor(x * map.scale)
  const j = Math.floor(y * map.scale)
  if (x < 0 || y < 0 || i >= map.width || j >= map.height) return undefined
  const k = j * map.width + i
  const bits = map.invalid[k] || (map.mm[k] === 0 ? DepthInvalid.NO_MATCH : 0)
  return bits ? { invalid: bits } : { metres: map.mm[k] / 1000 }
}

// The median valid depth in metres inside a box in frame pixels, and how
// many depth pixels it's over, or undefined when none is valid.
export function medianDepth(
  map: DepthMap,
  box: { x: number; y: number; width: number; height: number },
): { metres: number; n: number } | undefined {
  const x0 = Math.max(Math.trunc(box.x * map.scale), 0)
  const y0 = Math.max(Math.trunc(box.y * map.scale), 0)
  const x1 = Math.min(Math.trunc((box.x + box.width) * map.scale + 0.999), map.width)
  const y1 = Math.min(Math.trunc((box.y + box.height) * map.scale + 0.999), map.height)
  if (x1 <= x0 || y1 <= y0) return undefined
  const vals = new Uint16Array((x1 - x0) * (y1 - y0))
  let n = 0
  for (let j = y0; j < y1; j++) {
    for (let i = x0; i < x1; i++) {
      const k = j * map.width + i
      if (map.invalid[k] === 0 && map.mm[k] !== 0) vals[n++] = map.mm[k]
    }
  }
  if (n === 0) return undefined
  const sorted = vals.subarray(0, n).sort()
  const metres = n % 2 === 1 ? sorted[n >> 1] / 1000 : (sorted[n / 2 - 1] + sorted[n / 2]) / 2000
  return { metres, n }
}

// Causes first: where the right eye can't see, the other bits follow from it.
const reasons: [DepthInvalid, string][] = [
  [DepthInvalid.STRIP, 'the right eye can’t see here'],
  [DepthInvalid.HOUSING, 'the camera housing covers it'],
  [DepthInvalid.LOW_CONFIDENCE, 'low confidence'],
  [DepthInvalid.NO_MATCH, 'no stereo match'],
]

export function invalidReason(bits: number): string {
  return reasons.find(([bit]) => bits & bit)?.[1] ?? 'unknown'
}

export function formatMetres(m: number): string {
  return `${m < 10 ? m.toFixed(2) : m.toFixed(1)} m`
}

async function fetchBytes(url: string): Promise<Uint8Array> {
  const res = await fetch(url)
  if (!res.ok) throw new Error(`HTTP ${res.status} for ${url}`)
  return new Uint8Array(await res.arrayBuffer())
}

export async function readDepth(
  depthUrl: string,
  maskUrl: string,
  scale: number,
): Promise<DepthMap> {
  const [depth, mask] = await Promise.all([
    fetchBytes(depthUrl).then(decodeGrayPng),
    fetchBytes(maskUrl).then(decodeGrayPng),
  ])
  if (!(depth.data instanceof Uint16Array)) throw new Error('depth is not a 16-bit PNG')
  if (
    !(mask.data instanceof Uint8Array) ||
    mask.width !== depth.width ||
    mask.height !== depth.height
  )
    throw new Error('depth mask is not an 8-bit PNG the depth’s size')
  return { width: depth.width, height: depth.height, scale, mm: depth.data, invalid: mask.data }
}

const MAX_MAPS = 16
const cache = new Map<string, Promise<DepthMap>>()

// Keyed by video, frame, and the profile version the depth came from, since
// presigned URLs change on every fetch but the stored depth only changes
// with the profile.
export function loadDepth(
  key: string,
  depthUrl: string,
  maskUrl: string,
  scale: number,
): Promise<DepthMap> {
  const hit = cache.get(key)
  if (hit) {
    cache.delete(key)
    cache.set(key, hit)
    return hit
  }
  const p = readDepth(depthUrl, maskUrl, scale)
  p.catch(() => cache.delete(key))
  cache.set(key, p)
  while (cache.size > MAX_MAPS) {
    const oldest = cache.keys().next().value
    if (oldest === undefined) break
    cache.delete(oldest)
  }
  return p
}
