# ProctorNode build. Requires Go and Node (via nvm). All Windows/Linux builds
# are CGO-free, so every target cross-compiles from any OS.

VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X main.version=$(VERSION)
GOBUILD := CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)"
# nvm locally; CI runners without nvm use the Node already on PATH.
NVM     := [ ! -s "$$HOME/.nvm/nvm.sh" ] || . "$$HOME/.nvm/nvm.sh" >/dev/null 2>&1;
NPM     := $(NVM) cd web && npm

CONSOLE_TARGETS := windows/amd64 windows/arm64 linux/amd64 linux/arm64 darwin/amd64 darwin/arm64
# macOS agent is deferred (needs CGO + TCC permissions); see docs/MEMORY.md.
AGENT_TARGETS   := windows/amd64 windows/arm64 linux/amd64 linux/arm64

.PHONY: all web build test test-ext vet run run-agent dist bundles extension clean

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

## run: console with a throwaway data dir in ./.dev
run: build
	./bin/proctornode-console --data-dir .dev/console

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
	$(MAKE) extension
	cd dist && shasum -a 256 * > SHA256SUMS
	ls -lh dist

## bundles: one download per console platform (console + all agents), for the website
bundles:
	scripts/bundle.sh $(VERSION)

## extension: zip the ChromeOS agent for the Chrome Web Store / self-hosting
extension:
	mkdir -p dist
	cd extension && zip -qr ../dist/proctornode-chromeos-agent.zip manifest.json managed_schema.json lock.html lock.js src

clean:
	rm -rf bin dist web/dist/assets web/dist/index.html
