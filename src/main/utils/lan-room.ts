import { execFile, spawn, type ChildProcessWithoutNullStreams } from 'node:child_process'
import { randomUUID } from 'node:crypto'
import { existsSync } from 'node:fs'
import { hostname } from 'node:os'
import { join } from 'node:path'
import { createInterface } from 'node:readline'
import { app, dialog } from 'electron'
import { promisify } from 'node:util'
import { dataDir, resourcesDir } from './dirs'
import { IS_DEV_SHELL } from './flavor'

const exec = promisify(execFile)
const adapterName = IS_DEV_SHELL ? 'VelumLAN-DEV' : 'VelumLAN'
const normalizeNickname = (value: string): string => value.replace(/[\x00-\x1f\x7f]/g, '').trim().slice(0, 64)

function privateSubnet(value: string): string {
  const match = /^(\d{1,3})\.(\d{1,3})\.(\d{1,3})\.(\d{1,3})\/28$/.exec(value)
  if (!match) throw new Error('LAN subnet must be a private IPv4 /28 network')
  const [a, b, c, d] = match.slice(1).map(Number)
  const isPrivate = a === 10 || (a === 172 && b >= 16 && b <= 31) || (a === 192 && b === 168)
  if (!isPrivate || b > 255 || c > 255 || d > 240 || d % 16 !== 0) {
    throw new Error('LAN subnet must be a private IPv4 /28 network')
  }
  return `${a}.${b}.${c}.${d}/28`
}

function invitationSubnet(code: string): string {
  const normalized = code.toUpperCase().replace(/[-\s]/g, '')
  if (!normalized.startsWith('VLM6')) {
    throw new Error('Both participants need the updated VelumLAN build and a new invitation')
  }
  const alphabet = '0123456789ABCDEFGHJKMNPQRSTVWXYZ'
  const decoded: number[] = []
  let buffer = 0
  let length = 0
  for (const character of normalized.slice(4)) {
    const digit = alphabet.indexOf(character)
    if (digit < 0) throw new Error('Invalid LAN invitation')
    buffer = (buffer << 5) | digit
    length += 5
    if (length >= 8) {
      length -= 8
      decoded.push(buffer >> length)
      buffer &= (1 << length) - 1
    }
  }
  if (buffer !== 0 || length >= 5) throw new Error('Invalid LAN invitation')
  const bytes = Buffer.from(decoded)
  // VLAN magic, version, endpoint length, and four network-address octets.
  if (bytes.length < 5 || bytes.toString('ascii', 0, 4) !== 'VLAN' || bytes[4] !== 6) {
    throw new Error('Both participants need the updated VelumLAN build and a new invitation')
  }
  if (bytes.length < 76 || bytes.length !== 75 + bytes.readUInt16BE(5)) {
    throw new Error('Invalid LAN invitation')
  }
  return privateSubnet(`${Array.from(bytes.subarray(7, 11)).join('.')}/28`)
}

function guestAddressOffset(subnet: string, address: string): number {
  const network = subnet.split('/')[0].split('.')
  const ip = /^(\d{1,3})\.(\d{1,3})\.(\d{1,3})\.(\d{1,3})$/.exec(address)?.slice(1)
  if (!ip || ip.slice(0, 3).join('.') !== network.slice(0, 3).join('.')) {
    throw new Error('Host assigned an address outside the room subnet')
  }
  const offset = Number(ip[3]) - Number(network[3])
  if (offset < 2 || offset > 14) throw new Error('Host assigned an invalid guest address')
  return offset
}
const metricStateFile = join(dataDir(), 'lan-route-metric.json')
let preparation: AbortController | undefined

let child: ChildProcessWithoutNullStreams | undefined
let updateProcessDisplayName: ((name: string) => void) | undefined
let state: LanRoomState = { phase: 'idle' }
let quittingAfterRoomStop = false
const staleRoomRecovery = app.whenReady().then(restoreAdapterMetric)
let adapterCleanup = staleRoomRecovery

export function getLanRoomState(): LanRoomState {
  return state
}

function adapterArgs(role: 'host' | 'guest'): string[] {
  const script = join(resourcesDir(), 'lan-tap', 'prepare.ps1')
  return [
    '-NoProfile', '-NonInteractive', '-ExecutionPolicy', 'Bypass', '-File', script,
    '-Role', role, '-OwnerFile', join(dataDir(), 'lan-adapter-guid'), '-MetricStateFile', metricStateFile,
    '-AdapterName', adapterName
  ]
}

export async function getLanAdapterStatus(): Promise<LanAdapterStatus> {
  const { stdout } = await exec('powershell.exe', [...adapterArgs('host'), '-AdapterStatus'], {
    windowsHide: true, timeout: 15_000
  })
  const status = stdout.trim()
  if (status === 'missing' || status === 'ready' || status === 'needs-repair' || status === 'other-profile') return status
  throw new Error('Could not read the VelumLAN adapter status')
}

async function prepareAdapter(
  role: 'host' | 'guest', signal: AbortSignal, repair: boolean, adapterOnly = false, subnet = '', guestOffset = 0
): Promise<string> {
  const args = adapterArgs(role)
  const options = { windowsHide: true, timeout: 45_000, signal }
  const { stdout } = await exec('powershell.exe', [...args, '-Inspect'], options)
  const needsDriver = stdout.trim() === 'driver-required'
  if (needsDriver) {
    const ru = app.getLocale().startsWith('ru')
    const { response } = await dialog.showMessageBox({
      type: 'question',
      title: ru ? 'LAN-комната' : 'LAN room',
      message: ru ? 'Установить подписанный драйвер TAP-Windows?' : 'Install the signed TAP-Windows driver?',
      detail: ru
        ? 'VelumVPN создаст отдельный адаптер VelumLAN для игровой комнаты.'
        : 'VelumVPN will create a dedicated VelumLAN adapter for the game room.',
      buttons: ru ? ['Отмена', 'Установить'] : ['Cancel', 'Install'],
      defaultId: 0,
      cancelId: 0
    })
    if (response !== 1) throw new Error(ru ? 'Установка драйвера отменена' : 'Driver installation cancelled')
  }
  signal.throwIfAborted()
  const { stdout: prepared } = await exec('powershell.exe', [
    ...args,
    ...(needsDriver ? ['-InstallDriver'] : []),
    ...(repair ? ['-RepairAdapter'] : []),
    ...(adapterOnly ? ['-AdapterOnly'] : []),
    ...(subnet ? ['-Subnet', subnet] : []),
    ...(guestOffset ? ['-GuestOffset', String(guestOffset)] : [])
  ], options)
  if (adapterOnly) return ''
  const network = /^LAN-SUBNET:(.+)$/m.exec(prepared)?.[1]?.trim()
  return privateSubnet(network ?? '')
}

export async function configureLanAdapter(repair: boolean): Promise<LanAdapterStatus> {
  if (process.platform !== 'win32' || process.arch !== 'x64') throw new Error('VelumLAN requires Windows x64')
  if (child || preparation) throw new Error('Close the LAN room before configuring the adapter')
  const setup = new AbortController()
  preparation = setup
  try {
    await adapterCleanup
    await prepareAdapter('host', setup.signal, repair === true, true)
    return await getLanAdapterStatus()
  } finally {
    preparation = undefined
  }
}

async function restoreAdapterMetric(): Promise<void> {
  if (!existsSync(metricStateFile)) return
  const args = [...adapterArgs('host'), '-RestoreMetric']
  try {
    await exec('powershell.exe', args, { windowsHide: true, timeout: 15_000 })
  } catch (error) {
    console.error('Could not restore the VelumLAN interface metric:', error)
  }
}

export async function startLanRoom(
  role: 'host' | 'guest', value: string, name?: string, id?: string, repair = false, nickname?: string,
  requestedSubnet?: string, requestedSlots = 4
): Promise<LanRoomState> {
  if (process.platform !== 'win32' || process.arch !== 'x64') {
    throw new Error('This LAN build requires Windows x64')
  }
  if (child || preparation) throw new Error('A LAN room is already active')
  if (role !== 'host' && role !== 'guest') throw new Error('Invalid LAN room role')
  if (typeof value !== 'string') throw new Error('Invalid LAN room input')
  if (role === 'host' && (!Number.isInteger(requestedSlots) || requestedSlots < 2 || requestedSlots > 14)) {
    throw new Error('LAN room capacity must be between 2 and 14 participants')
  }

  const input = value.trim()
  const label = typeof name === 'string' ? name.trim().slice(0, 64) : ''
  const room: LanRoomEntry = {
    id: typeof id === 'string' && id.length <= 64 ? id : randomUUID(),
    name: role === 'host' ? label : '',
    ...(role === 'guest' ? { note: label } : { slots: requestedSlots }),
    role,
    value: input,
    lastUsed: Date.now()
  }
  if (role === 'host' && input) {
    const endpoint = /^(?:\[[a-f\d:.]+\]|[\w.-]+):(\d{1,5})$/i.exec(input)
    const port = Number(endpoint?.[1])
    if (!(port >= 1 && port <= 65535)) throw new Error('Enter a reachable host address and port')
  } else if (role === 'guest' && !/^[\w\s-]{32,2047}$/.test(input)) {
    throw new Error('Enter a valid LAN invitation')
  }
  const configuredSubnet = role === 'guest'
    ? invitationSubnet(input)
    : typeof requestedSubnet === 'string' && requestedSubnet.trim() ? privateSubnet(requestedSubnet.trim()) : ''
  if (role === 'host' && configuredSubnet) room.subnet = configuredSubnet

  const exe = join(resourcesDir(), 'sidecar', 'VelumLAN-P2P.exe')
  if (!existsSync(exe)) throw new Error('The LAN component is missing from this build')

  const setup = new AbortController()
  preparation = setup
  let subnet: string
  try {
    await adapterCleanup
    if (role === 'host') {
      subnet = await prepareAdapter(role, setup.signal, repair === true, false, configuredSubnet)
    } else {
      await prepareAdapter(role, setup.signal, repair === true, true)
      subnet = configuredSubnet
    }
    setup.signal.throwIfAborted()
  } catch (error) {
    await restoreAdapterMetric()
    throw error
  } finally {
    preparation = undefined
  }

  const args = role === 'host'
    ? ['-managed', '-slots', String(requestedSlots), `-room-name=${room.name}`, ...(input ? ['-host', input] : ['-upnp'])]
    : ['-join', '-managed']
  let displayName = typeof nickname === 'string' ? normalizeNickname(nickname) : ''
  const hostIP = subnet.replace(/\.(\d+)\/28$/, (_match, octet) => `.${Number(octet) + 1}`)
  const roomProcess = spawn(exe, ['-tap', adapterName, '-subnet', subnet, `-display-name=${displayName}`, ...args], { windowsHide: true })
  child = roomProcess
  const setDisplayName = (name: string): void => { displayName = name }
  updateProcessDisplayName = setDisplayName
  state = { phase: 'starting', role, room, slots: room.slots }
  let error = ''
  let guestSetup: Promise<void> | undefined
  let guestRoster: LanRoomParticipant[] = []

  createInterface({ input: roomProcess.stdout }).on('line', (line) => {
    if (child !== roomProcess || state.phase === 'stopping') return
    if (line.startsWith('Invitation: ')) {
      if (role === 'host') {
        const invitation = line.slice('Invitation: '.length).trim()
        if (state.invitation) {
          state = { ...state, invitation }
          return
        }
        state = {
          role,
          room,
          slots: requestedSlots,
          phase: 'waiting',
          invitation,
          participants: [{
            id: 'local',
            name: displayName || hostname() || app.getName(),
            role: 'host',
            internalIp: hostIP,
            online: true,
            rttMs: null
          }]
        }
      }
    } else if (line.startsWith('Guest address: ') && role === 'guest' && !guestSetup) {
      guestSetup = (async () => {
        const offset = guestAddressOffset(subnet, line.slice('Guest address: '.length))
        await prepareAdapter('guest', setup.signal, false, false, subnet, offset)
        if (child === roomProcess && state.phase !== 'stopping') roomProcess.stdin.write('ready\n')
      })().catch((cause) => {
        if (child === roomProcess && state.phase !== 'stopping') {
          error = String(cause).includes('conflicts with a route on another adapter')
            ? `LAN subnet ${subnet} conflicts with a route on another adapter. Ask the host to choose a different subnet.`
            : String(cause)
        }
        roomProcess.kill()
      })
    } else if (line.startsWith('Guest left: ') && role === 'host') {
      const ip = line.slice('Guest left: '.length)
      const participants = state.participants?.map((participant) =>
        participant.internalIp === ip ? { ...participant, online: false, rttMs: null } : participant
      )
      state = {
        ...state, participants,
        phase: participants?.some((participant) => participant.role === 'guest' && participant.online) ? 'connected' : 'waiting'
      }
    } else if (line.startsWith('Guest roster: ') && role === 'guest') {
      try {
        const members: { ip: string; name: string }[] = JSON.parse(line.slice('Guest roster: '.length))
        guestRoster = members.map(({ ip, name }) => {
          guestAddressOffset(subnet, ip)
          return { id: `peer:${ip}`, name, role: 'guest', internalIp: ip, online: true, rttMs: null }
        })
        if (state.participants) {
          state = { ...state, participants: [
            ...state.participants.filter((participant) => participant.id === 'local' || participant.role === 'host'),
            ...guestRoster
          ] }
        }
      } catch {
        console.error('Could not parse LAN room roster')
      }
    } else if (line.startsWith('Room status: ')) {
      try {
        const status = JSON.parse(line.slice('Room status: '.length)) as {
          localName: string
          localRole: 'host' | 'guest'
          localIp: string
          peerName: string
          roomName?: string
          peerRole: 'host' | 'guest'
          peerIp: string
          peerOnline: boolean
          rttMs: number | null
          slots: number
        }
        const local: LanRoomParticipant = {
          id: 'local', name: status.localName, role: status.localRole,
          internalIp: status.localIp, online: true, rttMs: null
        }
        const peer: LanRoomParticipant = {
          id: `peer:${status.peerIp}`, name: status.peerName, role: status.peerRole,
          internalIp: status.peerIp, online: status.peerOnline, rttMs: status.rttMs
        }
        if (role === 'guest') room.name = status.roomName || ''
        const others = role === 'host'
          ? (state.participants ?? []).filter((participant) => participant.id !== 'local' && participant.id !== peer.id)
          : guestRoster
        state = { ...state, role, room, slots: status.slots, phase: 'connected', participants: [local, ...others, peer] }
      } catch (parseError) {
        console.error('Could not parse LAN room status:', parseError)
      }
    }
  })
  createInterface({ input: roomProcess.stderr }).on('line', (line) => {
    error = line.slice(0, 400)
  })
  roomProcess.stdin.on('error', () => {})
  roomProcess.on('error', (err) => {
    error = err.message
  })
  roomProcess.once('close', (code) => {
    if (child !== roomProcess) return
    child = undefined
    updateProcessDisplayName = undefined
    setup.abort()
    adapterCleanup = (guestSetup ?? Promise.resolve()).then(restoreAdapterMetric)
    if (state.phase === 'stopping') {
      state = { phase: 'idle' }
      return
    }
    const ru = app.getLocale().startsWith('ru')
    const disconnected = state.phase === 'connected'
    const message = disconnected
      ? ru ? 'Связь с участником прервалась' : 'The peer disconnected'
      : ru ? 'Соединение не установлено. Проверьте приглашение и доступность UDP-порта хоста.'
        : 'No connection was established. Check the invitation and UDP port on the host.'
    state = {
      phase: 'failed',
      error: error || (code ? `${message} (${code})` : message)
    }
  })
  if (role === 'guest') roomProcess.stdin.write(`${input.replace(/\s/g, '')}\n`)
  return state
}

export async function setLanNickname(value: string): Promise<LanRoomState> {
  if (typeof value !== 'string') throw new Error('Invalid participant name')
  const name = normalizeNickname(value)
  const roomProcess = child
  if (!roomProcess || state.phase === 'stopping') return state
  await new Promise<void>((resolve, reject) => {
    roomProcess.stdin.write(`name ${name}\n`, (error) => error ? reject(error) : resolve())
  })
  if (child === roomProcess) {
    updateProcessDisplayName?.(name)
    if (state.participants) {
      state = { ...state, participants: state.participants.map((participant) =>
        participant.id === 'local' ? { ...participant, name: name || hostname() || app.getName() } : participant
      ) }
    }
  }
  return state
}

export async function kickLanGuest(id: string): Promise<void> {
  const roomProcess = child
  if (!roomProcess || state.role !== 'host' || state.phase !== 'connected') {
    throw new Error('No guest is connected to this room')
  }
  const guest = state.participants?.find((participant) => participant.id === id && participant.role === 'guest')
  if (!guest?.online) throw new Error('This guest is no longer connected')
  await new Promise<void>((resolve, reject) => {
    roomProcess.stdin.write(`kick ${guest.internalIp}\n`, (error) => error ? reject(error) : resolve())
  })
}

export async function rotateLanInvitation(): Promise<void> {
  const roomProcess = child
  if (!roomProcess || state.role !== 'host' || !state.invitation || state.phase === 'stopping') {
    throw new Error('Open a room before changing its invitation')
  }
  await new Promise<void>((resolve, reject) => {
    roomProcess.stdin.write('rotate\n', (error) => error ? reject(error) : resolve())
  })
}

export async function pingLanParticipant(id: string): Promise<number | null> {
  const participant = state.participants?.find((entry) => entry.id === id && entry.id !== 'local')
  if (!child || state.phase !== 'connected' || !participant?.online ||
    !/^(?:\d{1,3}\.){3}\d{1,3}$/.test(participant.internalIp)) {
    throw new Error('This participant is no longer connected')
  }
  const address = participant.internalIp
  const { stdout } = await exec('powershell.exe', [
    '-NoProfile', '-NonInteractive', '-Command',
    `$ping = [Net.NetworkInformation.Ping]::new(); try { $result = $ping.Send('${address}', 1500); if ($result.Status -eq 'Success') { $result.RoundtripTime } else { -1 } } finally { $ping.Dispose() }`
  ], { windowsHide: true, timeout: 5000 })
  const result = stdout.trim()
  return /^\d+$/.test(result) ? Number(result) : null
}

export function stopLanRoom(): LanRoomState {
  preparation?.abort()
  if (child && state.phase !== 'stopping') {
    const roomProcess = child
    const host = state.role === 'host'
    state = { phase: 'stopping', role: state.role }
    if (host) {
      roomProcess.stdin.end()
      const timeout = setTimeout(() => roomProcess.kill(), 8000)
      timeout.unref()
      roomProcess.once('close', () => clearTimeout(timeout))
    } else {
      roomProcess.kill()
    }
  } else if (!child) {
    state = { phase: 'idle' }
  }
  return state
}

app.on('before-quit', (event) => {
  stopLanRoom()
  if (!child || quittingAfterRoomStop) return

  event.preventDefault()
  quittingAfterRoomStop = true
  const roomProcess = child
  const closed = new Promise<void>((resolve) => roomProcess.once('close', () => resolve()))
  if (state.phase !== 'stopping') {
    const host = state.role === 'host'
    state = { phase: 'stopping', role: state.role }
    if (host) {
      roomProcess.stdin.end()
      const timeout = setTimeout(() => roomProcess.kill(), 8000)
      timeout.unref()
      roomProcess.once('close', () => clearTimeout(timeout))
    } else {
      roomProcess.kill()
    }
  }
  void closed.then(async () => {
    await adapterCleanup
    app.quit()
  })
})
