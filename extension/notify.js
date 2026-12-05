// Shows a console message (from the URL, as text only) and closes after 15 s.
document.getElementById('message').textContent = new URLSearchParams(location.search).get('t') || ''
document.getElementById('ok').addEventListener('click', () => window.close())
setTimeout(() => window.close(), 15000)
