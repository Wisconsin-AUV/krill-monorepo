import {
  ArrowPathIcon,
  ChevronDoubleLeftIcon,
  ChevronDoubleRightIcon,
  EyeIcon,
  ExclamationTriangleIcon,
  FlagIcon,
  TrashIcon,
  XMarkIcon,
} from '@heroicons/react/16/solid'
import { clsx } from 'clsx'
import { useMemo, type ReactNode } from 'react'
import { Button } from '@/components/ui/Button'
import { Select } from '@/components/ui/Select'
import type { LabelType } from '@/gen/krill/v1/label_pb'
import { plural } from '@/lib/format'
import { missingAttributes } from '@/lib/labels'
import { useWorkspaceStore } from '@/workspace/useWorkspaceStore'
import type { TrackInfo } from './AnnotationLayer'
import type { EyeFlag } from './review'
import { idKey, useLabelStore } from './useLabelStore'

function TrackEditor({
  info,
  types,
  positions,
  eyes,
  canTrack,
}: {
  info: TrackInfo
  types: LabelType[]
  positions: number[]
  eyes: EyeFlag[]
  canTrack: boolean
}) {
  const updateTrack = useLabelStore((s) => s.updateTrack)
  const deleteBox = useLabelStore((s) => s.deleteBox)
  const deleteTrack = useLabelStore((s) => s.deleteTrack)
  const trackObject = useLabelStore((s) => s.trackObject)
  const seek = useWorkspaceStore((s) => s.seek)
  const frame = useWorkspaceStore((s) => s.frames[s.index])
  const here = useLabelStore((s) =>
    frame ? s.boxes[idKey(frame.id)]?.[idKey(info.track.id)] : undefined,
  )
  const tracking = useLabelStore((s) => !!s.tracking[idKey(info.track.id)])
  const { track, type } = info

  return (
    <div className="space-y-3 border-t border-zinc-950/5 px-3 pt-3 pb-3 dark:border-white/5">
      <label className="block">
        <span className="text-xs/6 text-zinc-500 dark:text-zinc-400">Type</span>
        <Select
          value={String(track.labelTypeId)}
          onChange={(e) => void updateTrack(track.id, { labelTypeId: BigInt(e.target.value) })}
        >
          {types.map((t) => (
            <option key={String(t.id)} value={String(t.id)}>
              {t.name}
            </option>
          ))}
        </Select>
      </label>
      {type?.attributes.map((a) => (
        <label key={a.name} className="block">
          <span className="text-xs/6 text-zinc-500 dark:text-zinc-400">{a.name}</span>
          <Select
            value={track.attributes[a.name] ?? ''}
            onChange={(e) => {
              const next = { ...track.attributes }
              if (e.target.value) next[a.name] = e.target.value
              else delete next[a.name]
              void updateTrack(track.id, { attributes: next })
            }}
          >
            <option value="">Not set</option>
            {a.options.map((o) => (
              <option key={o} value={o}>
                {o}
              </option>
            ))}
          </Select>
        </label>
      ))}
      <div className="flex items-center gap-1 pt-1">
        <Button plain title="First box" onClick={() => positions.length && seek(positions[0])}>
          <ChevronDoubleLeftIcon data-slot="icon" />
        </Button>
        <Button
          plain
          title="Last box"
          onClick={() => positions.length && seek(positions[positions.length - 1])}
        >
          <ChevronDoubleRightIcon data-slot="icon" />
        </Button>
        <div className="flex-1" />
        {canTrack && (
          <Button
            plain
            title="Track from this frame (R)"
            disabled={!here?.box || !frame || tracking}
            onClick={() =>
              frame && here?.box && void trackObject(frame.id, { box: here.box }, track.id)
            }
          >
            <ArrowPathIcon data-slot="icon" />
          </Button>
        )}
      </div>
      {eyes.length > 0 && <EyesDisagree eyes={eyes} />}
      <div className="flex items-center justify-end gap-1">
        <Button
          plain
          title="Delete box (Delete)"
          disabled={!here || !frame}
          onClick={() => frame && void deleteBox(track.id, frame.id)}
        >
          <XMarkIcon data-slot="icon" />
          Delete box
        </Button>
        <Button
          plain
          title="Delete track (Shift+Delete)"
          onClick={() => void deleteTrack(track.id)}
        >
          <TrashIcon data-slot="icon" />
          Delete track
        </Button>
      </div>
    </div>
  )
}

// The frames where tracking in a stereo video's right eye disagrees with the
// track's proposals, for a reviewer to step through.
function EyesDisagree({ eyes }: { eyes: EyeFlag[] }) {
  const seek = useWorkspaceStore((s) => s.seek)
  const index = useWorkspaceStore((s) => s.index)
  const width = useWorkspaceStore((s) => s.imageSize.width)
  return (
    <div>
      <div className="text-xs/6 text-zinc-500 dark:text-zinc-400">
        Right eye disagrees on {plural(eyes.length, 'frame')}
      </div>
      <ul className="max-h-40 overflow-y-auto">
        {eyes.map(({ position, annotation }) => {
          const masks = annotation.eyes?.masks
          const keypoints = annotation.eyes?.keypoints
          const why = [
            masks !== undefined && `masks ${Math.round(masks * 100)}% overlap`,
            keypoints !== undefined &&
              (width
                ? `keypoints ${Math.round(keypoints * width)} px apart`
                : `keypoints ${(keypoints * 100).toFixed(1)}% of the width apart`),
          ]
            .filter(Boolean)
            .join(', ')
          return (
            <li key={position}>
              <button
                type="button"
                onClick={() => seek(position)}
                className={clsx(
                  'flex w-full items-baseline gap-2 rounded px-1 py-0.5 text-left text-xs/5 hover:bg-zinc-950/5 dark:hover:bg-white/5',
                  position === index && 'bg-rose-500/10',
                )}
              >
                <span className="shrink-0 font-medium whitespace-nowrap text-rose-600 tabular-nums dark:text-rose-400">
                  Frame {position + 1}
                </span>
                <span className="text-zinc-500 dark:text-zinc-400">{why}</span>
              </button>
            </li>
          )
        })}
      </ul>
    </div>
  )
}

const noEyes = new Map<string, EyeFlag[]>()

export function TrackPanel({
  tracks,
  types,
  unconfirmed,
  eyes = noEyes,
  canTrack = true,
  top,
}: {
  tracks: Map<string, TrackInfo>
  types: LabelType[]
  unconfirmed: Set<string>
  eyes?: Map<string, EyeFlag[]>
  canTrack?: boolean
  top?: ReactNode
}) {
  const frames = useWorkspaceStore((s) => s.frames)
  const index = useWorkspaceStore((s) => s.index)
  const boxes = useLabelStore((s) => s.boxes)
  const selectedTrackId = useLabelStore((s) => s.selectedTrackId)
  const select = useLabelStore((s) => s.select)
  const tracking = useLabelStore((s) => s.tracking)

  // Frame positions (within the clip) that each track has a box on.
  const positions = useMemo(() => {
    const out = new Map<string, number[]>()
    frames.forEach((f, i) => {
      for (const t of Object.keys(boxes[idKey(f.id)] ?? {})) {
        const list = out.get(t)
        if (list) list.push(i)
        else out.set(t, [i])
      }
    })
    return out
  }, [boxes, frames])

  const current = frames[index]
  const here = boxes[current ? idKey(current.id) : ''] ?? {}
  const list = [...tracks.values()]

  return (
    <aside className="flex w-72 shrink-0 flex-col border-l border-zinc-950/10 bg-white dark:border-white/10 dark:bg-zinc-900">
      {top}
      <div className="flex items-baseline justify-between px-3 pt-3 pb-2">
        <h2 className="text-xs/6 font-medium text-zinc-500 dark:text-zinc-400">Tracks in clip</h2>
        <span className="text-xs text-zinc-500 tabular-nums">{list.length}</span>
      </div>
      <ul className="flex-1 overflow-y-auto pb-3">
        {list.map((info) => {
          const k = idKey(info.track.id)
          const selected = info.track.id === selectedTrackId
          const missing = missingAttributes(info.type, info.track.attributes)
          const count = positions.get(k)?.length ?? 0
          return (
            <li key={k} className={clsx(selected && 'bg-zinc-950/[2.5%] dark:bg-white/5')}>
              <button
                type="button"
                onClick={() => select(selected ? null : info.track.id)}
                className="flex w-full items-center gap-2.5 px-3 py-2 text-left text-sm/5 hover:bg-zinc-950/5 dark:hover:bg-white/5"
              >
                <span
                  className="size-2.5 shrink-0 rounded-sm"
                  style={{ backgroundColor: info.type?.color ?? '#a1a1aa' }}
                />
                <span className="min-w-0 flex-1 truncate">
                  <span className="font-mono text-[13px] text-zinc-950 dark:text-zinc-100">
                    {info.type?.name ?? 'unknown'}
                  </span>
                  <span className="text-zinc-500"> #{info.number}</span>
                </span>
                {tracking[k] && (
                  <ArrowPathIcon
                    className="size-4 shrink-0 animate-spin text-sky-500"
                    aria-label="Tracking"
                  />
                )}
                {unconfirmed.has(k) && !tracking[k] && (
                  <FlagIcon
                    className="size-4 shrink-0 text-rose-500"
                    aria-label="Last box not confirmed"
                  />
                )}
                {(eyes.get(k)?.length ?? 0) > 0 && (
                  <EyeIcon
                    className="size-4 shrink-0 text-rose-500"
                    aria-label={`Right eye disagrees on ${plural(eyes.get(k)?.length ?? 0, 'frame')}`}
                  />
                )}
                {missing.length > 0 && (
                  <ExclamationTriangleIcon
                    className="size-4 shrink-0 text-amber-400"
                    aria-label={`Missing ${missing.join(', ')}`}
                  />
                )}
                <span
                  className="text-xs text-zinc-500 tabular-nums"
                  title={plural(count, 'box', 'boxes')}
                >
                  {count}
                </span>
                <span
                  className={clsx(
                    'size-1.5 shrink-0 rounded-full',
                    here[k] ? 'bg-sky-500 dark:bg-sky-400' : 'bg-transparent',
                  )}
                  title={here[k] ? 'Has a box on this frame' : undefined}
                />
              </button>
              {selected && (
                <TrackEditor
                  info={info}
                  types={types}
                  positions={positions.get(k) ?? []}
                  eyes={eyes.get(k) ?? []}
                  canTrack={canTrack}
                />
              )}
            </li>
          )
        })}
        {list.length === 0 && canTrack && (
          <li className="px-3 py-4 text-sm/6 text-zinc-500 dark:text-zinc-400">
            Pick a type and drag on the frame to draw a box, or Shift+click an object to track it
            through the clip. Each object becomes a track you carry across frames.
          </li>
        )}
      </ul>
    </aside>
  )
}
