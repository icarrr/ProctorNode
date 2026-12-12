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
# patched XTLS/go-win7 toolchain: `make dist GO_WIN7=$$(scripts/go-win7.sh)`.
# Without GO_WIN7, dist skips them.
GO_WIN7         ?=
LEGACY_ARCHS    := amd64 386

.PHONY: all web build test test-ext vet loadtest run run-desktop run-agent dist bundles extension desktop clean

all: web build

web/node_modules: web/package.json
	$(NPM) install --no-fund --no-audit
	touch $@

## web: build the operator UI into web/dist (embedded into the console)
web: web/node_modules
	rm -rf web/dist/assets web/dist/index.html
	$(NPM) run build

## build: console + agent for this machine into bin/
build:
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

## run: console with a throwaway data dir in ./.dev
run: build
	./bin/proctornode-console --data-dir .dev/console

## run-desktop: build and open the desktop app (data in ~/.proctornode; stop `make run`
## first, both listen on :8443)
run-desktop: desktop
ifeq ($(DESKTOP_OS),darwin)
	open -n -W dist/desktop/ProctorNode-darwin-$(DESKTOP_ARCH).app
else
	dist/desktop/ProctorNode-$(DESKTOP_OS)-$(DESKTOP_ARCH)$(if $(filter windows,$(DESKTOP_OS)),.exe)
endif

## run-agent: local agent against `make run` (approve it in the console)
run-agent: build
	./bin/proctornode-agent run --data-dir .dev/agent --server https://localhost:8443

## dist: release binaries named as in PRD §30
dist: web
	rm -rf dist
	mkdir -p dist
	for t in $(CONSOLE_TARGETS); do \
		os=$${t%/*}; arch=$${t#*/}; ext=$$([ $$os = windows ] && echo .exe); \
		GOOS=$$os GOARCH=$$arch $(GOBUILD) -o dist/proctornode-console-$$os-$$arch$$ext ./cmd/console || exit 1; \
	done
	for t in $(AGENT_TARGETS); do \
		os=$${t%/*}; arch=$${t#*/}; ext=$$([ $$os = windows ] && echo .exe); \
		GOOS=$$os GOARCH=$$arch $(GOBUILD) -o dist/proctornode-agent-$$os-$$arch$$ext ./cmd/agent || exit 1; \
	done
	@if [ -n "$(GO_WIN7)" ]; then \
		for arch in $(LEGACY_ARCHS); do \
			GOTOOLCHAIN=local GOOS=windows GOARCH=$$arch CGO_ENABLED=0 $(GO_WIN7) build -trimpath -ldflags "$(LDFLAGS)" \
				-o dist/proctornode-agent-windows7-$$arch.exe ./cmd/agent || exit 1; \
		done; \
	else echo "GO_WIN7 not set: skipping the Windows 7/8.1 agents"; fi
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
