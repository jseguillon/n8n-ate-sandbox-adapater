"""Check the upstream release pins used by the Kind workspace and remote adapter."""

import argparse
import json
import re
from pathlib import Path
from urllib.request import urlopen


def version(path, pattern):
    matches = re.findall(pattern, Path(path).read_text(), re.MULTILINE)
    if len(matches) != 1:
        raise SystemExit(f"Expected one version in {path}")
    return matches[0]


def fetch(url):
    with urlopen(url, timeout=30) as response:
        return response.read()


def check(name, actual, expected):
    if actual != expected:
        raise SystemExit(f"{name} is {actual}, expected {expected}")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument(
        "--sync-bindings",
        action="store_true",
        help="Copy the release's generated Go files into internal/pb",
    )
    args = parser.parse_args()

    service = version("internal/pb/service.version", r"^service/v(\d+\.\d+\.\d+)$")
    upstream = f"https://raw.githubusercontent.com/n8n-io/n8n-sandbox-service/service/v{service}"
    workspace = version(
        "Dockerfile.workspace",
        r"^FROM docker.io/n8nio/n8n-sandbox-service-sandbox:([\d.]+)@sha256:[a-f0-9]{64}$",
    )
    check("Workspace base image", workspace, service)

    chart = version(
        "scripts/deploy-substrate-remote-kind.sh",
        r"oci://ghcr.io/n8n-io/n8n-sandbox-service/n8n-sandbox-service\s+\\\s+--version ([\d.]+)",
    )
    metadata = fetch(f"{upstream}/charts/n8n-sandbox-service/Chart.yaml").decode()
    for field, expected in (("appVersion", service), ("version", chart)):
        match = re.search(rf'^{field}:\s*"?([\d.]+)"?$', metadata, re.MULTILINE)
        check(f"Sandbox Service chart {field}", match and match[1], expected)

    bindings = {}
    for name in ("remoteruntime.pb.go", "remoteruntime_grpc.pb.go"):
        bindings[Path("internal/pb", name)] = fetch(
            f"{upstream}/internal/runner/runtime/remote/pb/{name}"
        )
    for path, content in bindings.items():
        if args.sync_bindings:
            path.write_bytes(content)
        elif path.read_bytes() != content:
            raise SystemExit(
                f"{path} differs from service/v{service}. Run make sync-bindings and review the diff."
            )
    print(f"RemoteRuntime, chart {chart} and workspace match service/v{service}")

    n8n = version("docs/examples/kind/n8n/values.yaml", r'^  tag: "([\d.]+)"$')
    sdk = version("Dockerfile.workspace", r"@n8n/workflow-sdk@([\d.]+)")
    package = fetch(
        f"https://raw.githubusercontent.com/n8n-io/n8n/n8n@{n8n}/packages/@n8n/workflow-sdk/package.json"
    )
    check(f"Workflow SDK for n8n {n8n}", sdk, json.loads(package)["version"])
    print(f"Offline workflow SDK {sdk} matches n8n {n8n}")


if __name__ == "__main__":
    main()
