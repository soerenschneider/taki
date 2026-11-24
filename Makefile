BUILD_DIR = builds
MODULE = github.com/soerenschneider/taki
BINARY_NAME = taki
CHECKSUM_FILE = checksum.sha256
SIGNATURE_KEYFILE = ~/.signify/github.sec
CONFIG ?= config.yaml
# renovate: datasource=github-releases depName=mathismqn/godeez
GODEEZ_VERSION ?= v1.5.1
# renovate: datasource=npm depName=htmx.org
HTMX_VERSION ?= 2.0.11

# Reproducible builds: pin the compiler to the toolchain declared in go.mod, strip
# local paths and VCS metadata, and clear the build ID so identical sources yield
# identical binaries regardless of where they're built. -s -w strip the symbol table
# and DWARF data, which stack traces do not need.
export GOTOOLCHAIN = $(shell awk '/^toolchain/ {print $$2}' go.mod)
export CGO_ENABLED = 0
export GOFLAGS =
BUILD_FLAGS = -trimpath -buildvcs=false
LDFLAGS = -s -w -buildid= -X 'main.version=$(VERSION)'
GO_BUILD = go build $(BUILD_FLAGS) -ldflags="$(LDFLAGS)"

build: version-info
	$(GO_BUILD) -o $(BINARY_NAME) .

# compile builds without reading version info from git; the Dockerfile uses it.
# VERSION and OUTPUT must be passed, GOOS and GOARCH set in the environment.
compile:
	GOAMD64=v1 GOARM64=v8.0 $(GO_BUILD) -o $(OUTPUT) .

# Same flags as taki, so the godeez in the image is reproducible too. Built in
# its module directory, as go install would, since go install cannot cross-compile
# into GOBIN. OUTPUT is the directory, and must be absolute.
compile-godeez:
	cd "$$(cd / && go mod download -json github.com/mathismqn/godeez@$(GODEEZ_VERSION) | awk -F'"' '/"Dir"/ {print $$4}')" && \
		GOAMD64=v1 GOARM64=v8.0 go build $(BUILD_FLAGS) -ldflags="-s -w -buildid=" -o $(OUTPUT)/godeez .

docker-build: version-info
	docker build --build-arg VERSION=$(VERSION) --build-arg GODEEZ_VERSION=$(GODEEZ_VERSION) -t $(BINARY_NAME):$(VERSION) .

run: build $(CONFIG)
	./$(BINARY_NAME) -config $(CONFIG)

$(CONFIG):
	cp config.example.yaml $@
	@echo "Created $@ from config.example.yaml; edit it if needed."

# Installs godeez into $(BUILD_DIR) to run taki outside the container.
godeez:
	GOBIN=$(abspath $(BUILD_DIR)) go install github.com/mathismqn/godeez@$(GODEEZ_VERSION)
	@echo "Set 'godeez: $(abspath $(BUILD_DIR))/godeez' in $(CONFIG) to use it."

generate:
	go generate ./api

# the race detector requires cgo
tests: export CGO_ENABLED = 1
tests:
	go test ./... -race -covermode=atomic -coverprofile=coverage.out
	go tool cover -html=coverage.out -o=coverage.html
	go tool cover -func=coverage.out -o=coverage.out

check: fmt-check vet generate-check htmx-check tests

vet:
	go vet ./...

fmt:
	gofmt -l -w .

fmt-check:
	@out=$$(gofmt -l .); \
	if [ -n "$$out" ]; then echo "Not gofmt'ed:"; echo "$$out"; false; fi

generate-check:
	@tmp=$$(mktemp -d); trap 'rm -rf $$tmp' EXIT; \
	grep -v '^output:' api/cfg.yaml > $$tmp/cfg.yaml && \
	go tool oapi-codegen -config $$tmp/cfg.yaml api/openapi.yaml > $$tmp/api.gen.go && \
	cmp -s $$tmp/api.gen.go api/api.gen.go || \
		{ echo "api/api.gen.go is out of date; run 'make generate'"; false; }

tidy:
	go mod tidy

update-htmx:
	curl -sfL https://unpkg.com/htmx.org@$(HTMX_VERSION)/dist/htmx.min.js -o internal/ui/static/htmx.min.js

# Renovate bumps HTMX_VERSION but not the vendored file; this fails its PR until
# "make update-htmx" is run on the branch.
htmx-check:
	@grep -q 'version:"$(HTMX_VERSION)"' internal/ui/static/htmx.min.js || \
		{ echo "internal/ui/static/htmx.min.js is not htmx $(HTMX_VERSION); run 'make update-htmx'"; false; }

clean:
	rm -rf ./$(BUILD_DIR) $(BINARY_NAME) coverage.out coverage.html

release: check-tree clean version-info cross-build checksums

# The checksums list bare file names, so "sha256sum -c" works in the download directory.
checksums:
	cd $(BUILD_DIR) && LC_ALL=C sha256sum $(BINARY_NAME)-* > $(CHECKSUM_FILE)

# Signs keyless and writes $(CHECKSUM_FILE).sigstore.json. The signature is only
# trusted when made by the release workflow, so this only runs in CI.
sign:
	@if [ "$$CI" != "true" ]; then \
		echo "keyless signatures are only trusted from the release workflow"; false; \
	fi
	cosign sign-blob --yes --bundle $(BUILD_DIR)/$(CHECKSUM_FILE).sigstore.json $(BUILD_DIR)/$(CHECKSUM_FILE)

# Optional. Run on the release tag after the release workflow has published it:
# rebuilds the release, checks that it is byte-identical to the published one, and
# adds a signify signature of the published checksums. Nothing the workflow uploaded
# is replaced, so its cosign signature stays valid.
signed-release: check-tag release
	gh release download "$(VERSION)" --pattern $(CHECKSUM_FILE) --output $(BUILD_DIR)/$(CHECKSUM_FILE).published --clobber
	cmp $(BUILD_DIR)/$(CHECKSUM_FILE) $(BUILD_DIR)/$(CHECKSUM_FILE).published || \
		{ echo 'Local build differs from the published release'; false; }
	pass keys/signify/github | signify -S -s $(SIGNATURE_KEYFILE) -m $(BUILD_DIR)/$(CHECKSUM_FILE)
	gh release upload "$(VERSION)" $(BUILD_DIR)/$(CHECKSUM_FILE).sig --clobber

check-tree:
	@test -z "$$(git status --porcelain)" || { echo 'Dirty work tree'; false; }

check-tag:
	@git describe --tags --exact-match >/dev/null || { echo 'HEAD is not a release tag'; false; }

cross-build: version-info
	GOOS=linux GOARCH=amd64 GOAMD64=v1      $(GO_BUILD) -o $(BUILD_DIR)/$(BINARY_NAME)-linux-amd64    .
	GOOS=linux GOARCH=arm GOARM=6           $(GO_BUILD) -o $(BUILD_DIR)/$(BINARY_NAME)-linux-armv6    .
	GOOS=linux GOARCH=arm GOARM=7           $(GO_BUILD) -o $(BUILD_DIR)/$(BINARY_NAME)-linux-armv7    .
	GOOS=linux GOARCH=arm64 GOARM64=v8.0    $(GO_BUILD) -o $(BUILD_DIR)/$(BINARY_NAME)-linux-aarch64  .

pre-commit-init:
	pre-commit install

pre-commit-update:
	pre-commit autoupdate

version-info:
	$(eval VERSION ?= $(shell git describe --tags --abbrev=0 2>/dev/null || echo "dev"))

.PHONY: build compile compile-godeez docker-build run godeez generate tests check vet fmt fmt-check generate-check tidy update-htmx htmx-check clean release checksums sign signed-release check-tree check-tag cross-build version-info pre-commit-init pre-commit-update
