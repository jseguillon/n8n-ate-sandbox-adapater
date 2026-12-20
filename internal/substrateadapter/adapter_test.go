package substrateadapter

import (
	"context"
	"testing"

	"github.com/jseguillon/n8n-ate-sandbox-adapater/internal/pb"
	ate "go.ate.dev/substrate/api/ateapi/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type memoryControl struct {
	ate.ControlClient
	template *ate.ActorTemplate
	actor    *ate.Actor
	policy   *ate.EgressPolicy
	creates  int
}

func (m *memoryControl) GetActorTemplate(context.Context, *ate.GetActorTemplateRequest, ...grpc.CallOption) (*ate.ActorTemplate, error) {
	return m.template, nil
}
func (m *memoryControl) GetActor(context.Context, *ate.GetActorRequest, ...grpc.CallOption) (*ate.Actor, error) {
	if m.actor == nil {
		return nil, status.Error(codes.NotFound, "absent")
	}
	return m.actor, nil
}
func (m *memoryControl) CreateActor(_ context.Context, request *ate.CreateActorRequest, _ ...grpc.CallOption) (*ate.Actor, error) {
	m.creates++
	m.actor = request.GetActor()
	m.actor.Metadata.Uid = "create-uid"
	m.actor.Status = &ate.ActorStatus{}
	return m.actor, nil
}
func (m *memoryControl) GetActorEgressPolicy(context.Context, *ate.GetActorEgressPolicyRequest, ...grpc.CallOption) (*ate.EgressPolicy, error) {
	if m.policy == nil {
		return nil, status.Error(codes.NotFound, "absent")
	}
	return m.policy, nil
}
func (m *memoryControl) CreateActorEgressPolicy(_ context.Context, request *ate.CreateActorEgressPolicyRequest, _ ...grpc.CallOption) (*ate.EgressPolicy, error) {
	m.policy = request.GetEgressPolicy()
	return m.policy, nil
}
func (m *memoryControl) ResumeActor(context.Context, *ate.ResumeActorRequest, ...grpc.CallOption) (*ate.ResumeActorResponse, error) {
	if m.policy == nil || len(m.policy.GetRules()) != 0 {
		return nil, status.Error(codes.FailedPrecondition, "missing offline policy")
	}
	m.actor.Status.State = ate.ActorState_ACTOR_STATE_RUNNING
	return &ate.ResumeActorResponse{}, nil
}
func (m *memoryControl) SuspendActor(_ context.Context, request *ate.SuspendActorRequest, _ ...grpc.CallOption) (*ate.SuspendActorResponse, error) {
	if request.GetOptions().GetMode() != ate.DurabilityMode_DURABILITY_MODE_SYNCHRONOUS {
		return nil, status.Error(codes.InvalidArgument, "expected synchronous snapshot durability")
	}
	m.actor.Status.State = ate.ActorState_ACTOR_STATE_SUSPENDED
	return &ate.SuspendActorResponse{}, nil
}
func (m *memoryControl) ListActors(context.Context, *ate.ListActorsRequest, ...grpc.CallOption) (*ate.ListActorsResponse, error) {
	result := &ate.ListActorsResponse{}
	if m.actor != nil {
		result.Actors = []*ate.Actor{m.actor}
	}
	return result, nil
}
func (m *memoryControl) DeleteActor(_ context.Context, request *ate.DeleteActorRequest, _ ...grpc.CallOption) (*ate.Actor, error) {
	if m.actor.GetMetadata().GetUid() != request.GetOptions().GetUid() {
		return nil, status.Error(codes.FailedPrecondition, "UID mismatch")
	}
	before := m.actor
	m.actor = nil
	return before, nil
}

func TestOfflineWorkspaceLifecycle(t *testing.T) {
	ctx := t.Context()
	digest := "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	registry := "registry.example/n8n"
	fake := &memoryControl{template: &ate.ActorTemplate{
		Containers: []*ate.Container{{Command: []string{"/usr/local/bin/sandbox-daemon"}, Args: []string{"--listen-addr", ":80"}, Image: registry + "@" + digest, WakeupProbe: &ate.WakeupProbe{HttpGet: &ate.HttpGetAction{Path: "/healthz", Port: 80}},
			SecurityContext: &ate.SecurityContext{Capabilities: &ate.Capabilities{Add: []string{"NET_BIND_SERVICE"}, Drop: []string{"ALL"}}}}},
		SnapshotConfig: &ate.SnapshotConfig{PreferredFidelity: ate.SnapshotFidelity_SNAPSHOT_FIDELITY_ROOTFS, GoldenSnapshotConfig: &ate.GoldenSnapshotConfig{Mode: ate.GoldenSnapshotMode_GOLDEN_SNAPSHOT_MODE_DISABLED}},
		Resources:      &ate.ResourceRequirements{Limits: &ate.Resources{CpuMillicores: 1000, MemoryBytes: 536870912}},
	}}
	adapter, err := New(fake, "n8n", "template", "runner", "https://router.example:8444", 2)
	if err != nil {
		t.Fatal(err)
	}
	checkInfo := func(want codes.Code) {
		t.Helper()
		_, err := adapter.GetInfo(ctx, &pb.GetInfoRequest{})
		if status.Code(err) != want {
			t.Fatalf("GetInfo: got %v, want %v", err, want)
		}
	}
	checkInfo(codes.FailedPrecondition)
	fake.template.SnapshotConfig.GoldenSnapshotConfig.Mode = ate.GoldenSnapshotMode_GOLDEN_SNAPSHOT_MODE_ENABLED
	checkInfo(codes.Unavailable)
	golden := &ate.GoldenSnapshotStatus{ErrorMessage: "build failed"}
	fake.template.Status = &ate.ActorTemplateStatus{GoldenSnapshotStatus: golden}
	checkInfo(codes.FailedPrecondition)
	golden.ErrorMessage = ""
	golden.GoldenTag = &ate.ObjectRef{Atespace: "n8n", Name: "ready"}
	checkInfo(codes.OK)
	id := "f11d5c09-c059-4471-97b2-d8dc22c29861"
	request := &pb.CreateSandboxRequest{SandboxId: id, Kind: pb.SandboxKind_SANDBOX_KIND_WORKSPACE, Egress: pb.Egress_EGRESS_PUBLIC,
		Labels: map[string]string{"runner_id": "runner"}, Image: &pb.Image{Reference: registry, Digest: digest}, Resources: &pb.Resources{CpuPercent: 100, MemoryBytes: 536870912}}
	if _, err = adapter.CreateSandbox(ctx, request); status.Code(err) != codes.InvalidArgument || fake.creates != 0 {
		t.Fatalf("public egress did not fail closed: %v", err)
	}
	request.Egress = pb.Egress_EGRESS_NONE
	request.Resources.PidsLimit = 128
	if _, err = adapter.CreateSandbox(ctx, request); status.Code(err) != codes.InvalidArgument || fake.creates != 0 {
		t.Fatal("accepted a custom PID limit")
	}
	request.Resources.PidsLimit = 256
	adapter.ForceOfflineEgress = true
	request.Egress = pb.Egress_EGRESS_UNSPECIFIED
	if _, err = adapter.CreateSandbox(ctx, request); status.Code(err) != codes.InvalidArgument || fake.creates != 0 {
		t.Fatal("accepted unspecified egress")
	}
	request.Egress = pb.Egress_EGRESS_PUBLIC
	for range 2 {
		result, err := adapter.CreateSandbox(ctx, request)
		if err != nil {
			t.Fatal(err)
		}
		actor := fake.actor.GetMetadata().GetName()
		if result.GetDaemonEndpoint().GetHeaders()["ate-target-actor"] != "n8n/"+actor ||
			len(result.GetDaemonEndpoint().GetHeaders()) != 1 {
			t.Fatal("wrong actor route")
		}
	}
	if fake.policy == nil || len(fake.policy.GetRules()) != 0 {
		t.Fatal("workspace must remain offline")
	}
	if fake.creates != 1 {
		t.Fatalf("duplicate Actor creation: %d", fake.creates)
	}
	if _, err = adapter.StopSandbox(ctx, &pb.StopSandboxRequest{SandboxId: id}); err != nil {
		t.Fatal(err)
	}
	result, err := adapter.StartSandbox(ctx, &pb.StartSandboxRequest{SandboxId: id})
	if err != nil || result.GetKept() != pb.StopKeeps_STOP_KEEPS_FILES {
		t.Fatalf("start: %v, %v", result, err)
	}
	if _, err = adapter.DeleteSandbox(ctx, &pb.DeleteSandboxRequest{SandboxId: id}); err != nil {
		t.Fatal(err)
	}
	if fake.actor != nil {
		t.Fatal("Actor was not deleted")
	}
}

func TestTemplateMigration(t *testing.T) {
	adapter, err := New(&memoryControl{}, "n8n", "golden", "runner", "https://router.example", 2)
	if err != nil {
		t.Fatal(err)
	}
	if err := adapter.MigrateTemplate("original"); err != nil {
		t.Fatal(err)
	}
	ref, err := adapter.ref("f11d5c09-c059-4471-97b2-d8dc22c29861")
	if err != nil {
		t.Fatal(err)
	}
	actor := &ate.Actor{Metadata: &ate.ResourceMetadata{Atespace: "n8n", Name: ref.Name}, ActorTemplate: &ate.ObjectRef{Atespace: "n8n", Name: "original"}}
	if !adapter.owns(actor) || adapter.templateRef().Name != "golden" {
		t.Fatal("lost original Actor or wrong creation template")
	}
	actor.ActorTemplate.Name = "unrelated"
	if adapter.owns(actor) {
		t.Fatal("accepted unrelated template")
	}
}
