package substrateadapter

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/jseguillon/n8n-ate-sandbox-adapater/internal/pb"
	ate "go.ate.dev/substrate/api/ateapi/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type replayControl struct {
	*memoryControl
	mu sync.Mutex
}

func (c *replayControl) ListActors(ctx context.Context, req *ate.ListActorsRequest, opts ...grpc.CallOption) (*ate.ListActorsResponse, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.memoryControl.ListActors(ctx, req, opts...)
}

func (c *replayControl) CreateActor(_ context.Context, req *ate.CreateActorRequest, _ ...grpc.CallOption) (*ate.Actor, error) {
	// Leave time for the second request to read the same inventory.
	time.Sleep(10 * time.Millisecond)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.actor != nil {
		if c.actor.Metadata.Name != req.Actor.Metadata.Name {
			return nil, status.Error(codes.Internal, "different Actor name for the same request")
		}
		return nil, status.Error(codes.AlreadyExists, "Actor already exists")
	}
	c.actor = req.Actor
	c.actor.Metadata.Uid = "test-uid"
	c.actor.Status = &ate.ActorStatus{State: ate.ActorState_ACTOR_STATE_RUNNING}
	c.creates++
	return c.actor, nil
}

// Report how often the caller sees an allocation conflict on an identical retry.
func BenchmarkSameRunnerReplay(b *testing.B) {
	adapter, fake, request := newTestWorkspace(b)
	request.Egress = pb.Egress_EGRESS_NONE
	fake.policy = &ate.EgressPolicy{}
	adapter.control = &replayControl{memoryControl: fake}
	conflicts := 0
	for b.Loop() {
		fake.actor = nil
		fake.creates = 0
		responses := make(chan error, 2)
		for range 2 {
			go func() {
				_, err := adapter.CreateSandbox(b.Context(), request)
				responses <- err
			}()
		}
		for range 2 {
			err := <-responses
			if status.Code(err) == codes.AlreadyExists {
				conflicts++
			} else if err != nil {
				b.Fatal(err)
			}
		}
		if fake.creates != 1 {
			b.Fatalf("created %d Actors, want 1", fake.creates)
		}
	}
	b.ReportMetric(float64(conflicts)/float64(b.N), "conflicts/pair")
}
