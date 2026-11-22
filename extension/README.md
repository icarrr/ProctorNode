# ProctorNode ChromeOS agent

ChromeOS can't run a native background agent, so Chromebooks run this
**force-installed Chrome extension** instead. It speaks the same WebSocket
protocol as `proctornode-agent` and reports a smaller set of capabilities.

| Capability | ChromeOS | Notes |
|---|---|---|
| Monitoring | ✓ | CPU and memory. Disk usage and uptime aren't available to extensions and show as 0. |
| Processes | ✓ | Reported as **open tabs** (title and URL), shown in the console's "Tabs" tab. |
| Lock | ✓ (weak) | A fullscreen window that takes focus back and reopens if closed. It's a deterrent only: ChromeOS gives extensions no way to block the keyboard or the shelf. |
| File transfer | ✓ | Saved to `Downloads/ProctorNode/`. The console's destination folder is ignored, and the browser download manager can't verify SHA-256, so integrity relies on TLS. |
| Restart / shutdown, screen, remote control | ✗ | Not available to extensions without kiosk mode or admin policy. Screen capture is deferred until a spike on managed devices. |

## Requirements

- Chromebooks **enrolled** in Google Workspace / Chrome Education. Force-install
  and the `enterprise.deviceAttributes` API only work on managed devices.
- Chrome 116 or later. Its WebSocket traffic keeps the MV3 service worker alive.

## Deploying with Google Admin

1. **Trust the console certificate.** A browser can't pin a certificate the way
   the native agent does. Download `certificates/console.crt` from the console's
   data directory and upload it under *Devices → Networks → Certificates*,
   tick *Use this certificate as an HTTPS certificate authority*, and apply it to
   the Chromebooks' organisational unit.
2. **Publish the extension** privately (Chrome Web Store, unlisted/private to
   your domain), or self-host the packed `.crx` with an update manifest.
3. **Force-install it** under *Devices → Chrome → Apps & extensions → Users &
   browsers*, and set *Policy for extensions* to:

   ```json
   {
     "server_url": { "Value": "https://192.168.10.10:8443" },
     "enrollment_token": { "Value": "<token from Settings → Enrollment tokens>" }
   }
   ```

4. Approve the Chromebooks in the console as they appear under **New devices**.

Changing the policy (new console or token) reconnects without a reinstall.

## Development

```bash
cd extension
npm test                                                     # unit tests (Node 22, no dependencies)
PN_LIVE_URL=http://localhost:8080 PN_LIVE_TOKEN=<token> npm test   # also runs against a real console
```

To try it on desktop Chrome, use *chrome://extensions → Load unpacked*. Settings
come from `chrome.storage.managed`, which is read-only, so provide them with a
[policy JSON file](https://www.chromium.org/administrators/linux-quick-start/)
on Linux, or temporarily make `storage.managed` in `src/chromeapi.js` return them.
The enterprise APIs fall back to a random machine id.

`src/agent.js` holds all the logic, with Chrome APIs injected. `src/chromeapi.js`
is the thin adapter to the real APIs.
