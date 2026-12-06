import { ChevronRightIcon } from '@heroicons/react/20/solid'
import { clsx } from 'clsx'
import { useState } from 'react'
import { Field, Fieldset, Label, Legend } from '@/components/ui/Fieldset'
import { Input } from '@/components/ui/Input'
import { Text } from '@/components/ui/Text'
import {
  augmentationFields,
  waterFields,
  type AugmentationKey,
  type AugmentationValues,
} from '@/admin/pipeline'
import { AugmentationPreview } from '@/components/AugmentationPreview'
import type { ExportOptions } from '@/gen/krill/v1/export_pb'

// A distance field bounds the other only while it holds a number, so an empty
// one does not block typing into it.
function orBound(v: number, bound: number) {
  return Number.isFinite(v) ? v : bound
}

export function NumberField({
  label,
  value,
  onChange,
  min,
  max,
  step,
}: {
  label: string
  value: number
  onChange: (v: number) => void
  min: number
  max: number
  step?: number | 'any'
}) {
  return (
    <Field>
      <Label>{label}</Label>
      <Input
        type="number"
        min={min}
        max={max}
        step={step}
        value={Number.isNaN(value) ? '' : value}
        onChange={(e) => onChange(e.target.valueAsNumber)}
        required
      />
    </Field>
  )
}

export function AugmentationFields({
  value,
  onChange,
  omit = [],
  className = 'sm:grid-cols-3',
  dataset,
  previewClassName,
}: {
  value: AugmentationValues
  onChange: (v: AugmentationValues) => void
  omit?: AugmentationKey[]
  className?: string
  // Picks the train frames the settings can be previewed on.
  dataset?: ExportOptions
  previewClassName?: string
}) {
  const [open, setOpen] = useState(false)
  return (
    <Fieldset>
      <Legend>
        <button
          type="button"
          aria-expanded={open}
          onClick={() => setOpen((o) => !o)}
          className="flex items-center gap-2 rounded-sm focus:outline-none focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-blue-500"
        >
          <ChevronRightIcon
            className={clsx(
              'size-4 fill-zinc-400 transition-transform duration-150 dark:fill-zinc-500',
              open && 'rotate-90',
            )}
          />
          Augmentation
        </button>
      </Legend>
      {open && (
        <div className={clsx('mt-6 grid gap-6', className)}>
          {augmentationFields
            .filter((f) => !omit.includes(f.key))
            .map((f) => (
              <NumberField
                key={f.key}
                label={f.label}
                value={value[f.key]}
                onChange={(v) => onChange({ ...value, [f.key]: v })}
                min={f.min}
                max={f.max}
                step={f.step}
              />
            ))}
          <div className="col-span-full">
            <Text>
              Underwater images are seen through <i>d</i> more meters of water, as{' '}
              <i>
                I = J·e
                <sup>
                  −β<sub>attn</sub>d
                </sup>{' '}
                + B<sub>∞</sub>(1 − e
                <sup>
                  −β<sub>bs</sub>d
                </sup>
                )
              </i>{' '}
              in linear light. Attenuation β<sub>attn</sub>, backscatter β<sub>bs</sub>, and veiling
              light B<sub>∞</sub> (0 to 1) are set for each channel: B is blue, G green, R red. The
              defaults are our pool&rsquo;s.
            </Text>
            <Text className="mt-2">
              When an image&rsquo;s nearest object is <i>z</i> meters away, known from its label
              type&rsquo;s size and its video&rsquo;s field of view or camera calibration, the image
              is shown as if that object were up to Farther max times as far, after the zoom:{' '}
              <i>d = k·z/s − z</i> for <i>k</i> drawn from 1 to Farther max and zoom <i>s</i>, kept
              between the two distances. So near objects get little water and far ones more. Other
              images, or all with Farther max 0, draw <i>d</i> evenly between the two distances.
            </Text>
            <Text className="mt-2">
              By depth is the share of images from stereo cameras that get water by each
              pixel&rsquo;s own distance from their depth, as if the whole scene were <i>k/s</i>{' '}
              times as far: <i>d = k·z/s − z</i> per pixel, kept between the two distances. Far
              parts of the scene then fade more than near ones. Where stereo found no depth, as
              across open water, the surface, and the left edge, the depth around it is carried in,
              so streaks don&rsquo;t turn into bands of fog. Other images, and images with
              distractors pasted, get one <i>d</i>.
            </Text>
            <div className="mt-4 grid grid-cols-3 gap-x-6 gap-y-4">
              {waterFields.map((f) => (
                <NumberField
                  key={f.key}
                  label={f.label}
                  value={value[f.key]}
                  onChange={(v) => onChange({ ...value, [f.key]: v })}
                  min={
                    f.key === 'waterDistanceMax' ? orBound(value.waterDistanceMin, f.min) : f.min
                  }
                  max={
                    f.key === 'waterDistanceMin' ? orBound(value.waterDistanceMax, f.max) : f.max
                  }
                  step={f.step}
                />
              ))}
            </div>
          </div>
          {dataset && (
            <AugmentationPreview
              dataset={dataset}
              augmentation={value}
              mosaic={!omit.includes('mosaic')}
              className={previewClassName}
            />
          )}
        </div>
      )}
    </Fieldset>
  )
}
