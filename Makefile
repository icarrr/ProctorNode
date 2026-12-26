# ProctorNode build. Requires Go and Node (via nvm). All Windows/Linux builds
# are CGO-free, so every target cross-compiles from any OS.

VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X main.version=$(VERSION)
GOBUILD := CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)"
# nvm locally; CI runners without nvm use the Node already on PATH.
NVM     := [ ! -s "$$HOME/.nvm/nvm.sh" ] || . "$$HOME/.nvm/nvm.sh" >/dev/null 2>&1;
NPM     := $(NVM) cd web && npm
# desktop app: host OS; DESKTOP_ARCH=amd64 cross-builds on Apple silicon.
DESKTOP_OS   := $(shell go env GOOS)
DESKTOP_ARCH := $(shell go env GOARCH)

CONSOLE_TARGETS := windows/amd64 windows/arm64 linux/amd64 linux/arm64 darwin/amd64 darwin/arm64
# macOS agent is deferred (needs CGO + TCC permissions); see docs/MEMORY.md.
AGENT_TARGETS   := windows/amd64 windows/arm64 linux/amd64 linux/arm64
# Windows 7 SP1 / 8.1 agents (proctornode-agent-windows7-<arch>.exe) need the
# patched XTLS/go-win7 toolchain, which scripts/go-win7.sh fetches once. Where it
# has no build for the host, skip them with `make LEGACY_ARCHS=`.
LEGACY_ARCHS    := amd64 386

.PHONY: all web build agents test test-ext vet loadtest run stop run-desktop run-agent dist bundles extension desktop clean

all: build

web/node_modules: web/package.json
	$(NPM) install --no-fund --no-audit
	touch $@

## web: build the operator UI into web/dist (embedded into the console)
web: web/node_modules
	rm -rf web/dist/assets web/dist/index.html
	$(NPM) run build

## build (or just `make`): everything `make run` needs, into bin/: the console and agent for this
## machine, and every agent the one-line setup hands out
build: web agents
	$(GOBUILD) -o bin/proctornode-console ./cmd/console
	$(GOBUILD) -o bin/proctornode-agent ./cmd/agent

test: test-ext
	go test ./...

## test-ext: ChromeOS extension unit tests (Node, no dependencies)
test-ext:
	$(NVM) cd extension && npm test

## vet: vet for this OS and every agent target (catches build-tag breakage)
vet:
	go vet ./...
	for t in $(AGENT_TARGETS); do GOOS=$${t%/*} GOARCH=$${t#*/} CGO_ENABLED=0 go vet ./... || exit 1; done
	GOOS=windows GOARCH=386 CGO_ENABLED=0 go vet ./...  # the 32-bit windows7 agent

## loadtest: simulated agents + Screen Wall viewers (internal/server/load_test.go), N=40 then
## N=80; the N=80 run writes CPU/mutex/block profiles to $(LOADTEST_OUT)
LOADTEST_OUT ?= .dev/loadtest
LOADTEST    := go test -tags loadtest -run '^TestLoadHarness$$' -count=1 -timeout 10m -v
loadtest:
	mkdir -p $(LOADTEST_OUT)
	LOAD_N=40 $(LOADTEST) ./internal/server
	LOAD_N=80 $(LOADTEST) -o $(LOADTEST_OUT)/server.test -outputdir $(abspath $(LOADTEST_OUT)) -cpuprofile cpu-80.pprof \
		-mutexprofile mutex-80.pprof -mutexprofilefraction 5 -blockprofile block-80.pprof -blockprofilerate 100000 ./internal/server

# The run targets never build: run `make` first after changing code.
# `run` starts the console in the background; `stop` finds it by its command line, so there is no
# PID file to go stale. The pattern is anchored so it can't match the shell running the recipe.
CONSOLE_PID := pgrep -f '^\./bin/proctornode-console --data-dir \.dev/console$$'
CONSOLE_OUT := .dev/console.out

## run: console in the background with a throwaway data dir in ./.dev (output in .dev/console.out)
run:
	@[ -x bin/proctornode-console ] || { echo "bin/proctornode-console is missing: run 'make' first" >&2; exit 1; }
	@pid=$$($(CONSOLE_PID)); [ -z "$$pid" ] || { echo "the console is already running (PID $$pid): run 'make stop' first" >&2; exit 1; }
	@mkdir -p .dev; rm -f $(CONSOLE_OUT); (umask 077; : > $(CONSOLE_OUT)); \
	nohup ./bin/proctornode-console --data-dir .dev/console > $(CONSOLE_OUT) 2>&1 < /dev/null & pid=$$!; \
	n=0; until grep -q '^Open in a browser:' $(CONSOLE_OUT); do \
		kill -0 $$pid 2>/dev/null || { cat $(CONSOLE_OUT); echo "the console did not start" >&2; exit 1; }; \
		n=$$((n+1)); [ $$n -le 50 ] || { cat $(CONSOLE_OUT); echo "the console (PID $$pid) is not ready after 10 s; see $(CONSOLE_OUT)" >&2; exit 1; }; \
		sleep 0.2; \
	done; \
	sleep 0.2; cat $(CONSOLE_OUT); \
	echo "Running in the background (PID $$pid). Output: $(CONSOLE_OUT). Stop it with 'make stop'."

## stop: stop the console started by `make run`
stop:
	@pid=$$($(CONSOLE_PID)); [ -n "$$pid" ] || { echo "the console is not running"; exit 0; }; \
	kill $$pid || exit 1; \
	n=0; while $(CONSOLE_PID) >/dev/null; do \
		n=$$((n+1)); [ $$n -le 50 ] || { echo "the console (PID $$pid) is still running after 10 s" >&2; exit 1; }; \
		sleep 0.2; \
	done; \
	echo "console stopped"

## run-desktop: open the desktop app (data in ~/.proctornode; run `make stop` first, both
## listen on :8443). It serves the agents beside it, so they are copied from bin/.
run-desktop:
	@ls dist/desktop/ProctorNode-$(DESKTOP_OS)-$(DESKTOP_ARCH)* bin/proctornode-agent-* >/dev/null 2>&1 || \
		{ echo "the desktop app or the agents are missing: run 'make build desktop' first" >&2; exit 1; }
	cp bin/proctornode-agent-* dist/desktop/
ifeq ($(DESKTOP_OS),darwin)
	open -n -W dist/desktop/ProctorNode-darwin-$(DESKTOP_ARCH).app
else
	dist/desktop/ProctorNode-$(DESKTOP_OS)-$(DESKTOP_ARCH)$(if $(filter windows,$(DESKTOP_OS)),.exe)
endif

## run-agent: local agent against `make run` (approve it in the console)
run-agent:
	@[ -x bin/proctornode-agent ] || { echo "bin/proctornode-agent is missing: run 'make' first" >&2; exit 1; }
	./bin/proctornode-agent run --data-dir .dev/agent --server https://localhost:8443

## agents: Windows/Linux agents into $(AGENTS_OUT), where the console finds them for one-line setup
AGENTS_OUT ?= bin
agents:
	mkdir -p $(AGENTS_OUT)
	for t in $(AGENT_TARGETS); do \
		os=$${t%/*}; arch=$${t#*/}; ext=$$([ $$os = windows ] && echo .exe); \
		GOOS=$$os GOARCH=$$arch $(GOBUILD) -o $(AGENTS_OUT)/proctornode-agent-$$os-$$arch$$ext ./cmd/agent || exit 1; \
	done
	# -buildvcs=false: the fork's macOS build is x86_64 even for Apple silicon, where git can't start under Rosetta.
	for arch in $(LEGACY_ARCHS); do \
		go7=$$(scripts/go-win7.sh) || exit 1; \
		GOTOOLCHAIN=local GOOS=windows GOARCH=$$arch CGO_ENABLED=0 "$$go7" build -buildvcs=false -trimpath -ldflags "$(LDFLAGS)" \
			-o $(AGENTS_OUT)/proctornode-agent-windows7-$$arch.exe ./cmd/agent || exit 1; \
	done

## dist: release binaries named as in PRD §30
dist: web
	rm -rf dist
	mkdir -p dist
	for t in $(CONSOLE_TARGETS); do \
		os=$${t%/*}; arch=$${t#*/}; ext=$$([ $$os = windows ] && echo .exe); \
		GOOS=$$os GOARCH=$$arch $(GOBUILD) -o dist/proctornode-console-$$os-$$arch$$ext ./cmd/console || exit 1; \
	done
	$(MAKE) agents AGENTS_OUT=dist
	$(MAKE) extension
	cd dist && shasum -a 256 * > SHA256SUMS
	ls -lh dist

## desktop: the console as a native window app for THIS machine (needs CGO:
## Xcode CLT on macOS, MinGW gcc on Windows, libgtk-3-dev + libwebkit2gtk-4.1-dev
## on Linux). The only CGO build; see docs/MEMORY.md. Output in dist/desktop/.
desktop: web
	mkdir -p dist/desktop
ifeq ($(DESKTOP_OS),windows)
	# windres ships with the MinGW gcc this build needs anyway; Go links any .syso in the package.
	windres -O coff -F pe-x86-64 -I cmd/desktop/icon -i cmd/desktop/icon/desktop.rc -o cmd/desktop/rsrc_windows_amd64.syso
	CGO_ENABLED=1 GOARCH=$(DESKTOP_ARCH) go build -tags desktop -trimpath -ldflags "$(LDFLAGS) -H windowsgui" \
		-o dist/desktop/ProctorNode-windows-$(DESKTOP_ARCH).exe ./cmd/desktop
	rm -f cmd/desktop/rsrc_windows_amd64.syso
else ifeq ($(DESKTOP_OS),darwin)
	rm -rf dist/desktop/ProctorNode-darwin-$(DESKTOP_ARCH).app
	mkdir -p dist/desktop/ProctorNode-darwin-$(DESKTOP_ARCH).app/Contents/MacOS dist/desktop/ProctorNode-darwin-$(DESKTOP_ARCH).app/Contents/Resources
	cp cmd/desktop/icon/ProctorNode.icns dist/desktop/ProctorNode-darwin-$(DESKTOP_ARCH).app/Contents/Resources/
	CGO_ENABLED=1 GOARCH=$(DESKTOP_ARCH) go build -tags desktop -trimpath -ldflags "$(LDFLAGS)" \
		-o dist/desktop/ProctorNode-darwin-$(DESKTOP_ARCH).app/Contents/MacOS/proctornode-desktop ./cmd/desktop
	sed "s/@VERSION@/$(VERSION)/" scripts/Info.plist > dist/desktop/ProctorNode-darwin-$(DESKTOP_ARCH).app/Contents/Info.plist
else
	CGO_ENABLED=1 GOARCH=$(DESKTOP_ARCH) go build -tags desktop -trimpath -ldflags "$(LDFLAGS)" \
		-o dist/desktop/ProctorNode-$(DESKTOP_OS)-$(DESKTOP_ARCH) ./cmd/desktop
endif

## bundles: one download per console platform (console + all agents), for the website
bundles:
	scripts/bundle.sh $(VERSION)

## extension: zip the ChromeOS agent for the Chrome Web Store / self-hosting
extension:
	mkdir -p dist
	cd extension && zip -qr ../dist/proctornode-chromeos-agent.zip manifest.json managed_schema.json lock.html lock.js blocked.html blocked.js update.html update.js notify.html notify.js keepalive.html keepalive.js src

clean:
	rm -rf bin dist web/dist/assets web/dist/index.html
