import { describe, expect, it } from 'vitest'
import { DepthInvalid } from '@/gen/krill/v1/depth_pb'
import { depthAt, formatMetres, invalidReason, medianDepth, type DepthMap } from './depth'

// The API's depth map test: 4x2 depth pixels at half scale, so 8x4 frame
// pixels.
function testMap(): DepthMap {
  const invalid = new Uint8Array(8)
  invalid[0] = DepthInvalid.STRIP | DepthInvalid.NO_MATCH
  invalid[4] = DepthInvalid.STRIP
  invalid[6] = DepthInvalid.LOW_CONFIDENCE
  return {
    width: 4,
    height: 2,
    scale: 0.5,
    mm: Uint16Array.from([0, 1500, 2000, 65535, 1000, 3000, 2500, 1200]),
    invalid,
  }
}

describe('depthAt', () => {
  it('reads metres under a frame pixel, as the API does', () => {
    const m = testMap()
    expect(depthAt(m, 0, 0)).toEqual({ invalid: DepthInvalid.STRIP | DepthInvalid.NO_MATCH })
    expect(depthAt(m, 2.5, 1.9)).toEqual({ metres: 1.5 })
    expect(depthAt(m, 7.9, 0)).toEqual({ metres: 65.535 })
    expect(depthAt(m, 0, 3)).toEqual({ invalid: DepthInvalid.STRIP })
    expect(depthAt(m, 5, 2)).toEqual({ invalid: DepthInvalid.LOW_CONFIDENCE })
    expect(depthAt(m, 6, 3)).toEqual({ metres: 1.2 })
    expect(depthAt(m, 8, 0)).toBeUndefined()
    expect(depthAt(m, -1, 0)).toBeUndefined()
  })

  it('counts zero depth without a mask bit as no match', () => {
    const m = testMap()
    m.invalid[0] = 0
    expect(depthAt(m, 0, 0)).toEqual({ invalid: DepthInvalid.NO_MATCH })
  })
})

describe('medianDepth', () => {
  it('skips invalid pixels, as the API does', () => {
    const m = testMap()
    expect(medianDepth(m, { x: 0, y: 0, width: 8, height: 4 })).toEqual({ metres: 2, n: 5 })
    expect(medianDepth(m, { x: 2, y: 2, width: 6, height: 2 })).toEqual({ metres: 2.1, n: 2 })
    expect(medianDepth(m, { x: 0, y: 2, width: 1, height: 1 })).toBeUndefined()
  })

  it('clips boxes to the frame', () => {
    const m = testMap()
    expect(medianDepth(m, { x: -4, y: -4, width: 20, height: 20 })).toEqual({ metres: 2, n: 5 })
    expect(medianDepth(m, { x: 9, y: 0, width: 2, height: 2 })).toBeUndefined()
  })
})

describe('labels', () => {
  it('names the first cause of an invalid pixel', () => {
    expect(invalidReason(DepthInvalid.STRIP | DepthInvalid.NO_MATCH)).toBe(
      'the right eye can’t see here',
    )
    expect(invalidReason(DepthInvalid.LOW_CONFIDENCE | DepthInvalid.NO_MATCH)).toBe(
      'low confidence',
    )
  })

  it('drops a decimal past 10 m', () => {
    expect(formatMetres(2.165)).toBe('2.17 m')
    expect(formatMetres(12.34)).toBe('12.3 m')
  })
})
