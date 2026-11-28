export function formatUptime(seconds: number): string {
  const d = Math.floor(seconds / 86400)
  const h = Math.floor((seconds % 86400) / 3600)
  const m = Math.floor((seconds % 3600) / 60)
  const s = Math.floor(seconds % 60)
  const hms = [h, m, s].map((n) => String(n).padStart(2, '0')).join(':')
  return d > 0 ? `${d}d ${hms}` : hms
}

export function formatTime(unix: number): string {
  return new Date(unix * 1000).toLocaleString()
}

export function formatAgo(unix: number | null): string {
  if (!unix) return 'never'
  const s = Math.max(0, Math.floor(Date.now() / 1000 - unix))
  if (s < 60) return 'just now'
  if (s < 3600) return `${Math.floor(s / 60)} min ago`
  if (s < 86400) return `${Math.floor(s / 3600)} h ago`
  return `${Math.floor(s / 86400)} d ago`
}

export function osLabel(os: string, version: string): string {
  if (version) return version
  return { windows: 'Windows', linux: 'Linux', darwin: 'macOS', chromeos: 'ChromeOS' }[os] ?? os
}

/** Natural sort so PC-2 comes before PC-10. */
export const byName = new Intl.Collator(undefined, { numeric: true, sensitivity: 'base' }).compare

/** The browser extension agent: "browser" since 0.6.0 (any OS), "chromeos" before. */
export const isBrowserAgent = (d: { agent_type: string }) => d.agent_type === 'browser' || d.agent_type === 'chromeos'
