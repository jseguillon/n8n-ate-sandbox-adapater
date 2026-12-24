test:
	go test ./...
	go vet ./...
substrate-adapter-image:
	docker build -f Dockerfile.substrate-adapter -t "$(ADAPTER_IMAGE)" .
shell-fmt:
	shfmt -w scripts
shell-lint:
	shellcheck scripts/*.sh

# Upstream ships the chart and Kind certificate helper in the release archive.
.PHONY: sandbox-service-chart
sandbox-service-chart:
	test -d "$(DESTDIR)"
	curl -fsSL --retry 3 https://codeload.github.com/n8n-io/n8n-sandbox-service/tar.gz/refs/tags/service/v1.20.0 -o "$(DESTDIR)/service.tar.gz"
	echo "88b512fafcdbaec24437face8e35a1caef5e45cf0248f90c3136c694b92a243b  $(DESTDIR)/service.tar.gz" | sha256sum --check
	tar -xzf "$(DESTDIR)/service.tar.gz" -C "$(DESTDIR)" --strip-components=2 \
		n8n-sandbox-service-service-v1.20.0/charts/n8n-sandbox-service \
		n8n-sandbox-service-service-v1.20.0/scripts/bootstrap-mtls.sh
