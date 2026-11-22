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

1. Start the console on the operator PC.
2. Create an enrollment token and install the agent on each client.
3. Approve the new devices in the web UI and put them in rooms.
4. Monitor, control, send files, watch screens, and run exams.

## Features

- **Management:** enrollment with operator approval, live device list (Online / Warning /
  Offline, CPU, RAM, disk), rooms, operator accounts, an audit log of every action, LAN
  discovery, and HTTPS with certificate pinning on the agents.
- **Control:**
  - restart, shut down, lock and unlock one device, a selection, or a whole room;
  - a live process list;
  - file distribution with progress per device.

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
  - website rules for Chromebooks;
  - files to hand out;
  - lock rules.

  Each exam also has a readiness table and live alerts with acknowledgement. Violations raise
  alerts; applications are never closed automatically.

What each client platform supports:

| | Windows | Linux (Xorg) | Linux (Wayland) | ChromeOS |
|---|---|---|---|---|
| Monitoring, processes, files | ✓ | ✓ | ✓ | ✓ (open tabs instead of processes) |
| Restart / shut down | ✓ | ✓ (agent running as root) | ✓ | ✗ |
| Lock | ✓ overlay + keyboard hook | ✓ overlay + X grabs | ✗ | weak (fullscreen window) |
| Screen view / remote control | ✓ | ✓ | ✗ | ✗ |

Lock is a deterrent, not a security boundary: Ctrl+Alt+Del and switching to a text console
cannot be blocked.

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
- **The CI workflow in `.github/workflows/ci.yml` has not run yet**, because the repository has no
  remote.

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
# 1. Build the web UI and both binaries into bin/
make web build

# 2. Start the console (terminal 1). It prints the URLs, the certificate
#    fingerprint and, the first time, the admin password.
./bin/proctornode-console --data-dir .dev/console

# 3. Open https://localhost:8443, accept the self-signed certificate, and
#    log in as admin (see "Default login" below).

# 4. Create an enrollment token (terminal 2). You can also use Settings → New token.
./bin/proctornode-console token create --data-dir .dev/console --label "Local test"

# 5. Start an agent with the token and the fingerprint from step 2.
./bin/proctornode-agent run --data-dir .dev/agent \
  --server https://localhost:8443 --enroll-token <token> --fingerprint <fingerprint>

# 6. In the web UI, approve the device under "New devices waiting for approval".

# 7. Optional: see what this machine's desktop supports.
./bin/proctornode-agent selftest
```

`make run` does step 2. `make run-agent TOKEN=<token>` does step 5, against
`https://localhost:8443` and without `--fingerprint`, so the agent trusts the first
certificate it sees. For plain HTTP during development, start the console with
`--insecure-dev` (it serves on `http://localhost:8080`) and give the agent
`--server http://localhost:8080`.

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
If you lose the password, stop the console and run `proctornode-console user passwd admin`;
add `--data-dir DIR` if the console uses one.

## Usage

### Enrolling clients

1. In the console, open **Settings → New token**. The dialog shows a ready-to-paste install
   command. You can also run `proctornode-console token create --label "Room A" --ttl-hours 24`.
   One token can enroll many devices until it expires or is revoked.
2. On each Windows or Linux client, as Administrator or root:

   ```bash
   proctornode-agent install --server https://192.168.10.10:8443 \
     --enroll-token <token> --fingerprint <console fingerprint>
   ```

   Leave out `--server` to find the console by LAN discovery. On Windows,
   `deployments/windows/install-agent.ps1` copies the binary to Program Files and installs
   the service.
3. For Chromebooks, see [`extension/README.md`](extension/README.md). The extension is
   force-installed through Google Admin.
4. Approve each device under **New devices waiting for approval**, and give it a name and room.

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
   The exam page links to the Screen Wall for that room.
5. **Finish exam**, then **Complete**: the policy is removed and the room unlocks.

## Configuration

The console reads `config.yaml` from its data directory. The file is created with the defaults
on first start, and changes take effect after a restart.

| Key | Default | Meaning |
|---|---|---|
| `listen` | `:8443` | Main address: HTTPS, or HTTP with `insecure_dev` |
| `redirect_listen` | `:8080` | Plain-HTTP listener that redirects to HTTPS; empty disables it |
| `insecure_dev` | `false` | Serve plain HTTP without TLS (development only) |
| `discovery_port` | `8081` | UDP port for LAN discovery beacons; `0` disables discovery |
| `log_level` | `info` | `info` or `debug` |

Command-line flags override the file:

| Program | Flags |
|---|---|
| `proctornode-console` | `--data-dir`, `--listen`, `--insecure-dev`, `-v` |
| `proctornode-agent` | `--server`, `--enroll-token`, `--fingerprint`, `--data-dir`, `--files-dir`, `--discovery-port`, `-v` |

The agent stores the flags given at `install` in `agent.json` in its data directory, so the
service needs no arguments. ProctorNode reads no environment variables of its own.

| Data directory | Default | Contents |
|---|---|---|
| Console | OS application-data directory (see [Default login](#default-login)) | `config.yaml`, `proctornode.db`, `certificates/`, `files/`, `logs/`, `backups/` |
| Agent | `C:\ProgramData\ProctorNode` (Windows), `/var/lib/proctornode` (Linux) | `agent.json`, `logs/` |
| Received files | `Public Documents\ProctorNode` (Windows), `/var/lib/proctornode/files` (Linux) | files sent from the console; change with `--files-dir` |

Network ports: TCP 8443 (HTTPS), TCP 8080 (redirect), UDP 8081 (discovery).

## Deployment

- **Console:** copy `proctornode-console` to the operator PC and run it. To run it as a service
  on Linux, use `deployments/linux/proctornode-console.service`, which keeps data in
  `/var/lib/proctornode-console`.
- **Agents:** run `proctornode-agent install …` as shown above. It registers a Windows service or
  a systemd unit. Other commands: `uninstall`, `start`, `stop`, `status`, and `run` (foreground).
- **Chromebooks:** see [`extension/README.md`](extension/README.md).
- **Release builds:** `make dist` writes the binaries to `dist/`:
  - console for Windows, Linux and macOS (amd64 and arm64);
  - agent for Windows and Linux (amd64 and arm64);
  - the extension as `proctornode-chromeos-agent.zip`;
  - `SHA256SUMS`.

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
- **Operators:** under **Settings → Operators** you can add and remove operator accounts and
  change your own password. From the command line: `proctornode-console user add <name>` and
  `proctornode-console user passwd <name>`. Every operator has full rights, and the audit log
  records who did what.
- **Login protection:** after 5 failed logins from one IP address, that address is refused for
  5 minutes. The limit is per address, not per account, so a student cannot lock out the
  operator's account by guessing.

## Development

```bash
make web        # build the UI into web/dist (embedded into the console)
make build      # bin/proctornode-console and bin/proctornode-agent for this machine
make test       # Go tests and the ChromeOS extension tests
make vet        # go vet for this OS and every agent target
make run        # console with data in .dev/console
make dist       # release binaries, extension zip and SHA256SUMS in dist/
make clean      # remove bin/, dist/ and the built UI
```

UI with hot reload: start the console with `make run`, then run `npm --prefix web run dev`
and open `http://localhost:5173`. Vite forwards `/api` to the console.

Tests that drive the real desktop APIs are behind a build tag. Run them in a Windows desktop
session or an Xorg session, or headless on Linux with Xvfb:

```bash
go test -tags desktoptest ./internal/platform/
xvfb-run -s "-screen 0 1280x800x24" go test -tags desktoptest ./internal/platform/
```

The extension's tests can also run against a live console:

```bash
PN_LIVE_URL=http://localhost:8080 PN_LIVE_TOKEN=<token> npm --prefix extension test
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
internal/auth, audit       operators, sessions, tokens, login throttling; audit log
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
| Agent log: "console certificate does not match the pinned fingerprint" | The `--fingerprint` given at install doesn't match the console's certificate, for example because the console's `certificates/` directory was recreated. Re-run `install` with the fingerprint the console prints. |
| Lock shows "Lock pending" with a Wayland note | Lock, screen view and remote control need an Xorg session on Linux. Choose "Ubuntu on Xorg" at the login screen. |
| Device shows "Warning" | CPU or RAM has been above 90% for 60 seconds, or the system disk is more than 95% full. |
| Lock, screen or input doesn't work on a client | Run `proctornode-agent selftest --input` as the logged-in user. It reports PASS, FAIL or SKIP for each feature and saves `selftest-screen.png`. Run it as Administrator/root to also see whether the agent service started its desktop helper. |

## Documentation

- [`docs/MEMORY.md`](docs/MEMORY.md): design decisions, defaults, and where the implementation
  differs from the product requirements. The requirements document itself is kept outside the
  repository.
- [`extension/README.md`](extension/README.md): ChromeOS agent capabilities and Google Admin
  deployment.

## License

A license has not been specified yet.
