.PHONY: build build-image lint fmt test test-e2e bench release

NIX ?= nix

# All targets assume the direnv-loaded dev shell (.envrc: `use flake`),
# so they run commands directly instead of wrapping them in nix develop.

# go2nix resolves the module hashes from go.sum with a Nix plugin. The
# dev shell already loads it through NIX_CONFIG; the --option here makes
# the nix targets work outside the shell as well.
GO2NIX_PLUGIN = $(shell $(NIX) build --no-link --print-out-paths .#go2nix-nix-plugin 2>/dev/null)/lib/nix/plugins/libgo2nix_plugin.so
NIX_PLUGIN = --option plugin-files $(GO2NIX_PLUGIN)

## build: build the Go server binary into bin/sumomo
build:
	cd server && go build -o ../bin/sumomo .

## build-image: build the native-architecture container image archive
build-image:
	$(NIX) build $(NIX_PLUGIN) .#sumomo-image --print-out-paths --no-link

## lint: golangci-lint the server sources
lint:
	cd server && golangci-lint run

## fmt: gofmt the server sources
fmt:
	cd server && gofmt -w .

## test: run the server unit tests
test:
	cd server && go test ./...

## test-e2e: deploy Mastodon on kind with sumomo as its translation
## backend and verify translation through Mastodon's API
test-e2e:
	bash scripts/e2e.sh

## bench: measure sumomo's CPU and memory usage under translation load
## (flags reach sumomo, e.g.: make bench SUMOMO_ARGS="--threads 4")
bench: build
	python scripts/bench.py $(SUMOMO_ARGS)

## release: tag VERSION (e.g. 0.1.0; a leading "v" is optional and
## added if missing), push the tag, and create a GitHub release.
## Pushing the tag triggers CI to publish the multi-arch (amd64+arm64)
## image to ghcr.io/ushitora-anqou/sumomo.
release:
	@test -n "$(VERSION)" || (echo "usage: make release VERSION=X.Y.Z" >&2; exit 2)
	@TAG="v$$(printf '%s' "$(VERSION)" | sed 's/^v//')"; \
	git tag "$$TAG"; \
	git push origin "$$TAG"; \
	gh release create "$$TAG" --title "$$TAG" --generate-notes
