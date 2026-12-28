# Working on the Agent Substrate adapter

## Repository boundaries

This repository ships the Go gRPC adapter for the n8n Sandbox Service remote runtime. Each general workspace maps to an ATE Actor. The adapter handles lifecycle operations. The runner sends workspace HTTP traffic directly to the ATE router over mTLS using the adapter's `ate-target-actor` header. Keep the adapter out of the data path.

- Keep stock n8n and Sandbox Service unchanged unless the user explicitly requests changes there. Use official release tags for the API and runner. Leave managed workspaces to suspend naturally so they remain available for inspection. Update the Sandbox Service OCI chart version in `scripts/deploy-substrate-remote-kind.sh` and the base digest in `Dockerfile.workspace` together. The chart appVersion sets both image tags. Verify the runner patch against the rendered StatefulSet. Check the release protobuf against the generated bindings.
- The module path and GitHub repository really use the spelling `n8n-ate-sandbox-adapater`. The GHCR image uses the same spelling.
- Keep the user's local `LIMITATIONS.md` untracked unless explicitly asked to commit it. Check `git status` before editing or staging. Preserve unrelated work and never stage credentials, kubeconfigs or test artifacts.
- `cmd/substrate-adapter` loads configuration and authenticates RPCs. `internal/substrateadapter` owns the lifecycle, capacity, template checks and egress policy. The generated bindings in `internal/pb` must match the pinned remote runtime protobuf. Do not edit them by hand.

## Runtime invariants

- Identify existing Actors by canonical name and Atespace. Validate the template and image digest for creation. Keep operations retry-safe. Recover the runner label from the Actor name for inventory. Follow the README migration instructions for existing workspaces.
- Require a ready golden ROOTFS snapshot before advertising readiness or creating workspaces. Suspend running Actors synchronously. Resume guarantees files only. The router uses port 80, so the template drops all capabilities and adds only NET_BIND_SERVICE.
- Match CPU and memory to the template. The adapter accepts the runner's default 256 PID request without per-Actor enforcement. There is no PID policy flag or trusted-environment startup flag.
- Use the runner's native egress choice. Offline Actors use the `off-` prefix and empty rules. Public Actors use the `web-` prefix with HTTP 80 and TLS passthrough 443. Preserve mode across retries and resume. Keep blocked-cidrs.txt aligned with the pinned runner and verify the dedicated ATE resolved address filter after upgrades.
- In n8n 3.5.4, Assistant defaults to public through the shared client. Agents separately resolves `N8N_AGENTS_AI_SANDBOX_EGRESS_POLICY` and `sandboxEgress`. Check the deployed version before assuming these paths behave alike.
- Keep the official base image pinned by digest in `Dockerfile.workspace`. Match the installed SDK to the stock Assistant manifest (1.5.2 for n8n 3.5.4). A version mismatch can leave npm retrying offline. Use the same derived image digest in the template and runner.

## Validation and deployment

- Run `make test` (Go tests and vet), `gofmt -l cmd internal` and `golangci-lint run ./...` for Go changes. Run `make shell-fmt` and `make shell-lint` after shell edits. Validate Actions changes with `actionlint`. Review the diff for ownership, credential exposure and network-policy regressions.
- See README.md for fresh Kind installation. Use an explicit kubeconfig from `kind get kubeconfig --name n8n-ate-helm` and namespace `sandbox-system`. Do not touch the separate `substrate-remote` cluster. Never print Secret values or chat content.
- The Helm path uses `./scripts/deploy-kind.sh` on `n8n-ate-helm`. Run `helm lint --strict charts/substrate-adapter` and render the chart after edits. Keep the projected Service DNS certificate, ATE token and trust bundle together. Only the runner bearer token uses a shared Secret. Pin Chart.appVersion to a published adapter with certificate reload support.
- Check for existing sessions before rerunning deployment scripts. Runner restart or shutdown can delete even suspended workspaces. The example n8n database is ephemeral. Prefer an adapter-only rollout when possible. Obtain approval before discarding user data.
- For HTTP 503 with no eligible runner, check `GET /admin/runners`. Kind runners report zero total capacity and count suspended workspaces in usage. For ATE capacity errors, check WorkerPool `n8n-workspaces` in `sandbox-workers`. Worker resources limit simultaneously running Actors. Local Kind defaults to three workers and CI uses one.
- Verify workspace creation, the Assistant manifest install offline, streamed commands, isolation, same-Actor suspend/resume and cleanup. Delete only workspaces created for the test. Report separately what was tested through the API and through the Assistant UI.
- GitHub Actions runs **Go checks**, then **Kind tests**. A separate reusable **Publish adapter** workflow publishes only the tested adapter from successful main runs to GHCR, tagged with the commit SHA. Keep package write permission confined to publication. Check the run and digest before claiming publication.
