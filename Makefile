.PHONY: check secrets hooks

# Everything the CI jobs run.
check: secrets

secrets:
	scripts/hooks/scan

# Installs the pre-push hook in this clone, unless a hook of that name is already there.
hooks:
	@hook="$$(git rev-parse --git-path hooks/pre-push)"; \
	if [ -e "$$hook" ] || [ -L "$$hook" ]; then \
		echo "$$hook exists; call $(CURDIR)/scripts/hooks/pre-push from it"; exit 1; \
	fi; \
	mkdir -p "$$(dirname "$$hook")" && ln -s "$(CURDIR)/scripts/hooks/pre-push" "$$hook" && echo "installed $$hook"
