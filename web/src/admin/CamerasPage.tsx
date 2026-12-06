import { timestampDate } from '@bufbuild/protobuf/wkt'
import { useMutation, useQuery } from '@connectrpc/connect-query'
import { CameraIcon, DocumentArrowUpIcon, PlusIcon } from '@heroicons/react/20/solid'
import { useRef, useState } from 'react'
import { EmptyState } from '@/components/EmptyState'
import { Badge } from '@/components/ui/Badge'
import { Button } from '@/components/ui/Button'
import { FormError, QueryError } from '@/components/ui/Callout'
import { Dialog, DialogActions, DialogBody, DialogTitle } from '@/components/ui/Dialog'
import { Description, Field, FieldGroup, Label } from '@/components/ui/Fieldset'
import { Heading } from '@/components/ui/Heading'
import { Input } from '@/components/ui/Input'
import LoadingSpinner from '@/components/ui/LoadingSpinner'
import PageContentBlock from '@/components/ui/PageContentBlock'
import { Switch } from '@/components/ui/Switch'
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from '@/components/ui/Table'
import { Text } from '@/components/ui/Text'
import {
  CameraService,
  type CameraOutput,
  type CameraProfile,
  type CameraProfileSettings,
} from '@/gen/krill/v1/camera_pb'
import { formatRelative, plural } from '@/lib/format'
import { invalidateService } from '@/lib/queryClient'

const defaultIndex = '1.333'
const maxConfBytes = 64 << 10
const maxMaskBytes = 1 << 20

function correction(s: CameraProfileSettings | undefined, housingMask: Uint8Array) {
  const parts = [s?.rectify ? 'Rectified' : 'Not rectified']
  if (s?.snell) {
    parts.push(`Snell n ${s.snell.refractiveIndex}`)
    if (s.snell.focalLength) parts.push(`water f ${s.snell.focalLength} px`)
    if (s.snell.centerX !== undefined) parts.push(`center ${s.snell.centerX}, ${s.snell.centerY}`)
  } else {
    parts.push('in air')
  }
  if (housingMask.length > 0) parts.push('housing mask')
  return parts.join(' · ')
}

function Output({ o }: { o: CameraOutput }) {
  if (o.error) {
    return (
      <span className="text-red-600 dark:text-red-500">
        {o.resolution}: {o.error}
      </span>
    )
  }
  return (
    <span className="tabular-nums">
      <span className="font-medium text-zinc-950 dark:text-white">{o.resolution}</span> f{' '}
      {o.focalLength.toFixed(1)} px · center {o.centerX.toFixed(1)}, {o.centerY.toFixed(1)} ·{' '}
      {o.horizontalFovDeg.toFixed(0)}°×{o.verticalFovDeg.toFixed(0)}° · baseline{' '}
      {(o.baselineM * 1000).toFixed(1)} mm
    </span>
  )
}

// A blank number field leaves the setting unset.
function number(text: string): number | undefined {
  const t = text.trim()
  return t === '' ? undefined : Number(t)
}

function ProfileDialog({
  open,
  profile,
  onClose,
}: {
  open: boolean
  profile: CameraProfile | null
  onClose: () => void
}) {
  const snell = profile?.settings?.snell
  const [serial, setSerial] = useState(profile?.serial ?? '')
  const [file, setFile] = useState<{ name: string; text: string } | null>(null)
  const [fileError, setFileError] = useState('')
  const [rectify, setRectify] = useState(profile ? (profile.settings?.rectify ?? false) : true)
  const [useSnell, setUseSnell] = useState(profile ? snell !== undefined : true)
  const [index, setIndex] = useState(snell ? String(snell.refractiveIndex) : defaultIndex)
  const [focal, setFocal] = useState(snell?.focalLength ? String(snell.focalLength) : '')
  const [centerX, setCenterX] = useState(snell?.centerX !== undefined ? String(snell.centerX) : '')
  const [centerY, setCenterY] = useState(snell?.centerY !== undefined ? String(snell.centerY) : '')
  const input = useRef<HTMLInputElement>(null)
  const [mask, setMask] = useState<{ name: string; bytes: Uint8Array } | null>(null)
  const [removeMask, setRemoveMask] = useState(false)
  const [maskError, setMaskError] = useState('')
  const maskInput = useRef<HTMLInputElement>(null)
  const hasMask = mask !== null || (!removeMask && (profile?.housingMask.length ?? 0) > 0)
  const save = useMutation(CameraService.method.saveCameraProfile, {
    onSuccess: async () => {
      await invalidateService(CameraService)
      onClose()
    },
  })

  async function pick(f: File | undefined) {
    if (!f) return
    if (f.size > maxConfBytes) {
      setFileError('The calibration file must be at most 64 KB')
      return
    }
    setFileError('')
    setFile({ name: f.name, text: await f.text() })
  }

  async function pickMask(f: File | undefined) {
    if (!f) return
    if (f.size > maxMaskBytes) {
      setMaskError('The housing mask must be at most 1 MB')
      return
    }
    setMaskError('')
    setRemoveMask(false)
    setMask({ name: f.name, bytes: new Uint8Array(await f.arrayBuffer()) })
  }

  function submit() {
    save.mutate({
      housingMask: mask?.bytes ?? new Uint8Array(),
      removeHousingMask: removeMask && mask === null,
      serial: serial.trim(),
      conf: file?.text ?? '',
      confFilename: file?.name ?? '',
      baseVersion: profile?.version ?? 0,
      settings: {
        rectify,
        snell: useSnell
          ? {
              refractiveIndex: number(index) ?? Number(defaultIndex),
              focalLength: number(focal) ?? 0,
              centerX: number(centerX),
              centerY: number(centerY),
            }
          : undefined,
      },
    })
  }

  return (
    <Dialog open={open} onClose={onClose} size="xl">
      <form
        onSubmit={(e) => {
          e.preventDefault()
          submit()
        }}
      >
        <DialogTitle>{profile ? `Edit camera ${profile.serial}` : 'Add camera'}</DialogTitle>
        <DialogBody>
          <FieldGroup>
            <Field disabled={profile !== null}>
              <Label>Serial</Label>
              <Description>The number after SN in the SVO2's camera topics.</Description>
              <Input
                value={serial}
                maxLength={64}
                placeholder="59343135"
                className="font-mono"
                autoComplete="off"
                onChange={(e) => setSerial(e.target.value)}
              />
            </Field>
            <Field>
              <Label>Factory calibration</Label>
              <Description>
                The SN<i>serial</i>.conf file Stereolabs serves for the camera at
                calib.stereolabs.com.
              </Description>
              <div data-slot="control" className="flex items-center gap-3">
                <Button outline onClick={() => input.current?.click()}>
                  <DocumentArrowUpIcon data-slot="icon" />
                  {profile || file ? 'Replace file' : 'Choose file'}
                </Button>
                <span className="min-w-0 truncate text-sm/6 text-zinc-500 dark:text-zinc-400">
                  {file?.name ?? profile?.confFilename ?? 'No file chosen'}
                </span>
                <input
                  ref={input}
                  type="file"
                  accept=".conf,text/plain"
                  hidden
                  onChange={(e) => {
                    void pick(e.target.files?.[0])
                    e.target.value = ''
                  }}
                />
              </div>
              {fileError && <Text className="mt-2 text-red-600!">{fileError}</Text>}
            </Field>
            <Field>
              <div className="flex items-center justify-between gap-4">
                <Label>Rectify the pair</Label>
                <Switch checked={rectify} onChange={setRectify} />
              </div>
              <Description>
                Turns both eyes so a point sits on the same row in each, with one focal length and
                center. Stereo depth and matching along rows need it.
              </Description>
            </Field>
            <Field>
              <div className="flex items-center justify-between gap-4">
                <Label>Snell correction</Label>
                <Switch checked={useSnell} onChange={setUseSnell} />
              </div>
              <Description>
                Bends each eye's rays at the flat window into water, which straightens pool edges
                the factory calibration bends. Off leaves frames as the camera sees them in air.
              </Description>
            </Field>
            {useSnell && (
              <div className="grid grid-cols-2 gap-4">
                <Field>
                  <Label>Water index</Label>
                  <Input
                    type="number"
                    step="any"
                    value={index}
                    onChange={(e) => setIndex(e.target.value)}
                  />
                </Field>
                <Field>
                  <Label>Water focal length</Label>
                  <Input
                    type="number"
                    step="any"
                    value={focal}
                    placeholder="Automatic"
                    onChange={(e) => setFocal(e.target.value)}
                  />
                </Field>
                <Field>
                  <Label>Center x</Label>
                  <Input
                    type="number"
                    step="any"
                    value={centerX}
                    placeholder="Frame center"
                    onChange={(e) => setCenterX(e.target.value)}
                  />
                </Field>
                <Field>
                  <Label>Center y</Label>
                  <Input
                    type="number"
                    step="any"
                    value={centerY}
                    placeholder="Frame center"
                    onChange={(e) => setCenterY(e.target.value)}
                  />
                </Field>
              </div>
            )}
            {useSnell && (
              <Text>
                Focal length and center are in pixels of the recording's frames. Automatic picks the
                longest view the raw frame covers without empty edges.
              </Text>
            )}
            <Field>
              <Label>Housing mask</Label>
              <Description>
                A PNG the size of a raw side-by-side frame, left eye then right as the camera
                records them, that is white wherever the housing covers the view. Depth there is
                marked invalid. Leave it out if the housing never shows.
              </Description>
              <div data-slot="control" className="flex items-center gap-3">
                <Button outline onClick={() => maskInput.current?.click()}>
                  <DocumentArrowUpIcon data-slot="icon" />
                  {hasMask ? 'Replace mask' : 'Choose mask'}
                </Button>
                {hasMask && (
                  <Button
                    plain
                    onClick={() => {
                      setMask(null)
                      setRemoveMask(true)
                    }}
                  >
                    Remove
                  </Button>
                )}
                <span className="min-w-0 truncate text-sm/6 text-zinc-500 dark:text-zinc-400">
                  {mask?.name ?? (hasMask ? 'Current mask' : 'No mask')}
                </span>
                <input
                  ref={maskInput}
                  type="file"
                  accept="image/png"
                  hidden
                  onChange={(e) => {
                    void pickMask(e.target.files?.[0])
                    e.target.value = ''
                  }}
                />
              </div>
              {maskError && <Text className="mt-2 text-red-600!">{maskError}</Text>}
            </Field>
          </FieldGroup>
          {profile && profile.videoCount > 0 && (
            <Text className="mt-6">
              Saving adds version {profile.version + 1}. The {plural(profile.videoCount, 'video')}{' '}
              already imported{' '}
              {profile.videoCount === 1 ? 'keeps the version it was' : 'keep the version they were'}{' '}
              corrected with.
            </Text>
          )}
          <FormError error={save.error} className="mt-6" />
        </DialogBody>
        <DialogActions>
          <Button plain onClick={onClose}>
            Cancel
          </Button>
          <Button
            type="submit"
            color="sky"
            disabled={save.isPending || !serial.trim() || (!profile && !file)}
          >
            {profile ? 'Save version' : 'Add camera'}
          </Button>
        </DialogActions>
      </form>
    </Dialog>
  )
}

export function CamerasPage() {
  const { data, isPending, error } = useQuery(CameraService.method.listCameraProfiles, {})
  const [editing, setEditing] = useState<CameraProfile | null>(null)
  const [adding, setAdding] = useState(false)
  // Remounting the dialog per profile resets its form.
  const [dialogKey, setDialogKey] = useState(0)
  const profiles = data?.profiles ?? []

  function open(p: CameraProfile | null) {
    setDialogKey((k) => k + 1)
    setEditing(p)
    setAdding(p === null)
  }

  return (
    <PageContentBlock title="Cameras · Admin · Krill">
      <div className="flex flex-wrap items-end justify-between gap-4">
        <Heading>Cameras</Heading>
        <Button color="sky" onClick={() => open(null)}>
          <PlusIcon data-slot="icon" />
          Add camera
        </Button>
      </div>
      <Text className="mt-2 max-w-3xl">
        Frames from a ZED SVO2 recording are corrected with its camera's profile when it's imported,
        to match what the robot sees. A recording from a camera with no profile fails to import.
      </Text>

      {isPending ? (
        <div className="flex justify-center py-16">
          <LoadingSpinner />
        </div>
      ) : error ? (
        <QueryError title="Could not load cameras" error={error} className="mt-8" />
      ) : profiles.length === 0 ? (
        <div className="mt-8">
          <EmptyState
            icon={CameraIcon}
            title="No cameras"
            description="Add one before importing its SVO2 recordings."
          />
        </div>
      ) : (
        <Table className="mt-8 [--gutter:--spacing(6)] lg:[--gutter:--spacing(10)]">
          <TableHead>
            <TableRow>
              <TableHeader>Serial</TableHeader>
              <TableHeader>Correction</TableHeader>
              <TableHeader>Corrected frames</TableHeader>
              <TableHeader>Videos</TableHeader>
              <TableHeader>Saved</TableHeader>
              <TableHeader className="relative w-0">
                <span className="sr-only">Actions</span>
              </TableHeader>
            </TableRow>
          </TableHead>
          <TableBody>
            {profiles.map((p) => (
              <TableRow key={p.serial}>
                <TableCell>
                  <span className="font-mono font-medium text-zinc-950 dark:text-white">
                    {p.serial}
                  </span>
                  <Badge className="ml-2">v{p.version}</Badge>
                  <div className="text-xs/5 text-zinc-500 dark:text-zinc-400">{p.confFilename}</div>
                </TableCell>
                <TableCell className="text-zinc-500 dark:text-zinc-400">
                  {correction(p.settings, p.housingMask)}
                </TableCell>
                <TableCell className="text-zinc-500 dark:text-zinc-400">
                  <ul>
                    {p.outputs.map((o) => (
                      <li key={o.resolution}>
                        <Output o={o} />
                      </li>
                    ))}
                  </ul>
                </TableCell>
                <TableCell className="tabular-nums">{p.videoCount}</TableCell>
                <TableCell className="text-zinc-500 dark:text-zinc-400">
                  {p.updatedAt && formatRelative(timestampDate(p.updatedAt))}
                  {p.updatedBy && <div className="text-xs/5">by {p.updatedBy}</div>}
                </TableCell>
                <TableCell>
                  <Button plain onClick={() => open(p)}>
                    Edit
                  </Button>
                </TableCell>
              </TableRow>
            ))}
          </TableBody>
        </Table>
      )}

      <ProfileDialog
        key={dialogKey}
        open={adding || editing !== null}
        profile={editing}
        onClose={() => {
          setAdding(false)
          setEditing(null)
        }}
      />
    </PageContentBlock>
  )
}
