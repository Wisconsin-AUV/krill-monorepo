import { useQuery } from '@connectrpc/connect-query'
import { useEffect, useMemo, useState } from 'react'
import { DepthService, type FrameDepth } from '@/gen/krill/v1/depth_pb'
import { loadDepth, type DepthMap } from './depth'
import { useWorkspaceStore } from './useWorkspaceStore'

const POLL_MS = 10_000
const PRELOAD_AHEAD = 2

export interface Depth {
  // The video has depth, or will once it's computed.
  available: boolean
  // The depth of the frame on the canvas, once loaded.
  map?: DepthMap
  // Why there's no map, or why to doubt it.
  note?: string
}

// The stored depth of the workspace's frames. Maps are only fetched while
// enabled, but asking whether the video has depth queues computing it.
export function useDepth(videoId: bigint | undefined, enabled: boolean): Depth {
  const frames = useWorkspaceStore((s) => s.frames)
  const index = useWorkspaceStore((s) => s.index)
  const drawnFrameId = useWorkspaceStore((s) => s.drawnFrameId)
  const frameIndexes = useMemo(() => frames.map((f) => f.index), [frames])
  const { data, error } = useQuery(
    DepthService.method.getDepth,
    { videoId, frameIndexes },
    {
      enabled: videoId !== undefined && frameIndexes.length > 0,
      staleTime: 30 * 60_000,
      refetchInterval: (q) => (q.state.data?.computing ? POLL_MS : false),
    },
  )

  const geometry = data?.ready ? data.geometry : undefined
  const scale = geometry?.scale
  const version = geometry?.profileVersion
  const byIndex = useMemo(
    () => new Map((data?.frames ?? []).map((f) => [f.index, f])),
    [data?.frames],
  )
  const drawn = frames.find((f) => f.id === drawnFrameId)
  const current = enabled && drawn ? byIndex.get(drawn.index) : undefined
  const currentKey = current && `${videoId}:${version}:${current.index}`

  const [loaded, setLoaded] = useState<{ key: string; map?: DepthMap }>()
  useEffect(() => {
    if (!current || !currentKey || scale === undefined) return
    let live = true
    loadDepth(currentKey, current.depthUrl, current.maskUrl, scale).then(
      (map) => live && setLoaded({ key: currentKey, map }),
      (err: unknown) => {
        console.warn(`Could not load depth for frame ${current.index}`, err)
        if (live) setLoaded({ key: currentKey })
      },
    )
    return () => {
      live = false
    }
  }, [current, currentKey, scale])

  useEffect(() => {
    if (!enabled || scale === undefined) return
    for (let i = index + 1; i <= index + PRELOAD_AHEAD && i < frames.length; i++) {
      const f: FrameDepth | undefined = byIndex.get(frames[i].index)
      if (f)
        loadDepth(`${videoId}:${version}:${f.index}`, f.depthUrl, f.maskUrl, scale).catch(
          () => undefined,
        )
    }
  }, [enabled, videoId, version, scale, byIndex, frames, index])

  if (error || !data || data.unavailable) return { available: false }
  const done = loaded !== undefined && loaded.key === currentKey
  let note: string | undefined
  if (!data.ready) note = 'Depth is being computed'
  else if (done && !loaded.map) note = 'Depth didn’t load for this frame'
  else if (data.stale)
    note = `Depth is from camera profile v${version}, being recomputed for v${geometry?.currentProfileVersion}`
  return { available: true, map: done ? loaded.map : undefined, note }
}
