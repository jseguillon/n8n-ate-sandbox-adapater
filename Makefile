test:
	go test ./...
	go vet ./...
substrate-adapter-image:
	docker build -f Dockerfile.substrate-adapter -t "$(ADAPTER_IMAGE)" .
shell-fmt:
	shfmt -w scripts
shell-lint:
	shellcheck scripts/*.sh
