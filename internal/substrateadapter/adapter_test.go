package substrateadapter

import (
	"context"
	"errors"
	"fmt"
	"strings"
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
	others   []*ate.Actor
	policy   *ate.EgressPolicy
	creates  int

	createErr error
	resumeErr error
}

func (m *memoryControl) GetActorTemplate(context.Context, *ate.GetActorTemplateRequest, ...grpc.CallOption) (*ate.ActorTemplate, error) {
	return m.template, nil
}
func (m *memoryControl) CreateActor(_ context.Context, request *ate.CreateActorRequest, _ ...grpc.CallOption) (*ate.Actor, error) {
	if m.createErr != nil {
		return nil, m.createErr
	}
	m.creates++
	m.actor = request.GetActor()
	m.actor.Metadata.Uid = "uid-" + m.actor.Metadata.Name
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
	if m.policy == nil {
		return nil, status.Error(codes.FailedPrecondition, "missing policy")
	}
	if m.resumeErr != nil {
		return nil, m.resumeErr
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
	result.Actors = append(result.Actors, m.others...)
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

func newTestWorkspace(t *testing.T) (*Server, *memoryControl, *pb.CreateSandboxRequest) {
	t.Helper()
	ctx := t.Context()
	digest := "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	registry := "registry.example/n8n"
	fake := &memoryControl{template: &ate.ActorTemplate{
		Containers: []*ate.Container{{Command: []string{"/usr/local/bin/sandbox-daemon"}, Args: []string{"--listen-addr", ":80"}, Image: registry + "@" + digest, WakeupProbe: &ate.WakeupProbe{HttpGet: &ate.HttpGetAction{Path: "/healthz", Port: 80}},
			SecurityContext: &ate.SecurityContext{Capabilities: &ate.Capabilities{Add: []string{"NET_BIND_SERVICE"}, Drop: []string{"ALL"}}}}},
		SnapshotConfig: &ate.SnapshotConfig{PreferredFidelity: ate.SnapshotFidelity_SNAPSHOT_FIDELITY_ROOTFS, GoldenSnapshotConfig: &ate.GoldenSnapshotConfig{Mode: ate.GoldenSnapshotMode_GOLDEN_SNAPSHOT_MODE_DISABLED}},
		Resources:      &ate.ResourceRequirements{Limits: &ate.Resources{CpuMillicores: 1000, MemoryBytes: 536870912}},
	}}
	adapter, err := New(fake, "n8n", "template", "https://router.example:8444")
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
	return adapter, fake, request
}

func TestWorkspaceImageComesFromTemplate(t *testing.T) {
	adapter, control, request := newTestWorkspace(t)
	customImage := "registry.example/custom-workspace@sha256:" + strings.Repeat("a", 64)
	control.template.Containers[0].Image = customImage

	if _, err := adapter.CreateSandbox(t.Context(), request); err != nil {
		t.Fatal(err)
	}
	if control.actor.GetActorTemplate().GetName() != adapter.template || control.template.Containers[0].Image != customImage {
		t.Fatal("expected the operator's template and workspace image")
	}
}

func TestOperatorManagedLimits(t *testing.T) {
	for _, mode := range []pb.Egress{pb.Egress_EGRESS_NONE, pb.Egress_EGRESS_PUBLIC} {
		t.Run(mode.String(), func(t *testing.T) {
			adapter, control, request := newTestWorkspace(t)
			request.Egress = mode
			request.Resources = &pb.Resources{CpuPercent: 50, MemoryBytes: 268435456, PidsLimit: 128}
			request.BlockedCidrs = []string{"192.0.2.0/24"}
			if _, err := adapter.CreateSandbox(t.Context(), request); err != nil {
				t.Fatal(err)
			}
			if control.actor.GetActorTemplate().GetName() != "template" {
				t.Fatal("expected the Actor to inherit its template limits")
			}
			wantRules := 0
			if mode == pb.Egress_EGRESS_PUBLIC {
				wantRules = 2
			}
			if control.policy == nil || len(control.policy.GetRules()) != wantRules {
				t.Fatalf("unexpected egress policy for %v", mode)
			}
		})
	}
}

func TestUnsupportedDiskLimit(t *testing.T) {
	adapter, control, request := newTestWorkspace(t)
	request.Resources.DiskBytes = 1024
	if _, err := adapter.CreateSandbox(t.Context(), request); status.Code(err) != codes.InvalidArgument || control.creates != 0 {
		t.Fatalf("expected disk limit rejection before creation, got %v", err)
	}
}

func TestWorkspaceLifecycle(t *testing.T) {
	ctx := t.Context()
	adapter, fake, request := newTestWorkspace(t)
	id := request.SandboxId
	var err error
	request.Egress = pb.Egress_EGRESS_UNSPECIFIED
	if _, err = adapter.CreateSandbox(ctx, request); status.Code(err) != codes.InvalidArgument || fake.creates != 0 {
		t.Fatal("accepted unspecified egress")
	}
	for _, mode := range []pb.Egress{pb.Egress_EGRESS_PUBLIC, pb.Egress_EGRESS_NONE} {
		fake.creates = 0
		fake.policy = nil
		request.Egress = mode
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
		expected := 0
		if mode == pb.Egress_EGRESS_PUBLIC {
			expected = 2
		}
		if fake.policy == nil || len(fake.policy.GetRules()) != expected {
			t.Fatal("incorrect Actor egress rules")
		}
		listed, err := adapter.ListSandboxes(ctx, &pb.ListSandboxesRequest{})
		if err != nil || len(listed.GetSandboxes()) != 1 || listed.GetSandboxes()[0].GetSandboxId() != id {
			t.Fatal("wrong listed workspace ID")
		}
		request.Egress = pb.Egress_EGRESS_PUBLIC
		if mode == pb.Egress_EGRESS_PUBLIC {
			request.Egress = pb.Egress_EGRESS_NONE
		}
		if _, err = adapter.CreateSandbox(ctx, request); status.Code(err) != codes.FailedPrecondition {
			t.Fatal("changed egress on retry")
		}
		if fake.creates != 1 {
			t.Fatalf("duplicate Actor creation: %d", fake.creates)
		}
		if _, err = adapter.StopSandbox(ctx, &pb.StopSandboxRequest{SandboxId: id}); err != nil {
			t.Fatal(err)
		}
		saved := fake.policy
		fake.policy = &ate.EgressPolicy{Rules: []*ate.EgressRule{{}}}
		if _, err = adapter.StartSandbox(ctx, &pb.StartSandboxRequest{SandboxId: id}); status.Code(err) != codes.FailedPrecondition {
			t.Fatal("accepted changed policy")
		}
		fake.policy = saved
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
}

func TestInventoryUsesActorAtespaceAndName(t *testing.T) {
	adapter, fake, request := newTestWorkspace(t)
	if _, err := adapter.CreateSandbox(t.Context(), request); err != nil {
		t.Fatal(err)
	}
	if fake.actor.GetActorTemplate().GetName() != adapter.template {
		t.Fatal("creation did not use the configured template")
	}

	// Only the configured Atespace belongs in this inventory.
	fake.others = []*ate.Actor{{
		Metadata:      &ate.ResourceMetadata{Atespace: "other", Name: fake.actor.Metadata.Name},
		ActorTemplate: adapter.templateRef(),
	}}
	for _, template := range []*ate.ObjectRef{
		{Atespace: adapter.space, Name: "different"},
		nil,
	} {
		fake.actor.ActorTemplate = template
		list, err := adapter.ListSandboxes(t.Context(), &pb.ListSandboxesRequest{})
		if err != nil || len(list.GetSandboxes()) != 1 || list.Sandboxes[0].SandboxId != request.SandboxId {
			t.Fatalf("inventory with template %v: %v, %v", template, list, err)
		}
		actor, _, err := adapter.lookup(t.Context(), request.SandboxId)
		if err != nil || actor != fake.actor {
			t.Fatalf("lookup with template %v: got %v, %v", template, actor, err)
		}
	}
}

func TestSharedRunners(t *testing.T) {
	ctx := t.Context()
	adapter, fake, request := newTestWorkspace(t)
	request.Egress = pb.Egress_EGRESS_NONE
	id := request.SandboxId
	request.Labels = map[string]string{"runner_id": "runner-0", "project": "alpha"}
	if _, err := adapter.CreateSandbox(ctx, request); err != nil {
		t.Fatal(err)
	}
	first := fake.actor
	if first.Metadata.Name != "off-"+strings.ReplaceAll(id, "-", "")+"-runner-0" {
		t.Fatal("unexpected Actor name")
	}

	// Keep the first Actor in the fake inventory while runner-1 creates a second sandbox.
	fake.others = []*ate.Actor{first}
	fake.actor = nil
	request.Labels = map[string]string{"runner_id": "runner-1"}
	request.SandboxId = "1d28980f-490a-400a-a124-b51bd964dc14"
	if _, err := adapter.CreateSandbox(ctx, request); err != nil {
		t.Fatal(err)
	}

	// A sandbox must match every requested label, including the runner ID.
	for _, test := range []struct {
		filter map[string]string
		count  int
		id     string
	}{
		{nil, 2, ""},
		{map[string]string{"runner_id": "runner-0", "project": "alpha"}, 1, id},
		{map[string]string{"runner_id": "runner-1"}, 1, request.SandboxId},
		{map[string]string{"runner_id": "runner-1", "project": "alpha"}, 0, ""},
		{map[string]string{"runner_id": "runner-2"}, 0, ""},
	} {
		list, err := adapter.ListSandboxes(ctx, &pb.ListSandboxesRequest{Labels: test.filter})
		if err != nil || len(list.GetSandboxes()) != test.count {
			t.Fatalf("filter %v: %v %v", test.filter, list, err)
		}
		if test.count == 1 && list.Sandboxes[0].SandboxId != test.id {
			t.Fatal("wrong owner")
		}
	}

	// A fresh adapter must recover each runner ID from the Actor name alone.
	restarted, err := New(fake, adapter.space, adapter.template, adapter.router)
	if err != nil {
		t.Fatal(err)
	}
	byProject := &pb.ListSandboxesRequest{Labels: map[string]string{"project": "alpha"}}
	if list, err := restarted.ListSandboxes(ctx, byProject); err != nil || len(list.GetSandboxes()) != 0 {
		t.Fatalf("unexpected match for a process-local label after restart: %v, %v", list, err)
	}
	for runner, expected := range map[string]string{"runner-0": id, "runner-1": request.SandboxId} {
		list, err := restarted.ListSandboxes(ctx, &pb.ListSandboxesRequest{Labels: map[string]string{"runner_id": runner}})
		if err != nil || len(list.GetSandboxes()) != 1 || list.Sandboxes[0].SandboxId != expected || list.Sandboxes[0].Labels["runner_id"] != runner {
			t.Fatalf("inventory after restart for %s: %v %v", runner, list, err)
		}
	}

	// Repeating runner-1's request must succeed without creating a third Actor.
	if _, err := adapter.CreateSandbox(ctx, request); err != nil || fake.creates != 2 {
		t.Fatalf("repeat create: creates=%d, error=%v", fake.creates, err)
	}

}

func TestZeroCapacity(t *testing.T) {
	ctx := t.Context()
	adapter, fake, request := newTestWorkspace(t)
	info, err := adapter.GetInfo(ctx, &pb.GetInfoRequest{})
	if err != nil || info == nil || info.CapacityTotal != 0 {
		t.Fatalf("GetInfo: %v, %v", info, err)
	}
	request.Egress = pb.Egress_EGRESS_NONE
	// Keep every Actor visible to subsequent creates.
	for index := range 17 {
		request.SandboxId = fmt.Sprintf("f11d5c09-c059-4471-97b2-%012d", index)
		if _, err := adapter.CreateSandbox(ctx, request); err != nil {
			t.Fatalf("create %d: %v", index, err)
		}
		fake.others = append(fake.others, fake.actor)
		fake.actor = nil
	}
	list, err := adapter.ListSandboxes(ctx, &pb.ListSandboxesRequest{Labels: request.Labels})
	if err != nil || len(list.GetSandboxes()) != 17 {
		t.Fatalf("inventory size %d: %v", len(list.GetSandboxes()), err)
	}
}

func TestConcurrentRunners(t *testing.T) {
	adapter, fake, request := newTestWorkspace(t)
	request.Egress = pb.Egress_EGRESS_NONE
	results := make(chan error, 2)

	// Each runner can create its own workspace.
	for runner, id := range map[string]string{
		"one": request.SandboxId,
		"two": "1d28980f-490a-400a-a124-b51bd964dc14",
	} {
		go func() {
			_, err := adapter.CreateSandbox(t.Context(), &pb.CreateSandboxRequest{
				SandboxId: id,
				Kind:      request.Kind,
				Egress:    request.Egress,
				Image:     request.Image,
				Resources: request.Resources,
				Labels:    map[string]string{"runner_id": runner},
			})
			results <- err
		}()
	}
	for range 2 {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
	if fake.creates != 2 {
		t.Fatalf("created %d Actors, want 2", fake.creates)
	}
}

func TestATEExhaustion(t *testing.T) {
	ctx := t.Context()
	adapter, fake, request := newTestWorkspace(t)
	request.Egress = pb.Egress_EGRESS_NONE
	// ATE can reject a create before allocation or fail placement after allocation.
	fake.createErr = status.Error(codes.ResourceExhausted, "Actor quota exceeded")
	if _, err := adapter.CreateSandbox(ctx, request); !errors.Is(err, fake.createErr) || fake.actor != nil {
		t.Fatalf("create: %v", err)
	}
	fake.createErr = nil
	fake.resumeErr = status.Error(codes.ResourceExhausted, "no worker has room for the actor")
	if _, err := adapter.CreateSandbox(ctx, request); !errors.Is(err, fake.resumeErr) || fake.actor == nil {
		t.Fatalf("initial resume: %v", err)
	}
	fake.resumeErr = nil
	if _, err := adapter.CreateSandbox(ctx, request); err != nil || fake.creates != 1 {
		t.Fatalf("retry: %v, creates=%d", err, fake.creates)
	}
	if _, err := adapter.StopSandbox(ctx, &pb.StopSandboxRequest{SandboxId: request.SandboxId}); err != nil {
		t.Fatal(err)
	}
	fake.resumeErr = status.Error(codes.ResourceExhausted, "no worker has room for the actor")
	if _, err := adapter.StartSandbox(ctx, &pb.StartSandboxRequest{SandboxId: request.SandboxId}); !errors.Is(err, fake.resumeErr) {
		t.Fatalf("resume: %v", err)
	}
}

func TestUUIDAfterAdapterRestart(t *testing.T) {
	ctx := t.Context()
	adapter, fake, request := newTestWorkspace(t)
	request.Egress = pb.Egress_EGRESS_NONE
	original, err := adapter.CreateSandbox(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	restarted, err := New(fake, adapter.space, adapter.template, adapter.router)
	if err != nil {
		t.Fatal(err)
	}
	id := request.SandboxId
	if _, err = restarted.StopSandbox(ctx, &pb.StopSandboxRequest{SandboxId: id}); err != nil {
		t.Fatal(err)
	}
	resumed, err := restarted.StartSandbox(ctx, &pb.StartSandboxRequest{SandboxId: id})
	if err != nil || resumed.GetDaemonEndpoint().GetHeaders()["ate-target-actor"] != original.GetDaemonEndpoint().GetHeaders()["ate-target-actor"] {
		t.Fatalf("resume: %v", err)
	}
	filtered, err := restarted.ListSandboxes(ctx, &pb.ListSandboxesRequest{Labels: request.Labels})
	if err != nil || len(filtered.GetSandboxes()) != 1 || filtered.Sandboxes[0].Labels["runner_id"] != "runner" {
		t.Fatal("unexpected filtered result", filtered, err)
	}
	all, err := restarted.ListSandboxes(ctx, &pb.ListSandboxesRequest{})
	if err != nil || len(all.GetSandboxes()) != 1 || all.Sandboxes[0].SandboxId != id {
		t.Fatal("lost sandbox", err)
	}
	request.Labels = nil
	request.SandboxId = "1d28980f-490a-400a-a124-b51bd964dc14"
	if _, err = restarted.DeleteSandbox(ctx, &pb.DeleteSandboxRequest{SandboxId: id}); err != nil {
		t.Fatal(err)
	}
	if _, err = restarted.CreateSandbox(ctx, request); err != nil {
		t.Fatalf("create without labels: %v", err)
	}
}

func TestExistingOfflineActorRouting(t *testing.T) {
	adapter, fake, request := newTestWorkspace(t)
	request.Egress = pb.Egress_EGRESS_NONE
	if _, err := adapter.CreateSandbox(t.Context(), request); err != nil {
		t.Fatal(err)
	}
	name := "nr-" + strings.ReplaceAll(request.SandboxId, "-", "") + "-runner"
	fake.actor.Metadata.Name = name
	_, ref, err := adapter.lookup(t.Context(), request.SandboxId)
	if err != nil || ref.GetName() != name {
		t.Fatalf("offline Actor lookup: %v, %v", ref, err)
	}
}

func TestPublicActorNameLimit(t *testing.T) {
	adapter, fake, request := newTestWorkspace(t)
	for _, invalid := range []string{"runner.example", strings.Repeat("x", 27)} {
		request.Labels["runner_id"] = invalid
		if _, err := adapter.CreateSandbox(t.Context(), request); status.Code(err) != codes.InvalidArgument || fake.creates != 0 {
			t.Fatalf("runner %q: %v", invalid, err)
		}
	}
	runner := strings.Repeat("r", 26)
	request.Labels["runner_id"] = runner
	if _, err := adapter.CreateSandbox(t.Context(), request); err != nil {
		t.Fatal(err)
	}
	id, got, ok := adapter.actorIdentity(fake.actor)
	if !ok || id != request.SandboxId || got != runner || len(fake.actor.Metadata.Name) != 63 {
		t.Fatal("invalid public Actor name", fake.actor.Metadata.Name)
	}
}

type pagedActorControl struct {
	ate.ControlClient
	pagesByToken map[string]*ate.ListActorsResponse
}

func (control *pagedActorControl) ListActors(_ context.Context, request *ate.ListActorsRequest, _ ...grpc.CallOption) (*ate.ListActorsResponse, error) {
	token := request.GetOptions().GetPageToken()
	page, ok := control.pagesByToken[token]
	if !ok {
		return nil, status.Errorf(codes.InvalidArgument, "unexpected or repeated page token %q", token)
	}
	delete(control.pagesByToken, token)
	return page, nil
}

func TestRunnerInventoryAcrossPages(t *testing.T) {
	adapter, fake, request := newTestWorkspace(t)
	if _, err := adapter.CreateSandbox(t.Context(), request); err != nil {
		t.Fatal(err)
	}
	name, err := actorName(request.SandboxId, "another-runner", false)
	if err != nil {
		t.Fatal(err)
	}
	duplicate := &ate.Actor{
		Metadata:      &ate.ResourceMetadata{Atespace: adapter.space, Name: name},
		ActorTemplate: adapter.templateRef(),
	}

	// Only the second page matches the runner filter, even though both Actors share a UUID.
	pages := &pagedActorControl{pagesByToken: map[string]*ate.ListActorsResponse{
		"":       {Actors: []*ate.Actor{fake.actor}, NextPageToken: "second"},
		"second": {Actors: []*ate.Actor{duplicate}},
	}}
	adapter.control = pages

	list, err := adapter.ListSandboxes(t.Context(), &pb.ListSandboxesRequest{
		Labels: map[string]string{"runner_id": "another-runner"},
	})
	if err != nil || len(list.GetSandboxes()) != 1 {
		t.Fatalf("expected one sandbox on the second page: %v, %v", list, err)
	}
	sandbox := list.Sandboxes[0]
	if sandbox.SandboxId != request.SandboxId || sandbox.Labels["runner_id"] != "another-runner" {
		t.Fatalf("unexpected sandbox identity: %v", sandbox)
	}
}

func TestInventoryIgnoresNonCanonicalActorNames(t *testing.T) {
	adapter, fake, request := newTestWorkspace(t)
	if _, err := adapter.CreateSandbox(t.Context(), request); err != nil {
		t.Fatal(err)
	}
	compact := strings.ReplaceAll(request.SandboxId, "-", "")
	for _, name := range []string{
		"off-invalid-uuid",
		"other-" + compact + "-runner",
		"web-" + request.SandboxId + "-runner",
		"off-" + compact + "-" + strings.Repeat("x", 27),
	} {
		fake.others = append(fake.others, &ate.Actor{
			Metadata:      &ate.ResourceMetadata{Atespace: adapter.space, Name: name},
			ActorTemplate: adapter.templateRef(),
		})
	}
	list, err := adapter.ListSandboxes(t.Context(), &pb.ListSandboxesRequest{})
	if err != nil || len(list.GetSandboxes()) != 1 {
		t.Fatalf("expected one sandbox: list=%v, error=%v", list, err)
	}
	sandbox := list.Sandboxes[0]
	if sandbox.SandboxId != request.SandboxId || sandbox.Labels["runner_id"] != "runner" {
		t.Fatalf("unexpected sandbox identity: %v", sandbox)
	}
}
