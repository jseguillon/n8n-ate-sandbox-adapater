package substrateadapter

import (
	"testing"

	"github.com/jseguillon/n8n-ate-sandbox-adapater/internal/pb"
	ate "go.ate.dev/substrate/api/ateapi/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Only ATE state survives the loss of the first adapter.
func newTestReplica(t *testing.T, control *memoryControl) *Server {
	t.Helper()
	replica, err := New(control, "n8n", "template", "https://router.example:8444")
	if err != nil {
		t.Fatal(err)
	}
	return replica
}

func TestRecoverTransitions(t *testing.T) {
	ctx := t.Context()
	adapter, fake, request := newTestWorkspace(t)
	if _, err := adapter.CreateSandbox(ctx, request); err != nil {
		t.Fatal(err)
	}
	replica := newTestReplica(t, fake)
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
	policy := fake.policy
	fake.policy = &ate.EgressPolicy{}
	if _, err := replica.StartSandbox(ctx, start); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("resume with a mismatched policy: %v", err)
	}
	fake.policy = policy
	fake.resumeErr = status.Error(codes.Aborted, "busy")
	if _, err := replica.StartSandbox(ctx, start); status.Code(err) != codes.Unavailable {
		t.Fatalf("lease conflict: %v", err)
	}
	fake.resumeErr = nil
	if _, err := replica.StartSandbox(ctx, start); err != nil || fake.actor.Status.State != ate.ActorState_ACTOR_STATE_RUNNING || fake.creates != 1 {
		t.Fatalf("finish resume: %v", err)
	}
}

// ATE commits the operation before the connection drops. Keep dropping the
// same reply so a retry can only succeed if it skips the completed step.
func TestCreateAfterLostReply(t *testing.T) {
	for _, operation := range []string{"CreateActor", "CreateActorEgressPolicy", "ResumeActor"} {
		t.Run(operation, func(t *testing.T) {
			ctx := t.Context()
			adapter, control, request := newTestWorkspace(t)
			control.loseReply = operation
			if _, err := adapter.CreateSandbox(ctx, request); status.Code(err) != codes.Unavailable {
				t.Fatalf("interrupted creation: %v", err)
			}
			uid := control.actor.GetMetadata().GetUid()
			if uid == "" {
				t.Fatal("ATE did not persist the Actor")
			}

			replica := newTestReplica(t, control)
			result, err := replica.CreateSandbox(ctx, request)
			if err != nil {
				t.Fatal(err)
			}
			if control.creates != 1 || control.actor.GetMetadata().GetUid() != uid {
				t.Fatal("retry replaced the Actor")
			}
			if control.actor.GetStatus().GetState() != ate.ActorState_ACTOR_STATE_RUNNING || len(control.policy.GetRules()) != 2 {
				t.Fatal("expected a running Actor with the public egress policy")
			}
			if result.GetDaemonEndpoint().GetHeaders()["ate-target-actor"] != "n8n/"+control.actor.GetMetadata().GetName() {
				t.Fatal("retry returned a different Actor route")
			}
		})
	}
}

func TestDeleteAfterLostReply(t *testing.T) {
	ctx := t.Context()
	adapter, control, request := newTestWorkspace(t)
	if _, err := adapter.CreateSandbox(ctx, request); err != nil {
		t.Fatal(err)
	}
	control.loseReply = "DeleteActor"
	deletion := &pb.DeleteSandboxRequest{SandboxId: request.SandboxId}
	if _, err := adapter.DeleteSandbox(ctx, deletion); status.Code(err) != codes.Unavailable || control.actor != nil {
		t.Fatalf("expected a lost reply after deletion, got %v", err)
	}
	replica := newTestReplica(t, control)
	if _, err := replica.DeleteSandbox(ctx, deletion); err != nil {
		t.Fatal(err)
	}
}

// The runner cleans up a failed create unless the error allows a retry.
func TestCreateDuringResume(t *testing.T) {
	ctx := t.Context()
	adapter, control, request := newTestWorkspace(t)
	control.resumeErr = status.Error(codes.Unavailable, "connection lost")
	if _, err := adapter.CreateSandbox(ctx, request); status.Code(err) != codes.Unavailable {
		t.Fatalf("interrupted creation: %v", err)
	}
	control.actor.Status.State = ate.ActorState_ACTOR_STATE_RESUMING
	control.resumeErr = status.Error(codes.Aborted, "lease held")
	replica := newTestReplica(t, control)
	if _, err := replica.CreateSandbox(ctx, request); status.Code(err) != codes.Unavailable {
		t.Fatalf("expected a retryable conflict, got %v", err)
	}
	control.resumeErr = nil
	if _, err := replica.CreateSandbox(ctx, request); err != nil || control.creates != 1 {
		t.Fatalf("create retry: %v, Actor count: %d", err, control.creates)
	}
}
