import { useEffect, useId, useState } from 'react'
import { useTranslation } from 'react-i18next'
import useSWR from 'swr'
import { toast } from 'sonner'
import { AnimatePresence, motion, useReducedMotion } from 'motion/react'
import { ArrowLeft, CalendarDays, Check, Copy, Gamepad2, Info, Keyboard, Lock, MonitorCog, Network, PanelsTopLeft, Plus, RefreshCw, Settings2, Users } from 'lucide-react'
import { configureLanAdapter, getLanAdapterStatus, getLanRoomState, kickLanGuest, pingLanParticipant, rotateLanInvitation, setLanNickname, startLanRoom, stopLanRoom } from '@renderer/utils/ipc'
import { GhostButton, PageShell, PrimaryButton, Segmented, panelClass } from '@renderer/velum/ui/primitives'

const roomHistoryKey = 'velum.lanRooms'
const nicknameKey = 'velum.lanNickname'
const adminBadgeClass = 'whitespace-nowrap rounded-full border border-amber-400/30 bg-amber-400/10 px-2.5 py-1 text-xs text-amber-300'

function readRooms(): LanRoomEntry[] {
  try {
    const stored: LanRoomEntry[] = JSON.parse(localStorage.getItem(roomHistoryKey) ?? '[]')
    if (!Array.isArray(stored)) return []
    return stored.map((room) =>
      room.role === 'guest' && room.note === undefined
        ? { ...room, note: room.name, name: '' }
        : room
    )
  } catch {
    return []
  }
}

export default function LanRoom(): React.JSX.Element {
  const { t } = useTranslation()
  const label = (key: string): string => t(`velumUi.lanRoom.${key}`)
  const formId = useId()
  const reducedMotion = useReducedMotion()
  const [role, setRole] = useState<'host' | 'guest' | null>(null)
  const [value, setValue] = useState('')
  const [name, setName] = useState('')
  const [subnet, setSubnet] = useState('')
  const [slots, setSlots] = useState(4)
  const [rooms, setRooms] = useState(readRooms)
  const [pending, setPending] = useState(false)
  const [pinging, setPinging] = useState<string>()
  const [nickname, setNickname] = useState(() => localStorage.getItem(nicknameKey) ?? '')
  const [savedNickname, setSavedNickname] = useState(nickname)
  const [savingNickname, setSavingNickname] = useState(false)
  const [adapterPending, setAdapterPending] = useState(false)
  const [adapterRefreshing, setAdapterRefreshing] = useState(false)
  const [adapterCheckedAt, setAdapterCheckedAt] = useState<number>()
  const { data: adapterStatus, error: adapterError, mutate: refreshAdapter } = useSWR(
    'lanAdapterStatus', getLanAdapterStatus
  )
  const [detailOpen, setDetailOpen] = useState(true)
  const [repairRequest, setRepairRequest] = useState<{
    role: 'host' | 'guest'
    input: string
    name: string
    id?: string
    subnet?: string
    slots?: number
  }>()
  const { data: state, error, mutate } = useSWR('lanRoomState', getLanRoomState, {
    refreshInterval: 1000
  })

  const active = state && state.phase !== 'idle' && state.phase !== 'failed'
  const roomActionHint = active
    ? label(state.role === 'host' ? 'closeBeforeAnotherRoom' : 'leaveBeforeAnotherRoom')
    : undefined
  const currentRoom = active ? state.room : undefined
  const listedRooms = currentRoom
    ? [currentRoom, ...rooms.filter((room) => room.id !== currentRoom.id)]
    : rooms
  const openedRoom = state?.phase === 'waiting' || (state?.phase === 'connected' && state.participants)
    ? state.room
    : undefined
  useEffect(() => {
    if (!openedRoom) return
    const previous = readRooms()
    if (previous.some((entry) => entry.id === openedRoom.id && entry.lastUsed === openedRoom.lastUsed)) return
    const next = [openedRoom, ...previous.filter((entry) =>
      entry.id !== openedRoom.id && !(entry.role === 'guest' && openedRoom.role === 'guest' && entry.value === openedRoom.value)
    )]
    localStorage.setItem(roomHistoryKey, JSON.stringify(next))
    setRooms(next)
  }, [openedRoom])

  const start = async (
    selectedRole: 'host' | 'guest', input: string, roomName: string, id?: string, repair = false,
    requestedSubnet?: string, requestedSlots?: number
  ): Promise<void> => {
    if (pending || adapterPending) return
    setPending(true)
    setRepairRequest(undefined)
    try {
      await mutate(startLanRoom(selectedRole, input, roomName, id, repair, savedNickname, requestedSubnet, requestedSlots), { revalidate: false })
      setDetailOpen(true)
      setRole(null)
      setValue('')
      setName('')
      setSubnet('')
      setSlots(4)
    } catch (error) {
      const message = String(error)
      if (message.includes('not owned by this app profile')) {
        toast.error(label('adapterStatus.other-profile'))
      } else if (message.includes('Run VelumVPN as administrator')) {
        toast.error(label('adapterAdminRequired'))
      } else if (/VelumLAN.*(?:IPv4|TCP\/IPv4|TAP)/i.test(message)) {
        setRepairRequest({ role: selectedRole, input, name: roomName, id, subnet: requestedSubnet, slots: requestedSlots })
      } else if (message.includes('LAN subnet must be')) {
        toast.error(label('invalidSubnet'))
      } else if (message.includes('conflicts with a route on another adapter')) {
        toast.error(label(selectedRole === 'host' ? 'subnetConflictHost' : 'subnetConflictGuest'))
      } else {
        toast.error(message)
      }
    } finally {
      setPending(false)
      void refreshAdapter()
    }
  }

  const saveNickname = async (): Promise<void> => {
    const name = nickname.trim()
    if (savingNickname || name === savedNickname || pending) return
    setSavingNickname(true)
    try {
      await mutate(setLanNickname(name), { revalidate: false })
      localStorage.setItem(nicknameKey, name)
      setSavedNickname(name)
      setNickname(name)
      toast.success(label('nicknameSaved'))
    } catch (error) {
      toast.error(String(error))
    } finally {
      setSavingNickname(false)
    }
  }

  const pingParticipant = async (id: string, name: string): Promise<void> => {
    if (pinging) return
    setPinging(id)
    try {
      const delay = await pingLanParticipant(id)
      if (delay === null) toast.info(`${name} · ${label('pingNoReply')}`)
      else toast.success(`${name} · ${delay} ms`)
    } catch (error) {
      toast.error(String(error))
    } finally {
      setPinging(undefined)
    }
  }

  const manageAdapter = async (): Promise<void> => {
    if (!adapterStatus || adapterStatus === 'other-profile' || pending || adapterPending || adapterRefreshing || active) return
    setAdapterPending(true)
    try {
      await refreshAdapter(configureLanAdapter(adapterStatus !== 'missing'), { revalidate: false })
    } catch (error) {
      const message = String(error)
      toast.error(message.includes('Run VelumVPN as administrator') ? label('adapterAdminRequired') : message)
      void refreshAdapter()
    } finally {
      setAdapterPending(false)
    }
  }

  const checkAdapter = async (): Promise<void> => {
    if (pending || adapterPending || adapterRefreshing) return
    setAdapterRefreshing(true)
    try {
      await refreshAdapter(getLanAdapterStatus(), { revalidate: false })
      setAdapterCheckedAt(Date.now())
    } catch {
      toast.error(label('adapterUnavailable'))
    } finally {
      setAdapterRefreshing(false)
    }
  }

  return (
    <PageShell title={
      <span className="flex items-center gap-3">
        <span className="rounded-full bg-vl-accent/10 p-2 text-vl-accent"><Network size={20} aria-hidden="true" /></span>
        {label('title')}
      </span>
    } subtitle={label('subtitle')}>
      <div className="mx-auto flex w-full max-w-6xl flex-col gap-4">
      {repairRequest && !active && (
        <div className={`${panelClass} order-3 flex flex-wrap items-center justify-between gap-3 p-4`} role="alert">
          <p className="text-sm text-vl-danger">{label('adapterNeedsRepair')}</p>
          <GhostButton disabled={pending} onClick={() => {
            void start(repairRequest.role, repairRequest.input, repairRequest.name, repairRequest.id, true, repairRequest.subnet, repairRequest.slots)
          }}>{label('repairAdapter')}</GhostButton>
        </div>
      )}
        <div className="order-1 flex flex-wrap items-center justify-between gap-3">
          <Segmented<'lobbies' | 'room'>
            value={currentRoom && detailOpen ? 'room' : 'lobbies'}
            onChange={(tab) => setDetailOpen(tab === 'room')}
            items={[
              { key: 'lobbies', label: <span className="flex items-center gap-1.5"><Users size={14} aria-hidden="true" />{label('lobbies')}</span> },
              ...(currentRoom ? [{
                key: 'room' as const,
                label: <span className="flex items-center gap-1.5"><Gamepad2 size={14} aria-hidden="true" className="shrink-0" />{label('currentRoom')}</span>
              }] : [])
            ]}
          />
            <div className="ml-auto flex flex-wrap justify-end gap-2">
              <span className="inline-flex" title={roomActionHint}>
                <PrimaryButton type={role === 'host' ? 'submit' : 'button'} form={role === 'host' ? `${formId}-host` : undefined}
                  disabled={Boolean(active) || pending || adapterPending}
                  className={active ? 'pointer-events-none' : role === 'host' ? 'ring-2 ring-vl-accent/40 ring-offset-2 ring-offset-vl-panel' : undefined}
                  aria-description={roomActionHint}
                  aria-expanded={role === 'host'}
                  onClick={(event) => {
                    if (role === 'host') return
                    event.preventDefault()
                    setRole('host')
                  }}>
                  <Plus size={16} aria-hidden="true" />
                  <span className="grid">
                    <span className="invisible col-start-1 row-start-1" aria-hidden="true">{label('create')}</span>
                    <span className="invisible col-start-1 row-start-1" aria-hidden="true">{label('confirmCreate')}</span>
                    <span className="col-start-1 row-start-1">{label(role === 'host' ? 'confirmCreate' : 'create')}</span>
                  </span>
                </PrimaryButton>
              </span>
              <span className="inline-flex" title={roomActionHint}>
                <GhostButton type={role === 'guest' ? 'submit' : 'button'} form={role === 'guest' ? `${formId}-guest` : undefined}
                  disabled={Boolean(active) || pending || adapterPending}
                  aria-expanded={role === 'guest'}
                  className={active ? 'pointer-events-none' : role === 'guest' ? 'bg-vl-accent/15 text-vl-text ring-1 ring-vl-accent/55' : undefined}
                  aria-description={roomActionHint}
                  onClick={(event) => {
                    if (role === 'guest') return
                    event.preventDefault()
                    setRole('guest')
                  }}>
                  <Keyboard size={16} aria-hidden="true" />
                  <span className="grid">
                    <span className="invisible col-start-1 row-start-1" aria-hidden="true">{label('enter')}</span>
                    <span className="invisible col-start-1 row-start-1" aria-hidden="true">{label('join')}</span>
                    <span className="col-start-1 row-start-1">{label(role === 'guest' ? 'join' : 'enter')}</span>
                  </span>
                </GhostButton>
              </span>
            </div>
        </div>
      <section className={`${panelClass} order-2 w-full p-5`}>
        {(state?.error || error) && (
          <p role="alert" className="break-words text-sm text-vl-danger">
            {String(state?.error || error)}
          </p>
        )}
        {active ? detailOpen && (
          <motion.div
            initial={reducedMotion ? false : { opacity: 0, y: 4 }}
            animate={{ opacity: 1, y: 0 }}
            transition={{ duration: reducedMotion ? 0 : 0.18 }}
            className="grid gap-4 rounded-2xl border border-vl-line bg-vl-tile/40 p-4 min-[740px]:grid-cols-[minmax(0,1.15fr)_minmax(0,1fr)]">
            <div className="flex flex-wrap items-center justify-between gap-3 min-[740px]:col-span-2">
              <div className="flex min-w-0 flex-wrap items-center gap-3">
                <span className="rounded-xl bg-vl-accent/10 p-3 text-vl-accent"><Gamepad2 size={22} aria-hidden="true" /></span>
                <h2 className="break-all text-lg font-semibold text-vl-text">
                  {state.room?.name || label('title')}
                </h2>
                {state.role === 'host' && (
                  <span className={adminBadgeClass}>{label('roomAdmin')}</span>
                )}
              </div>
            </div>
            {state.room?.note && (
              <p className="break-words text-sm text-vl-muted min-[740px]:col-span-2">
                {label('roomNote')} · {state.room.note}
              </p>
            )}
              <section className="order-2 flex min-w-0 flex-col gap-2 border-t border-vl-line pt-4" aria-label={label('participants')}>
                <h3 className="flex items-center gap-2 text-sm font-semibold text-vl-text">
                  <Users size={17} aria-hidden="true" />{label('participants')}
                  {state.slots && <span className="font-normal text-vl-muted">{state.participants?.filter((participant) => participant.online).length ?? 0} / {state.slots}</span>}
                </h3>
                {!state.participants?.length && <p className="text-sm text-vl-muted">{label(state.phase)}</p>}
                {state.participants?.map((participant) => (
                  <div
                    key={participant.id}
                    className="grid grid-cols-[auto_minmax(0,1fr)_auto] items-center gap-x-3 gap-y-1 rounded-xl border border-vl-line bg-vl-panel/60 px-3 py-2 text-sm"
                  >
                    <span aria-hidden="true" className="row-span-2 flex size-8 items-center justify-center rounded-full bg-vl-accent/15 font-semibold text-vl-accent">
                      {Array.from(participant.name)[0]?.toLocaleUpperCase()}
                    </span>
                    <span className="truncate font-medium text-vl-text">
                      {participant.name}{participant.id === 'local' ? ` (${label('you')})` : ''}
                    </span>
                    <span className={`inline-flex items-center justify-end gap-1.5 whitespace-nowrap text-xs ${participant.online ? 'text-emerald-300' : 'text-vl-muted'}`}>
                      <span className={`size-2 rounded-full ${participant.online ? 'bg-emerald-400' : 'bg-slate-500'}`} aria-hidden="true" />
                      {label(participant.online ? 'online' : 'offline')}
                    </span>
                    <span className="font-mono text-xs text-vl-muted">
                      {participant.internalIp}
                    </span>
                    <span className="text-right text-xs text-vl-muted">
                      {participant.id === 'local'
                        ? label('localPeer')
                        : participant.online
                          ? participant.rttMs === null
                            ? state.role === 'guest' && participant.role === 'guest' ? '—' : label('measuring')
                            : `${label('ping')}: ${Math.round(participant.rttMs)} ms`
                          : '—'}
                    </span>
                    {participant.id !== 'local' && participant.online && (
                      <div className="col-start-2 col-span-2 flex justify-end">
                        <GhostButton disabled={Boolean(pinging)} onClick={() => void pingParticipant(participant.id, participant.name)}>
                          {label(pinging === participant.id ? 'pinging' : 'ping')}
                        </GhostButton>
                        {state.role === 'host' && participant.role === 'guest' && (
                          <GhostButton className="text-vl-danger" onClick={() => void kickLanGuest(participant.id).catch((error) => toast.error(String(error)))}>
                            {label('kickGuest')}
                          </GhostButton>
                        )}
                      </div>
                    )}
                  </div>
                ))}
              </section>
            {state.invitation && (
              <div className="flex w-full max-w-xl items-end min-[740px]:col-span-2">
                <div className="min-w-0 flex-1 text-sm text-vl-muted">
                  <p>{label('invitation')}</p>
                  <code className="mt-1 flex h-9 w-full items-center rounded-l-lg border border-vl-line bg-vl-panel/60 px-3 tracking-wide text-vl-text">
                    {state.invitation.slice(0, 16)} ··· {state.invitation.slice(-5)}
                  </code>
                </div>
                <GhostButton
                  aria-label={label('copy')}
                  title={label('copy')}
                  className="h-9 rounded-l-none border border-l-0 border-vl-line bg-vl-accent/10 px-3 text-vl-accent"
                  onClick={() => {
                    void navigator.clipboard.writeText(state.invitation!).then(
                      () => toast.success(label('copied')),
                      () => toast.error(label('copyFailed'))
                    )
                  }}
                >
                  <Copy size={16} aria-hidden="true" />
                </GhostButton>
              </div>
            )}
            <section className="order-3 flex flex-col gap-4 border-t border-vl-line pt-4 min-[740px]:border-l min-[740px]:pl-4">
              <h3 className="flex items-center gap-2.5 text-sm font-semibold text-vl-text"><Info size={18} className="text-vl-accent" aria-hidden="true" />{label('roomInfo')}</h3>
              <dl className="grid grid-cols-[minmax(0,1fr)_auto] items-center gap-x-3 gap-y-2.5 text-sm">
                <dt className="flex items-center gap-2.5 text-vl-muted"><Gamepad2 size={16} aria-hidden="true" />{label('roomRole')}</dt>
                <dd className="text-right text-vl-text">{label(state.role === 'host' ? 'roleHost' : 'roleGuest')}</dd>
                <dt className="flex items-center gap-2.5 text-vl-muted"><PanelsTopLeft size={16} aria-hidden="true" />{label('roomStatus')}</dt>
                <dd role="status" className={`inline-flex items-center justify-end gap-2 text-right ${state.phase === 'waiting' || state.phase === 'connected' ? 'text-emerald-300' : 'text-vl-muted'}`}>
                  <span className="size-2 shrink-0 rounded-full bg-current" aria-hidden="true" />
                  {label(state.phase)}
                </dd>
                {state.room && <>
                  <dt className="flex items-center gap-2.5 text-vl-muted"><CalendarDays size={16} aria-hidden="true" />{label('roomOpened')}</dt>
                  <dd className="text-right text-vl-text">{new Date(state.room.lastUsed).toLocaleString()}</dd>
                </>}
              </dl>
              <div className="mt-auto flex flex-col gap-2.5">
                {state.role === 'host' && state.invitation && (
                  <GhostButton className="w-full border border-vl-line bg-vl-panel/80 py-2.5 text-sm text-vl-text"
                    disabled={state.phase === 'stopping'} onClick={() => void rotateLanInvitation().then(
                      () => mutate(),
                      (error) => toast.error(String(error))
                    )}>
                    <RefreshCw size={17} aria-hidden="true" />{label('rotateInvitation')}
                  </GhostButton>
                )}
                <GhostButton className="w-full border border-vl-accent/30 bg-vl-accent/15 py-3 text-sm text-vl-text hover:bg-vl-accent/25"
                  disabled={state.phase === 'stopping'}
                  onClick={() => {
                    void mutate(stopLanRoom(), { revalidate: false }).catch((error) =>
                      toast.error(String(error))
                    )
                  }}
                >
                  <Lock size={17} aria-hidden="true" />
                  {label(state.role === 'host' ? 'close' : 'leave')}
                </GhostButton>
              </div>
            </section>
          </motion.div>
        ) : null}
        <AnimatePresence initial={false} mode="wait">
        {!active && role && (
          <motion.div
            key={role}
            className="overflow-hidden"
            initial={reducedMotion ? false : { opacity: 0 }}
            animate={{ opacity: 1 }}
            exit={reducedMotion ? undefined : { opacity: 0 }}
            transition={{ duration: reducedMotion ? 0 : 0.18, ease: 'easeInOut' }}
          >
          <form
            id={`${formId}-${role}`}
            className={`flex flex-col gap-3 ${listedRooms.length > 0 ? 'pb-4' : ''}`}
            onSubmit={(event) => {
              event.preventDefault()
              void start(role, role === 'host' ? '' : value, name, undefined, false, subnet, slots)
            }}
          >
            <label className="flex flex-col gap-2 text-sm text-vl-text">
              {label(role === 'host' ? 'roomName' : 'roomNote')}
              <input
                maxLength={64}
                value={name}
                onChange={(event) => setName(event.target.value)}
                className="rounded-lg border border-vl-line bg-transparent px-3 py-2"
              />
            </label>
            {role === 'host' && (
              <div className="grid gap-3 sm:grid-cols-[1fr_auto]">
              <label className="flex min-w-0 flex-col gap-2 text-sm text-vl-text">
                {label('roomSubnet')}
                <input maxLength={18} value={subnet} spellCheck={false}
                  placeholder={label('subnetAutomatic')}
                  onChange={(event) => setSubnet(event.target.value)}
                  className="rounded-lg border border-vl-line bg-transparent px-3 py-2 font-mono"
                />
              </label>
              <label className="flex flex-col gap-2 text-sm text-vl-text">
                {label('roomSlots')}
                <select value={slots} onChange={(event) => setSlots(Number(event.target.value))}
                  className="rounded-lg border border-vl-line bg-vl-panel px-3 py-2 text-vl-text">
                  {Array.from({ length: 13 }, (_, index) => index + 2).map((count) => (
                    <option key={count} value={count}>{count}</option>
                  ))}
                </select>
              </label>
              </div>
            )}
            {role === 'guest' && (
              <label className="flex flex-col gap-2 text-sm text-vl-text">
                {label('invitation')}
                <input
                  required
                  maxLength={2047}
                  className="rounded-lg border border-vl-line bg-transparent px-3 py-2 font-mono"
                  value={value}
                  spellCheck={false}
                  onChange={(event) => setValue(event.target.value)}
                />
              </label>
            )}
            <div className="flex flex-wrap gap-2">
              <GhostButton
                type="button"
                className="border border-vl-line px-3 py-2"
                disabled={pending}
                onClick={() => {
                  setRole(null)
                  setValue('')
                  setName('')
                  setSubnet('')
                  setSlots(4)
                  setRepairRequest(undefined)
                }}
              >
                <ArrowLeft size={16} aria-hidden="true" />
                {label('back')}
              </GhostButton>
            </div>
          </form>
          </motion.div>
        )}
        </AnimatePresence>
        {active && detailOpen ? null : listedRooms.length === 0 ? (
          role ? null : <p className="text-sm text-vl-muted">{label('noLobbies')}</p>
        ) : (
          <div className="overflow-x-auto">
            <table className="w-full border-separate border-spacing-x-0 border-spacing-y-1.5 text-left text-sm">
              <thead className="text-xs text-vl-muted">
                <tr>
                  <th scope="col" className="px-3 pb-1 font-medium">{label('roomName')}</th>
                  <th scope="col" className="px-3 pb-1 font-medium">{label('roomStatus')}</th>
                  <th scope="col" className="px-3 pb-1 text-right font-medium">{label('roomActions')}</th>
                </tr>
              </thead>
              <tbody>
                {listedRooms.map((room) => {
                  const current = currentRoom?.id === room.id
                  const live = current && (state?.phase === 'waiting' || state?.phase === 'connected')
                  const cell = `border-y border-vl-line px-3 py-2 ${current ? 'bg-vl-accent/8' : 'bg-vl-tile/55'}`
                  return (
                    <tr key={room.id}>
                      <td className={`${cell} rounded-l-xl border-l text-vl-text`}>
                        <div className="flex items-center gap-2.5">
                          <span className="rounded-lg bg-vl-accent/12 p-2 text-vl-accent"><Gamepad2 size={16} aria-hidden="true" /></span>
                          <div className="min-w-0">
                            <div className="flex flex-wrap items-center gap-1.5">
                              <span className="break-all font-medium">{room.name || label('title')}</span>
                              {room.role === 'host' && <span className={adminBadgeClass}>{label('roomAdmin')}</span>}
                            </div>
                            {room.note && <p className="break-words text-xs text-vl-muted">{label('roomNote')} · {room.note}</p>}
                          </div>
                        </div>
                      </td>
                      <td className={cell}>
                        <span className={`inline-flex items-center gap-2 whitespace-nowrap text-xs ${live ? 'text-emerald-300' : 'text-vl-muted'}`}>
                          <span className={`size-1.5 rounded-full ${live ? 'bg-emerald-400' : 'bg-vl-muted'}`} aria-hidden="true" />
                          {current && state ? label(state.phase) : label(room.role === 'host' ? 'roomClosed' : 'roomNotConnected')}
                        </span>
                      </td>
                      <td className={`${cell} rounded-r-xl border-r`}>
                        {current ? (
                          <div className="flex justify-end">
                            <GhostButton className="border border-vl-line bg-vl-panel/70" aria-expanded={detailOpen} onClick={() => setDetailOpen(true)}>
                              {label('roomDetails')}
                            </GhostButton>
                          </div>
                        ) : (
                          <div className="flex justify-end gap-2">
                            <GhostButton className="border border-vl-line bg-vl-panel/70" disabled={Boolean(active) || pending} onClick={() => void start(room.role, room.value, room.role === 'host' ? room.name : room.note ?? '', room.id, false, room.subnet, room.slots)}>
                              {label(room.role === 'host' ? 'reopenRoom' : 'join')}
                            </GhostButton>
                            <GhostButton onClick={() => {
                              const next = readRooms().filter((entry) => entry.id !== room.id)
                              localStorage.setItem(roomHistoryKey, JSON.stringify(next))
                              setRooms(next)
                            }}>
                              {label('forgetRoom')}
                            </GhostButton>
                          </div>
                        )}
                      </td>
                    </tr>
                  )
                })}
              </tbody>
            </table>
          </div>
        )}
      </section>
      {(!active || !detailOpen) && (
      <form className={`${panelClass} order-4 flex flex-wrap items-center justify-between gap-3 p-4`}
        onSubmit={(event) => {
          event.preventDefault()
          void saveNickname()
        }}
      >
        <label htmlFor="lan-nickname" className="text-sm font-semibold text-vl-text">{label('nickname')}</label>
        <div className="flex min-w-0 flex-wrap items-center gap-2">
          <input id="lan-nickname" maxLength={64} value={nickname}
            placeholder={label('nicknamePlaceholder')}
            disabled={savingNickname}
            className="min-w-0 rounded-lg border border-vl-line bg-transparent px-3 py-2 text-sm text-vl-text"
            onChange={(event) => setNickname(event.target.value)}
          />
          <PrimaryButton type="submit" disabled={savingNickname || pending || nickname.trim() === savedNickname}>
            <Check size={16} aria-hidden="true" />{label(savingNickname ? 'nicknameSaving' : 'nicknameSave')}
          </PrimaryButton>
        </div>
      </form>
      )}
      <section className={`${panelClass} order-5 flex flex-wrap items-center justify-between gap-3 p-4`}>
        <div className="flex items-center gap-3">
          <span className="rounded-xl bg-vl-accent/10 p-3 text-vl-accent"><MonitorCog size={21} aria-hidden="true" /></span>
          <div>
          <h2 className="flex items-center gap-2 font-semibold text-vl-text">
            VelumLAN
            {adapterStatus === 'ready' && !adapterPending && !adapterError && (
              <span className="rounded-full bg-emerald-500/20 p-0.5 text-emerald-300"><Check size={14} aria-hidden="true" /></span>
            )}
          </h2>
          <p role="status" className="text-sm text-vl-muted">
            {label(adapterPending ? 'adapterWorking' : adapterRefreshing ? 'adapterChecking' : adapterError ? 'adapterUnavailable' :
              adapterStatus ? `adapterStatus.${adapterStatus}` : 'adapterChecking')}
            {adapterCheckedAt && !adapterRefreshing && !adapterPending && !adapterError && (
              <span className="ml-2 text-xs">
                {label('adapterCheckedAt')} {new Date(adapterCheckedAt).toLocaleTimeString()}
              </span>
            )}
          </p>
          </div>
        </div>
        <div className="flex flex-wrap gap-2">
          <GhostButton className="border border-vl-line px-3 py-2 active:bg-vl-accent/20"
            disabled={pending || adapterPending || adapterRefreshing}
            aria-busy={adapterRefreshing}
            onClick={() => void checkAdapter()}
          >
            <RefreshCw size={16} className={adapterRefreshing ? 'motion-safe:animate-spin' : undefined} aria-hidden="true" />
            {label(adapterRefreshing ? 'adapterChecking' : 'adapterRefresh')}
          </GhostButton>
          {adapterStatus && adapterStatus !== 'other-profile' && !adapterError && (
            <GhostButton className="border border-vl-line px-3 py-2" disabled={Boolean(active) || pending || adapterPending || adapterRefreshing} onClick={() => void manageAdapter()}>
              <Settings2 size={16} aria-hidden="true" />
              {label(adapterStatus === 'missing' ? 'adapterInstall' : 'adapterReinstall')}
            </GhostButton>
          )}
        </div>
      </section>
      </div>
    </PageShell>
  )
}
