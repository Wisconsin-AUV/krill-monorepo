import { describe, expect, it } from 'vitest'
import { decodeGrayPng } from './png'

async function deflate(data: Uint8Array<ArrayBuffer>): Promise<Uint8Array> {
  const stream = new ReadableStream<BufferSource>({
    start(c) {
      c.enqueue(data)
      c.close()
    },
  }).pipeThrough(new CompressionStream('deflate'))
  return new Uint8Array(await new Response(stream).arrayBuffer())
}

function chunk(type: string, body: Uint8Array): Uint8Array {
  const out = new Uint8Array(12 + body.length)
  const view = new DataView(out.buffer)
  view.setUint32(0, body.length)
  for (let i = 0; i < 4; i++) out[4 + i] = type.charCodeAt(i)
  out.set(body, 8)
  return out
}

function paeth(a: number, b: number, c: number) {
  const p = a + b - c
  const pa = Math.abs(p - a)
  const pb = Math.abs(p - b)
  const pc = Math.abs(p - c)
  return pa <= pb && pa <= pc ? a : pb <= pc ? b : c
}

// Filters row y with filters[y], as an encoder would, and splits the image
// data over two IDAT chunks.
async function encode(
  width: number,
  height: number,
  bitDepth: 8 | 16,
  samples: number[],
  filters: number[],
  colorType = 0,
): Promise<Uint8Array> {
  const bpp = bitDepth / 8
  const stride = width * bpp
  const bytes = new Uint8Array(stride * height)
  samples.forEach((v, i) => {
    if (bitDepth === 16) {
      bytes[2 * i] = v >> 8
      bytes[2 * i + 1] = v & 0xff
    } else bytes[i] = v
  })
  const raw = new Uint8Array((stride + 1) * height)
  for (let y = 0; y < height; y++) {
    const type = filters[y]
    raw[y * (stride + 1)] = type
    for (let i = 0; i < stride; i++) {
      const x = bytes[y * stride + i]
      const a = i >= bpp ? bytes[y * stride + i - bpp] : 0
      const b = y > 0 ? bytes[(y - 1) * stride + i] : 0
      const c = y > 0 && i >= bpp ? bytes[(y - 1) * stride + i - bpp] : 0
      const pred = [0, a, b, (a + b) >> 1, paeth(a, b, c)][type]
      raw[y * (stride + 1) + 1 + i] = (x - pred) & 0xff
    }
  }
  const ihdr = new Uint8Array(13)
  const v = new DataView(ihdr.buffer)
  v.setUint32(0, width)
  v.setUint32(4, height)
  ihdr[8] = bitDepth
  ihdr[9] = colorType
  const z = await deflate(raw)
  const half = z.length >> 1
  const parts = [
    new Uint8Array([137, 80, 78, 71, 13, 10, 26, 10]),
    chunk('IHDR', ihdr),
    chunk('IDAT', z.subarray(0, half)),
    chunk('IDAT', z.subarray(half)),
    chunk('IEND', new Uint8Array()),
  ]
  const out = new Uint8Array(parts.reduce((n, p) => n + p.length, 0))
  let at = 0
  for (const p of parts) {
    out.set(p, at)
    at += p.length
  }
  return out
}

describe('decodeGrayPng', () => {
  it('reads 16-bit samples through every filter', async () => {
    const samples = Array.from({ length: 30 }, (_, i) => (i * 7919 + (i % 3) * 40000) % 65536)
    samples[0] = 0
    samples[29] = 65535
    const png = await encode(6, 5, 16, samples, [0, 1, 2, 3, 4])
    const img = await decodeGrayPng(png)
    expect(img.width).toBe(6)
    expect(img.height).toBe(5)
    expect(img.data).toBeInstanceOf(Uint16Array)
    expect(Array.from(img.data)).toEqual(samples)
  })

  it('reads 8-bit samples', async () => {
    const samples = [0, 1, 4, 8, 255, 12, 3, 9, 200]
    const img = await decodeGrayPng(await encode(3, 3, 8, samples, [4, 3, 1]))
    expect(img.data).toBeInstanceOf(Uint8Array)
    expect(Array.from(img.data)).toEqual(samples)
  })

  it('rejects colour images and non-PNGs', async () => {
    await expect(decodeGrayPng(await encode(1, 1, 8, [0], [0], 2))).rejects.toThrow(/grayscale/)
    await expect(decodeGrayPng(new Uint8Array([1, 2, 3]))).rejects.toThrow(/not a PNG/)
  })
})
