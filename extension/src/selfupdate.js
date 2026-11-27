// One-click update for an unpacked extension. The extension can't write its
// own folder, but its update page can once the user grants that folder through
// the File System Access API (showDirectoryPicker). The page fetches the new
// version from the console as one JSON document and writes every file;
// manifest.json goes last, so the service worker never sees a new version
// next to half-written code. Pure functions over handles, testable with fakes.

export const MANIFEST_NAME = 'ProctorNode Agent'

/** Is this the folder the agent runs from? (Its manifest names the agent.) */
export async function isAgentFolder(dir) {
  try {
    const file = await (await dir.getFileHandle('manifest.json')).getFile()
    return JSON.parse(await file.text()).name === MANIFEST_NAME
  } catch {
    return false
  }
}

/** A relative path with no "..", empty or absolute parts. */
export function safePath(p) {
  if (typeof p !== 'string' || p === '' || p.startsWith('/') || p.includes('\\')) return false
  return p.split('/').every((s) => s !== '' && s !== '.' && s !== '..')
}

function fromBase64(b64) {
  const bin = atob(b64)
  const out = new Uint8Array(bin.length)
  for (let i = 0; i < bin.length; i++) out[i] = bin.charCodeAt(i)
  return out
}

/** Parses the console's /install/chromebook.json into {version, files: {path: bytes}}. */
export function decodeBundle(doc) {
  if (!doc || typeof doc.files !== 'object' || !doc.files['manifest.json']) throw new Error('the console sent an invalid update')
  const files = {}
  for (const [path, b64] of Object.entries(doc.files)) {
    if (!safePath(path)) throw new Error(`the console sent an invalid file name: ${path}`)
    files[path] = fromBase64(b64)
  }
  return { version: String(doc.version || ''), files }
}

async function writeFile(root, path, bytes) {
  const parts = path.split('/')
  let dir = root
  for (const p of parts.slice(0, -1)) dir = await dir.getDirectoryHandle(p, { create: true })
  const fh = await dir.getFileHandle(parts[parts.length - 1], { create: true })
  const w = await fh.createWritable()
  await w.write(bytes)
  await w.close()
}

/** Writes every file, manifest.json last. Returns the paths in write order. */
export async function writeBundle(dir, files) {
  const order = Object.keys(files)
    .filter((p) => p !== 'manifest.json')
    .sort()
  order.push('manifest.json')
  for (const p of order) await writeFile(dir, p, files[p])
  return order
}

/** Downloads the extension from the console and writes it into dir. Returns the new version. */
export async function runUpdate({ dir, server, fetch }) {
  const res = await fetch(`${server}/install/chromebook.json`, { cache: 'no-store' })
  if (!res.ok) throw new Error(`the console refused the download (${res.status})`)
  const { version, files } = decodeBundle(await res.json())
  await writeBundle(dir, files)
  return version
}
