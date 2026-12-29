test:
	go test ./...
	go vet ./...
substrate-adapter-image:
	docker build -f Dockerfile.substrate-adapter -t "$(ADAPTER_IMAGE)" .
shell-fmt:
	shfmt -w scripts
shell-lint:
	shellcheck scripts/*.sh

.PHONY: check-n8n-dependencies sync-bindings
check-n8n-dependencies:
	python3 scripts/check-n8n-dependencies.py

sync-bindings:
	python3 scripts/check-n8n-dependencies.py --sync-bindings
