package substrateadapter

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/jseguillon/n8n-ate-sandbox-adapater/internal/pb"
	ate "go.ate.dev/substrate/api/ateapi/v1"
	"google.golang.org/grpc"
)

type forkControl struct {
	tags    []*ate.Tag
	removed []string
	*memoryControl
	child *ate.Actor
}

func (m *forkControl) GetActor(ctx context.Context, r *ate.GetActorRequest, o ...grpc.CallOption) (*ate.Actor, error) {
	if m.child != nil && m.child.Metadata.Name == r.Actor.Name {
		return m.child, nil
	}
	return m.memoryControl.GetActor(ctx, r, o...)
}
func (m *forkControl) CreateTag(_ context.Context, r *ate.CreateTagRequest, _ ...grpc.CallOption) (*ate.Tag, error) {
	if m.actor.Status.State != ate.ActorState_ACTOR_STATE_SUSPENDED {
		return nil, fmt.Errorf("source not suspended")
	}
	return r.Tag, nil
}

func TestForkGuards(t *testing.T) {
	ctx := context.Background()
	f := &forkControl{memoryControl: &memoryControl{}}
	s, err := New(f, "space", "template", "runner", "https://router", 4)
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"", "*,", "bad*host", "https://example.com", "127.0.0.1"} {
		if s.SetPublicHosts(bad) == nil {
			t.Fatalf("accepted %q", bad)
		}
	}
	if err = s.SetPublicHosts("registry.npmjs.org, *.example.org"); err != nil {
		t.Fatal(err)
	}
	pub := "f543f2e0-54ba-5a70-b0da-28203adbcc9d"
	off := offlineID(pub)
	a, _ := s.ref(off)
	b, _ := s.ref(pub)
	b.Name = webPrefix + b.Name
	if len(s.actorRules(a)) != 0 || len(s.actorRules(b)[0].GetHttp().GetHostnames()) != 2 {
		t.Fatal("incorrect egress")
	}
	list := &pb.ListSandboxesResponse{Sandboxes: []*pb.SandboxSummary{{SandboxId: pub}, {SandboxId: off}}}
	if s.peer(a, list).Name != b.Name || s.peer(b, list).Name != a.Name {
		t.Fatal("pair mismatch")
	}
	f.actor = &ate.Actor{Metadata: &ate.ResourceMetadata{Name: a.Name, Atespace: s.space, Uid: "original"}, ActorTemplate: s.templateRef(), Status: &ate.ActorStatus{State: ate.ActorState_ACTOR_STATE_RUNNING, Snapshots: []*ate.Snapshot{{Uuid: "one", Generation: 1}}}}
	tag, err := s.checkpoint(ctx, a)
	if err != nil {
		t.Fatal(err)
	}
	f.child = &ate.Actor{Metadata: &ate.ResourceMetadata{Name: b.Name, Atespace: s.space, Uid: "child"}, ActorTemplate: s.templateRef(), SourceTag: tag, Status: &ate.ActorStatus{State: ate.ActorState_ACTOR_STATE_RUNNING}}
	deletes := 0
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Api-Key") != "test" {
			t.Error("missing key")
		}
		if r.Method == "DELETE" {
			if r.URL.Path != "/sandboxes/"+off {
				t.Error("wrong target")
			}
			deletes++
			w.WriteHeader(204)
			return
		}
		id, mode := pub, "public"
		if r.URL.Path == "/sandboxes/"+off {
			id, mode = off, "none"
		}
		_, _ = fmt.Fprintf(w, `{"id":%q,"egress":%q,"tenant_id":"tenant"}`, id, mode)
	}))
	defer api.Close()
	if err = s.EnableAgentForks(api.URL, "test"); err != nil {
		t.Fatal(err)
	}
	if s.retire(ctx, a, b) == nil || deletes != 0 {
		t.Fatal("removed without policy")
	}
	f.policy = &ate.EgressPolicy{Rules: s.actorRules(b)}
	if err = s.retire(ctx, a, b); err != nil || deletes != 1 {
		t.Fatalf("cleanup: %v, deletes %d", err, deletes)
	}
	f.actor.Status.Snapshots[0].Uuid = "another"
	if s.retire(ctx, a, b) == nil || deletes != 1 {
		t.Fatal("deleted newer state")
	}
}

func (m *forkControl) ListTags(context.Context, *ate.ListTagsRequest, ...grpc.CallOption) (*ate.ListTagsResponse, error) {
	return &ate.ListTagsResponse{Tags: m.tags}, nil
}
func (m *forkControl) DeleteTag(_ context.Context, r *ate.DeleteTagRequest, _ ...grpc.CallOption) (*ate.Tag, error) {
	m.removed = append(m.removed, r.Options.Uid)
	return &ate.Tag{}, nil
}

func TestKeepBorrowedSnapshot(t *testing.T) {
	f := &forkControl{memoryControl: &memoryControl{}}
	s, err := New(f, "space", "template", "runner", "https://router", 4)
	if err != nil {
		t.Fatal(err)
	}
	src, _ := s.ref("f543f2e0-54ba-5a70-b0da-28203adbcc9d")
	const name = "fork-0123456789012345678901234567890123456789"
	f.tags = []*ate.Tag{{Metadata: &ate.ResourceMetadata{Atespace: s.space, Name: name, Uid: "tag-uid"}, SourceActor: src, Scope: ate.TagScope_TAG_SCOPE_ATESPACE}}
	f.actor = &ate.Actor{Metadata: &ate.ResourceMetadata{Name: "child"}, SourceTag: &ate.ObjectRef{Atespace: s.space, Name: name}}
	if err = s.collectForkTags(context.Background()); err != nil || len(f.removed) != 0 {
		t.Fatalf("borrowed tag deleted: %v", err)
	}
	f.actor = nil
	if err = s.collectForkTags(context.Background()); err != nil || len(f.removed) != 1 || f.removed[0] != "tag-uid" {
		t.Fatalf("orphan cleanup: %v", err)
	}
}
