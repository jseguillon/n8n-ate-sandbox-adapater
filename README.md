# n8n Agent Substrate remote adapter

An experimental runtime adapter for n8n Sandbox Service. It provisions offline
workspaces as Agent Substrate Actors. The n8n runner sends commands and files
directly through the ATE router over mTLS; this adapter handles lifecycle only.

Start with the [Kind quickstart](docs/quickstart-substrate-remote.md).
The separate runner revision is pinned in [sandbox-service.rev](sandbox-service.rev).
This is a disposable lab, not a production deployment.
