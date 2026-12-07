type OutboundMode = 'rule' | 'global' | 'direct'
type LogLevel = 'info' | 'debug' | 'warning' | 'error' | 'silent'
type SysProxyMode = 'auto' | 'manual'
type CardStatus = 'col-span-2' | 'col-span-1' | 'hidden'
type AppTheme = 'system' | 'light' | 'dark'
type Priority =
  | 'PRIORITY_LOW'
  | 'PRIORITY_BELOW_NORMAL'
  | 'PRIORITY_NORMAL'
  | 'PRIORITY_ABOVE_NORMAL'
  | 'PRIORITY_HIGH'
  | 'PRIORITY_HIGHEST'

type MihomoGroupType = 'Selector' | 'Fallback' | 'URLTest' | 'LoadBalance' | 'Relay'
type MihomoProxyType =
  | 'Direct'
  | 'Reject'
  | 'RejectDrop'
  | 'Compatible'
  | 'Pass'
  | 'Dns'
  | 'Relay'
  | 'Selector'
  | 'Fallback'
  | 'URLTest'
  | 'LoadBalance'
  | 'Shadowsocks'
  | 'ShadowsocksR'
  | 'Snell'
  | 'Socks5'
  | 'Http'
  | 'Vmess'
  | 'Vless'
  | 'Trojan'
  | 'Hysteria'
  | 'Hysteria2'
  | 'WireGuard'
  | 'Tuic'
  | 'Ssh'
  | 'Mieru'
  | 'AnyTLS'
  | 'Sudoku'
type TunStack = 'gvisor' | 'mixed' | 'system'
type FindProcessMode = 'off' | 'strict' | 'always'
type DnsMode = 'normal' | 'fake-ip' | 'redir-host'
type FilterMode = 'blacklist' | 'whitelist'
type NetworkInterfaceInfo = os.NetworkInterfaceInfo
type Fingerprints =
  | ''
  | 'random'
  | 'randomized'
  | 'chrome'
  | 'chrome_psk'
  | 'chrome_psk_shuffle'
  | 'chrome_padding_psk_shuffle'
  | 'chrome_pq'
  | 'chrome_pq_psk'
  | 'firefox'
  | 'safari'
  | 'ios'
  | 'android'
  | 'edge'
  | '360'
  | 'qq'

type TunHealthLevel = 'ok' | 'warn' | 'fail' | 'info'

interface TunHealthCheck {
  id: string
  level: TunHealthLevel
  detail?: string
}

interface TunHealthRoute {
  interfaceIndex: number
  interfaceAlias: string
  prefix: string
  nextHop: string
  routeMetric: number
  interfaceMetric: number
}

interface TunHealthAdapter {
  name: string
  description: string
  status: string
  mac?: string
  interfaceIndex?: number
  kind: 'tun' | 'vpn' | 'other'
}

interface TunHealthService {
  id: string
  displayName: string
  status: string
  required: boolean
}

interface TunHealthReport {
  platform: NodeJS.Platform
  checkedAt: number
  admin: boolean
  helperService: 'running' | 'stopped' | 'not-installed' | 'paused' | 'unknown' | 'need-init'
  protectionOn: boolean
  runtimeTun: boolean | null
  aiKillSwitch: boolean
  checks: TunHealthCheck[]
  adapters: TunHealthAdapter[]
  services: TunHealthService[]
  discoveryRoutes: TunHealthRoute[] | null
}

type TunHealthLevel = 'ok' | 'warn' | 'fail' | 'info'

interface TunHealthCheck {
  id: string
  level: TunHealthLevel
  detail?: string
}

interface TunHealthAdapter {
  name: string
  description: string
  status: string
  mac?: string
  interfaceIndex?: number
  kind: 'tun' | 'vpn' | 'other'
}

interface TunHealthService {
  id: string
  displayName: string
  status: string
  required: boolean
}

interface TunHealthReport {
  platform: NodeJS.Platform
  checkedAt: number
  admin: boolean
  helperService: 'running' | 'stopped' | 'not-installed' | 'paused' | 'unknown' | 'need-init'
  protectionOn: boolean
  runtimeTun: boolean | null
  aiKillSwitch: boolean
  checks: TunHealthCheck[]
  adapters: TunHealthAdapter[]
  services: TunHealthService[]
  discoveryRoutes: TunHealthRoute[] | null
}

interface LanRoomParticipant {
  id: 'local' | `peer:${string}`
  name: string
  role: 'host' | 'guest'
  internalIp: string
  online: boolean
  rttMs: number | null
}

interface LanRoomState {
  phase: 'idle' | 'starting' | 'waiting' | 'connected' | 'stopping' | 'failed'
  role?: 'host' | 'guest'
  invitation?: string
  error?: string
  participants?: LanRoomParticipant[]
  room?: LanRoomEntry
  slots?: number
}

interface LanRoomEntry {
  id: string
  name: string
  note?: string
  subnet?: string
  slots?: number
  role: 'host' | 'guest'
  value: string
  lastUsed: number
}

type LanAdapterStatus = 'missing' | 'ready' | 'needs-repair' | 'other-profile'
