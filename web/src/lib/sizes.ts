// A label type's size turns into the range its boxes may measure, size ÷ to
// size × this, for a bound it doesn't set. The API's boxsize.Tolerance.
export const SIZE_TOLERANCE = 1.5

// The bound a label type's size gives an unset least or most size, or
// undefined when it has no size.
export function defaultRange(size: number): { min?: number; max?: number } {
  if (!(size > 0)) return {}
  return { min: size / SIZE_TOLERANCE, max: size * SIZE_TOLERANCE }
}

// Meters to at most three decimals, as a size field shows them.
export function meters(v: number): string {
  return String(Number(v.toFixed(3)))
}
