package substrateadapter

import (
	"testing"

	"github.com/jseguillon/n8n-ate-sandbox-adapater/internal/pb"
	ate "go.ate.dev/substrate/api/ateapi/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestRecoverTransitions(t *testing.T) {
	ctx := t.Context()
	adapter, fake, request := newTestWorkspace(t)
	if _, err := adapter.CreateSandbox(ctx, request); err != nil {
		t.Fatal(err)
	}
	// A different adapter must be able to finish the interrupted operation.
	replica, err := New(fake, "n8n", "template", "https://router.example")
	if err != nil {
		t.Fatal(err)
	}
	stop := &pb.StopSandboxRequest{SandboxId: request.SandboxId}
	start := &pb.StartSandboxRequest{SandboxId: request.SandboxId}
	checkPending := func() {
		t.Helper()
		if _, err := replica.GetSandbox(ctx, &pb.GetSandboxRequest{SandboxId: request.SandboxId}); status.Code(err) != codes.Unavailable {
			t.Fatalf("get during transition: %v", err)
		}
		if _, err := replica.ListSandboxes(ctx, &pb.ListSandboxesRequest{}); status.Code(err) != codes.Unavailable {
			t.Fatalf("list during transition: %v", err)
		}
		list, err := replica.ListSandboxes(ctx, &pb.ListSandboxesRequest{Labels: map[string]string{"runner_id": "other"}})
		if err != nil || len(list.Sandboxes) != 0 {
			t.Fatalf("unrelated inventory: %v, %v", list, err)
		}
	}
	fake.actor.Status.State = ate.ActorState_ACTOR_STATE_SUSPENDING
	checkPending()
	if _, err := replica.StartSandbox(ctx, start); status.Code(err) != codes.Unavailable {
		t.Fatalf("start during suspension: %v", err)
	}
	if _, err := replica.StopSandbox(ctx, stop); err != nil || fake.actor.Status.State != ate.ActorState_ACTOR_STATE_SUSPENDED {
		t.Fatalf("finish suspension: %v", err)
	}
	fake.actor.Status.State = ate.ActorState_ACTOR_STATE_RESUMING
	checkPending()
	if _, err := replica.StopSandbox(ctx, stop); status.Code(err) != codes.Unavailable {
		t.Fatalf("stop during resume: %v", err)
	}
	fake.resumeErr = status.Error(codes.Aborted, "busy")
	if _, err := replica.StartSandbox(ctx, start); status.Code(err) != codes.Unavailable {
		t.Fatalf("lease conflict: %v", err)
	}
	fake.resumeErr = nil
	if _, err := replica.StartSandbox(ctx, start); err != nil || fake.actor.Status.State != ate.ActorState_ACTOR_STATE_RUNNING || fake.creates != 1 {
		t.Fatalf("finish resume: %v", err)
	}
}
