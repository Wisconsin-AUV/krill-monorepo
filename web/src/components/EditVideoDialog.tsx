import { useMutation } from '@connectrpc/connect-query'
import { useState } from 'react'
import { Button } from '@/components/ui/Button'
import { FormError } from '@/components/ui/Callout'
import { Dialog, DialogActions, DialogBody, DialogTitle } from '@/components/ui/Dialog'
import { Description, Field, FieldGroup, Label } from '@/components/ui/Fieldset'
import { Input } from '@/components/ui/Input'
import { Select } from '@/components/ui/Select'
import { Textarea } from '@/components/ui/Textarea'
import { VideoService, type SplitAssignment, type Video } from '@/gen/krill/v1/video_pb'
import { invalidateService } from '@/lib/queryClient'
import { splitOptions } from '@/lib/video'

function EditVideoForm({ video, onClose }: { video: Video; onClose: () => void }) {
  const [name, setName] = useState(video.name)
  const [notes, setNotes] = useState(video.notes)
  const [split, setSplit] = useState(video.split)
  // Degrees as typed; empty for unknown.
  const [fov, setFov] = useState(video.fieldOfView ? String(video.fieldOfView) : '')
  const update = useMutation(VideoService.method.updateVideo, {
    onSuccess: async () => {
      await invalidateService(VideoService)
      onClose()
    },
  })

  return (
    <form
      onSubmit={(e) => {
        e.preventDefault()
        update.mutate({ id: video.id, name, notes, split, fieldOfView: Number(fov) || 0 })
      }}
    >
      <DialogTitle>Edit video</DialogTitle>
      <DialogBody>
        <FieldGroup>
          <Field>
            <Label>Name</Label>
            <Input
              value={name}
              onChange={(e) => setName(e.target.value)}
              required
              maxLength={200}
            />
          </Field>
          <Field>
            <Label>Notes</Label>
            <Description>Where and how it was shot: pool, depth, lighting, turbidity.</Description>
            <Textarea value={notes} onChange={(e) => setNotes(e.target.value)} rows={3} />
          </Field>
          <Field>
            <Label>Dataset split</Label>
            <Description>{splitOptions.find((o) => o.value === split)?.description}</Description>
            <Select
              value={split}
              onChange={(e) => setSplit(Number(e.target.value) as SplitAssignment)}
            >
              {splitOptions.map((o) => (
                <option key={o.value} value={o.value}>
                  {o.label}
                </option>
              ))}
            </Select>
          </Field>
          <Field>
            <Label>Field of view (°)</Label>
            <Description>
              Horizontal, as the camera sees underwater. With label types&rsquo; sizes it tells how
              far away boxes are, for the water underwater augmentation adds. Leave it empty to use
              a ZED camera&rsquo;s calibration, or when unknown.
            </Description>
            <Input
              type="number"
              min={1}
              max={179}
              step="any"
              value={fov}
              onChange={(e) => setFov(e.target.value)}
              className="max-w-40"
            />
          </Field>
          <FormError error={update.error} />
        </FieldGroup>
      </DialogBody>
      <DialogActions>
        <Button plain onClick={onClose}>
          Cancel
        </Button>
        <Button type="submit" color="sky" disabled={update.isPending || !name.trim()}>
          Save
        </Button>
      </DialogActions>
    </form>
  )
}

export function EditVideoDialog({
  video,
  open,
  onClose,
}: {
  video: Video
  open: boolean
  onClose: () => void
}) {
  return (
    <Dialog open={open} onClose={onClose}>
      {open && <EditVideoForm video={video} onClose={onClose} />}
    </Dialog>
  )
}
