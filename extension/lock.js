/* global chrome */
// Shows the operator's message and swallows keys that would leave the page.
const el = document.getElementById('message')

function show(lock) {
  el.textContent = (lock && lock.message) || 'Please wait...'
}

chrome.storage.local.get('lock').then(({ lock }) => show(lock))
chrome.storage.onChanged.addListener((changes, area) => {
  if (area === 'local' && changes.lock) show(changes.lock.newValue)
})

for (const type of ['keydown', 'keyup', 'keypress', 'contextmenu']) {
  window.addEventListener(type, (e) => e.preventDefault(), { capture: true })
}
window.addEventListener('beforeunload', (e) => e.preventDefault())
