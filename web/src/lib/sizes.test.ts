import { describe, expect, it } from 'vitest'
import { defaultRange, meters } from './sizes'

describe('defaultRange', () => {
  it('spans size ÷ to × the tolerance', () => {
    const r = defaultRange(0.3)
    expect(meters(r.min!)).toBe('0.2')
    expect(meters(r.max!)).toBe('0.45')
  })

  it('is open without a size', () => {
    expect(defaultRange(0)).toEqual({})
    expect(defaultRange(NaN)).toEqual({})
  })
})
