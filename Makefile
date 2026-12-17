.DEFAULT_GOAL := test
ADAPTER_IMAGE ?= n8n-substrate-adapter:poc
RUNNER_IMAGE ?= n8n-runner-remote:poc

.PHONY: bindings test substrate-remote-images substrate-remote-kind
bindings:
	@bash scripts/prepare-sandbox-service.sh >/dev/null

test: bindings
	go test -race ./...

substrate-remote-images: bindings
	docker build -f Dockerfile.substrate-adapter -t "$(ADAPTER_IMAGE)" .
	bash scripts/build-lab-runner.sh "$(RUNNER_IMAGE)"

substrate-remote-kind:
	./scripts/deploy-substrate-remote-kind.sh
