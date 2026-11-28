/* global chrome */
// Chrome/Edge 109–115 stop the service worker after 30 s without an event
// (WebSocket traffic doesn't count before 116; seen as a reconnect every 30 s
// on Chrome 109). A service-worker `message` event resets that timer and
// starts the worker if Chrome stopped it; runtime.sendMessage is a second wake
// path for when no worker is registered as active yet.
async function ping() {
  try {
    const reg = await navigator.serviceWorker.ready
    if (reg.active) reg.active.postMessage('keepalive')
  } catch {}
  chrome.runtime.sendMessage({ keepalive: true }).catch(() => {})
}
ping()
setInterval(ping, 20000)
