import { create } from '@bufbuild/protobuf'
import { useMutation } from '@connectrpc/connect-query'
import { clsx } from 'clsx'
import { useEffect, useMemo } from 'react'
import type { AugmentationValues } from '@/admin/pipeline'
import { Button } from '@/components/ui/Button'
import { FormError } from '@/components/ui/Callout'
import LoadingSpinner from '@/components/ui/LoadingSpinner'
import { Text } from '@/components/ui/Text'
import { KeypointVisibility } from '@/gen/krill/v1/annotation_pb'
import {
  AugmentationSchema,
  ExportOptionsSchema,
  ExportService,
  type AugmentedSample,
  type ExportOptions,
} from '@/gen/krill/v1/export_pb'

const FRAMES = 6
const FALLBACK_COLOR = '#facc15'

function SampleImage({ sample }: { sample: AugmentedSample }) {
  const url = useMemo(
    () =>
      URL.createObjectURL(
        new Blob([sample.image as Uint8Array<ArrayBuffer>], { type: 'image/jpeg' }),
      ),
    [sample.image],
  )
  useEffect(() => () => URL.revokeObjectURL(url), [url])

  return (
    <figure className="min-w-0">
      <div className="relative overflow-hidden rounded-md bg-zinc-950">
        <img src={url} alt="" className="block w-full" />
        <svg
          className="absolute inset-0 size-full"
          viewBox="0 0 1 1"
          preserveAspectRatio="none"
          aria-hidden="true"
        >
          {sample.boxes.map((b, i) => {
            const box = b.box
            if (!box) return null
            const color = b.color || FALLBACK_COLOR
            return box.corners.length > 0 ? (
              <polygon
                key={i}
                points={box.corners.map((p) => `${p.x},${p.y}`).join(' ')}
                fill="none"
                stroke={color}
                strokeWidth={1.5}
                vectorEffect="non-scaling-stroke"
              />
            ) : (
              <rect
                key={i}
                x={box.x}
                y={box.y}
                width={box.width}
                height={box.height}
                fill="none"
                stroke={color}
                strokeWidth={1.5}
                vectorEffect="non-scaling-stroke"
              />
            )
          })}
        </svg>
        {sample.boxes.flatMap((b, i) =>
          (b.box?.keypoints ?? []).map(
            (k, j) =>
              k.visibility !== KeypointVisibility.UNSPECIFIED && (
                <span
                  key={`${i}-${j}`}
                  className="absolute size-1 -translate-1/2 rounded-full ring-1 ring-zinc-950"
                  style={{
                    left: `${k.x * 100}%`,
                    top: `${k.y * 100}%`,
                    backgroundColor:
                      k.visibility === KeypointVisibility.VISIBLE
                        ? b.color || FALLBACK_COLOR
                        : 'transparent',
                  }}
                />
              ),
          ),
        )}
      </div>
      <figcaption className="mt-1 truncate text-xs/5 text-zinc-500 tabular-nums dark:text-zinc-400">
        {sample.videoName} · frame {sample.frameIndex + 1}
      </figcaption>
    </figure>
  )
}

// Applies the settings being edited to a few random train frames, through the
// same code that makes an export's augmented copies.
export function AugmentationPreview({
  dataset,
  augmentation,
  mosaic,
  className = 'grid-cols-2 sm:grid-cols-3',
}: {
  dataset: ExportOptions
  augmentation: AugmentationValues
  mosaic: boolean
  className?: string
}) {
  const preview = useMutation(ExportService.method.previewAugmentation)
  const samples = preview.data?.samples ?? []
  const valid = Object.values(augmentation).every(Number.isFinite)

  function run(frameIds: bigint[]) {
    preview.mutate({
      options: create(ExportOptionsSchema, {
        ...dataset,
        augmentation: create(AugmentationSchema, augmentation),
      }),
      frameIds,
      count: FRAMES,
    })
  }

  return (
    <div className="col-span-full space-y-4">
      <div className="flex flex-wrap items-center gap-3">
        <Button
          outline
          disabled={!valid || preview.isPending}
          onClick={() => run(samples.map((s) => s.frameId))}
        >
          Preview
        </Button>
        {samples.length > 0 && (
          <Button plain disabled={!valid || preview.isPending} onClick={() => run([])}>
            New frames
          </Button>
        )}
        {preview.isPending && <LoadingSpinner />}
      </div>
      <Text>
        Applies these settings to {FRAMES} random train frames, as an export makes its augmented
        copies. Preview again to see the same frames with changed settings.
        {mosaic && ' Training also tiles images into mosaics, which this leaves out.'}
      </Text>
      <FormError error={preview.error} />
      {preview.isSuccess && samples.length === 0 && (
        <Text>No train frames to augment. Mark frames labeled or empty first.</Text>
      )}
      {samples.length > 0 && (
        <div className={clsx('grid gap-3', className)}>
          {samples.map((s) => (
            <SampleImage key={String(s.frameId)} sample={s} />
          ))}
        </div>
      )}
    </div>
  )
}
