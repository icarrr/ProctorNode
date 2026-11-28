# ProctorNode browser agent (ChromeOS, and Chrome/Edge on any OS)

ChromeOS can't run a native background agent, so Chromebooks run this
**Chrome extension** instead. It speaks the same WebSocket
protocol as `proctornode-agent` and reports a smaller set of capabilities.

Since 0.6.0 the same extension also runs in desktop **Chrome or Edge on Windows, macOS and Linux**. It
reports the real OS (from `chrome.runtime.getPlatformInfo`) and `agent_type: "browser"`, and the console
treats it like a Chromebook.
- Use it where the native agent can't run: Macs, PCs where you may not install a service, or old Windows.
- Install **either** the extension **or** the native agent on a PC, not both. Otherwise the PC shows up as
  two devices.

On desktop OSes it's weaker than on a Chromebook, and weaker than the native agent:
- It sees **only that browser**. Other browsers and apps aren't listed, alerted on or blocked, so a
  student can open Firefox.
- **Lock** is a fullscreen browser window. Alt+Tab / Cmd+Tab reach other apps.
- **Screen** shows the active tab only, never the desktop.
- **Site blocking** covers that browser only.
- Removing the extension is easy unless browser policy force-installs it: Chrome `ExtensionInstallForcelist`
  via GPO/MDM, or the same for Edge.

**Chrome/Edge 109–115** (109 is the last version for Windows 7 / 8.1) are supported since 0.6.1.
- Before 116, WebSocket traffic doesn't keep an MV3 service worker alive. On those versions the extension
  opens a hidden offscreen page (`keepalive.html`) that pings the worker every 20 s.
- On 109, Chrome still restarts the worker every 5 minutes. The agent reconnects within seconds and
  re-applies lock and keep-awake, but the device may blink offline and a Screen Wall stream restarts.
- On 116+ nothing extra runs.

The capability table below is for Chromebooks; desktop browsers behave the same within these limits.

| Capability | ChromeOS | Notes |
|---|---|---|
| Monitoring | ✓ | CPU and memory. Disk usage and uptime aren't available to extensions and show as 0. |
| Processes | ✓ | Reported as **open tabs** (title and URL), shown in the console's "Tabs" tab. |
| Lock | ✓ (weak) | A fullscreen window that takes focus back and reopens if closed. It's a deterrent only: ChromeOS gives extensions no way to block the keyboard or the shelf. |
| File transfer | ✓ | Saved to `Downloads/ProctorNode/`. The console's destination folder is ignored, and the browser download manager can't verify SHA-256, so integrity relies on TLS. |
| Keep awake | ✓ | `chrome.power.requestKeepAwake('display')`: no dimming, screen-off, idle lock or idle sleep while the operator has it on. It survives restarts. Closing the lid still sleeps unless Google Admin sets *Lid close action*. |
| Screen (Screen Wall, focus view) | ✓ (active tab) | The active tab of the front browser window, at up to 2 fps. Android apps, the Files app and `chrome://` pages can't be captured, so the tile shows a note instead. |
| Site blocking | ✓ while an exam runs | Allow-list exams redirect every other site to a "Site blocked" page. Block-list exams block the listed sites. Tabs already open on blocked sites are redirected within 5 s, and every attempt still raises an alert. Blocking stops when the exam finishes. |
| Restart / shutdown, remote control | ✗ | Not available to extensions without kiosk mode or admin policy. |

## Quick setup (no Google Admin)

On each Chromebook or desktop Chrome/Edge (version 109 or later):

1. Open `http://<console-ip>:8080/chromebook`. The console's **Settings → Add devices** shows
   the exact address.
2. Click **Download agent**, open the Files app, and **Extract all** on
   `proctornode-chromebook.zip`. Keep the extracted folder.
3. Open `chrome://extensions`, turn on **Developer mode**, click **Load unpacked**,
   and choose the `proctornode-agent` folder.
4. Approve the Chromebook in the console. No token is needed.

The zip already holds the console address (`config.json`), so there is nothing to configure.
Trade-offs:
- Chromebooks connect over plain HTTP on port 8080, because a browser can't pin the
  console's self-signed certificate. Their traffic is not encrypted on the LAN. The :8080
  listener serves only this page and the agent endpoints; the operator UI stays HTTPS-only.
- A student can remove an unpacked extension. The device then shows as offline.
- If Developer mode is greyed out, the Chromebook is school-managed. Use Google Admin below.

### Updating

Chrome only auto-updates extensions from the Web Store or through Google Admin, and an extension can't write its
own folder. Its **update page** can, though, once the user grants it that folder (File System Access API). So:

1. Put the new console in place (it carries the new extension). Older Chromebooks show **Update available**.
2. Select them and click **Update agent**. Each Chromebook opens the update page (`update.html`).
3. On the Chromebook, click **Update now**. **First time only:** pick the `proctornode-agent` folder the agent was
   loaded from (`chrome://extensions` shows it under *Loaded from*) and click **Allow**. The folder is remembered.
4. The page downloads the new version from the console (`/install/chromebook.json`), writes every file into the
   folder (`manifest.json` last), and reloads the extension. Its storage survives the reload, so it stays approved.

If Chrome keeps the permission ("Allow on every visit"), the page updates without any click.

Rules:
- **Don't Remove and re-add the extension.** Removing it deletes its storage (device id and token), so the
  Chromebook registers again as a new, pending device.
- It never reloads while an exam is running. The console also refuses **Update agent** for such rooms.
- **Fallback:** if the page shows an error, its *Update by hand* link gives the manual steps: download the zip and
  copy its files over the folder with **Replace**. The extension notices the newer `manifest.json` on disk within
  about a minute and reloads. As a last resort, use the **Update** button at the top of `chrome://extensions`.
- Versions before 0.5.0 lack the update page: copy 0.5.0 over them by hand once.

### Closing the gaps in site blocking

The extension only sees normal browser windows, so a student can still get around it:
- **Incognito and guest windows.** The extension doesn't run there. In Google Admin, set *Incognito mode* to
  *Disallow incognito mode* (`IncognitoModeAvailability=1`) and turn off *Guest mode*.
- **Removing an unpacked extension.** The device then shows offline in the console. Force-install the extension
  with Google Admin (below) so it can't be removed.
- **Sites that the exam itself needs.** Allow-list them too, for example `accounts.google.com` for Google
  sign-in. Use `*.example.com` for subdomains: the pattern doesn't match `example.com` itself, so list both.

## Deploying with Google Admin (managed Chromebooks)

Requires Chromebooks **enrolled** in Google Workspace / Chrome Education.
Force-install and the `enterprise.deviceAttributes` API only work on managed devices.
The extension can't be removed, and it uses HTTPS.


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
     "server_url": { "Value": "https://192.168.10.10:8443" }
   }
   ```

4. Approve the Chromebooks in the console as they appear under **New devices**.

No token is needed: each Chromebook waits as pending until an operator approves it.
Changing the policy (new console) reconnects without a reinstall.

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
