# PostgreSQL workspace mappings

Use one database per ATE cluster and a fresh, dedicated Atespace. All replicas
serving that space must use the same database. Keep the existing deployment
for any workspaces that use name-based discovery, including suspended ones.
Switching modes in place hides those workspaces from the runner.

## Setup

1. Apply [schema.sql](schema.sql) once as the database owner. Give the
   adapter role schema usage and SELECT, INSERT, UPDATE and DELETE on
   `sandbox_mapping`. Keep schema creation privileges with the owner.
2. Set `SUBSTRATE_ADAPTER_DATABASE_URL` to a PostgreSQL connection URL.
   With Helm, set `postgres.existingSecret` to a Secret in the adapter
   namespace whose `url` key contains that URL. Use TLS with
   `sslmode=verify-full` and a trusted CA. Keep credentials out of values.
3. Check `GetInfo` before connecting runners. An empty URL, unreachable
   database or missing table prevents startup. Back up the database and
   test restoration alongside ATE. Losing the table loses the association
   between sandbox IDs and Actors.

## Identity and labels

The primary key is the Atespace and sandbox UUID. Each reservation has an
opaque Actor name starting with `off-pg-` or `web-pg-`. The name identifies
the network policy. Runner IDs have no Actor name length constraint.

The first create stores the entire string map. Retries preserve it.
[Remote Runtime v1](https://github.com/n8n-io/n8n-sandbox-service/blob/service/v1.20.0/proto/remoteruntime/v1/remoteruntime.proto#L234-L246)
requires every filter entry to match exactly. For example, a filter with
`runner_id=runner-0` and `project=alpha` requires both values. An empty
filter selects all mapped sandboxes in the space. A missing key differs
from an empty value. PostgreSQL uses JSONB containment and a GIN index.
Labels cannot contain NUL. Keep secrets out of labels.

The stock runner sends only `runner_id` for ownership, cleanup and counting.
Helm pod labels do not become sandbox labels. Other clients can supply more
keys. A list returns all labels and reads live state with one ATE GetActor
per match. Broad filters can be slow. A UUID lookup uses one mapping and
one GetActor, regardless of inventory size.

## Recovery limits

A committed reservation precedes Actor creation. A retry resolves the same
name after a lost response. Create and delete lock that row during ATE
calls. Once recorded, the Actor UID must still match. Delete removes the row
after ATE confirms deletion or absence. An interrupted operation needs a
retry. There is no background reconciliation. Inspect unresolved reservations
with a null Actor UID and compare their names against ATE before intervening.
A database outage returns UNAVAILABLE. ATE and PostgreSQL have no shared
transaction.

The chart keeps one replica. Row locks do not coordinate concurrent start
and stop operations across replicas or cancel a create on another replica.
Runner affinity and runner startup cleanup still apply.

## Integration tests

Set `TEST_ADAPTER_POSTGRES_URL` to a disposable database where the test user
can create schemas. Run `go test -race -count=1 -run TestPostgres ./internal/substrateadapter`.
The tests use real PostgreSQL connections and a simulated ATE control API.
Each test creates and removes its own schema.
