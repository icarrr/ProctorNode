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
- Build: Makefile only. GoReleaser and CI are deferred until there are releases.

## Security model
- Console serves **HTTPS by default** with an auto-generated self-signed ECDSA cert (10 years,
  `certificates/` in the data dir). Agents **pin its SHA-256 fingerprint** (`--fingerprint`, or
  TOFU on first contact, stored in `agent.json`). Rotating the cert means re-enrolling agents.
  Plain HTTP only with `--insecure-dev`.
- Operators: bcrypt passwords, server-side sessions (token stored as SHA-256), cookie `HttpOnly` +
  `SameSite=Strict`. CSRF: mutations must come from the same Origin and carry a JSON body.
- First run creates `admin` with a random password printed once. CLI: `user add|passwd`,
  `token create`.
- Enrollment tokens are **reusable until expiry or revoke** (one token per room deployment) and
  stored hashed. A device token is issued at registration and stored hashed.
- Re-registration of the same `machine_id` **rotates the token and resets approval** (keeps name and
  room), so a copied machine id plus an enrollment token can't silently take over an approved device.
- Removing a device revokes its token. If its agent still holds a valid enrollment token it
  re-enrolls as pending, so **revoke the token to keep a machine out**.
- **One-line setup** (2026-11-22): clients paste a line from Settings → New token that fetches
  `/install/{token}.sh|.ps1` (public, token checked read-only, fetch audited as INSTALL_SCRIPT_FETCHED).
  Trust for the bootstrap download comes from the pasted line itself: `curl --pinnedpubkey sha256//<SPKI>`
  on Linux, and a `ServerCertificateValidationCallback` comparing the cert SHA-256 on Windows PowerShell 5.1
  (PS 7 ignores that callback, so it fails closed). The script embeds the SHA-256 of the agent binaries and
  then calls the unchanged `install --server --enroll-token --fingerprint`. The binaries come from
  `agents_dir` (default: the console executable's dir = the `make dist` layout); they are not embedded, which keeps
  the console small. Rejected: `-k` without a pin (a LAN MITM could serve a script that runs as root).
- Discovery beacons (UDP 8081) only provide an address. A pinned fingerprint protects against a
  rogue console, and the enrollment token protects against rogue agents.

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
- Keys are sent as physical `KeyboardEvent.code` and mapped to Windows VK / X11 keysym tables in
  `platform/keymap.go`. The client's own keyboard layout decides the character.

## ChromeOS agent (3b)
- MV3 extension in `extension/`. A browser WebSocket can't send headers, so credentials go in a
  subprotocol entry `pn-auth.<base64url(id:token)>` next to `proctornode`, and the server echoes
  only `proctornode`. Bad credentials are detected by probing an authenticated endpoint for 401,
  because the browser hides handshake status codes.
- v1 capabilities: monitoring, tabs as processes, lock (fullscreen window, weak), downloads to
  `Downloads/ProctorNode` (no SHA-256 check is possible), URL policy. No power, screen or input.
- TLS trust comes from the admin pushing `console.crt` as a CA via Google Admin; there's no
  fingerprint pinning in the browser.

## Proctoring (4)
- Lifecycle: preparing → ready → running → finishing → completed, plus ready → preparing. Status
  changes are compare-and-set, and **one active exam per room** is enforced.
- Ready pushes the policy (inactive), sends the exam files and optionally locks. Running unlocks
  and activates the policy. Finishing optionally locks. Completed and preparing clear the policy
  and unlock. Each step reuses setLock, transfers and policy push. Devices that connect later get the
  room's current policy and lock state.
- Policy: case-insensitive process-name globs; `chrome` also matches `chrome.exe`. **Allowlist only
  judges processes owned by the logged-in user** (no false alarms from system services). The agent
  reports **new** violations only, and again if an app is closed and reopened. **Alerts only, never
  kill.** On ChromeOS the rules are URL host globs over open tabs.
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

## Deferred (with reason)
- H.264/VP8: needs CGO. JPEG tiles are enough on a LAN.
- macOS agent: needs CGO and TCC permission prompts; not a target.
- Wayland lock, screen and input: the portal asks the user every session.
- Multi-monitor selection, clipboard, session recording (PRD §8 "Later").
- Killing processes: alerts only; automatic kills risk damage mid-exam.
- Wake-on-LAN, mDNS discovery, GoReleaser/CI.
- ChromeOS screen capture: needs admin policy plus an offscreen document; spike first.
- **Code signing: required before a wide Windows rollout.** A keyboard hook plus a service spawning
  processes looks like malware to AV and SmartScreen.
- Lock does not block Ctrl+Alt+Del or a TTY switch. It's a deterrent by design.

## Gotchas
- Fake-agent tests must wait for a *specific* command (`fa.next(match)` / `fa.all(...)`): approved
  agents also get `lock.set` and `policy.set` pushes on connect, concurrently.
- One pixel can disappear when a frame is scaled down. Screen tests change a block of at least
  32×32, not a single pixel.
- httptest does not track hijacked (WebSocket) connections: `CloseClientConnections` will not drop
  them. Tests that need an agent disconnected must go through the operator API.
- The developer shell is zsh with `noclobber`: use `>|` to overwrite files in commands.
