// Mirrors the JSON shapes in internal/device, internal/audit, internal/auth.

export type Status = 'online' | 'warning' | 'offline'

export interface Capabilities {
  monitoring: boolean
  processes: boolean
  lock: boolean
  power: boolean
  file_transfer: boolean
  screen: boolean
  input: boolean
  clipboard: boolean
  keep_awake?: boolean
  self_update?: boolean
  notify?: boolean
}

export interface Telemetry {
  cpu: number
  mem: number
  disk: number
  uptime: number
  user?: string
  locked: boolean
  awake?: boolean
  lock_note?: string
  time?: number
  helper?: boolean
  disk_free_gb?: number
  violations?: string[]
}

export interface Device {
  id: string
  name: string
  hostname: string
  os: string
  os_version: string
  arch: string
  agent_type: string
  agent_version: string
  /** Asked for by `proctornode-agent stop|uninstall` on the client. */
  stop_code: string
  /** The console holds a different agent build for this device's platform. */
  update_available: boolean
  ip: string
  capabilities: Capabilities
  approved: boolean
  room_id: number | null
  last_seen: number | null
  created_at: number
  lock_desired: boolean
  keep_awake: boolean
  lock_message: string
  online: boolean
  clock_skew_ms: number | null
  status: Status
  telemetry: Telemetry | null
}

export interface Room {
  id: number
  name: string
  device_count: number
  created_at: number
}

export interface AuditEntry {
  id: number
  created_at: number
  actor: string
  action: string
  target: string
  detail: string
  result: string
}

/** A machine an operator blocked: its agent cannot register until unblocked. */
export interface BlockedMachine {
  machine_id: string
  hostname: string
  blocked_by: string
  blocked_at: number
}

export interface User {
  id: number
  username: string
}

export interface ServerInfo {
  version: string
  fingerprint: string
  spki_pin: string
  urls: string[]
  /** Agent builds the console can hand out for one-line setup, e.g. "linux-amd64". */
  agent_platforms: string[]
  /** One-line setup commands; absent when the console knows no address. */
  setup?: SetupCommands
}

/** One-liners that download and install the agent from this console. */
export interface SetupCommands {
  url: string
  linux: string
  windows: string
  /** Windows 7 / 8.1 line: plain-HTTP download checked by SHA-256; absent without a windows7 build or plain listener. */
  windows7?: string
  /** Setup page to open on an unmanaged Chromebook (plain HTTP); absent when unavailable. */
  chromebook?: string
}

export interface ProcessInfo {
  pid: number
  name: string
  user: string
  cpu: number
  rss: number
}

export type ActionStatus = 'ok' | 'queued' | 'offline' | 'unsupported' | 'not_approved' | 'not_found' | 'error'

export interface ActionResult {
  device_id: string
  name: string
  status: ActionStatus
  error?: string
}

export interface FileItem {
  id: number
  name: string
  size: number
  sha256: string
  uploaded_by: string
  created_at: number
}

export type TransferStatus = 'queued' | 'sent' | 'downloading' | 'done' | 'failed'

export interface TransferTarget {
  device_id: string
  device_name: string
  status: TransferStatus
  bytes: number
  error: string
  updated_at: number
}

export interface Transfer {
  id: number
  file: FileItem
  dest_dir: string
  created_by: string
  created_at: number
  targets: TransferTarget[]
}

export type ExamStatus = 'preparing' | 'ready' | 'running' | 'finishing' | 'completed'

export interface ExamSettings {
  mode: 'blocklist' | 'allowlist'
  apps: string[]
  urls: string[]
  lock_until_running: boolean
  lock_on_finish: boolean
  file_ids: number[]
}

export interface Exam {
  id: number
  name: string
  room_id: number | null
  status: ExamStatus
  settings: ExamSettings
  transfer_ids: number[]
  created_by: string
  created_at: number
  started_at: number | null
  ended_at: number | null
}

export interface Alert {
  id: number
  exam_id: number
  device_id: string
  device_name: string
  kind: string
  name: string
  detail: string
  created_at: number
  acknowledged_by: string
  acknowledged_at: number | null
  /** Set on live and open-alert payloads (alert center), not on per-exam lists. */
  exam_name?: string
  exam_mode?: 'blocklist' | 'allowlist'
}

export interface Readiness {
  device_id: string
  name: string
  online: boolean
  user: string
  helper: boolean
  clock_skew_ms: number | null
  clock_ok: boolean
  policy_ok: boolean
  files_done: number
  files_total: number
  locked: boolean
  violations: number
  ready: boolean
}
