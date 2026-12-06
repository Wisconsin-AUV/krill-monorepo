// A decoder for the grayscale PNGs depth is stored as. Browsers only decode
// images to 8 bits a channel, which would round 16-bit millimetres to
// quarter-metre steps, so this reads the samples itself.

export interface GrayImage {
  width: number
  height: number
  // Row-major samples, 16-bit for a 16-bit PNG and 8-bit for an 8-bit one.
  data: Uint16Array | Uint8Array
}

const SIGNATURE = [137, 80, 78, 71, 13, 10, 26, 10]

async function inflate(data: Uint8Array<ArrayBuffer>): Promise<Uint8Array> {
  const stream = new ReadableStream<BufferSource>({
    start(c) {
      c.enqueue(data)
      c.close()
    },
  }).pipeThrough(new DecompressionStream('deflate'))
  return new Uint8Array(await new Response(stream).arrayBuffer())
}

function paeth(a: number, b: number, c: number): number {
  const p = a + b - c
  const pa = Math.abs(p - a)
  const pb = Math.abs(p - b)
  const pc = Math.abs(p - c)
  return pa <= pb && pa <= pc ? a : pb <= pc ? b : c
}

function unfilter(raw: Uint8Array, stride: number, height: number, bpp: number): Uint8Array {
  const out = new Uint8Array(stride * height)
  for (let y = 0; y < height; y++) {
    const type = raw[y * (stride + 1)]
    const src = y * (stride + 1) + 1
    const row = y * stride
    const up = row - stride
    for (let i = 0; i < stride; i++) {
      const x = raw[src + i]
      const a = i >= bpp ? out[row + i - bpp] : 0
      const b = y > 0 ? out[up + i] : 0
      const c = y > 0 && i >= bpp ? out[up + i - bpp] : 0
      let v: number
      switch (type) {
        case 0:
          v = x
          break
        case 1:
          v = x + a
          break
        case 2:
          v = x + b
          break
        case 3:
          v = x + ((a + b) >> 1)
          break
        case 4:
          v = x + paeth(a, b, c)
          break
        default:
          throw new Error(`PNG row ${y} has unknown filter ${type}`)
      }
      out[row + i] = v & 0xff
    }
  }
  return out
}

export async function decodeGrayPng(bytes: Uint8Array): Promise<GrayImage> {
  if (bytes.length < 8 || SIGNATURE.some((b, i) => bytes[i] !== b)) throw new Error('not a PNG')
  const view = new DataView(bytes.buffer, bytes.byteOffset, bytes.byteLength)
  let width = 0
  let height = 0
  let bitDepth = 0
  const idat: Uint8Array[] = []
  let pos = 8
  while (pos + 8 <= bytes.length) {
    const length = view.getUint32(pos)
    const type = String.fromCharCode(...bytes.subarray(pos + 4, pos + 8))
    const body = bytes.subarray(pos + 8, pos + 8 + length)
    if (type === 'IHDR') {
      width = view.getUint32(pos + 8)
      height = view.getUint32(pos + 12)
      bitDepth = body[8]
      const colorType = body[9]
      const interlace = body[12]
      if (colorType !== 0 || (bitDepth !== 8 && bitDepth !== 16) || interlace !== 0)
        throw new Error('PNG is not 8- or 16-bit grayscale without interlacing')
    } else if (type === 'IDAT') {
      idat.push(body)
    } else if (type === 'IEND') {
      break
    }
    pos += 12 + length
  }
  if (!width || !height || idat.length === 0) throw new Error('PNG has no image data')

  const joined = new Uint8Array(idat.reduce((n, c) => n + c.length, 0))
  let at = 0
  for (const c of idat) {
    joined.set(c, at)
    at += c.length
  }
  const bpp = bitDepth / 8
  const stride = width * bpp
  const raw = await inflate(joined)
  if (raw.length < (stride + 1) * height) throw new Error('PNG image data is truncated')
  const pixels = unfilter(raw, stride, height, bpp)
  if (bitDepth === 8) return { width, height, data: pixels }
  const data = new Uint16Array(width * height)
  for (let i = 0; i < data.length; i++) data[i] = (pixels[2 * i] << 8) | pixels[2 * i + 1]
  return { width, height, data }
}
