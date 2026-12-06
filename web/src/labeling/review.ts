import { AnnotationSource, AnnotationStatus, type Annotation } from '@/gen/krill/v1/annotation_pb'
import type { Frame } from '@/gen/krill/v1/clip_pb'
import { idKey } from './useLabelStore'

export interface TrackReview {
  // frame id -> ids of tracks whose proposal on that frame the server flagged as drifted
  drift: Map<string, Set<string>>
  // Tracked objects whose last box is still a proposal. Exports skip them.
  unconfirmed: Set<string>
  // track id -> proposals on which tracking in a stereo video's right eye
  // disagrees with the box, in frame order
  eyes: Map<string, EyeFlag[]>
}

export interface EyeFlag {
  // Position of the frame in the clip
  position: number
  annotation: Annotation
}

export function reviewTracks(
  frames: Frame[],
  boxes: Record<string, Record<string, Annotation>>,
): TrackReview {
  const drift = new Map<string, Set<string>>()
  const last = new Map<string, Annotation>()
  const eyes = new Map<string, EyeFlag[]>()
  for (const [position, f] of frames.entries()) {
    const frameKey = idKey(f.id)
    for (const [trackKey, a] of Object.entries(boxes[frameKey] ?? {})) {
      if (a.eyesDisagree && a.status === AnnotationStatus.PROPOSED) {
        eyes.set(trackKey, [...(eyes.get(trackKey) ?? []), { position, annotation: a }])
      }
      // Accepting or editing a box verifies it locally without clearing the server's flag.
      if (a.drift && a.status === AnnotationStatus.PROPOSED) {
        const set = drift.get(frameKey) ?? new Set()
        drift.set(frameKey, set.add(trackKey))
      }
      last.set(trackKey, a)
    }
  }
  const unconfirmed = new Set<string>()
  for (const [trackKey, a] of last) {
    // Pre-labels are found on each frame on their own, so they can't drift.
    if (a.status === AnnotationStatus.PROPOSED && a.source === AnnotationSource.SAM)
      unconfirmed.add(trackKey)
  }
  return { drift, unconfirmed, eyes }
}
