test:
	go test ./...
	go vet ./...
substrate-remote-images:
	docker build -f Dockerfile.substrate-adapter -t "$(ADAPTER_IMAGE)" .
	docker build -f "$(SERVICE_DIR)/Dockerfile.runner-remote" -t "$(RUNNER_IMAGE)" "$(SERVICE_DIR)"
shell-fmt:
	shfmt -w scripts
shell-lint:
	shellcheck scripts/*.sh
