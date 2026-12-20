package substrateadapter

import (
	"context"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"
	"github.com/jseguillon/n8n-ate-sandbox-adapater/internal/pb"
	ate "go.ate.dev/substrate/api/ateapi/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type checkpointControl struct {
	ate.ControlClient
	entered chan string
	proceed chan struct{}
}

func (control *checkpointControl) GetActor(_ context.Context, request *ate.GetActorRequest, _ ...grpc.CallOption) (*ate.Actor, error) {
	ref := request.GetActor()
	return &ate.Actor{
		Metadata:      &ate.ResourceMetadata{Atespace: ref.GetAtespace(), Name: ref.GetName()},
		ActorTemplate: &ate.ObjectRef{Atespace: "n8n", Name: "template"},
		Status:        &ate.ActorStatus{State: ate.ActorState_ACTOR_STATE_RUNNING},
	}, nil
}

func (control *checkpointControl) SuspendActor(ctx context.Context, request *ate.SuspendActorRequest, _ ...grpc.CallOption) (*ate.SuspendActorResponse, error) {
	control.entered <- request.GetActor().GetName()
	select {
	case <-control.proceed:
		return &ate.SuspendActorResponse{}, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func TestIndependentCheckpointsAndCancelledWaiter(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		control := &checkpointControl{entered: make(chan string, 3), proceed: make(chan struct{})}
		adapter, err := New(control, "n8n", "template", "runner", "https://router.example", 16)
		if err != nil {
			t.Fatal(err)
		}
		metrics := adapter.EnableMetrics()
		first, second := uuid.NewString(), uuid.NewString()
		results := make(chan error, 3)
		stop := func(ctx context.Context, id string) {
			_, err := adapter.StopSandbox(ctx, &pb.StopSandboxRequest{SandboxId: id})
			results <- err
		}
		go stop(t.Context(), first)
		synctest.Wait()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go stop(ctx, first)
		go stop(t.Context(), second)
		synctest.Wait()
		if len(control.entered) != 2 {
			t.Fatalf("expected two independent checkpoints, got %d", len(control.entered))
		}
		firstActor, secondActor := <-control.entered, <-control.entered
		if firstActor != adapter.prefix+first || secondActor != adapter.prefix+second {
			t.Fatal("overlapping checkpoints on one workspace")
		}
		time.Sleep(time.Second)
		cancel()
		synctest.Wait()
		if len(results) != 1 || status.Code(<-results) != codes.Canceled {
			t.Fatal("canceled waiter did not exit promptly")
		}
		checkMetrics(t, metrics,
			`sandbox_adapter_lock_wait_seconds_count{lock="workspace",outcome="acquired"} 2`,
			`sandbox_adapter_lock_wait_seconds_sum{lock="workspace",outcome="canceled"} 1`)
		close(control.proceed)
		for range 2 {
			if err := <-results; err != nil {
				t.Fatal(err)
			}
		}
		adapter.mutationsByID.Range(func(key, value any) bool { t.Error("workspace lock leaked"); return false })
	})
}

type allocationControl struct {
	ate.ControlClient
	mu     sync.Mutex
	actors []*ate.Actor
}

func (control *allocationControl) ListActors(context.Context, *ate.ListActorsRequest, ...grpc.CallOption) (*ate.ListActorsResponse, error) {
	control.mu.Lock()
	defer control.mu.Unlock()
	return &ate.ListActorsResponse{Actors: append([]*ate.Actor(nil), control.actors...)}, nil
}
func (control *allocationControl) CreateActor(_ context.Context, request *ate.CreateActorRequest, _ ...grpc.CallOption) (*ate.Actor, error) {
	time.Sleep(time.Millisecond)
	control.mu.Lock()
	defer control.mu.Unlock()
	control.actors = append(control.actors, request.GetActor())
	return request.GetActor(), nil
}
func TestConcurrentAdmission(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		adapter, err := New(&allocationControl{}, "n8n", "template", "runner", "https://router.example", 16)
		if err != nil {
			t.Fatal(err)
		}
		metrics := adapter.EnableMetrics()
		results := make(chan error, 64)
		for range cap(results) {
			ref, err := adapter.ref(uuid.NewString())
			if err != nil {
				t.Fatal(err)
			}
			go func() {
				_, err := adapter.createWithinCapacity(t.Context(), ref)
				results <- err
			}()
		}
		admitted := 0
		for range cap(results) {
			switch err := <-results; status.Code(err) {
			case codes.OK:
				admitted++
			case codes.ResourceExhausted:
			default:
				t.Fatal(err)
			}
		}
		checkMetrics(t, metrics,
			`sandbox_adapter_lock_wait_seconds_count{lock="admission",outcome="acquired"} 64`,
			`sandbox_adapter_rejections_total{reason="capacity"} 48`)
		if admitted != 16 {
			t.Fatalf("admitted %d requests for 16 slots", admitted)
		}
	})
}

func TestConcurrentWorkspaceMutations(t *testing.T) {
	adapter := new(Server)
	var group sync.WaitGroup
	counts := [8]int{}
	for index := range 256 {
		group.Go(func() {
			slot := index % len(counts)
			release, err := adapter.lockWorkspace(t.Context(), string(rune('a'+slot)))
			if err != nil {
				t.Error(err)
				return
			}
			defer release()
			counts[slot]++
		})
	}
	group.Wait()
	for _, count := range counts {
		if count != 32 {
			t.Fatalf("lost changes, got %d", count)
		}
	}
}
