package substrateadapter

import (
	"context"
	"maps"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jseguillon/n8n-ate-sandbox-adapater/internal/pb"
	ate "go.ate.dev/substrate/api/ateapi/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Each test uses a private schema, even when two pools share the database.
func postgresPools(t *testing.T) (*pgxpool.Pool, *pgxpool.Pool) {
	t.Helper()
	url := os.Getenv("TEST_ADAPTER_POSTGRES_URL")
	if url == "" {
		t.Skip("set TEST_ADAPTER_POSTGRES_URL to a disposable database")
	}
	ctx := t.Context()
	admin, err := pgxpool.New(ctx, url)
	if err != nil {
		t.Fatal("invalid test database configuration")
	}
	t.Cleanup(admin.Close)
	schema := "test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err = admin.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := admin.Exec(context.Background(), "DROP SCHEMA "+schema+" CASCADE"); err != nil {
			t.Error(err)
		}
	})
	open := func() *pgxpool.Pool {
		cfg := admin.Config()
		cfg.ConnConfig.RuntimeParams["search_path"] = schema
		pool, err := pgxpool.NewWithConfig(ctx, cfg)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(pool.Close)
		return pool
	}
	first := open()
	sql, err := os.ReadFile("../../docs/postgres/schema.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = first.Exec(ctx, string(sql)); err != nil {
		t.Fatal(err)
	}
	return first, open()
}

type mappedControl struct {
	*memoryControl
	mu                     sync.Mutex
	loseCreate, loseDelete bool
	gets                   int
}

func (c *mappedControl) GetActor(_ context.Context, req *ate.GetActorRequest, _ ...grpc.CallOption) (*ate.Actor, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.gets++
	if c.actor == nil || c.actor.Metadata.Name != req.Actor.Name || c.actor.Metadata.Atespace != req.Actor.Atespace {
		return nil, status.Error(codes.NotFound, "absent")
	}
	return c.actor, nil
}

func (c *mappedControl) ListActors(context.Context, *ate.ListActorsRequest, ...grpc.CallOption) (*ate.ListActorsResponse, error) {
	panic("database mode scanned the Atespace")
}

func (c *mappedControl) CreateActor(ctx context.Context, req *ate.CreateActorRequest, opts ...grpc.CallOption) (*ate.Actor, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	actor, err := c.memoryControl.CreateActor(ctx, req, opts...)
	if c.loseCreate {
		c.loseCreate = false
		return nil, status.Error(codes.Unavailable, "lost create reply")
	}
	return actor, err
}

func (c *mappedControl) DeleteActor(ctx context.Context, req *ate.DeleteActorRequest, opts ...grpc.CallOption) (*ate.Actor, error) {
	actor, err := c.memoryControl.DeleteActor(ctx, req, opts...)
	if c.loseDelete {
		c.loseDelete = false
		return nil, status.Error(codes.Unavailable, "lost delete reply")
	}
	return actor, err
}

func mappedServers(t *testing.T) (*Server, *Server, *mappedControl, *pb.CreateSandboxRequest) {
	t.Helper()
	firstPool, secondPool := postgresPools(t)
	first, fake, request := newTestWorkspace(t)
	control := &mappedControl{memoryControl: fake}
	first.control = control
	second, err := New(control, first.space, first.template, first.router)
	if err != nil {
		t.Fatal(err)
	}
	if err = first.UsePostgres(t.Context(), firstPool); err != nil {
		t.Fatal(err)
	}
	if err = second.UsePostgres(t.Context(), secondPool); err != nil {
		t.Fatal(err)
	}
	return first, second, control, request
}

func TestPostgresLabelsAndRecovery(t *testing.T) {
	first, second, control, request := mappedServers(t)
	ctx := t.Context()
	labels := map[string]string{"runner_id": strings.Repeat("runner", 9), "project": "Alpha", "empty": "", "x/y": "a || b"}
	request.Labels = maps.Clone(labels)
	control.loseCreate = true
	if _, err := first.CreateSandbox(ctx, request); status.Code(err) != codes.Unavailable {
		t.Fatal(err)
	}
	request.Labels = map[string]string{"runner_id": "other"}
	if _, err := second.CreateSandbox(ctx, request); err != nil {
		t.Fatal(err)
	}
	if control.creates != 1 || strings.Contains(control.actor.Metadata.Name, "runner") {
		t.Fatal("unexpected Actor identity")
	}
	for _, test := range []struct {
		filter map[string]string
		want   int
	}{
		{nil, 1}, {map[string]string{}, 1}, {labels, 1},
		{map[string]string{"project": "Alpha", "empty": ""}, 1},
		{map[string]string{"runner_id": labels["runner_id"], "project": "alpha"}, 0},
		{map[string]string{"missing": ""}, 0}, {map[string]string{"runner_id": "other"}, 0},
		{map[string]string{"x/y": "a || b"}, 1},
	} {
		before := control.gets
		list, err := second.ListSandboxes(ctx, &pb.ListSandboxesRequest{Labels: test.filter})
		if err != nil || len(list.GetSandboxes()) != test.want || control.gets-before != test.want {
			t.Fatalf("filter %v: %v %v", test.filter, list, err)
		}
		if test.want == 1 && !maps.Equal(list.Sandboxes[0].Labels, labels) {
			t.Fatal("labels changed on retry")
		}
	}
	id := request.SandboxId
	if _, err := first.StopSandbox(ctx, &pb.StopSandboxRequest{SandboxId: id}); err != nil {
		t.Fatal(err)
	}
	if _, err := second.StartSandbox(ctx, &pb.StartSandboxRequest{SandboxId: id}); err != nil {
		t.Fatal(err)
	}
	other, err := New(control, "other", first.template, first.router)
	if err != nil {
		t.Fatal(err)
	}
	if err = other.UsePostgres(ctx, second.db); err != nil {
		t.Fatal(err)
	}
	list, err := other.ListSandboxes(ctx, &pb.ListSandboxesRequest{})
	if err != nil || len(list.Sandboxes) != 0 {
		t.Fatal("cross-space match", err)
	}
	uid := control.actor.Metadata.Uid
	control.actor.Metadata.Uid = "replacement"
	del := &pb.DeleteSandboxRequest{SandboxId: id}
	if _, err := second.DeleteSandbox(ctx, del); status.Code(err) != codes.FailedPrecondition {
		t.Fatal("replacement was not protected", err)
	}
	control.actor.Metadata.Uid = uid
	control.loseDelete = true
	if _, err := first.DeleteSandbox(ctx, del); status.Code(err) != codes.Unavailable {
		t.Fatal(err)
	}
	if _, err := second.DeleteSandbox(ctx, del); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := second.db.QueryRow(ctx, "SELECT count(*) FROM sandbox_mapping").Scan(&count); err != nil || count != 0 {
		t.Fatal("stale mapping", err)
	}
}

func TestPostgresConcurrentCreate(t *testing.T) {
	first, second, control, request := mappedServers(t)
	request.Labels = map[string]string{"runner_id": "runner-0"}
	done := make(chan error, 2)
	for _, server := range []*Server{first, second} {
		go func() { _, err := server.CreateSandbox(t.Context(), request); done <- err }()
	}
	for range 2 {
		if err := <-done; err != nil {
			t.Error(err)
		}
	}
	if control.creates != 1 {
		t.Fatalf("created %d Actors", control.creates)
	}
	list, err := second.ListSandboxes(t.Context(), &pb.ListSandboxesRequest{Labels: request.Labels})
	if err != nil || len(list.GetSandboxes()) != 1 || !maps.Equal(list.Sandboxes[0].Labels, request.Labels) {
		t.Fatal("runner inventory", err)
	}
	first.db.Close()
	if _, err := first.GetSandbox(t.Context(), &pb.GetSandboxRequest{SandboxId: request.SandboxId}); status.Code(err) != codes.Unavailable {
		t.Fatal("expected unavailable", err)
	}
}

func TestPostgresFailedStartRetainsUID(t *testing.T) {
	first, second, control, request := mappedServers(t)
	ctx := t.Context()
	request.Labels = nil
	control.resumeErr = status.Error(codes.Unavailable, "resume interrupted")
	if _, err := first.CreateSandbox(ctx, request); status.Code(err) != codes.Unavailable {
		t.Fatal(err)
	}
	control.actor.Metadata.Uid = "new-actor"
	if _, err := second.DeleteSandbox(ctx, &pb.DeleteSandboxRequest{SandboxId: request.SandboxId}); status.Code(err) != codes.FailedPrecondition {
		t.Fatal("replacement after failed resume", err)
	}
}

func TestPostgresEgressAndUnlabelledInventory(t *testing.T) {
	first, second, control, request := mappedServers(t)
	ctx := t.Context()
	request.Labels = nil
	request.Egress = pb.Egress_EGRESS_NONE
	if _, err := first.CreateSandbox(ctx, request); err != nil {
		t.Fatal(err)
	}
	request.Egress = pb.Egress_EGRESS_PUBLIC
	if _, err := second.CreateSandbox(ctx, request); status.Code(err) != codes.FailedPrecondition {
		t.Fatal("changed egress", err)
	}
	list, err := second.ListSandboxes(ctx, &pb.ListSandboxesRequest{})
	if err != nil || len(list.GetSandboxes()) != 1 || len(list.Sandboxes[0].Labels) != 0 {
		t.Fatal("empty labels", err)
	}
	before := control.gets
	got, err := second.GetSandbox(ctx, &pb.GetSandboxRequest{SandboxId: request.SandboxId})
	if err != nil || got.GetState() != pb.SandboxState_SANDBOX_STATE_RUNNING || control.gets-before != 1 {
		t.Fatal("direct lookup", err)
	}
}

func TestPostgresStartHistory(t *testing.T) {
	first, second, _, request := mappedServers(t)
	ctx := t.Context()
	if _, err := first.CreateSandbox(ctx, request); err != nil {
		t.Fatal(err)
	}
	start := func(server *Server, want pb.StopKeeps) {
		t.Helper()
		got, err := server.StartSandbox(ctx, &pb.StartSandboxRequest{SandboxId: request.SandboxId})
		if err != nil || got.GetKept() != want {
			t.Fatalf("start kept %v, want %v, error %v", got.GetKept(), want, err)
		}
	}
	start(second, pb.StopKeeps_STOP_KEEPS_MEMORY)
	for _, server := range []*Server{first, second} {
		if _, err := server.StopSandbox(ctx, &pb.StopSandboxRequest{SandboxId: request.SandboxId}); err != nil {
			t.Fatal(err)
		}
	}
	start(first, pb.StopKeeps_STOP_KEEPS_FILES)
	start(second, pb.StopKeeps_STOP_KEEPS_FILES)
}
