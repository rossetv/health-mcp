.PHONY: check secrets test build dev hooks

# Everything the pull request's jobs run, but for the image, govulncheck and the dependency review.
check: secrets
	@test -z "$$(gofmt -l .)" || { echo "run gofmt on:"; gofmt -l .; exit 1; }
	go vet ./...
	golangci-lint run ./...
	go test -p 4 ./...

secrets:
	scripts/hooks/scan

test:
	go test -p 4 ./...

build:
	CGO_ENABLED=0 go build -trimpath -o bin/health-mcp ./cmd/health-mcp

dev:
	go run ./cmd/dev

# Installs the pre-push hook in this clone, unless a hook of that name is already there.
hooks:
	@hook="$$(git rev-parse --git-path hooks/pre-push)"; \
	if [ -e "$$hook" ] || [ -L "$$hook" ]; then \
		echo "$$hook exists; call $(CURDIR)/scripts/hooks/pre-push from it"; exit 1; \
	fi; \
	mkdir -p "$$(dirname "$$hook")" && ln -s "$(CURDIR)/scripts/hooks/pre-push" "$$hook" && echo "installed $$hook"
