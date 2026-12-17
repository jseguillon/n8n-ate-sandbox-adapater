# Agent Substrate remote adapter proof of concept

This trusted-lab integration uses the experimental n8n Sandbox Service stack
ending in [#525](https://github.com/n8n-io/n8n-sandbox-service/pull/525), plus
the runner's generic daemon mTLS support. [sandbox-service.rev](../sandbox-service.rev)
pins the exact runner revision. The adapter has its own Go module, image and
deployment. The design and deployment are subject to change.

The build fetches the pinned Sandbox Service source and materializes its
versioned generated gRPC bindings in this module. The adapter does not import
Sandbox Service's internal packages or link against the runner. Run
`make test` to prepare the bindings and test the adapter.

- Lifecycle: `runner-remote → gRPC/TLS + bearer → adapter → ATE Control API/TLS + projected token`.
- Workspace: `runner-remote → mTLS CONNECT on atenet-router → HTTP daemon on Actor port 8081`.
- The adapter returns a fixed router origin, `ate-target-actor` and an
  Actor-specific CONNECT authority. The runner shares one origin-scoped
  transport between its health probe and workspace proxy. It reloads the
  projected key pair on new TLS handshakes. The adapter never proxies commands.
- The daemon runs in the stock digest-pinned n8n sandbox image without a
  command or entrypoint override. The ActorTemplate probes `/healthz:8081`.
- Workspace only, no volumes and offline requests only. The runner passes
  the create-time egress mode and blocked CIDRs; the adapter installs an
  empty ATE policy before waking an offline Actor. It rejects `PUBLIC`
  rather than ignoring any requested restriction.

## Deploy the local lab

Start Docker and install Kind v0.31.0, `kubectl`, `envsubst`, Go 1.27 or newer,
Git, `crane`, OpenSSL, and Python 3. Then run:

```sh
make substrate-remote-kind
```

The first run creates `substrate-remote` if needed and bootstraps the lab on an
empty cluster. It installs Substrate v1.0.1, a gVisor WorkerPool, the Atespace
and ActorTemplate, the Sandbox Service API, and generated TLS and registration
Secrets. The API uses a ClusterIP Service. To inspect the default lab without
changing your current Kubernetes context:

```bash
kubectl --kubeconfig <(kind get kubeconfig --name substrate-remote) \
  --context kind-substrate-remote -n sandbox-system get pods
```

Rerun the same command if setup is interrupted. Set `KIND_CLUSTER` to use a
different disposable Kind cluster. For a manually configured lab, see below.

Do not send customer workloads to this POC. Substrate v1.0 does not expose all
isolation controls in the n8n remote runtime contract (notably no-new-privileges
and a per-Actor PID limit). The adapter rejects nonzero PID requests. For this
lab only, the runner image includes [a local build patch](../patches/lab-allow-unset-pids-limit.patch)
that allows explicit zero PIDs (no per-Actor limit requested). This is not a
change in the mTLS branch. Do not treat this opt-out as enforcing a PID limit.

## Deploy to a preconfigured lab

Use a dedicated Sandbox Service API with no other eligible runner. Projected pod
identity requires the corresponding Kubernetes features and Substrate signers.
Limit the runner, adapter, and ATE Control API to their intended clients.

1. Export these defaults before rendering the lab manifests, or use your own
   values and keep them exported for deployment:

   ```sh
   export SERVICE_NS=sandbox-system ATESPACE=substrate-remote ATE_WORKLOAD=substrate-remote
   export ACTOR_TEMPLATE=substrate-remote-stock-rootfs
   export SANDBOX_IMAGE=docker.io/n8nio/n8n-sandbox-service-sandbox@sha256:83d7cf8eb48ec0a5098f66fed2d02939490065f57e83f59a78e8fd9c0428d953
   ```

   Render `docs/examples/substrate-remote/access-policy.yaml` and
   `actor-template.yaml` with `envsubst`. Install the policy in the dedicated
   Atespace and create the new template with `kubectl ate`. Do not replace
   an existing Atespace policy. Use the same stock `SANDBOX_IMAGE` digest
   for the template and runner. Check that the router Service exposes its
   TLS CONNECT listener (default `https://atenet-router.ate-system.svc:8444`);
   the ordinary HTTPS listener routes to Actor port 80. The adapter's Kubernetes
   ServiceAccount needs Control access; the runner's SPIFFE ID needs router ingress access.
2. In the example namespace, provision `substrate-remote-auth` with a
   strong random `token` and `substrate-remote-tls` with `tls.crt`,
   `tls.key` and `ca.crt`. Issue the adapter server certificate for
   `substrate-remote-adapter.<namespace>.svc`. Prepare the separate runner
   registration environment Secret (default `substrate-remote-runner-registration`)
   with the API address, registration token, runner API key and TLS file variables in
   [Sandbox Service configuration](https://github.com/jseguillon/n8n-sandbox-service-substrate/blob/feat/remote-daemon-mtls/docs/configuration.md#shared-runner-config). Those variables must
   point to files provided by `RUNNER_TLS_SECRET` (default
   `substrate-remote-runner-tls`), mounted at `/runner-tls`.
   The runner serving certificate must include
   `substrate-remote-runner-0.substrate-remote-runner.<namespace>.svc`.
3. Run `make substrate-remote-kind` after lab setup. No environment variables are required when
   the lab matches [the deploy script's defaults](../scripts/deploy-substrate-remote-kind.sh).
   It builds the runner and adapter images, loads them into the named Kind cluster,
   and applies the single-runner overlay. Set `KIND_IMAGE_REGISTRY` to an already-configured
   Kind registry mirror (such as `localhost:5001`) to push images and deploy
   by digest instead of using `kind load`. Rollout status alone is not a
   functional check.

## Acceptance checks

1. Confirm this runner is registered. Create a workspace explicitly with
   `POST /sandboxes` and `{"egress":"none"}` in the
   [Sandbox Service API](https://github.com/jseguillon/n8n-sandbox-service-substrate/blob/feat/remote-daemon-mtls/docs/API.md#post-sandboxes). Verify the Actor is running
   and the runner's probe reaches the stock daemon through the CONNECT
   listener. Create a file through the API, execute a command to read it,
   then read it back through the file API. Check the actor cannot reach the
   network; confirm a `public` request creates no Actor.
2. Trigger idle stop and access the workspace again. The same Actor should
   resume and return the file; process memory is not promised. A local
   ROOTFS checkpoint can be usable before the durable upload completes.
   The upstream runner still deletes its own Actors at startup and shutdown;
   stop/start does not preserve workspaces across a runner rollout.
3. Delete the sandbox and confirm its Actor is gone. Keep this explicit lab
   check separate from local tests, which use an in-memory ATE client and an
   mTLS CONNECT test server rather than a real Kubernetes worker.

## GitHub Actions

[Substrate remote on Kind](../.github/workflows/e2e-substrate-remote.yml) uses
an ephemeral GitHub-hosted runner and generates disposable credentials; it
does not use a developer's kubeconfig. The focused race tests gate a single
Kind smoke job. That job creates two offline workspaces, checks distinct file
markers at the same path and an exec stream, observes the first Actor enter
`SUSPENDED` via the Sandbox Service idle sweeper, wakes it through the API and
checks the same Actor UID and retained file. It touches the second workspace
while it waits and checks that its marker is unchanged. This tests local
ROOTFS continuation, not recovery after worker loss or snapshot upload.

The workflow publishes the completed checks in the run summary and uploads
`substrate-kind-diagnostics-<attempt>` even on test failure.
It collects Kind node logs, pod logs, events, HTTP status, and exec events before
cleanup. It does not collect the kubeconfig, Secret manifests or TLS key files.
