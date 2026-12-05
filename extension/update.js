/* global chrome */
// The page "Update agent" opens on a Chromebook: one click writes the new
// version into the extension's folder, then the extension reloads itself.
// The folder is chosen once and remembered (IndexedDB); if Chrome keeps the
// permission, later updates run with no click at all.
import { isAgentFolder, runUpdate } from './src/selfupdate.js'
import { storage } from './src/chromeapi.js'
import { versionNewer } from './src/protocol.js'

const $ = (id) => document.getElementById(id)
const want = new URLSearchParams(location.search).get('v') || ''
const current = chrome.runtime.getManifest().version

// --- remembered folder handle (IndexedDB can store FileSystemHandles) ---
function db() {
  return new Promise((resolve, reject) => {
    const req = indexedDB.open('pn-update', 1)
    req.onupgradeneeded = () => req.result.createObjectStore('kv')
    req.onsuccess = () => resolve(req.result)
    req.onerror = () => reject(req.error)
  })
}
async function idb(mode, fn) {
  const tx = (await db()).transaction('kv', mode)
  const req = fn(tx.objectStore('kv'))
  return new Promise((resolve, reject) => {
    tx.oncomplete = () => resolve(req.result)
    tx.onerror = () => reject(tx.error)
  })
}
const loadFolder = () => idb('readonly', (s) => s.get('folder')).catch(() => undefined)
const saveFolder = (dir) => idb('readwrite', (s) => s.put(dir, 'folder'))
const forgetFolder = () => idb('readwrite', (s) => s.delete('folder')).catch(() => {})

function status(text, kind = '') {
  $('status').textContent = text
  $('status').className = kind
}

let server = ''
let folder

async function update(dir) {
  $('go').disabled = true
  $('first').hidden = true
  status('Updating…')
  try {
    const v = await runUpdate({ dir, server, fetch: (...a) => fetch(...a) })
    status(`Updated to ${v}. Restarting the agent…`, 'ok')
    setTimeout(() => chrome.runtime.reload(), 800) // closes this page too
  } catch (e) {
    if (e.name === 'NotFoundError') {
      // The remembered folder was moved or deleted: ask for it again.
      folder = undefined
      await forgetFolder()
      $('first').hidden = false
    }
    status(`Update failed: ${e.message}`, 'error')
    $('fallback').hidden = false
    $('go').disabled = false
    $('go').hidden = false
    if (!goWired) wireButton()
  }
}

async function onClick() {
  try {
    if (!folder) {
      folder = await showDirectoryPicker({ mode: 'readwrite', id: 'proctornode' })
    } else if ((await folder.requestPermission({ mode: 'readwrite' })) !== 'granted') {
      status('Chrome needs permission to update the agent folder. Click Update now and choose Allow.', 'error')
      return
    }
    if (!(await isAgentFolder(folder))) {
      folder = undefined
      await forgetFolder()
      $('first').hidden = false
      status("That's not the agent folder. Pick the folder shown under “Loaded from” for ProctorNode Agent in chrome://extensions.", 'error')
      return
    }
    await saveFolder(folder)
    await update(folder)
  } catch (e) {
    if (e.name === 'AbortError') return // picker cancelled
    status(`Update failed: ${e.message}`, 'error')
    $('fallback').hidden = false
  }
}

async function main() {
  server = String((await storage.managed()).server_url || '').replace(/\/+$/, '')
  // The console changed IP and the agent found it again: download from where it is now.
  const { found_url: foundUrl, found_for: foundFor } = await storage.get(['found_url', 'found_for'])
  if (foundUrl && foundFor === server) server = foundUrl
  $('manual').href = `${server}/chromebook?update=${encodeURIComponent(want)}`
  $('title').textContent = want ? `Update ProctorNode to ${want}` : 'Update ProctorNode'
  if (want && !versionNewer(want, current)) {
    status(`Already up to date (${current}).`, 'ok')
    return
  }
  if (!server) {
    status('No console address configured.', 'error')
    return
  }
  folder = await loadFolder()
  if (folder && (await folder.queryPermission({ mode: 'readwrite' }).catch(() => 'denied')) === 'granted') {
    return update(folder) // permission kept: no click needed
  }
  $('first').hidden = !!folder
  $('go').hidden = false
  wireButton()
}

let goWired = false
function wireButton() {
  goWired = true
  $('go').addEventListener('click', onClick)
}

main().catch((e) => status(e.message, 'error'))
