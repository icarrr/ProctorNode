# ProctorNode

Local-network monitoring, management and remote assistance for PCs in exam rooms,
computer labs and training rooms. Everything runs on the LAN; no internet connection
or cloud service is needed.

## Overview

ProctorNode has three parts:

| Program | Runs on | Role |
|---|---|---|
| `proctornode-console` | operator PC (Windows, Linux, macOS) | HTTPS server with the operator web UI, WebSocket hub, SQLite database and audit log, in one binary |
| `proctornode-agent` | each client PC (Windows, Linux) | OS service: telemetry, commands and file downloads. Starts a desktop helper in the logged-in user's session for lock, screen capture and remote input |
| ChromeOS extension (`extension/`) | managed Chromebooks | Smaller agent: monitoring, open tabs, lock, file delivery, website rules |

The basic workflow:

1. Start the console on the operator PC. Its address (e.g. `https://192.168.10.10:8443`) shows a
   public landing page with the product overview and live setup steps; operators sign in at `/login`.
2. Paste the one-line setup on each client (no token needed).
3. Approve the new devices in the web UI and put them in rooms.
4. Monitor, control, send files, watch screens, and run exams.

## Features

- **Management:** enrollment with operator approval, live device list (Online / Warning /
  Offline, CPU, RAM, disk), rooms, operator accounts, an audit log of every action, LAN
  discovery, and HTTPS with certificate pinning on the agents.
- **Control:**
  - restart, shut down, lock and unlock one device, a selection, or a whole room;
  - **Keep awake / Allow sleep**: holds off sleep, screen dimming and the idle screen lock (Windows,
    Linux, Chromebook), through each OS's keep-awake API. The cursor is never moved. It survives reboots.
    A closed laptop lid still sleeps; set that in the power plan or, for Chromebooks, with the Google
    Admin policy *Lid close action*;
  - a live process list;
  - file distribution with progress per device;
  - **Update agent**: push a new agent build to one device, a selection or every outdated one
    (see [Updating agents](#updating-agents)).

  Lock and file transfers are kept as pending work: an offline device locks or receives the
  file when it reconnects, and a locked room stays locked through reboots.
- **Remote:**
  - Screen Wall with 4, 9, 16 or 25 live thumbnails;
  - focus view of one screen;
  - remote mouse and keyboard control. The student sees a red "Remote assistance active ·
    Operator: …" banner, and every session is audited. Nothing is captured while nobody
    is watching.
- **Proctoring:** exams that move through Preparing → Ready → Running → Finishing →
  Completed. Each exam combines:
  - a room;
  - an application policy, as a block-list or an allow-list (an allow-list judges only the
    student's own processes);
  - website rules for Chromebooks, the browser extension, and Chrome/Edge on Windows PCs;
  - files to hand out;
  - lock rules.

  Each exam also has a readiness table and live alerts with acknowledgement. Violations raise
  alerts; applications are never closed automatically.

What each client platform supports:

Chromebooks run the browser extension (`extension/`), which also runs in Chrome/Edge on Windows, macOS and
Linux for PCs that can't take the native agent. There it watches and blocks only that browser; see
[`extension/README.md`](extension/README.md).

| | Windows | Linux (Xorg) | Linux (Wayland) | ChromeOS |
|---|---|---|---|---|
| Monitoring, processes, files | ✓ | ✓ | ✓ | ✓ (open tabs instead of processes) |
| Restart / shut down | ✓ | ✓ (agent running as root) | ✓ | ✗ |
| Lock | ✓ overlay + keyboard hook | ✓ overlay + X grabs | ✗ | weak (fullscreen window) |
| Screen view / remote control | ✓ | ✓ | ✗ | ✗ |
| Website rules during an exam | ✓ Chrome and Edge | ✗ | ✗ | ✓ |

On Windows the agent sets Chrome's and Edge's own `URLBlocklist`/`URLAllowlist` policies while an exam runs
(incognito included) and removes them when it finishes or the agent stops. Policies your school already set
are kept. Firefox and other browsers are not blocked: in an allow-list exam, leave them out of the apps so they
raise an alert. An attempt to open a blocked site raises an alert while its "blocked" page is the active tab.
Rule changes reach an open Chrome 142 or newer within seconds; older versions follow after a restart of the browser
or about 15 minutes. Tabs already open are blocked on their next page load. `*.example.com` also covers
`example.com`; wildcards elsewhere in a name are ignored there. Check `chrome://policy` if a rule seems missing.

Lock is a deterrent, not a security boundary: Ctrl+Alt+Del and switching to a text console
cannot be blocked.

**Windows versions:** the agent runs on Windows 10 and 11 (x64, ARM64). Windows 7 SP1 and 8.1 (x64 and
32-bit) get a separate build, `proctornode-agent-windows7-<arch>.exe`, made with the patched
[XTLS/go-win7](https://github.com/XTLS/go-win7) toolchain, because official Go stopped running there in Go 1.21.
The console picks that build by the reported OS version, for setup and for **Update agent**.

- Windows 7 SP1 needs KB3125574 (or all updates up to April 2016), KB4474419 and KB4490628.
- Windows 8.1 needs KB2919355. Windows 8.0 is not supported: upgrade it to 8.1 (free).
- Setup: use the separate **Windows 7 / 8.1** line in **Settings → Add devices**. PowerShell 2.0 on Windows 7
  usually can't do TLS 1.2: the regular line then fails with *cannot convert value "3072" … Ssl3, Tls*.
  - The Windows 7 line downloads the `windows7` agent from the plain-HTTP listener (`:8080`) and checks it
    against the SHA-256 embedded in the line. The line is copied from the console over HTTPS, so tampering is
    caught. The installed agent then uses HTTPS, pinned to the console's certificate.
  - Only the `windows7-*` agents are served over HTTP.
  - Without the plain listener, copy the agent over and run
    `proctornode-agent.exe install --server … --fingerprint …`.
- The windows7 builds have only been compiled, not yet run on real Windows 7/8.1 machines.

## Project status

All planned features are implemented, and the automated tests and local runs on macOS pass.
Some things haven't been verified yet:

- **The desktop code has not run on a real Windows or Linux desktop.** That covers the lock
  overlay, screen capture, input injection and the banner. It compiles and passes its tests
  through fakes. Before relying on it, run `proctornode-agent selftest --input` on a test PC
  (see [Troubleshooting](#troubleshooting)). Then check from the console:
  - lock covers every monitor;
  - the Screen Wall shows live thumbnails;
  - remote control moves the mouse and types;
  - restart works.
- **The ChromeOS extension has only been tested** with unit tests and against a real console from
  Node. It hasn't been tried on a managed Chromebook.
- **Windows binaries are not code-signed.** Antivirus and SmartScreen may flag the agent.
- **The one-line agent setup has not run on a real Windows or Linux client.** Its download, pin and
  checksum steps were checked against a running console on macOS only.

## Tech stack

- **Go**, built without CGO, so every target cross-compiles from one machine.
- **SQLite** through `modernc.org/sqlite` (pure Go), with embedded migrations.
- **WebSockets** through `github.com/coder/websocket`, for agents, the live UI and screen streaming.
- **Screen streaming:** JPEG tiles; only changed 64×64 tiles are sent.
- **Platform code:** `golang.org/x/sys/windows` on Windows; `github.com/jezek/xgb` (X11, XTEST)
  on Linux.
- **Web UI:** Preact + TypeScript, built with Vite and embedded into the console binary.
- **ChromeOS agent:** a Manifest V3 extension written in plain JavaScript modules.

## Requirements

- **Running:** download or build the binaries. Nothing else is needed: the database is a
  file and the UI is built into the console.
- **Building from source:**
  - Go 1.27 or newer;
  - Node.js 22 (the repository uses nvm);
  - `make`;
  - `zip` and `shasum` for `make dist`.

## Getting started

### Run it locally

This runs a console and an agent side by side on one machine.

```bash
# 1. Build everything into bin/: web UI, console, and the agents for every platform.
#    The first time it also downloads the Windows 7 toolchain into .cache/.
make

# 2. Start the console (terminal 1). It prints the URLs, the certificate
#    fingerprint and, the first time, the admin password.
./bin/proctornode-console --data-dir .dev/console

# 3. Open https://localhost:8443, accept the self-signed certificate, and
#    log in as admin (see "Default login" below).

# 4. Start an agent with the fingerprint from step 2 (terminal 2). No token needed.
./bin/proctornode-agent run --data-dir .dev/agent \
  --server https://localhost:8443 --fingerprint <fingerprint>

# 5. In the web UI, approve the device under "New devices waiting for approval".

# 6. Optional: see what this machine's desktop supports.
./bin/proctornode-agent selftest
```

`make run` does step 2 in the background: it prints the same output, keeps it in
`.dev/console.out`, and `make stop` stops the console. `make run-agent` does step 4, against
`https://localhost:8443` and without `--fingerprint`, so the agent trusts the first
certificate it sees. For plain HTTP during development, start the console with
`--insecure-dev` (it serves on `http://localhost:8080`) and give the agent
`--server http://localhost:8080`.

### Desktop app (no terminal)

`proctornode-desktop` is the same console with the operator UI in a native window: double-click
it and sign in. Closing the window stops the console. It keeps its data in `~/.proctornode` on every OS
(`--data-dir` to override), separate from the CLI console's default folder, and still serves
agents on `:8443`. The window talks to the console
over plain HTTP on `127.0.0.1` only, so there is no certificate warning.

```bash
make desktop       # dist/desktop/ProctorNode-<os>-<arch>(.app|.exe) for this machine
make run-desktop   # open it (needs `make build desktop` first; data in ~/.proctornode; run `make stop` first, same port)
```

It is the only CGO build: it needs Xcode Command Line Tools on macOS, MinGW gcc on Windows, and
`libgtk-3-dev libwebkit2gtk-4.1-dev` on Linux. To run it, Windows needs the WebView2 runtime
(already part of Windows 10/11) and Linux needs `libwebkit2gtk-4.1`. The app is unsigned, so on
macOS open it the first time with right-click → Open. The app icon comes from the brand logo
(`internal/server/landing/logo.svg`); after changing the logo, run `scripts/desktop-icons.sh` and
commit `cmd/desktop/icon/`. Releases build it on each OS in CI and put it
in the matching download bundle.

`make` builds every agent, Windows 7 / 8.1 included, so the one-line setup from **Settings → Add devices** works
locally. The `run` targets never build: run `make` again after changing code. If the Windows 7 toolchain has no build
for your machine, skip those agents with `make LEGACY_ARCHS=`.

On macOS the agent supports monitoring, processes and file transfer only. Lock, screen
view and remote control need a Windows or Linux (Xorg) client.

### Default login

| | |
|---|---|
| Username | `admin` |
| Password | random, created on first start. There is no fixed default password |

On first start the console prints the password and also saves it to
`initial-admin-password.txt` in its data directory. The file is readable only by the account
running the console:

| Where | File |
|---|---|
| Windows | `%AppData%\ProctorNode\initial-admin-password.txt` |
| macOS | `~/Library/Application Support/ProctorNode/initial-admin-password.txt` |
| Linux | `~/.config/ProctorNode/initial-admin-password.txt` |
| systemd unit in `deployments/` | `/var/lib/proctornode-console/initial-admin-password.txt` |
| With `--data-dir DIR` | `DIR/initial-admin-password.txt` |

Change the password after the first login, under **Settings → Your password**, or with
`proctornode-console user passwd admin`. The file is deleted once the password has changed.
To hand the account to a named person, rename `admin` under **Settings → Operators**; the
password stays the same until it is changed.
If you lose the password, stop the console and run `proctornode-console user passwd admin`;
add `--data-dir DIR` if the console uses one.

## Usage

### Enrolling clients

1. Put the agent binaries next to the console executable. A `make dist` release already has
   this layout: `proctornode-agent-linux-amd64`, `proctornode-agent-windows-amd64.exe`, and so on.
   To use another folder, set `--agents-dir DIR` or `agents_dir:` in `config.yaml`.
2. In the console, open **Settings → Add devices**. It shows one line for Linux and one for
   Windows, each with a Copy button. The lines contain no secret and work for any number of
   clients. From a terminal, `proctornode-console setup-commands` prints the same lines (add
   `--server https://<ip>:8443` if the guessed address is wrong).
3. Paste the line on each client. On Linux run it as a user with `sudo`; on Windows run it in
   **Windows PowerShell as Administrator** (2.0 to 5.1, so Windows 7 works too; PowerShell 7 is not supported):

   ```bash
   # Linux
   curl -fsSk --pinnedpubkey 'sha256//<pin>' https://192.168.10.10:8443/install/linux.sh | sudo sh
   ```

   ```powershell
   # Windows (shortened here; copy the full line from the console)
   [Net.ServicePointManager]::SecurityProtocol=[Net.SecurityProtocolType]3072;[Net.ServicePointManager]::ServerCertificateValidationCallback={…-eq '<fingerprint>'};iex (New-Object Net.WebClient).DownloadString('https://192.168.10.10:8443/install/windows.ps1')
   ```

   The script downloads the agent from the console, checks its SHA-256, and installs and starts the
   service. Running it again on the same machine upgrades the agent in place. The line trusts
   only this console's certificate (`-k` only skips the CA check; the pin is still enforced), so
   a fake server on the LAN can't serve a different script.

   The device then appears on the Dashboard under **New devices waiting for approval**. Only an
   operator can approve it (and give it a name and room) or **Reject** it, which blocks that
   machine from registering again. Blocked machines are listed in Settings, where you can unblock them.

   **Manual install** (offline, or no `curl`): copy the agent binary to the client, then run
   `proctornode-agent install --server https://192.168.10.10:8443 --fingerprint <fingerprint>`.
   To have the agent find the console by LAN discovery, leave out `--server`. On Windows,
   `deployments/windows/install-agent.ps1` does the same from a local binary.
4. For Chromebooks, open the address shown under **Settings → Add devices → Chromebook**
   (`http://<console-ip>:8080/chromebook`) in the Chromebook's browser. Download the agent and
   load it with Developer mode → Load unpacked. No Google Admin is needed. Chromebooks use plain HTTP;
   see [`extension/README.md`](extension/README.md) for the trade-offs and the Google Admin route.
5. Approve each device under **New devices waiting for approval**, and give it a name and room.

**If the console PC's IP changes** (DHCP), agents find it again on their own and keep their approval.
PCs listen for the console's UDP beacon. Chromebooks and browser agents scan the old address's /24
for a console with the same certificate fingerprint. Both start after 3 failed connects, so it takes
about a minute. Settings → Add devices always shows the current address, so copy the setup line again
after a change. To avoid the problem altogether, give the console PC a DHCP reservation or a
static IP.

### Removing devices

Tick the devices on the Dashboard (or a whole room) and click **Remove**. Offline devices can be removed too.
**Also block** is on by default; untick it if the machine should be able to register again. Removing a device
does not uninstall its agent (see [Operations](#operations)).

### Installing the console as an app

In Chrome or Edge, open the console and choose **Install ProctorNode** from the address bar or menu; on iPhone and
iPad use **Share → Add to Home Screen**. It opens in its own window and still needs a connection to the console.

Chrome and Edge offer this only when the browser trusts the certificate: through a
[Cloudflare Tunnel](#cloudflare-tunnel), or on a device where the console's certificate is trusted. An address that
shows a certificate warning can't be installed.

### Updating agents

Agents update themselves from the console, so a new release doesn't need a visit to every PC.

1. Build the release (`make dist`) and put the new `proctornode-agent-*` binaries next to the console,
   replacing the old ones (the same files the setup line installs).
2. Devices whose agent differs from those builds show **Update available**. On the Dashboard,
   **Select outdated** selects them all, then **Update agent** in the selection bar sends the update.
   It's also under a device's **Actions** tab.
3. Each agent downloads the build for its OS and CPU from the console, checks the SHA-256, test-runs
   it, swaps its own binary and restarts. It's offline for about 5–10 s, and the lock, keep-awake and exam
   policy are re-applied afterwards. If any check fails, the agent keeps running the old version and
   the failure is written to the audit log (`AGENT_UPDATE_FAILED`).

Notes:
- Rooms with a **running or finishing exam are skipped**. Update before or after the exam.
- Agents installed before this feature can't update themselves (they show "agent too old"). Re-run the
  setup line on those PCs **once**; every later update comes from the console.
- **Chromebooks** (unpacked extension): **Update agent** opens an update page on each Chromebook, where someone
  clicks **Update now**. The first time, they also pick the `proctornode-agent` folder the agent was installed
  from and click **Allow**. The agent then writes its new files itself and restarts, keeping its approval. If Chrome
  remembers the permission, later updates need no click at all. Never use **Remove** in `chrome://extensions`:
  that wipes the device identity and the Chromebook needs approving again. Chromebooks on an extension older than
  0.5.0 need the new version copied over their folder by hand once. Details are in
  [`extension/README.md`](extension/README.md#updating).

### Running an exam

1. **Files:** upload the exam paper or installer.
2. **Exams → New exam:** choose:
   - the room;
   - the apps to block (or to allow);
   - the files;
   - whether to lock until the exam starts and after it finishes.
3. **Get ready:** the files are sent, the policy is pushed, and the room locks. Wait for the
   readiness table to turn green.
4. **Start exam:** the room unlocks and application monitoring starts. Alerts appear live.
   The exam page links to the Screen Wall for that room. Forgot an app or site? **Edit rules**
   changes the name, apps and websites of a running exam, and the room gets them at once. In an
   allow-list exam, **Allow** on an "unlisted" alert adds that app or site in one click; allowed one
   by mistake? **Undo** (shown for a minute after Allow) blocks it again, and the exam keeps running.
   Later, remove it with **Edit rules**.
   Rule warnings pop up on **every** console page, not just the exam page: a card per app or site,
   with the devices that tried it, a sound and a count on the top-bar bell. From the card you can
   **Allow**, **Keep blocked**, **View screen** or **Lock** the PC(s). Sound and desktop notifications
   can be switched on or off in the bell panel.
5. **Finish exam**, then **Complete**: the policy is removed and the room unlocks.

## Configuration

The console reads `config.yaml` from its data directory. The file is created with the defaults
on first start, and changes take effect after a restart.

| Key | Default | Meaning |
|---|---|---|
| `listen` | `:8443` | Main address: HTTPS, or HTTP with `insecure_dev` |
| `redirect_listen` | `:8080` | Plain-HTTP listener that redirects to HTTPS; empty disables it |
| `insecure_dev` | `false` | Serve plain HTTP without TLS (development only) |
| `public_url` | none | `https://` address of a Cloudflare Tunnel in front of the console, without port or path (see [Cloudflare Tunnel](#cloudflare-tunnel)) |
| `discovery_port` | `8081` | UDP port for LAN discovery beacons; `0` disables discovery |
| `log_level` | `info` | `info` or `debug` |
| `agents_dir` | directory of the console executable | agent binaries served to the one-line setup (`proctornode-agent-<os>-<arch>[.exe]`) |

Command-line flags override the file:

| Program | Flags |
|---|---|
| `proctornode-console` | `--data-dir`, `--listen`, `--insecure-dev`, `--agents-dir`, `-v` |
| `proctornode-agent` | `--server`, `--fingerprint`, `--data-dir`, `--files-dir`, `--discovery-port`, `-v` |

The agent stores the flags given at `install` in `agent.json` in its data directory, so the
service needs no arguments. ProctorNode reads no environment variables of its own.

| Data directory | Default | Contents |
|---|---|---|
| Console | OS application-data directory (see [Default login](#default-login)) | `config.yaml`, `proctornode.db`, `certificates/`, `files/`, `logs/`, `backups/` |
| Agent | `C:\ProgramData\ProctorNode` (Windows), `/var/lib/proctornode` (Linux) | `agent.json`, `logs/` |
| Received files | `Public Documents\ProctorNode` (Windows), `/var/lib/proctornode/files` (Linux) | files sent from the console; change with `--files-dir` |

Network ports: TCP 8443 (HTTPS), TCP 8080 (redirect to HTTPS, plus Chromebook setup and agent endpoints), UDP 8081 (discovery).

## Deployment

- **Console:** copy `proctornode-console` to the operator PC and run it. To run it as a service
  on Linux, use `deployments/linux/proctornode-console.service`, which keeps data in
  `/var/lib/proctornode-console`.
- **Agents:** paste the setup line from **Settings → Add devices** (see [Enrolling clients](#enrolling-clients)),
  or run `proctornode-agent install …` by hand. It registers a Windows service or
  a systemd unit. Other commands: `uninstall`, `start`, `stop`, `status`, and `run` (foreground).
- **Stop or remove an agent:** paste a line from **Settings → Stop or remove an agent** on the client, or from
  the console's public page (`/#stop`, no sign-in). It asks for the **stop code** shown in **Settings**, which is
  the same for every device; any operator can change it there (offline devices keep the old one until they reconnect). Unlock the PC first if it is locked. On Windows (PowerShell as Administrator) the remove line is:

  ```powershell
  & "$env:ProgramFiles\ProctorNode\proctornode-agent.exe" uninstall; if($?){Start-Sleep 2; Remove-Item -Recurse -Force "$env:ProgramFiles\ProctorNode","$env:ProgramData\ProctorNode"}
  ```

  Then **Remove** the device in the console. Untick **Also block this machine** if you will install it again.
  To only pause it until the next reboot, run the same `.exe` with `stop` (`start` resumes).

  The code protects the agent's own commands. Anyone with administrator rights can still stop the service through
  Windows or systemd, so give students standard accounts. A stopped agent shows as offline in the console.
- **Chromebooks:** see [`extension/README.md`](extension/README.md).
- **Release builds:** `make dist` writes the binaries to `dist/`:
  - console for Windows, Linux and macOS (amd64 and arm64);
  - agent for Windows and Linux (amd64 and arm64);
  - agent for Windows 7/8.1 (`windows7-amd64`, `windows7-386`), built with the pinned, checksum-verified
    XTLS/go-win7 toolchain, which `scripts/go-win7.sh` fetches into `.cache/`;
  - the extension as `proctornode-chromeos-agent.zip`;
  - `SHA256SUMS`.
- **Download bundles:** `make dist bundles` packs one download per console platform into
  `dist/bundles/` (console + every agent + the extension, so the one-line client setup works
  straight after extracting). Windows gets `.zip`; Linux and macOS get `.tar.xz`, which is about half the size.
- **Public website (`site/`):** a static page on Vercel (Root Directory `site`) that reuses the console's
  brand assets (`site/build.sh` copies them). Pushing a `v*` tag runs `.github/workflows/release.yml`:
  the full CI suite, then `make dist bundles`, then an upload to Vercel Blob. The upload is done by
  `site/scripts/upload-release.mjs` and needs the repo secret `BLOB_READ_WRITE_TOKEN`. The page fetches
  `releases/latest.json` straight from the store (`<meta name="release-manifest">` in `site/public/index.html`;
  the same host is allowed in `connect-src` in `site/vercel.json`).
  Deploy by hand: in `site/`, `npx vercel@65.15.0 build --prod`, then `deploy --prebuilt --prod`. Building locally
  lets `build.sh` reach `../internal`. Pushes to `main` also deploy through the Vercel Git integration, which
  needs the project's Root Directory set to `site`.

### Cloudflare Tunnel

For operators or clients outside the console's LAN. Run `cloudflared` **on the console PC**: the console
only believes the visitor IP Cloudflare reports when the request comes from its own machine.

1. In the console's `config.yaml`, set `public_url: https://proctor.example.com` and restart the console.
2. In `cloudflared`'s `config.yml`, add this above the final `http_status:404` rule. Don't set `httpHostHeader`:
   the console needs the original hostname.

   ```yaml
   - hostname: proctor.example.com
     service: https://localhost:8443
     originRequest:
       noTLSVerify: true   # the console's own certificate is self-signed; this hop stays on the PC
   ```

3. Turn on **Always Use HTTPS** for the domain, and put Cloudflare Access in front: *Allow* your operators on the
   whole hostname, and *Bypass* `/api/agent/*`, `/install/*`, `/brand/*`, `/chromebook`, `/browser` and `/chrome`,
   because agents can't sign in to Access. Bypassed paths are open to the internet: new devices still wait for
   approval, but a stranger could fill the waiting list.
4. Open **Settings → Add devices** at the public address and use the setup lines shown there. A client moved from the LAN
   address needs its setup line re-run and a new approval; it stays the same device.

Agents set up this way (`--fingerprint public-ca`) check the public certificate like a browser does, because
Cloudflare replaces it regularly. Agents on the LAN keep the pinned certificate.

Limits:
- If the internet drops, the console loses those agents until it returns. They keep their last lock and exam policy.
- Cloudflare limits uploads to 100 MB per request on Free and Pro; upload bigger files from the LAN address.
- Screens use the upload bandwidth of both the client site and the console. Try the Screen Wall with your real
  number of PCs before an exam.
- Windows 7 has no one-line setup through the tunnel; use the manual install.

## Operations

- **Logs:**
  - console: `<data-dir>/logs/console.log`;
  - agents: `logs/agent.log` in the agent data directory.

  Files rotate at 10 MB and 5 are kept. Use `log_level: debug` or `-v` for more detail.
- **Backups:**
  - the console keeps a daily copy of its database in `<data-dir>/backups/`, and 7 are kept;
  - `proctornode-console backup --out FILE` writes an extra copy at any time, safely while the
    console runs;
  - to restore, stop the console and replace `proctornode.db` with a backup.
- **Operators:** under **Settings → Operators** you can add, rename (including `admin`) and
  remove operator accounts, and reset the password of an operator who forgot theirs. Change your
  own password under **Settings → Your password**. From the command line: `proctornode-console user add <name>` and
  `proctornode-console user passwd <name>`. Every operator has full rights, and the audit log
  records who did what.

## Security

- **Transport:** the console serves HTTPS with a self-signed certificate it creates on first start
  (`certificates/` in its data directory). Agents pin its SHA-256 fingerprint. If none is given at
  install, an agent trusts the first certificate it sees. Regenerating the certificate means
  re-enrolling the agents.
- **One-line setup:** the pasted line trusts only this console. curl checks the public-key pin, and
  Windows PowerShell checks the certificate hash. The script then checks the agent binary's SHA-256
  before installing it.
- **Enrollment:** open: any machine that can reach the console may register, with no token. A new
  device can do nothing until an operator approves it. If a known machine registers again, its
  device token is replaced and it needs approval again, so a copied machine id can't take over an
  approved device. Registration is limited to 60 per 5 minutes per IP, and at most 500 devices
  may wait for approval. Rejecting a device blocks its machine id. Device tokens are stored only as hashes.
- **Operators:** passwords use bcrypt. The session cookie is `HttpOnly` and `SameSite=Strict`, and
  requests that change data must come from the console's own origin with a JSON or binary body.
- **Login protection:** after 5 failed logins from one IP address, that address is refused for
  5 minutes. The limit is per address, not per account, so a student cannot lock out the
  operator's account by guessing.
- **Lock** is a deterrent, not a security boundary (see [Features](#features)).

## Development

```bash
make web        # build the UI into web/dist (embedded into the console)
make            # everything into bin/: UI, console, and all agents (same as `make build`)
make agents     # only the Windows (7 included) and Linux agents
make test       # Go tests and the ChromeOS extension tests
make vet        # go vet for this OS and every agent target
make run        # start the built console in the background, data in .dev/console (does not build)
make stop       # stop the console started by `make run`
make desktop    # native-window console app for this machine (CGO; see "Desktop app")
make run-desktop  # open the built desktop app, data in ~/.proctornode (does not build)
make dist       # release binaries, extension zip and SHA256SUMS in dist/
make clean      # remove bin/, dist/ and the built UI
```

UI with hot reload: start the console with `make run`, then run `npm --prefix web run dev`
and open `http://localhost:5173`. Vite forwards `/api` to the console.

Tests that drive the real desktop APIs are behind a build tag. Run them in a Windows desktop
session or an Xorg session, or headless on Linux with Xvfb:

```bash
go test -tags desktoptest ./internal/platform/
xvfb-run -s "-noreset -screen 0 1280x800x24" go test -tags desktoptest ./internal/platform/
```

The extension's tests can also run against a live console:

```bash
PN_LIVE_URL=http://localhost:8080 npm --prefix extension test
```

`.github/workflows/ci.yml` defines three jobs:
- vet, race-enabled tests, the extension tests and the release build;
- the X11 desktop tests under Xvfb;
- the Windows desktop tests.

## Project structure

```
cmd/console, cmd/agent     entry points and CLIs (agent also has selftest and session-helper)
internal/protocol          wire format: JSON envelopes, binary frame header, shared types
internal/server            HTTP API, auth, agent/browser/screen WebSockets, exam orchestration
  installscripts/          templates for the one-line setup scripts served at /install/…
internal/console           data directory, config.yaml, TLS certificate, backups, serve loop
internal/agent             agent service: enrollment, connection, commands, downloads, helper
                           supervisor, policy monitor; session-helper main loop
internal/platform          per-OS code: power, session discovery, lock overlay, capture, input
internal/helperipc         framing between the agent service and its session helper
internal/remote            screen profiles and the tile-diff JPEG encoder
internal/policy            exam application rules
internal/exam              exam lifecycle and alerts
internal/filetransfer      file library and transfer tracking
internal/device            devices, rooms, live presence and status rules
internal/auth, audit       operators, sessions, device tokens, throttling; audit log
internal/discovery, tlspin LAN discovery beacon; certificate pinning
internal/logging           log file rotation
internal/database          SQLite, embedded migrations, backups
web/                       operator UI (Preact)
extension/                 ChromeOS agent (Manifest V3)
deployments/               systemd unit and Windows install script
```

## Troubleshooting

| Symptom | Cause and fix |
|---|---|
| Login fails with the right password | After 5 failed attempts, your IP address is refused for 5 minutes; restarting the console clears this. If the password was changed, `initial-admin-password.txt` has been deleted: reset with `proctornode-console user passwd admin`. |
| Device stays "Pending" | New devices need approval: **Dashboard → New devices waiting for approval → Approve**. |
| Setup line: `curl: (90) … public key does not match pinned public key` | The console's certificate is not the one the line was made for, for example because `certificates/` was recreated. Copy a fresh line from Settings → Add devices. |
| Setup script: "the console has no linux-amd64 agent binary" (or another platform) | Put the `proctornode-agent-<os>-<arch>` files from `make dist` next to the console executable, or start it with `--agents-dir`. For a console run from `bin/`, `make agents` builds them there. Settings → Add devices warns when binaries are missing. |
| Windows setup line fails with a trust or SSL error | It ran in PowerShell 7, which ignores the certificate check in the line. Use **Windows PowerShell** (5.1) as Administrator. |
| Agent log: "console certificate does not match the pinned fingerprint" | The `--fingerprint` given at install doesn't match the console's certificate, for example because the console's `certificates/` directory was recreated. Re-run `install` with the fingerprint the console prints. |
| Lock shows "Lock pending" with a Wayland note | Lock, screen view and remote control need an Xorg session on Linux. Choose "Ubuntu on Xorg" at the login screen. |
| Device shows "Warning" | CPU or RAM has been above 90% for 60 seconds, or the system disk is more than 95% full. |
| Lock, screen or input doesn't work on a client | Run `proctornode-agent selftest --input` as the logged-in user. It reports PASS, FAIL or SKIP for each feature and saves `selftest-screen.png`. Run it as Administrator/root to also see whether the agent service started its desktop helper. |

## Contributing

1. Branch from `main`.
2. Before opening a pull request, run the same checks as CI:

   ```bash
   make test
   make vet
   gofmt -l cmd internal web/embed.go     # must print nothing
   npm --prefix web run typecheck
   ```

3. Record design decisions and changed defaults in [`docs/MEMORY.md`](docs/MEMORY.md).
4. Open a pull request against `main`.

## Documentation

- [`docs/MEMORY.md`](docs/MEMORY.md): design decisions, defaults, and where the implementation
  differs from the product requirements. The requirements document itself is kept outside the
  repository.
- [`extension/README.md`](extension/README.md): ChromeOS agent capabilities and Google Admin
  deployment.
- [`docs/PILOT.md`](docs/PILOT.md): checklist for the first run on a real Windows 11 and Ubuntu (Xorg)
  PC, with a run-report template in [`docs/pilot-report.md`](docs/pilot-report.md).

## License

A license has not been specified yet.
