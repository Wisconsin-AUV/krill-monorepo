import type Konva from 'konva'
import { Fragment, useEffect, useMemo, useRef, useState } from 'react'
import { Group, Label, Rect, Tag, Text, Transformer } from 'react-konva'
import {
  AnnotationSource,
  AnnotationStatus,
  KeypointVisibility,
  type Annotation,
  type Track,
} from '@/gen/krill/v1/annotation_pb'
import type { LabelType } from '@/gen/krill/v1/label_pb'
import { hasKeypoints, setKeypoint } from '@/lib/keypoints'
import { missingAttributes, withAlpha } from '@/lib/labels'
import { bounds, fromTopLeft, isRotated, konvaBox, toCorners } from '@/lib/obb'
import { formatMetres } from '@/workspace/depth'
import type { Size } from '@/workspace/useWorkspaceStore'
import { moveKeypoint } from './keypointEdit'
import { KeypointMarks } from './KeypointMarks'
import { ReferenceOverlay } from './ReferenceOverlay'
import { idKey, useLabelStore, type BoxRect, type BoxShape } from './useLabelStore'

const sourceNames: Partial<Record<AnnotationSource, string>> = {
  [AnnotationSource.SAM]: 'SAM',
  [AnnotationSource.YOLO]: 'YOLO',
  [AnnotationSource.CV]: 'CV',
}

function proposalSource(a: Annotation) {
  const name = sourceNames[a.source] ?? 'proposed'
  return a.confidence === undefined ? name : `${name} ${Math.round(a.confidence * 100)}%`
}

const MIN_SIDE_PX = 3
const FALLBACK_COLOR = '#a1a1aa'
const DRIFT_COLOR = '#f43f5e'

function toPixels(box: BoxRect, size: Size) {
  return {
    x: box.x * size.width,
    y: box.y * size.height,
    width: box.width * size.width,
    height: box.height * size.height,
  }
}

function toNormalized(node: Konva.Node, size: Size): BoxRect {
  const w = Math.max(node.width() * node.scaleX(), 1)
  const h = Math.max(node.height() * node.scaleY(), 1)
  return {
    x: node.x() / size.width,
    y: node.y() / size.height,
    width: w / size.width,
    height: h / size.height,
  }
}

// A box that already has corners keeps them when turned back to level, so it
// isn't counted as unrotated and refit.
function toOriented(node: Konva.Node, hadCorners: boolean, size: Size): BoxShape {
  const r = fromTopLeft({
    x: node.x(),
    y: node.y(),
    width: Math.max(node.width() * node.scaleX(), 1),
    height: Math.max(node.height() * node.scaleY(), 1),
    rotation: node.rotation(),
  })
  const corners = toCorners(r, size)
  return isRotated(r) || hadCorners ? { ...bounds(corners), corners } : bounds(corners)
}

// Holding Cmd/Ctrl lets clicks pass through boxes to the stage, so a new box
// can be drawn inside an existing one without grabbing it.
function useModHeld() {
  const [held, setHeld] = useState(false)
  useEffect(() => {
    const update = (e: KeyboardEvent) => setHeld(e.metaKey || e.ctrlKey)
    const release = () => setHeld(false)
    window.addEventListener('keydown', update)
    window.addEventListener('keyup', update)
    window.addEventListener('blur', release)
    return () => {
      window.removeEventListener('keydown', update)
      window.removeEventListener('keyup', update)
      window.removeEventListener('blur', release)
    }
  }, [])
  return held
}

export interface TrackInfo {
  number: number
  track: Track
  type?: LabelType
}

export function AnnotationLayer({
  frameId,
  ghost,
  imageSize,
  scale,
  tracks,
  drifted,
  draft,
  draftColor,
  pointer,
  activeKeypoint,
  distances,
  onKeypointDrag,
  onSelectedClick,
}: {
  frameId: bigint
  ghost?: Annotation
  imageSize: Size
  scale: number
  tracks: Map<string, TrackInfo>
  drifted?: Set<string>
  draft: BoxRect | null
  draftColor: string
  pointer: { x: number; y: number } | null
  activeKeypoint: number | null
  // Each box's median depth in metres by track, undefined where none of it
  // is valid. Unset when distances aren't shown.
  distances?: Map<string, number | undefined>
  onKeypointDrag: (point: { x: number; y: number } | null) => void
  // A click, not a drag, on the box of the track that was already selected.
  onSelectedClick: (point: { x: number; y: number }, evt: MouseEvent) => void
}) {
  const byTrack = useLabelStore((s) => s.boxes[idKey(frameId)])
  const selectedTrackId = useLabelStore((s) => s.selectedTrackId)
  const hidden = useLabelStore((s) => s.hideBoxes)
  const select = useLabelStore((s) => s.select)
  const moveBox = useLabelStore((s) => s.moveBox)
  const focusKeypoint = useLabelStore((s) => s.focusKeypoint)
  const transformer = useRef<Konva.Transformer>(null)
  const selectedRect = useRef<Konva.Rect>(null)
  const drawThrough = useModHeld()
  const downOnSelected = useRef(false)

  const boxes = useMemo(() => Object.values(byTrack ?? {}), [byTrack])
  const selectedBox = boxes.find((b) => b.trackId === selectedTrackId)
  const stroke = 2 / scale

  useEffect(() => {
    const tr = transformer.current
    if (!tr) return
    tr.nodes(selectedRect.current && !hidden ? [selectedRect.current] : [])
    tr.getLayer()?.batchDraw()
  })

  useEffect(() => {
    const c = transformer.current?.getStage()?.container()
    if (drawThrough && c) c.style.cursor = ''
  }, [drawThrough])

  const selectedType = selectedBox ? tracks.get(idKey(selectedBox.trackId))?.type : undefined

  // The keypoint being dragged, shown where it is so the quad, center, and
  // reference design follow it before the drop saves it.
  const [dragging, setDragging] = useState<{
    index: number
    point: { x: number; y: number }
  } | null>(null)
  const savedKeypoints = selectedBox?.box?.keypoints ?? []
  const selectedKeypoints =
    dragging && selectedType
      ? setKeypoint(savedKeypoints, selectedType, dragging.index, {
          x: dragging.point.x / imageSize.width,
          y: dragging.point.y / imageSize.height,
          visibility: savedKeypoints[dragging.index]?.visibility ?? KeypointVisibility.VISIBLE,
        })
      : savedKeypoints

  const commit = (a: Annotation, node: Konva.Node, oriented: boolean) => {
    const keypoints = a.box?.keypoints ?? []
    if (!oriented) {
      const box = { ...toNormalized(node, imageSize), keypoints }
      node.scaleX(1)
      node.scaleY(1)
      void moveBox(a.trackId, a.frameId, box)
      return
    }
    const box = { ...toOriented(node, (a.box?.corners.length ?? 0) > 0, imageSize), keypoints }
    // The rect is redrawn from what was saved, which can match the props it
    // had before the edit and so not be reapplied.
    node.setAttrs({ ...konvaBox(box, true, imageSize), scaleX: 1, scaleY: 1 })
    void moveBox(a.trackId, a.frameId, box)
  }

  return (
    <>
      {pointer && (
        <Group listening={false}>
          <Rect x={0} y={pointer.y} width={imageSize.width} height={1 / scale} fill="#ffffff66" />
          <Rect x={pointer.x} y={0} width={1 / scale} height={imageSize.height} fill="#ffffff66" />
        </Group>
      )}

      {ghost &&
        !hidden &&
        (() => {
          const info = tracks.get(idKey(ghost.trackId))
          const color = info?.type?.color ?? FALLBACK_COLOR
          return (
            <Rect
              {...konvaBox(ghost.box!, !!info?.type?.oriented, imageSize)}
              stroke={color}
              strokeWidth={stroke}
              dash={[6 / scale, 4 / scale]}
              opacity={0.7}
              listening={false}
            />
          )
        })()}

      {!hidden &&
        boxes.map((a) => {
          const info = tracks.get(idKey(a.trackId))
          const color = info?.type?.color ?? FALLBACK_COLOR
          const selected = a.trackId === selectedTrackId
          const proposed = a.status === AnnotationStatus.PROPOSED
          const drift = proposed && !!drifted?.has(idKey(a.trackId))
          const oriented = !!info?.type?.oriented
          const p = toPixels(a.box!, imageSize)
          const missing = info
            ? missingAttributes(info.type, info.track.attributes).length > 0
            : false
          const metres = distances?.get(idKey(a.trackId))
          const distance = !distances
            ? ''
            : metres === undefined
              ? ' · no depth'
              : ` · ${formatMetres(metres)}`
          const caption = `${info?.type?.name ?? 'unknown'} #${info?.number ?? '?'}${drift ? (a.eyesDisagree ? ' (eyes disagree?)' : ' (drift?)') : proposed ? ` (${proposalSource(a)})` : ''}${missing ? ' ⚠' : ''}${distance}`
          return (
            <Fragment key={idKey(a.trackId)}>
              <Rect
                ref={selected ? selectedRect : undefined}
                {...konvaBox(a.box!, oriented, imageSize)}
                stroke={drift ? DRIFT_COLOR : color}
                strokeWidth={selected ? 3 : 2}
                dash={proposed ? [6, 4] : undefined}
                fill={withAlpha(color, selected ? 0.18 : 0.06)}
                strokeScaleEnabled={false}
                listening={!drawThrough}
                draggable
                onMouseDown={(e) => {
                  if (e.evt.button !== 0 || e.evt.altKey) return
                  e.cancelBubble = true
                  downOnSelected.current = selected
                  select(a.trackId)
                }}
                onClick={(e) => {
                  if (!selected || !downOnSelected.current || e.evt.button !== 0) return
                  const at = e.target.getParent()?.getRelativePointerPosition()
                  if (at) onSelectedClick(at, e.evt)
                }}
                onMouseEnter={(e) => {
                  const c = e.target.getStage()?.container()
                  if (c) c.style.cursor = 'move'
                }}
                onMouseLeave={(e) => {
                  const c = e.target.getStage()?.container()
                  if (c) c.style.cursor = ''
                }}
                onDragEnd={(e) => commit(a, e.target, oriented)}
                onTransformEnd={(e) => commit(a, e.target, oriented)}
              />
              <Label
                x={p.x}
                y={p.y}
                scaleX={1 / scale}
                scaleY={1 / scale}
                offsetY={20}
                listening={false}
              >
                <Tag fill={drift ? DRIFT_COLOR : color} cornerRadius={3} />
                <Text text={caption} fontSize={12} fontStyle="600" padding={4} fill="#09090b" />
              </Label>
            </Fragment>
          )
        })}

      {!hidden &&
        boxes.map((a) => {
          const type = tracks.get(idKey(a.trackId))?.type
          if (a.trackId === selectedTrackId || !hasKeypoints(type) || !a.box?.keypoints.length)
            return null
          return (
            <KeypointMarks
              key={idKey(a.trackId)}
              keypoints={a.box.keypoints}
              type={type}
              color={type.color}
              imageSize={imageSize}
              scale={scale}
              dashed={a.status === AnnotationStatus.PROPOSED}
            />
          )
        })}

      {draft && (
        <Rect
          {...toPixels(draft, imageSize)}
          stroke={draftColor}
          strokeWidth={stroke}
          fill={withAlpha(draftColor, 0.12)}
          dash={[4 / scale, 3 / scale]}
          listening={false}
        />
      )}

      <Transformer
        ref={transformer}
        rotateEnabled={!!selectedType?.oriented}
        // Keypoints often sit on the box's corners, as a crate's rim does,
        // where the resize handles would take the click.
        resizeEnabled={activeKeypoint === null}
        rotationSnaps={[0, 90, 180, 270]}
        flipEnabled={false}
        keepRatio={false}
        ignoreStroke
        anchorSize={8}
        anchorCornerRadius={2}
        borderStroke={selectedType?.color ?? FALLBACK_COLOR}
        anchorStroke="#ffffff"
        anchorFill="#18181b"
        boundBoxFunc={(oldBox, newBox) =>
          newBox.width < MIN_SIDE_PX || newBox.height < MIN_SIDE_PX ? oldBox : newBox
        }
      />

      {!hidden && selectedBox && hasKeypoints(selectedType) && (
        <>
          {selectedType.referenceUrl && (
            <ReferenceOverlay
              type={selectedType}
              keypoints={selectedKeypoints}
              imageSize={imageSize}
            />
          )}
          <KeypointMarks
            keypoints={selectedKeypoints}
            type={selectedType}
            color={selectedType.color}
            imageSize={imageSize}
            scale={scale}
            dashed={selectedBox.status === AnnotationStatus.PROPOSED}
            showIndex
            editing={{
              active: activeKeypoint,
              onPick: (index) => focusKeypoint({ trackId: selectedBox.trackId, frameId, index }),
              onDragMove: (index, p) => {
                setDragging({ index, point: p })
                onKeypointDrag(p)
              },
              onDragEnd: (index, p) => {
                setDragging(null)
                onKeypointDrag(null)
                moveKeypoint(selectedType, selectedBox.trackId, frameId, index, {
                  x: p.x / imageSize.width,
                  y: p.y / imageSize.height,
                })
              },
            }}
          />
        </>
      )}
    </>
  )
}
