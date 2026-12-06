import { useQuery } from '@connectrpc/connect-query'
import { ClipService } from '@/gen/krill/v1/clip_pb'

const POLL_MS = 5000

// Opening a clip has the GPU worker embed it if it isn't already. Asking again
// is harmless, so the same call follows the job until it finishes. Embedding
// only speeds tracking up, so a failure is left unreported.
export function useEmbedClip(clipId: bigint | undefined): boolean {
  const { data } = useQuery(
    ClipService.method.embedClip,
    { id: clipId },
    {
      enabled: clipId !== undefined,
      retry: false,
      refetchOnWindowFocus: false,
      refetchInterval: (q) => (q.state.data?.embedding ? POLL_MS : false),
    },
  )
  return data?.embedding ?? false
}
