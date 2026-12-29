"""Restrict ATE's existing shared DNS cache in a dedicated IPv4 Kind cluster."""
import ipaddress
import json
import os
from pathlib import Path
import subprocess

cluster = os.environ["KIND_CLUSTER"]
kubectl = ["kubectl", "--kubeconfig", os.environ["KUBECONFIG"],
           "--context", "kind-" + cluster, "-n", "ate-system"]
config = json.loads(subprocess.check_output(
    kubectl + ["get", "configmap", "atenet-egress", "-o", "json"]))
original = config["data"]["envoy.yaml"]
anchor = "                resolved_address_filter:\n                  ranges:\n"
if original.count(anchor) != 1 or original.count("&egress_dns_cache") != 1:
    raise SystemExit("Expected the ATE v1.0.1 egress DNS cache and address filter")
updated = original.replace("dns_lookup_family: ALL", "dns_lookup_family: V4_ONLY")
if updated.count("dns_lookup_family: V4_ONLY") != 1:
    raise SystemExit("Expected one IPv4 egress DNS cache")

ranges = Path("docs/examples/kind/substrate/blocked-cidrs.txt").read_text().split()
entries = ['"::", prefix_len: 0']
for item in ranges:
    network = ipaddress.IPv4Network(item)
    entries.append(f"{network.network_address}, prefix_len: {network.prefixlen}")
    entries.append(f'"::ffff:{network.network_address}", prefix_len: {96 + network.prefixlen}')
lines = ["                  - { address_prefix: " + entry + " }\n" for entry in entries]
updated = updated.replace(anchor, anchor + "".join(line for line in lines if line not in updated))
if updated != original:
    config["data"]["envoy.yaml"] = updated
    subprocess.run(kubectl + ["replace", "-f", "-"], input=json.dumps(config), text=True, check=True)
    subprocess.run(kubectl + ["rollout", "restart", "deployment/atenet-egress"], check=True)
subprocess.run(kubectl + ["rollout", "status", "deployment/atenet-egress", "--timeout=180s"], check=True)
