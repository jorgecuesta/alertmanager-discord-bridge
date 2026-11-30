BINARY      := alertmanager-discord-bridge
IMAGE       ?= ghcr.io/jorgecuesta/alertmanager-discord-bridge
VERSION     ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
STATICCHECK := honnef.co/go/tools/cmd/staticcheck@2026.2.2
GOVULNCHECK := golang.org/x/vuln/cmd/govulncheck@v1.10.0
ACTIONLINT  := github.com/rhysd/actionlint/cmd/actionlint@v1.7.12

.PHONY: all test cover fuzz lint vuln build docker run clean

all: lint test build

test: ## Run tests with the race detector
	go test -race -coverprofile=coverage.out ./...

cover: test ## Show the coverage summary
	go tool cover -func=coverage.out | tail -1

fuzz: ## Fuzz the renderer, 60 s per target
	go test ./internal/render/ -run '^$$' -fuzz '^FuzzRender$$' -fuzztime 60s
	go test ./internal/render/ -run '^$$' -fuzz '^FuzzTruncate$$' -fuzztime 60s

lint: ## gofmt, go vet, staticcheck, actionlint
	@test -z "$$(gofmt -l .)" || (gofmt -l . && echo "gofmt: files above need formatting" && exit 1)
	go vet ./...
	go run $(STATICCHECK) ./...
	go run $(ACTIONLINT)

vuln: ## Check dependencies and stdlib for known vulnerabilities
	go run $(GOVULNCHECK) ./...

build: ## Build the binary into dist/
	CGO_ENABLED=0 go build -trimpath -buildvcs=false \
		-ldflags "-s -w -X main.version=$(VERSION)" \
		-o dist/$(BINARY) ./cmd/$(BINARY)

docker: ## Build the container image
	docker build --build-arg VERSION=$(VERSION) -t $(IMAGE):$(VERSION) .

run: build ## Run locally (needs DISCORD_WEBHOOK_URL)
	./dist/$(BINARY)

clean:
	rm -rf dist coverage.out
