# ProctorNode — decisions log

Durable decisions and the reasons for them, so later sessions do not re-ask. Plan: MVP 1–4 per
`docs/PRD.md` §34; the full analysis lives in the approved plan (stack table, PRD conflicts, phased
checklist). Status: **all phases implemented** (MVP 1, 2a–2c, 3, 3b, 4), 2026-11-22. Lock, screen capture and input
are compiled and unit-tested through fakes only: they still need checks on real Windows 11 and Ubuntu Xorg
machines (see README). The ChromeOS extension needs a managed Chromebook.

## Scope
- **Client targets: Windows, Linux, Chromebook.** macOS agent deferred (needs CGO + TCC permission
  prompts). The console builds for all three desktop OSes.
- **Chromebook = a force-installed Chrome extension**, not a native binary (ChromeOS can't run a
  background native agent). It speaks the same WS protocol with reduced capabilities. Assumes
  enterprise/education-managed devices. Comes after a spike (MVP 3b). This knowingly breaks the
  PRD's "only 2 binaries" for ChromeOS.

## Stack
- Go, **CGO off for every Windows/Linux build**, so everything cross-compiles from one machine.
  Libraries were chosen to keep that true: `modernc.org/sqlite`, `coder/websocket`, `gopsutil/v4`,
  `kardianos/service`, `x/sys/windows` and `jezek/xgb` (planned for MVP 2–3).
- Web UI: Vite + Preact + TypeScript, built into `web/dist`, embedded with `go:embed`. Node via nvm.
  `emptyOutDir: false` keeps `web/dist/.gitkeep` so `go build` works on a fresh clone; `make web`
  cleans old assets.
- Migrations: embedded `internal/database/migrations/NNNN_*.sql`, tracked with `PRAGMA user_version`.
  To add one, create the next number. There is no down-migration.
- **`make` builds everything, the `run` targets build nothing (2026-12-25, user's choice).** Windows 7 agents used to be
  opt-in through `GO_WIN7` and were skipped unnoticed. The desktop app stays apart (`make desktop`): it needs CGO.
- **`make run` runs the console in the background, `make stop` ends it (2026-12-26, user's choice).** Found by command
  line (`pgrep`), not a PID file. `run` refuses when one is already running, so an old binary never stays up unnoticed.
- Build: Makefile only; no GoReleaser. Releases are made with `make dist bundles` from `release.yml` (see Public website).

## Desktop app (2026-11-29)
- `cmd/desktop` → `proctornode-desktop`: the console in-process, with the operator UI in a native
  webview window (`webview/webview_go`). The user wanted to open an app, not run a CLI, and chose a
  native window over "double-click opens the browser".
- **This is the only CGO build**, and it sits behind the `desktop` build tag. Without the tag, a stub
  `main` builds, so `go build/vet/test ./...` stay CGO-free. It is built natively per OS (`make desktop`,
  plus the `desktop` job in `release.yml`), for darwin arm64/amd64, windows/amd64 and linux/amd64.
  `cmd/console` stays the CGO-free server binary. Wails was rejected: it is a whole framework that
  wants to own the frontend build.
- **The window loads a loopback plain-HTTP listener** (`ServeOptions.LocalUI` → `127.0.0.1:0`,
  `Info.LocalURL`), using the same handler. Why: a webview cannot accept the self-signed cert, the
  cookie's `Secure` flag follows `r.TLS`, and loopback never leaves the machine. The `:8443` TLS
  listener is unchanged, so agents and remote browsers keep working.
- **Data folder: `~/.proctornode` on every OS** (the user's choice), separate from the CLI console's
  `os.UserConfigDir()/ProctorNode`. `--data-dir` overrides it. The dev machine's copy was seeded once from
  `.dev/console` (2026-11-29); after that the two drift apart.
- The first-run admin password is shown in the window, because there is no stdout. In a macOS `.app`,
  `AgentsDir` defaults to the folder holding the `.app`. The app is unsigned (see code signing below).
- **Icon:** `scripts/desktop-icons.sh` generates `cmd/desktop/icon/ProctorNode.{icns,ico}` from the brand
  logo; the outputs are committed, so CI needs no image tools. On Windows, `windres` (part of MinGW) compiles
  `desktop.rc` into a `.syso` at **ID 32512 = IDI_APPLICATION**, because webview loads that ID as the window
  icon. go-winres/rsrc were not used, to avoid adding a tool. Linux: no icon yet (it would need a `.desktop` file).

## Security model
- Console serves **HTTPS by default** with an auto-generated self-signed ECDSA cert (10 years,
  `certificates/` in the data dir). Agents **pin its SHA-256 fingerprint** (`--fingerprint`, or
  TOFU on first contact, stored in `agent.json`). Rotating the cert means re-enrolling agents.
  Plain HTTP only with `--insecure-dev`, except the Chromebook endpoints on :8080 (see ChromeOS).
- Operators: bcrypt passwords, server-side sessions (token stored as SHA-256), cookie `HttpOnly` +
  `SameSite=Strict`. CSRF: mutations must come from the same Origin and carry a JSON body.
- First run creates `admin` with a random password printed once. CLI: `user add|passwd`,
  `setup-commands`.
- **Reassigning accounts (2026-11-27):** no roles are added; any operator can **rename** any account,
  including `admin` (`PATCH /api/users/{id}`), and **reset another operator's password**
  (`POST /api/users/{id}/password`).
  - **Your own password:** it still goes through `/api/me/password`, which asks for the current one.
  - **Renaming:** sessions follow `users.id`, so they survive a rename. Past audit entries keep the old name,
    and the rename is audited as RENAME_USER `renamed from <old>`.
  - **First-run password file:** it is removed once its password logs in **no** account
    (`CleanupInitialPassword`). Checking every account, not just `admin`, means a rename can't leave the file
    behind or delete it early. `OnCredentialsChanged` runs this after any change, reset or rename.
- **Open enrollment (2026-11-27, replaces enrollment tokens):** any agent may `POST /api/agent/register`
  with no token. It lands **pending** and can do nothing until an operator approves it. Approval is the
  gate. Why: the user wanted the setup to be just "curl the installer". The token added a create-and-copy step
  per room and protected nothing the approval step doesn't. Guards on the now-open endpoint:
  - **60 registrations / 5 min per IP** (was 10; a lab behind one NAT shares an IP): every attempt counts, using `auth.Throttle`; over the limit → 429.
  - **`device.MaxPending` = 500**: a new machine over the cap gets 503; known machines still re-register.
  - **Block list** (`blocked_machines`, migration 0005): Reject or Remove+block deletes the device and
    blocks its `machine_id` (403 on register). Unblock is in Settings. This replaces "revoke the token
    to keep a machine out".

  The `enrollment_tokens` table is left unused (no down-migration). `--enroll-token` and the
  `enrollment_token` JSON field are accepted and ignored, so old scripts and agents keep working.
- A device token is issued at registration and stored hashed.
- Re-registration of the same `machine_id` **rotates the token and resets approval** (keeps name and
  room), so a copied machine id can't silently take over an approved device. At worst it sends the
  device back to pending (a nuisance an operator can see, not a takeover).
- Removing a device without blocking revokes its token; its agent re-registers as pending.
- **One-line setup** (2026-11-22, tokenless since 2026-11-27): clients paste a line from Settings → Add devices that fetches
  `/install/linux.sh` or `/install/windows.ps1` (public, fetch audited as INSTALL_SCRIPT_FETCHED).
  Trust for the bootstrap download comes from the pasted line itself: `curl --pinnedpubkey sha256//<SPKI>`
  on Linux, and a `ServerCertificateValidationCallback` comparing the cert SHA-256 on Windows PowerShell 5.1
  (PS 7 ignores that callback, so it fails closed). The script embeds the SHA-256 of the agent binaries and
  then calls `install --server --fingerprint`. The binaries come from
  `agents_dir` (default: the console executable's dir = the `make dist` layout); they are not embedded, which keeps
  the console small. Rejected: `-k` without a pin (a LAN MITM could serve a script that runs as root).
- Discovery beacons (UDP 8081) only provide an address. A pinned fingerprint protects against a
  rogue console, and operator approval protects against rogue agents.

## Landing page (2026-11-27)
- `GET /` (exact) shows a public, server-rendered landing page to anyone **without** an operator session
  (`internal/server/landing.go`). With a valid session, `/` is the operator UI. `/login` always serves the
  SPA, and logout navigates to `/`. Why: so the product (branding, features, setup steps) can be previewed
  and promoted, and the root doubles as a setup hub.
- The setup section uses live data: the pinned Linux/Windows one-liners built for the visitor's Host, the
  Chromebook link and the certificate fingerprint. The page stays **HTTPS-only** (:8080 `/` still
  redirects), because a page served over HTTP could have its pin swapped on the LAN.
- The landing follows the **Obsidian** design system (obsidian-ui skill): tokens, Inter and the icon sprite are
  copied into `internal/server/landing/` and served at `/brand/`. The page uses no inline styles or scripts,
  so the CSP is unchanged. Brand mark: `/brand/logo.svg` (also the SPA favicon).
- **All pages use Obsidian (2026-11-27).** `internal/server/landing/` is the single source, served at `/brand/`.
  - **Operator SPA:** links `/brand/obsidian-tokens.css`, `fonts.css` and `theme.js` from `web/index.html`, and
    does not copy them. Its short variables (`--bg`, `--primary`, …) are aliases of the Obsidian tokens, so pages
    didn't need any markup changes.
  - **Light/dark:** follows a toggle, not the OS. The choice is shared across pages via `localStorage.theme`
    (`ThemeToggle` in `web/src/components/ui.tsx` uses the same contract as `theme-toggle.js`).
  - **Chromebook setup page:** uses `/brand/setup.css`. `/brand/` is also served on :8080, since it contains
    public static files only.
  - **Extension pages:** they can't load console assets, so `blocked.html` inlines the dark tokens. `lock.html`
  stays black on purpose.
- The product preview is an HTML/CSS mock with sample data, not a screenshot, so it is sharp and themed.

## Public website and downloads (2026-11-27)
- **`site/`** is a static page on Vercel (Root Directory `site`, no framework). `build.sh` copies the brand assets from
  `internal/server/landing/` at build time, so there is a single source and nothing drifts. `site/public/brand/` is git-ignored.
- **Binaries live in Vercel Blob** (the user's choice). The repo is private, so GitHub Release assets aren't public.
  - Layout: `releases/<ver>/<bundle>` and `releases/latest.json`. The page fetches the manifest **directly from
    Blob**: Blob sends `access-control-allow-origin: *`, and CSP `connect-src` names the store host.
    - A `vercel.json` rewrite proxy was tried and dropped. Its edge cache served brotli even to clients that
      sent `Accept-Encoding: identity`.
  - Deployed (2026-11-27) with the CLI: project `demithub/proctornode`, https://proctornode.vercel.app.
    - Store `proctornode-releases` (`store_til1flQA8TLavGyA`, public, sin1); host
      `til1flqa8tlavgya.public.blob.vercel-storage.com`.
    - Deploy: run `vercel build --prod` then `vercel deploy --prebuilt --prod` in `site/`. A plain `vercel deploy`
      uploads only `site/`, so `build.sh` couldn't reach `../internal`.
    - The project is also connected to GitHub, so every push to `main` builds. That needs the project setting
      Root Directory = `site` (with "include files outside the root directory" on). Without it the build runs at
      the repo root and fails with `sh: build.sh: No such file or directory` (2026-12-05).
  - Vercel Web Analytics is on (2026-12-05): a script tag for `/_vercel/insights/script.js` in `index.html`. Page views
    are sent to the same origin, so CSP `connect-src` includes `'self'`.
  - The upload script keeps the newest 3 versions. There are no `latest/` copies, which halves storage.
  - Cost: Hobby is non-commercial and has a small transfer quota. Use Pro for commercial branding. R2 is the
    fallback, and switching to it only changes the upload script and the rewrite.
- **One bundle per console platform**, containing the console, all 4 agents, the extension, SHA256SUMS and README.txt.
  Why: one-line setup serves agents from the console's own folder (`AgentsDir`).
- **Compression (measured):** a bundle is 47.7 MB raw. It is 20.3 MB as zip or tar.gz, and **10.2 MB as tar.xz -9e**.
  - Linux/macOS use `.tar.xz`. Windows uses `.zip` (about 19 MB), the only archive format Windows 10 opens natively.
  - The whole release is about 77 MB.
  - **No UPX**: antivirus flags packed binaries, which would be fatal for an agent that locks screens and injects input.
- **Releasing:** push a `v*` tag. `release.yml` runs `ci.yml` (now `workflow_call` too; branch pushes only, not tags),
  then publishes. It needs the GitHub secret `BLOB_READ_WRITE_TOKEN`.
- The Makefile sources nvm only if it exists, so `make dist` also works on CI runners.

## Behaviour defaults (PRD left them open)
- Heartbeat every 5 s. **Offline** after 15 s with no heartbeat (sweep every 5 s) or when the
  socket closes.
- **Warning**: CPU or RAM > 90% sustained for 60 s, or disk > 95% (instant). Values are in
  `device.DefaultThresholds`; they are not configurable yet.
- Live telemetry is kept in memory only. The DB stores the device record + `last_seen`.
- Ports: 8443 HTTPS, with 8080 redirecting to it (the PRD's `http://host:8080` still works),
  UDP 8081 for discovery. `--insecure-dev` serves HTTP on 8080.

## Commands (MVP 2a)
- Console → agent `command` envelope, with the result correlated by `Envelope.ID`. Pending requests
  live in `agentHub` and fail immediately when the agent disconnects. Timeout is 10 s (15 s for
  processes).
- `POST /api/actions {action, device_ids | room_id}` always returns 200 with one result per device:
  `ok | offline | unsupported | not_approved | not_found | error`. Check order: approved →
  online → capability (offline comes first because a device that never connected has reported no
  capabilities). The UI mirrors this in `web/src/actions.tsx`; keep the two in sync.
- Restart/shutdown: the agent acks, then runs after 3 s. Windows uses `shutdown.exe /f /t 0`
  (closes apps without asking, because the operator already confirmed). Linux uses
  `systemctl reboot|poweroff`, and reports the power capability only when running as root.
  macOS: unsupported.
- The process list samples CPU twice, 1 s apart, normalised to total capacity (like Task Manager).
  Killing processes is deferred to MVP 4.
- Audit: one entry per device per action, recording its result.

## File distribution (2b)
- The agent **pulls** from `GET /api/agent/transfers/{id}/content` (device token, target-only). It uses
  `http.ServeContent` Range requests to resume, writes to `.name.part`, checks SHA-256, then renames
  atomically. Downloads run one at a time, with up to 5 attempts and backoff.
- Offline targets stay `queued`. **Every unfinished transfer is resent on connect**, and the agent
  reports `done` at once if it already has the file, so a lost "done" message heals itself.
- Status only moves forward: a late progress message never undoes `done`. Uploads are streamed raw
  (`POST /api/files?name=`, `application/octet-stream`, which the CSRF guard also accepts), 4 GiB max.
- Default destination: Windows `%PUBLIC%\Documents\ProctorNode`, Linux `/var/lib/proctornode/files`,
  macOS dev `<data-dir>/files`. The agent flag `--files-dir` overrides it.

## Session helper and lock (2c)
- The service spawns `proctornode-agent session-helper` in the active session. Windows uses
  `CreateProcessAsUser` with `lpDesktop=winsta0\default`; Linux uses `loginctl` plus
  DISPLAY/XAUTHORITY read from a user process's `/proc/*/environ`.
- IPC is **length-prefixed frames over the child's stdin/stdout** (`internal/helperipc`): JSON plus
  binary tiles. The helper exits, unlocking and hiding the banner, when stdin closes.
- The supervisor polls every 5 s, respawns with backoff (crash-loop guard: an exit under 10 s doubles
  the delay), and restarts on a user change.
- **Lock is desired state**: `devices.lock_desired/lock_message` on the console (truth, resent on every
  connect) and `agent.json` on the agent (re-applied when the helper starts or after a reboot).
  Offline devices, or devices where nobody is logged in, get `queued` plus a note.
- **Deviation from the plan:** capabilities are static per platform (Windows and Linux: lock, screen,
  input). Runtime problems such as Wayland, no session or a missing helper show up as
  `telemetry.lock_note` or `screen.info.error`, instead of a dynamic capabilities event.
- **Windows capture reads a DIB section, not `GetDIBits`** (2026-12-26). `GetDIBits` must not be used on a bitmap
  selected into a DC; a client reported "GetDIBits failed", and the cached objects made every retry fail too.

## Keep awake (2026-11-27)
- **Operator toggle** per device, selection or room: the actions `keep_awake`/`allow_sleep`. The desired state is
  stored in `devices.keep_awake` (migration 0006), resent on every connect and kept in `agent.json`/extension storage,
  so it survives reboots and console outages, like lock.
- **OS APIs, not cursor jiggling** (the user suggested moving the mouse after 2 idle minutes; rejected). Jiggling
  fights the student's input, needs input injection (impossible on Chromebook and Wayland), and doesn't stop every
  sleep path. What is used instead:
  - **Windows:** `SetThreadExecutionState`, system + display, on an OS-locked thread in the service, plus display
    in the session helper.
  - **Linux:** `systemd-inhibit --what=sleep:idle … cat` fed by a pipe, so an agent crash releases it, plus the
    X screensaver reset every 30 s and DPMS off in the helper.
  - **ChromeOS:** `chrome.power.requestKeepAwake('display')`.
- **Limit:** closing the lid still sleeps. That needs a power plan or the Admin `LidCloseAction`.
- Agents too old to support it report the capability as false; the desired state is still stored and applied
  after an update.

## Agent self-update (2026-11-27)
- **Operator action `update_agent`** (bulk, a room, or a single device) → `agent.update {path, sha256}`. The console
  names its **own** build `/install/agent/<os>-<arch>` (the files the setup one-liner installs, from `agents_dir`).
  The agent joins the path with its pinned `ServerURL`, so it never downloads from anywhere else.
- **Why not reuse Send File** (the user's first idea): Send File only places files. Making it run them would turn it
  into a general "run any file on every PC" channel, and the operator would have to pick the right binary for each
  OS and arch by hand.
- **Agent steps:** ack → download `<exe>.new` → SHA-256 → **smoke test `<new> version`** (catches a wrong-arch or
  broken build before it takes down the fleet) → swap → `os.Exit(3)`.
  - **Swap:** Linux renames over the file. Windows renames the running exe to `.old` first; it is deleted on the next
    start.
  - **Restart:** comes from the service manager (systemd `Restart=always`, the Windows recovery action
    `OnFailure=restart`). The desired lock, keep-awake, screen and policy are re-applied as after any restart.
  - **Failure:** the old binary stays and an `agent.update_failed` event is audited as AGENT_UPDATE_FAILED.
- **Outdated detection is by hash, not version string:** Hello carries `binary_sha256` (stored in
  `devices.agent_sha256`, migration 0007). `update_available` = the console has a build for that platform and its
  hash differs. Dev builds are all named "dev", so version strings can't be trusted.
- **Exam guard:** devices in a room whose exam is Running or Finishing get `error` and no update. A restart drops the
  agent for about 5–10 s and restarts the desktop helper. Ready is allowed.
- **Capability `self_update`** = the same rule as power: the Windows service, or root on Linux; never macOS.
- **One-time catch:** agents older than this feature lack the command (shown as "agent too old"). Re-run the setup
  line once per PC.
- **Not verified on real machines yet:** in particular, check that `os.Exit` from the Windows service triggers the SCM
  recovery restart.
- **Chromebooks: one-click update (extension 0.5.0, 2026-11-27).** Full auto-update is impossible on unmanaged
  Chrome:
  - an extension can't write its own folder;
  - MV3 forbids loading code from a server;
  - Chrome accepts updates and `.crx` files from outside the Web Store only through Google Admin policy.

  How it works:
  - **Sending:** `update_agent` on a chromeos device sends `agent.update {version}`, the version of the console's
    embedded `manifest.json`. `update_available` = that version is newer than `agent_version` (dotted compare).
  - **Update page:** the extension opens its own `update.html`. Its page can write the extension folder through the
    **File System Access API** once the user picks it (`showDirectoryPicker`, read-write). The handle is kept in
    IndexedDB (`pn-update`), and the page checks that the folder's manifest name is "ProctorNode Agent".
  - **Writing:** the page fetches `/install/chromebook.json` (every file in base64 + `config.json`, the same files as
    the zip via `chromebookFiles`), writes `manifest.json` last, then calls `chrome.runtime.reload()`.
    - If `queryPermission` is already granted, it runs with no click.
    - Otherwise it's one click plus Allow (first time: also pick the folder).
  - **Safety net:** `checkUpdate()` (on start and on the 30 s alarm) reloads if a newer `manifest.json` is on disk.
    That also covers the manual route (zip + Replace), the fallback link on the page. It skips this while an exam
    is active, and closes the page after the reload.
  - **Never Remove + re-add:** that wipes `chrome.storage` (device id/token), so the device comes back as pending.
  - **Not verified on a real Chromebook yet:**
    - whether the ChromeOS picker allows the folder under MyFiles/Downloads;
    - whether Chrome keeps the permission between updates;
    - whether the disk manifest is read fresh.
  - 0.4.0 was an intermediate version that only opened the console's manual page and was never deployed.
  - **Declined (user, 2026-11-27):** a public landing page with an unlisted **Chrome Web Store** listing, the only
    zero-touch channel on unmanaged Chrome (a public download page alone changes nothing). Reasons: no Google
    developer account or review, everything stays local, and the console address stays baked into the zip.
    Don't re-propose unless the constraints change.

## Remote screen and control (3)
- Measured on an M-series Mac: 1280×720 keyframe 27 ms (worst-case noise), typical small change
  0.36 ms, 1080p→720p scaling 10.7 ms. Focus at 15 fps is about 20% of one core; expect 2–3× that on
  old lab PCs.
- Tiles are 64×64 JPEG, with a per-tile seq check in the browser so stale tiles never overwrite newer
  ones. `screen.info` resets the seq table after a helper restart.
- The console reference-counts viewers per device and requests the best profile any viewer wants.
  The last viewer leaving sends `screen.stop`, so **nothing is captured while nobody watches**. A
  slow viewer drops tiles and triggers a keyframe (limited to 1/s).
- **Deviation from the plan:** remote sessions start over the screen WebSocket (`remote.start`)
  instead of a POST endpoint, so input is accepted **only from the connection that owns the
  session**. One controller per device; the session ends when the viewer closes, the agent
  disconnects, or after 10 min idle. Audited as REMOTE_SESSION_STARTED/ENDED (with duration).
- **Live wall (2026-11-27):** screen capture is **desired state on the agent**, like lock. The supervisor keeps
  the requested `ScreenParams` and re-sends `screen.start` to every helper that starts. A wall opened before
  students log in, a logout/login, or a crashed helper therefore resumes with no reload.
  - With no helper, `screen.start` still returns OK and the viewer sees a reason ("No user logged in…") as
    `screen.info.error`. A helper exiting mid-stream sends "Desktop helper restarting…", so a frozen frame never
    looks live.
  - **Heartbeat:** agents (native and Chromebook) send a full frame at least every **10 s** even when idle. This
    repaints dropped tiles and lets the UI tell idle from dead. The UI shows a LIVE dot, or "Not updating · N s"
    after **25 s** without a frame, and then requests a keyframe.
  - **Console:** `syncCapture` serializes screen.start/stop per device and sends the state as it is at send time.
    Before, a stop and a start from separate goroutines (a wall switching pages) could arrive in the wrong order.
    `TestScreenViewerSwapEndsCapturing` guards this, but it doesn't reliably reproduce the old race.
- Keys are sent as physical `KeyboardEvent.code` and mapped to Windows VK / X11 keysym tables in
  `platform/keymap.go`. The client's own keyboard layout decides the character.

## ChromeOS agent (3b)
- MV3 extension in `extension/`. A browser WebSocket can't send headers, so credentials go in a
  subprotocol entry `pn-auth.<base64url(id:token)>` next to `proctornode`, and the server echoes
  only `proctornode`. Bad credentials are detected by probing an authenticated endpoint for 401,
  because the browser hides handshake status codes.
- v1 capabilities: monitoring, tabs as processes, lock (fullscreen window, weak), downloads to
  `Downloads/ProctorNode` (no SHA-256 check is possible), URL policy. No power or input.
- **Screen (0.2.0, 2026-11-27): active tab only**, via `chrome.tabs.captureVisibleTab`. Why: there's no prompt
  and it works on managed and unmanaged devices. `desktopCapture` shows the whole screen but needs a share
  dialog every session, which a student can cancel. The whole frame is sent as **one tile at (0,0)** in the usual
  `FrameHeader`, so the console and web UI need no change. It runs at ≤2 fps (Chrome's limit is 2 captures/s),
  and a frame whose dataURL hasn't changed is skipped unless a keyframe is pending. On `chrome://` pages or apps,
  `screen.info.error` is set and clears by itself.
- **Site blocking (0.2.0, 2026-11-27):** while an exam is **Running** (`policy.active`), the extension
  installs declarativeNetRequest dynamic rules. Allow-list: redirect every main_frame to `blocked.html?host=`,
  block sub_frames, and add priority-2 allow rules for the globs plus the console host. Block-list: redirect and
  block the listed globs. Only page loads are judged, so CDNs keep working. Wildcards in the rules match host
  characters only (`[^/?#@:]`), so `*.x.com` can't match a path. Tabs already open on bad hosts are
  redirected by the 5 s policy check. A tab sitting on `blocked.html?host=X` counts as a violation on X, so
  attempts still alert. Rules persist in Chrome, so `start()` reconciles them with the stored policy.
  Known holes: incognito/guest windows (the extension isn't there) and removing an unpacked extension. Fix
  these with Admin policy (see `extension/README.md`).
- Managed Chromebooks: TLS trust comes from the admin pushing `console.crt` as a CA via Google Admin;
  there's no fingerprint pinning in the browser.
- **Unmanaged Chromebooks, no Google Admin (2026-11-27):** open `http://<console>:8080/chromebook`
  and download `/install/chromebook.zip`. The zip is the embedded extension (`extension/embed.go`) plus a
  `config.json` with `server_url` = `http://<Host>`. Then Developer mode → Load unpacked.
  `chromeapi.js` uses the managed policy if it sets `server_url`, else the bundled `config.json`.
  - Why plain HTTP: a browser can't pin a self-signed cert, and the current cert isn't a CA. Importing
    it on each Chromebook may be refused, and changing it would force every agent to re-enroll. The user
    chose HTTP for simplicity. The :8080 listener (`server.PlainHandler`) serves **only** `/chromebook`,
    the zip, `/brand/` (public theme assets) and `/api/agent/{register,ws,transfers}`; everything else redirects to HTTPS, so operator
    logins never go over HTTP. On the HTTPS port, `/chromebook` redirects to :8080.
  - Accepted costs: Chromebook traffic (device token, tabs, files) is cleartext on the LAN, and a student
    can remove an unpacked extension (the device then shows offline).
  - Why there's no `.crx` download: unmanaged Chrome refuses CRX installs from websites.
- `csrfGuard` skips the Origin check for `/api/agent/*`. Agents use device tokens, not cookies, and the
  extension's POST carries `Origin: chrome-extension://…`.

## Windows 7 / 8.1 agents (2026-11-28)
- **Decision:** the user chose to support Windows 7 SP1 / 8.1 clients rather than reject them. Windows 8.0 is not
  supported (upgrade to 8.1); the console itself still needs Windows 10+.
- **Why a separate build:** official Go ≥ 1.21 binaries don't start on NT 6.x. The `windows7-amd64` and
  `windows7-386` agents are built with **XTLS/go-win7** `patched-1.27.4`, pinned by SHA-256 per host in
  `scripts/go-win7.sh`. `make` and `make dist` always build them and fail if they can't. To bump the
  version: review the fork's diff first, then update VERSION and every SUM together.
  - Fork baseline: Win7 SP1 + KB3125574 (or updates to April 2016) + KB4474419 + KB4490628; 8.1 + KB2919355.
- **Platform choice:** `agentPlatform` sends Windows devices whose `os_version` is NT 6.0–6.3 to `windows7-<arch>`
  (`legacyWindows` in `internal/server/install.go`), with no database field. It applies to setup and **Update
  agent**, and a PC upgraded to Windows 10 moves to the regular build on its next update. There's no 32-bit
  Windows 10 build.
- **Setup line and `install.ps1.tmpl` must stay PowerShell 2.0-safe:** TLS 1.2 as `[Net.SecurityProtocolType]3072`
  (.NET 3.5 has no `Tls12` name; that was the reported error), `Net.WebClient` instead of `iwr`, a .NET SHA-256
  instead of `Get-FileHash`, and `2>&1 | Out-Null` instead of `*>`. `install_test.go` guards these. .NET 3.5 still
  needs the 2016 TLS 1.2 update; otherwise use the manual install.
- **Windows 7 setup line (2026-11-28):** on real Windows 7, the regular line failed with
  `cannot convert value "3072" … Ssl3, Tls`, because PowerShell 2.0's .NET 3.5 had no TLS 1.2.
  `SetupCommands.Windows7` (`BuildWindows7Command`) avoids .NET TLS entirely:
  - it downloads `windows7-<arch>` from the plain listener and checks it against SHA-256 values embedded in the
    line (copied over HTTPS, so integrity holds);
  - it then runs `install --server https://… --fingerprint …`.
  - `PlainHandler` serves `/install/agent/windows7-*` only.
  - The line changes whenever the agent builds change.
- **Not verified yet:** none of this has run on real Windows 7/8.1 (no VM in CI), and the fork toolchain build was
  not run locally either.

## Browser agent on every OS (2026-11-28)
- **Decision:** the user chose **standalone**. The extension also runs in desktop Chrome/Edge (Windows, macOS,
  Linux) as its own device, and a PC runs either it or the native agent, never both. Merging the two into one
  device (companion mode) was rejected as several days of pairing work.
- **Extension 0.6.0:**
  - It sends `agent_type: "browser"` and the real `os` from `chrome.runtime.getPlatformInfo`.
  - New machine ids are prefixed `ext-` off ChromeOS; stored `cros-` ids are kept, so nothing re-enrolls.
  - The console's `browserAgent()` (Go, `update.go`) and `isBrowserAgent()` (web, `format.ts`) accept
    "browser" and the old "chromeos" everywhere the type used to be checked.
  - `agentPlatform` returns "" for browser agents, so a browser agent on Windows is never sent the native `.exe`.
- The setup page `/chromebook` is OS-neutral, with an alias at `/browser`.
- Known desktop limits: only that browser is seen or blocked, and lock is a fullscreen window that Alt+Tab
  escapes. `enterprise.deviceAttributes` stays in the manifest; desktop Chrome ignores it and the calls are
  try/catch-wrapped.
- **Chrome/Edge 109+ (0.6.1):** `minimum_chrome_version` was 116 only because WebSocket traffic keeps an MV3
  worker alive from 116. Windows 7 / 8.1 stop at 109, so the minimum is now 109.
  - On versions before 116 (`needsKeepalive` in `protocol.js`), `background.js` creates an offscreen
    `keepalive.html` (reason `BLOBS`: `WORKERS` and `hasDocument()` didn't exist in 109) that sends a
    runtime message every 20 s.
  - Accepted cost: on 109 the worker is still restarted every 5 minutes, and the agent reconnects.
  - **0.6.2:** with only `runtime.sendMessage` as the ping, Chrome 109 PCs still reconnected every ~30 s (console
    log, 2026-11-28), and some stayed offline 10–20 s each time. The offscreen page now uses
    `navigator.serviceWorker.ready → active.postMessage` (a real service-worker event, which resets the idle timer),
    and `background.js` has a `message` listener. sendMessage stays as a wake-up path.
  - Chrome's frozen user agent says "Windows NT 10.0" even on Windows 7. The OS label uses
    `userAgentData.platformVersion` instead (0.1 = 7, 0.3 = 8.1, ≥ 13 = 11).
  - New extension files must also be added to `extension/embed.go` and the Makefile `extension` zip list
    (the Makefile list had also been missing the blocked/update pages).
- **Not verified yet:** loading it unpacked in desktop Chrome/Edge (does Chrome only warn about the ChromeOS-only
  permission, or refuse?).

## Proctoring (4)
- **Editing active exams (2026-11-27):** Ready, Running and Finishing exams can still change their **name and
  rules** (mode, apps, websites) via `PATCH /api/exams/{id}` → `UpdateRules`. The new policy is pushed to the
  room at once, and the audit records a `+x -y` diff. Room, files and lock options are fixed after Preparing,
  because they were already acted on at Ready. Completed exams are read-only; a resume (completed → running)
  is the only way back.
  - **Alert center (2026-11-27):** rule warnings show on every console page (`web/src/components/AlertCenter.tsx`
  in the Shell), not only on the exam page. It is seeded from `GET /api/alerts/open` (open alerts of running
  exams) on sign-in and on each live reconnect, then follows `alert.new`/`alert.updated`. Live alert payloads
  carry `exam_name`/`exam_mode` (not stored).
  - **Grouping:** alerts are grouped by exam + kind + name, and one decision covers the group: Allow, and Ack
    with `{"all_matching": true}`, use `AcknowledgeMatching`. The per-device Acknowledge on the exam page stays
    single.
  - **Notifying:** a beep (WebAudio, mutable per browser) and the tab title `(n) ProctorNode`. Desktop
    notifications are opt-in through a button, never prompted on load.
- **Allow from an alert:** `POST /api/exams/{id}/allow {alert_id}` covers `unlisted_app`/`unlisted_url` in
    allow-list exams. It is a server-side append (compare-and-set on the settings JSON, so concurrent clicks
    don't lose items), then pushes the policy and acknowledges the alert.
- **Undo an Allow (2026-11-28):** `POST /api/exams/{id}/revoke {alert_id}` → `exam.Store.RevokeItem`, the same
    compare-and-set as Allow but removing the item (case-insensitive). It pushes the policy and audits
    "blocked … again (undid Allow)", and it doesn't un-acknowledge alerts (new attempts raise new ones). In the UI:
    an Undo button in the exam page's note and a 60 s "Allowed X · Undo" toast in the alert center (the
    warning card itself disappears once its alerts are acknowledged). For anything older, use **Edit rules**.
- Lifecycle: preparing → ready → running → finishing → completed, plus ready → preparing. Status
  changes are compare-and-set, and **one active exam per room** is enforced.
  - **Resume (2026-12-12):** completed → running is allowed. It needs a room with no other active exam
    (same check as Ready), keeps `started_at`, clears `ended_at`, re-pushes the active policy and the
    Running lock state (unlock) to the room, and audits `EXAM_RUNNING` with detail `resumed; …`. The CSV
    report covers the whole exam across resumes (audit matched by exam name, alerts by exam id, no time window).
- Ready pushes the policy (inactive), sends the exam files and optionally locks. Running unlocks
  and activates the policy. Finishing optionally locks. Completed and preparing clear the policy
  and unlock. Each step reuses setLock, transfers and policy push. Devices that connect later get the
  room's current policy and lock state.
- Policy: case-insensitive process-name globs; `chrome` also matches `chrome.exe`. **Allowlist only
  judges processes owned by the logged-in user** (no false alarms from system services). The agent
  reports **new** violations only, and again if an app is closed and reopened. **Alerts only, never
  kill.** On ChromeOS the rules are URL host globs over open tabs, and since 0.2.0 they are also
  **blocked** while the exam runs. Blocking a page is low-risk, unlike killing a process, which could lose work.
- **Website rules on native Windows (2026-12-25):** the user chose Chrome/Edge machine policies over "extension
  only" and "alerts only". `policy.WebFilters` converts the host globs; `platform.WebPolicy` writes them to HKLM
  `URLBlocklist`/`URLAllowlist` under value names from 900001, so the school's own entries (1, 2, …) stay.
  - Filters outlive the process, so they are cleared when the policy clears, the agent stops, the console rejects
    the device, and on `uninstall`; they are re-applied at agent start.
  - **Open browsers reload through `--refresh-platform-policy`** (Chromium 142+), run by the session helper as the
    logged-in user for each open Chrome/Edge. On a real Windows 11 PC neither `RefreshPolicyEx` nor `gpupdate /force`
    had any effect, and this switch did, in Chrome. **Edge is not verified.** Older browsers (Chrome 109 on Windows 7)
    follow on restart or after about 15 minutes; force-closing them was rejected, as it could lose answers.
  - On stop the order matters: clear the rules, refresh, then end the helper, or sites stay blocked.
  - **Attempt alerts:** Chromium titles its blocked page with just the host, so while an exam runs the session helper
    reads Chrome/Edge window titles once a second (`policy.BlockedPageHost`) and the service judges the host
    (`policy.EvaluateSites`). Only hosts leave the helper, and only during an exam. Chosen over UI Automation of the
    address bar, which also sees half-typed text. Known gap: only the active tab, and only if it stays about a second.
    Seen working on a real Windows 11 PC.
  - Limits: open tabs stay until the next load, Firefox and Linux are not covered.
- **Stop code (2026-12-25):** the user wanted stop/remove lines on the public page that non-operators can't use. One
  code for all devices, changed in Settings (`settings.stop_code`, migration 0009); it replaced per-device codes the
  same day at the user's request. It starts random. The agent gets its SHA-256 in `Welcome` and checks it offline, so
  it works while the console is down, and an offline PC keeps the old code until it reconnects.
  - The hash goes only to **approved native** agents: it is shared and can be cracked offline, while anyone can
    register and a student can inspect the browser extension. So a new pending PC stops without a code.
  - Typed at a prompt, not part of the line, so the line is the same for all.
  - It can't stop an administrator (`Stop-Service`); the answer to that is standard accounts for students.
  - Installers replace an old agent through the OS service manager, because `uninstall` now asks for the code.
  - The hash is dropped when the console rejects the device, but **not** when `--server` or `--fingerprint` changes:
    otherwise `install --server x` would be a way around the code. The new console's code replaces it.
- The exam policy is also pushed on **approve and room change**, not only on connect. Before 2026-12-25 a PC
  approved after connecting got no rules at all.
- Readiness = online and helper running (ChromeOS exempt) and |clock skew| ≤ 5 s and policy confirmed
  and exam files done.

## Field readiness (phase 5)
- **File logs:** stderr plus a size-rotated file (10 MB × 5, own rotator in `internal/logging`).
  Console: `<data>/logs/console.log`. Agent: `<agent data>/logs/agent.log`. This is essential
  because a Windows service's stderr is discarded. The first-run admin password is printed to stdout
  only, never written to the log file.
- `proctornode-agent selftest [--input]` is the first thing to run on a real PC: PASS/FAIL per
  desktop feature, a screenshot, and the service's helper status read from the agent log.
- `-tags desktoptest` suites (`internal/platform/desktop_*_test.go`) exercise the real OS APIs:
  Windows desktop, Xorg session or Xvfb. CI runs them (Linux under Xvfb; the Windows job is
  `continue-on-error`).
- **Login throttling is per IP only** (5 failures / 5 min → 5 min lockout, 429 + Retry-After).
  **Deviation from the plan:** no per-username lockout. In an exam room it would let a student lock
  the operator out of `admin` on purpose.
- Backups use `VACUUM INTO` (consistent while running): daily automatic, 7 kept in `<data>/backups`,
  plus the `backup --out` CLI. Restore = stop the console and replace the file.
- Operators UI: list, add, delete (never yourself, never the last one); change own password (needs
  the current one; other sessions end, this one gets a fresh cookie). Everyone is still admin.

## Device name, messages and exam report (2026-12-05)
- **Device name on the client** comes from the server, never from the agent: `lockText` in
  `internal/server/actions.go` prefixes the admin-set name to the lock text and to messages. This works on
  old agents too, because they render the lock message as-is. A rename while locked re-pushes the lock.
- **Send message** (`notify` action → `notify.show`, capability `notify`):
  - Live only. It is not stored, and offline devices don't get it later.
  - Shown for 15 s.
  - Windows and Linux reuse the remote-assistance banner. The helper's `banner` type restores the remote
    text afterwards, so there is no second window.
  - The browser agent opens a small popup window (`notify.html`, text from the URL as `textContent`) instead of
    `chrome.notifications`, so no new manifest permission is needed. Extension 0.7.0.
- **Exam report**: `GET /api/exams/{id}/report.csv`, alerts plus audit, oldest first.
  - Audit entries are matched by exam name. A rename loses older entries; add `exam_id` to `audit_log` if that matters.
  - Cells starting with `= + - @` get a leading `'`, because names come from student machines.

## Console moved to a new IP (2026-12-05)
- **Identity = the cert fingerprint**, which survives an IP change. The cert is never regenerated.
  Agents switch only when the new address proves to be the same console, and they change **only the
  URL**: the device id, token and pin are kept, so there is no re-approval.
- **Native agent**: after 3 failed connects in a row (not 401), it listens 10 s for a beacon with the pinned
  fingerprint (`discovery.ListenFor` skips other consoles), then updates `server_url` (`Agent.relocate`). TLS
  still checks the pin.
- **Browser agent**: there is no UDP in MV3, so after 3 failures (at most once a minute) it scans the old IP's
  /24 on the same scheme and port for `GET /api/agent/identity` (public, CORS `*`; the same data the beacon
  broadcasts).
  - It stores `found_url` and `found_for` (the configured URL it overrides). A new policy URL voids them.
  - When `config.json` catches up (a self-update downloaded from the moved console writes its new host),
    the enrollment is kept.
  - The fingerprint is remembered after each connect (`console_fp`). A plain-HTTP-only console has no
    fingerprint, so there is no scan.
  - Hostnames are not scanned.
- **Limit:** over plain HTTP, a LAN host could fake the identity reply and receive one device's token. This
  is the same exposure plain-HTTP enrollment already has.
- **Setup lines** use the console's addresses at request time (`Server.LiveURLs`), not those at startup, so
  they follow an IP change without a restart. They still contain an IP: a new PC needs one for its first download.
- **Advice to operators:** a DHCP reservation for the console PC (README).

## Load harness (2026-12-12)
- `make loadtest` runs `internal/server/load_test.go` (build tag `loadtest`, so `make test` never builds it) at
  N=40, then at N=80 with CPU, mutex and block profiles saved in `.dev/loadtest/`. Env vars: `LOAD_N`, `LOAD_V`
  (operators, default 3), `LOAD_DURATION` (default 60s), `LOAD_TILES` (changed tiles per frame, default 3).
- It reuses `newHarness` with an httptest TLS server swapped in, plus `connectAgent` and `openViewer`. Each
  operator watches every device in 25-device sockets (`maxScreenStreams`). CPU, heap and goroutine counts cover
  the whole process, simulated clients included.
- Two runs on an M-series Mac at N=80 (V=3): 0.39–0.47 cores, heap peak 21–31 MB, RSS 77–81 MB, about 1700
  tiles/s in and 5000/s out, 0.5–1.4 % of tiles dropped, tile delay p99 47–111 ms, no disconnects and no SQLite
  busy errors. The results vary a lot between runs, so compare several runs, not one. Main
  costs: one TLS write syscall per tile per viewer, and full-frame bursts. All agents get `screen.start` at the same
  moment, so their 10 s full frames line up and most likely overflow the 512-message viewer queue (inferred
  from about 20 lag keyframes in 60 s, roughly one per socket per burst; not measured directly).

## Cloudflare Tunnel (2026-12-25)
- **Decision:** operators **and** agents may reach the console through a tunnel, set by `public_url`.
- **Trust:** the edge certificate rotates, so it can't be pinned. Agents store `public-ca` in the fingerprint field
  (`tlspin.PublicCA`) and use normal CA + hostname checks. It is explicit, never a fallback from pinning or trust
  on first use, and it skips the LAN beacon search. LAN agents are unchanged.
- **The request's Host decides** what setup lines show: the public host gets unpinned HTTPS lines, any other host
  gets the pinned ones.
- **`CF-Connecting-IP`** is trusted only for the public host from a loopback peer, so `cloudflared` must run on the
  console PC.
- **Not tuned yet:** stream quality and the 2048-message viewer queue, which can lag by seconds on a slow link.
  Measure through a real tunnel first.
- **Screen data is paced by acks (2026-12-26).** Four Windows PCs behind one tunnel uplink dropped 25 times in 28
  minutes while Chromebooks (≤2 fps) stayed up. A tile write had a 5 s limit, and `coder/websocket` closes the whole
  connection when a write times out; heartbeats also queued behind buffered tiles. Reproduced by
  `TestScreenOnSlowLinkStaysOnline` (32 KB/s proxy).
  - The console sends `screen.ack` (running total) every **32 KB**; the agent holds tiles while more than **128 KB**
    is unacked. That blocks the helper's pipe, so it captures fewer frames instead of queueing old ones. 128 KB is
    about 2.5 MB/s at 50 ms round trip, and 4 s of lag at 32 KB/s. Raise it only with a measured need.
  - `Welcome.ScreenAck` announces it, so old agents and old consoles still work together. Native agents only: the
    Chromebook agent already sends ≤2 fps.
  - Screen data counts as a sign of life (`Registry.Touch`); the 15 s offline limit is unchanged.
  - "agent disconnected" in the console log now has the reason (`err`).
  - Still open: a cheaper profile (smaller, lower quality) for slow links. Measure on the real PCs first.

## Installable web app and bulk remove (2026-12-26)
- **Install only, no service worker (user's choice):** the console is useless offline, and a cached UI could outlive
  a console update. Browsers offer install only with a trusted certificate (tunnel or trusted `console.crt`).
- `start_url` is `/login`, not `/`: `/` shows the landing page to anyone signed out.
- The manifest and icons are in `/brand/`, which the tunnel setup already bypasses in Cloudflare Access; browsers fetch
  manifests without cookies. It is named `.json` because Go has no built-in type for `.webmanifest`.
- **Bulk remove loops over the single-device endpoints** in the browser (`RemoveDialog`), so audit, disconnect and
  broadcast stay per device. Approved devices only; pending ones are still rejected one by one.

## Deferred (with reason)
- H.264/VP8: needs CGO. JPEG tiles are enough on a LAN.
- macOS agent: needs CGO and TCC permission prompts; not a target.
- Wayland lock, screen and input: the portal asks the user every session.
- Multi-monitor selection, clipboard, session recording (PRD §8 "Later").
- Killing processes: alerts only; automatic kills risk damage mid-exam.
- Wake-on-LAN, mDNS discovery, GoReleaser/CI.
- ChromeOS full-desktop capture (Android apps, Files): would need `desktopCapture` and a share prompt. Deferred; tab capture is enough for now.
- **Code signing: required before a wide Windows rollout.** A keyboard hook plus a service spawning
  processes looks like malware to AV and SmartScreen.
- Lock does not block Ctrl+Alt+Del or a TTY switch. It's a deterrent by design.

## Promo video (2026-11-28)
- **Moved 2026-12-16**: video production is centralised in Postly (`npm run video:new -- --project <name>`); this repo no longer has `video/`. The old folder (renders, snapshots) is kept at `Postly/video/out/<repo>/legacy-video/` and in git history. This section is history.
- **`video/`** is a Remotion 4 project (cartoon-story-video template): `npm run render` writes `out/story.mp4`
  (1920×1080) and `out/story-vertical.mp4` (1080×1920). Bubbles are in Bahasa Indonesia; the real site stays English.
- It shows the real `site/public` page: `scripts/sync.sh` runs `site/build.sh`, copies the page into `public/site/`
  and rewrites the root-absolute `/brand/` and `/site.css` paths to relative ones (also in `theme-toggle.js`).
  It **drops `download.js`**, because it fetches the live release manifest from Blob, so renders would depend
  on the network.
- The story has no business-voice lines. Beat 4 is Download, then Run it, with the Linux commands from the page.
  Every bubble claim is quoted from the site; keep it that way when the page changes.
- **Blocked-site scenes (2026-11-28):** after Download, `Diblokir` (a student, teal hoodie, hits "Site blocked") and
  `Alert` (the teacher's Screen Wall zooms to the alert toast, then clicks "Keep blocked"). They use real console
  screenshots in `video/public/shots/`, shown by `ShotLaptop` (camera keyframes in image pixels). Total 55.5 s.
  The user chose to show them **unblurred**, although they contain real exam screens, the UT logo, a room name
  and an IP: think before committing or publishing them. Keep camera boxes inside the shot (dark border at the edge).

## Gotchas
- Fake-agent tests must wait for a *specific* command (`fa.next(match)` / `fa.all(...)`): approved
  agents also get `lock.set` and `policy.set` pushes on connect, concurrently.
- One pixel can disappear when a frame is scaled down. Screen tests change a block of at least
  32×32, not a single pixel.
- httptest does not track hijacked (WebSocket) connections: `CloseClientConnections` will not drop
  them. Tests that need an agent disconnected must go through the operator API.
- The developer shell is zsh with `noclobber`: use `>|` to overwrite files in commands.
