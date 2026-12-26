import type {
  ActionResult,
  Alert,
  AuditEntry,
  Device,
  BlockedMachine,
  Exam,
  ExamSettings,
  FileItem,
  ProcessInfo,
  Readiness,
  Room,
  ServerInfo,
  Transfer,
  Role,
  User,
} from './types'

export class ApiError extends Error {
  constructor(public status: number, message: string) {
    super(message)
  }
}

/** Called on any 401 so the app can return to the login screen. */
let onUnauthorized: () => void = () => {}
export function setUnauthorizedHandler(fn: () => void) {
  onUnauthorized = fn
}

async function request<T>(method: string, path: string, body?: unknown): Promise<T> {
  const res = await fetch(path, {
    method,
    headers: body !== undefined ? { 'Content-Type': 'application/json' } : undefined,
    body: body !== undefined ? JSON.stringify(body) : undefined,
    credentials: 'same-origin',
  })
  if (res.status === 204) return undefined as T
  const data = await res.json().catch(() => ({}))
  if (!res.ok) {
    if (res.status === 401 && path !== '/api/login') onUnauthorized()
    throw new ApiError(res.status, (data as { error?: string }).error ?? res.statusText)
  }
  return data as T
}

/** Upload with progress (fetch has no upload progress events). */
export function uploadFile(file: File, onProgress: (fraction: number) => void): Promise<FileItem> {
  return new Promise((resolve, reject) => {
    const xhr = new XMLHttpRequest()
    xhr.open('POST', `/api/files?name=${encodeURIComponent(file.name)}`)
    xhr.setRequestHeader('Content-Type', 'application/octet-stream')
    xhr.upload.onprogress = (e) => e.lengthComputable && onProgress(e.loaded / e.total)
    xhr.onload = () => {
      let data: any = {}
      try {
        data = JSON.parse(xhr.responseText)
      } catch {}
      if (xhr.status === 201) resolve(data as FileItem)
      else {
        if (xhr.status === 401) onUnauthorized()
        reject(new ApiError(xhr.status, data.error ?? xhr.statusText))
      }
    }
    xhr.onerror = () => reject(new ApiError(0, 'upload failed: network error'))
    xhr.send(file)
  })
}

export const api = {
  login: (username: string, password: string) => request<User>('POST', '/api/login', { username, password }),
  logout: () => request<void>('POST', '/api/logout'),
  me: () => request<User>('GET', '/api/me'),
  serverInfo: () => request<ServerInfo>('GET', '/api/server-info'),
  stopCode: () => request<{ code: string }>('GET', '/api/stop-code'),
  setStopCode: (code: string) => request<{ code: string }>('PUT', '/api/stop-code', { code }),

  devices: () => request<Device[]>('GET', '/api/devices'),
  updateDevice: (id: string, name: string, room_id: number | null) =>
    request<Device>('PATCH', `/api/devices/${id}`, { name, room_id }),
  approveDevice: (id: string, name: string, room_id: number | null) =>
    request<Device>('POST', `/api/devices/${id}/approve`, { name, room_id }),
  deleteDevice: (id: string) => request<void>('DELETE', `/api/devices/${id}`),
  processes: (id: string) => request<ProcessInfo[]>('GET', `/api/devices/${id}/processes`),
  runAction: (action: string, deviceIds: string[], message?: string) =>
    request<ActionResult[]>('POST', '/api/actions', { action, device_ids: deviceIds, message }),

  rooms: () => request<Room[]>('GET', '/api/rooms'),
  createRoom: (name: string) => request<Room>('POST', '/api/rooms', { name }),
  renameRoom: (id: number, name: string) => request<Room>('PATCH', `/api/rooms/${id}`, { name }),
  deleteRoom: (id: number) => request<void>('DELETE', `/api/rooms/${id}`),

  audit: (params: Record<string, string | number | undefined>) => {
    const q = new URLSearchParams()
    for (const [k, v] of Object.entries(params)) if (v !== undefined && v !== '') q.set(k, String(v))
    return request<AuditEntry[]>('GET', `/api/audit?${q}`)
  },

  files: () => request<FileItem[]>('GET', '/api/files'),
  deleteFile: (id: number) => request<void>('DELETE', `/api/files/${id}`),
  transfers: (deviceId?: string) =>
    request<Transfer[]>('GET', `/api/transfers${deviceId ? `?device_id=${encodeURIComponent(deviceId)}` : ''}`),
  createTransfer: (body: { file_id: number; device_ids?: string[]; room_id?: number; dest_dir?: string }) =>
    request<{ transfer: Transfer; skipped: ActionResult[] }>('POST', '/api/transfers', body),
  retryTransfer: (id: number) => request<{ retried: number }>('POST', `/api/transfers/${id}/retry`),

  exams: () => request<Exam[]>('GET', '/api/exams'),
  exam: (id: number) => request<Exam>('GET', `/api/exams/${id}`),
  examDefaults: () => request<{ blocklist: string[] }>('GET', '/api/exams/defaults'),
  createExam: (body: { name: string; room_id: number | null; settings: ExamSettings }) => request<Exam>('POST', '/api/exams', body),
  updateExam: (id: number, body: { name: string; room_id: number | null; settings: ExamSettings }) =>
    request<Exam>('PATCH', `/api/exams/${id}`, body),
  deleteExam: (id: number) => request<void>('DELETE', `/api/exams/${id}`),
  transitionExam: (id: number, to: string) =>
    request<{ exam: Exam; notes: string[] }>('POST', `/api/exams/${id}/transition`, { to }),
  readiness: (id: number) => request<Readiness[]>('GET', `/api/exams/${id}/readiness`),
  alerts: (id: number) => request<Alert[]>('GET', `/api/exams/${id}/alerts`),
  ackAlert: (id: number, allMatching = false) =>
    request<Alert>('POST', `/api/alerts/${id}/ack`, allMatching ? { all_matching: true } : undefined),
  openAlerts: () => request<Alert[]>('GET', '/api/alerts/open'),
  allowFromAlert: (examId: number, alertId: number) => request<Exam>('POST', `/api/exams/${examId}/allow`, { alert_id: alertId }),
  /** Undo allowFromAlert: block the alert's app or site again. */
  revokeFromAlert: (examId: number, alertId: number) => request<Exam>('POST', `/api/exams/${examId}/revoke`, { alert_id: alertId }),

  users: () => request<User[]>('GET', '/api/users'),
  createUser: (username: string, password: string, role: Role) => request<User>('POST', '/api/users', { username, password, role }),
  deleteUser: (id: number) => request<void>('DELETE', `/api/users/${id}`),
  renameUser: (id: number, username: string) => request<User>('PATCH', `/api/users/${id}`, { username }),
  setRole: (id: number, role: Role) => request<User>('PATCH', `/api/users/${id}`, { role }),
  resetPassword: (id: number, password: string) => request<void>('POST', `/api/users/${id}/password`, { password }),
  changePassword: (current: string, next: string) => request<void>('POST', '/api/me/password', { current, new: next }),

  /** Remove a device and block its machine so the agent cannot register again. */
  blockDevice: (id: string) => request<void>('POST', `/api/devices/${id}/block`, {}),
  blockedMachines: () => request<BlockedMachine[]>('GET', '/api/blocked-machines'),
  unblockMachine: (machineId: string) => request<void>('DELETE', `/api/blocked-machines/${encodeURIComponent(machineId)}`),
}
