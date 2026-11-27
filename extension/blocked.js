// Names the blocked host. The redirect rule drops the original URL, so the
// host is only known when the agent sent an already-open tab here.
const host = new URLSearchParams(location.search).get('host')
if (host) document.getElementById('host').textContent = host
