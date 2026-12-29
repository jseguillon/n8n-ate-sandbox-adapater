package substrateadapter

import (
	"context"
	"testing"
	"time"

	"github.com/jseguillon/n8n-ate-sandbox-adapater/internal/pb"
	ate "go.ate.dev/substrate/api/ateapi/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

// The Actor exists, but its first start has not returned yet.
type interruptedStart struct {
	*memoryControl
	entered chan struct{}
}

func (c *interruptedStart) ResumeActor(ctx context.Context, _ *ate.ResumeActorRequest, _ ...grpc.CallOption) (*ate.ResumeActorResponse, error) {
	close(c.entered)
	<-ctx.Done()
	return nil, status.FromContextError(ctx.Err()).Err()
}

func TestDeleteCancelsCreate(t *testing.T) {
	adapter, control, request := newTestWorkspace(t)
	start := &interruptedStart{memoryControl: control, entered: make(chan struct{})}
	adapter.control = start
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	created := make(chan error, 1)
	go func() {
		_, err := adapter.CreateSandbox(ctx, request)
		created <- err
	}()
	select {
	case <-start.entered:
	case err := <-created:
		t.Fatalf("create ended before first start: %v", err)
	case <-ctx.Done():
		t.Fatal("first start did not begin")
	}
	id := request.SandboxId
	if _, err := adapter.DeleteSandbox(ctx, &pb.DeleteSandboxRequest{SandboxId: id}); err != nil {
		t.Fatal(err)
	}
	if err := <-created; status.Code(err) != codes.Canceled {
		t.Fatalf("expected delete to cancel create, got %v", err)
	}
	if control.creates != 1 || control.actor != nil {
		t.Fatal("expected the partially created Actor to be deleted")
	}
	checkState(t, adapter, id, pb.SandboxState_SANDBOX_STATE_GONE)
}

func checkState(t *testing.T, adapter *Server, id string, want pb.SandboxState) {
	t.Helper()
	got, err := adapter.GetSandbox(t.Context(), &pb.GetSandboxRequest{SandboxId: id})
	if err != nil || got.GetState() != want {
		t.Fatalf("GetSandbox: got %v, %v, want %v", got, err, want)
	}
}

func TestUnknownSandbox(t *testing.T) {
	adapter, _, request := newTestWorkspace(t)
	ctx := t.Context()
	id := request.SandboxId
	checkState(t, adapter, id, pb.SandboxState_SANDBOX_STATE_GONE)
	if _, err := adapter.StopSandbox(ctx, &pb.StopSandboxRequest{SandboxId: id}); status.Code(err) != codes.NotFound {
		t.Fatalf("stop: %v", err)
	}
	if _, err := adapter.StartSandbox(ctx, &pb.StartSandboxRequest{SandboxId: id}); status.Code(err) != codes.NotFound {
		t.Fatalf("start: %v", err)
	}
	if _, err := adapter.DeleteSandbox(ctx, &pb.DeleteSandboxRequest{SandboxId: id}); err != nil {
		t.Fatal(err)
	}
}

func TestRepeatedLifecycleCalls(t *testing.T) {
	adapter, control, request := newTestWorkspace(t)
	ctx := t.Context()
	id := request.SandboxId
	// A retry can reach the same adapter before the first caller gets its reply.
	results := make(chan *pb.CreateSandboxResponse, 2)
	for range 2 {
		go func() {
			result, err := adapter.CreateSandbox(ctx, request)
			if err != nil {
				t.Errorf("create: %v", err)
			}
			results <- result
		}()
	}
	first, second := <-results, <-results
	if first.GetDaemonEndpoint() == nil || !proto.Equal(first, second) || control.creates != 1 {
		t.Fatal("expected one Actor and identical endpoints")
	}
	checkState(t, adapter, id, pb.SandboxState_SANDBOX_STATE_RUNNING)
	for range 2 {
		if _, err := adapter.StopSandbox(ctx, &pb.StopSandboxRequest{SandboxId: id}); err != nil {
			t.Fatal(err)
		}
	}
	checkState(t, adapter, id, pb.SandboxState_SANDBOX_STATE_STOPPED)
	list, err := adapter.ListSandboxes(ctx, &pb.ListSandboxesRequest{Labels: request.Labels})
	if err != nil || len(list.GetSandboxes()) != 1 || list.Sandboxes[0].SandboxId != id || list.Sandboxes[0].State != pb.SandboxState_SANDBOX_STATE_STOPPED {
		t.Fatalf("stopped inventory: %v, %v", list, err)
	}
	for range 2 {
		result, err := adapter.StartSandbox(ctx, &pb.StartSandboxRequest{SandboxId: id})
		if err != nil || result.GetKept() != pb.StopKeeps_STOP_KEEPS_FILES || !proto.Equal(result.GetDaemonEndpoint(), first.GetDaemonEndpoint()) {
			t.Fatalf("start: %v, %v", result, err)
		}
	}
	for range 2 {
		if _, err := adapter.DeleteSandbox(ctx, &pb.DeleteSandboxRequest{SandboxId: id}); err != nil {
			t.Fatal(err)
		}
	}
	checkState(t, adapter, id, pb.SandboxState_SANDBOX_STATE_GONE)
}

func TestDeleteCancelsOnlyMatchingCreates(t *testing.T) {
	var tracker createTracker
	ctx := t.Context()
	active, finishActive, err := tracker.beginCreate(ctx, "a")
	if err != nil {
		t.Fatal(err)
	}
	queued, finishQueued, err := tracker.beginCreate(ctx, "a")
	if err != nil {
		t.Fatal(err)
	}
	other, finishOther, err := tracker.beginCreate(ctx, "b")
	if err != nil {
		t.Fatal(err)
	}
	finishDelete := tracker.beginDelete("a")
	finishRetry := tracker.beginDelete("a")
	if active.Err() == nil || queued.Err() == nil || other.Err() != nil {
		t.Fatal("delete must cancel only creates for the same ID")
	}
	finishActive()
	finishQueued()
	finishDelete()
	if _, _, err := tracker.beginCreate(ctx, "a"); status.Code(err) != codes.Canceled {
		t.Fatalf("create during second delete: %v", err)
	}
	finishRetry()
	finishOther()
	_, finish, err := tracker.beginCreate(ctx, "a")
	if err != nil {
		t.Fatal(err)
	}
	finish()
	if len(tracker.byID) != 0 {
		t.Fatal("idle sandboxes remain in the tracker")
	}
}

type pausedSnapshot struct {
	*memoryControl
	entered chan struct{}
	release chan struct{}
}

func (c *pausedSnapshot) SuspendActor(ctx context.Context, request *ate.SuspendActorRequest, opts ...grpc.CallOption) (*ate.SuspendActorResponse, error) {
	close(c.entered)
	select {
	case <-c.release:
		return c.memoryControl.SuspendActor(ctx, request, opts...)
	case <-ctx.Done():
		return nil, status.FromContextError(ctx.Err()).Err()
	}
}

func TestConcurrentStopStart(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	adapter, control, request := newTestWorkspace(t)
	if _, err := adapter.CreateSandbox(ctx, request); err != nil {
		t.Fatal(err)
	}
	snapshot := &pausedSnapshot{memoryControl: control, entered: make(chan struct{}), release: make(chan struct{})}
	adapter.control = snapshot
	id := request.SandboxId
	stopped := make(chan error, 1)
	go func() {
		_, err := adapter.StopSandbox(ctx, &pb.StopSandboxRequest{SandboxId: id})
		stopped <- err
	}()
	select {
	case <-snapshot.entered:
	case err := <-stopped:
		t.Fatalf("stop ended before snapshot: %v", err)
	case <-ctx.Done():
		t.Fatal("snapshot did not begin")
	}
	// The start must take effect after the pending snapshot.
	started := make(chan error, 1)
	starting := make(chan struct{})
	go func() {
		close(starting)
		_, err := adapter.StartSandbox(ctx, &pb.StartSandboxRequest{SandboxId: id})
		started <- err
	}()
	<-starting
	close(snapshot.release)
	if err := <-stopped; err != nil {
		t.Fatal(err)
	}
	if err := <-started; err != nil {
		t.Fatal(err)
	}
	checkState(t, adapter, id, pb.SandboxState_SANDBOX_STATE_RUNNING)
}
