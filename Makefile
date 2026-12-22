.PHONY: build lint test test-slow install release-clean release-build release

PKG = github.com/Jonksar/subconscious/internal/subconscious
# A release build needs VERSION=vX.Y.Z. Source builds stay "dev" and never update themselves.
VERSION ?= dev
LDFLAGS = -s -w -X $(PKG).version=$(VERSION)
PLATFORMS = darwin/amd64 darwin/arm64 linux/amd64 linux/arm64 windows/amd64 windows/arm64
DIST ?= dist

build:
	go build -o subconscious ./cmd/subconscious

lint:
	sh scripts/lint-statistical-domain.sh

# Go's timeout covers the whole package of serialized statistical tests.
test: lint
	go vet ./...
	GOOS=linux go vet ./...
	GOOS=windows go vet ./...
	go test -timeout=90m -parallel=1 ./...

# Full-size statistical checks, simulation-based calibration included (hours).
# Run after any change to the model, sampler or calibration (CONTRIBUTING.md,
# which also says why TestCalibrationWithTheModel is left out).
test-slow: lint
	SUBCONSCIOUS_SLOW_TESTS=1 go test -timeout=12h -parallel=1 -skip '^TestCalibrationWithTheModel$$' ./...

install:
	mkdir -p "$(HOME)/.local/bin"
	go build -o "$(HOME)/.local/bin/subconscious" ./cmd/subconscious

# Cross-compile every release asset into an empty $(DIST), plus VERSION and checksums.txt.
release-build:
	@echo "$(VERSION)" | grep -Eq '^v[0-9]+\.[0-9]+\.[0-9]+$$' || { echo "set VERSION=vX.Y.Z" >&2; exit 2; }
	@test ! -e "$(DIST)" || test -z "$$(ls -A "$(DIST)")" || { echo "$(DIST) is not empty" >&2; exit 2; }
	mkdir -p "$(DIST)"
	@for platform in $(PLATFORMS); do \
		os=$${platform%/*}; arch=$${platform#*/}; ext=; [ "$$os" = windows ] && ext=.exe; \
		echo "build $$os/$$arch"; \
		CGO_ENABLED=0 GOOS=$$os GOARCH=$$arch go build -trimpath -ldflags "$(LDFLAGS)" \
			-o "$(DIST)/subconscious-$$os-$$arch$$ext" ./cmd/subconscious || exit 1; \
	done
	cp install.sh install.ps1 "$(DIST)/"
	echo "$(VERSION)" > "$(DIST)/VERSION"
	cd "$(DIST)" && if command -v sha256sum >/dev/null; then sha256sum subconscious-*; \
		else shasum -a 256 subconscious-*; fi > checksums.txt

release-clean:
	@test -z "$$(git status --porcelain)" || { echo "commit changes first" >&2; exit 2; }

# Publish the GitHub release for an existing pushed tag VERSION.
# DRY_RUN=1 builds everything and prints the gh command instead of running it.
release: release-clean release-build
	$(if $(DRY_RUN),@echo) gh release create "$(VERSION)" --verify-tag --title "$(VERSION)" --generate-notes "$(DIST)"/*
