# Workspace concurrency

Run one active adapter per shared Atespace. Concurrent requests for different workspaces can resume Actors and wait for durable checkpoints independently. Create, start, stop and delete operations on the same sandbox UUID execute one at a time, including retries with a different egress mode. A canceled caller can leave the queue without waiting for an ATE operation to finish.

With a positive quota, new allocations share a separate lock across the capacity check and Actor creation. This prevents two requests from claiming the last slot. The adapter releases that lock before installing the egress policy and resuming the Actor. Suspended workspaces count against capacity. At zero capacity, distinct UUIDs can allocate Actors concurrently.

Both locks are local to the process. Adding replicas behind the same Service would allow competing allocations. To add capacity with the current architecture, use independent adapter deployments with dedicated Atespaces and credentials. Size the WorkerPool for the expected number of active Actors.

Run `CGO_ENABLED=1 go test -race ./...` with a C compiler to check concurrency and admission. The tests use simulated ATE calls.
