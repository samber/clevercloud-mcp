# Clever Cloud's OpenAPI document. Only the filtered subset is committed.
SPEC_URL := https://api.clever-cloud.com/openapi.json
# Download timeout in seconds: the spec is a few MB.
SPEC_FETCH_TIMEOUT := 60
# SPEC_OUT is where spec-fetch writes; SPEC_IN is what generate filters.
# generate reuses the spec cached in $TMPDIR; run `make spec-fetch` to
# refresh it from Clever Cloud before regenerating.
SPEC_OUT ?= $(or $(TMPDIR),/tmp)/clever-openapi.json
SPEC_IN ?= $(SPEC_OUT)

spec-fetch:
	curl -fsSL --max-time $(SPEC_FETCH_TIMEOUT) -o "$(SPEC_OUT)" "$(SPEC_URL)"

# generate filters SPEC_IN (fetched first when missing) down to the endpoints
# in internal/clever/endpoints.txt, then regenerates the Go client.
generate:
	@if [ ! -f "$(SPEC_IN)" ]; then $(MAKE) spec-fetch SPEC_OUT="$(SPEC_IN)"; fi
	go run ./internal/clever/gen/filterspec -spec "$(SPEC_IN)" -endpoints internal/clever/endpoints.txt -out internal/clever/openapi.filtered.json
	go generate ./internal/clever/api

# VERSION is stamped into main.version: the latest tag, the commits since it
# and -dirty for uncommitted changes; a bare commit hash when no tag exists.
# Outside a git checkout it is empty, and the binary falls back to the build
# info Go embeds.
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null)

# build compiles every package (CI relies on it), then writes the stamped
# binary to dist/clevercloud-mcp.
build:
	go build -v ./...
	CGO_ENABLED=0 go build -ldflags "-X main.version=$(VERSION)" -o dist/clevercloud-mcp ./cmd/clevercloud-mcp

# plugin-openai stages plugin/openai with the shared icon, then zips it.
plugin-openai:
	mkdir -p dist
	rm -f dist/clevercloud-openai-plugin.zip
	rm -rf dist/plugin-openai-staging
	mkdir -p dist/plugin-openai-staging/assets
	cp -R plugin/openai/. dist/plugin-openai-staging/
	cp plugin/assets/icon.png dist/plugin-openai-staging/assets/icon.png
	cd dist/plugin-openai-staging && zip -r -X ../clevercloud-openai-plugin.zip . -x '.DS_Store'
	rm -rf dist/plugin-openai-staging

# plugin-claude zips plugin/claude (the directory portal also reads it from the repository).
plugin-claude:
	mkdir -p dist
	rm -f dist/clevercloud-claude-plugin.zip
	cd plugin/claude && zip -r -X ../../dist/clevercloud-claude-plugin.zip . -x '.DS_Store'

test:
	go test -race -v ./...
watch-test:
	reflex -t 50ms -s -- sh -c 'gotest -race -v ./...'

coverage:
	go test -v -coverprofile=cover.out -covermode=atomic ./...
	go tool cover -html=cover.out -o cover.html

tools:
	go install github.com/cespare/reflex@latest
	go install github.com/rakyll/gotest@latest
	go install github.com/psampaz/go-mod-outdated@latest
	go install github.com/jondot/goweight@latest
	go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@latest
	go get -t -u golang.org/x/tools/cmd/cover
	go install github.com/sonatype-nexus-community/nancy@latest
	go install golang.org/x/perf/cmd/benchstat@latest
	go install github.com/cespare/prettybench@latest
	go mod tidy

lint:
	golangci-lint run --timeout 60s --max-same-issues 50 ./...
lint-fix:
	golangci-lint run --timeout 60s --max-same-issues 50 --fix ./...

audit:
	go list -json -m all | nancy sleuth

outdated:
	go list -u -m -json all | go-mod-outdated -update -direct

weight:
	goweight
