package substrateadapter

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jseguillon/n8n-ate-sandbox-adapater/internal/pb"
	ate "go.ate.dev/substrate/api/ateapi/v1"
	"google.golang.org/grpc"
)

type snapshotControl struct {
	*memoryControl
}

func (control *snapshotControl) SuspendActor(context.Context, *ate.SuspendActorRequest, ...grpc.CallOption) (*ate.SuspendActorResponse, error) {
	// Simulate the same storage latency for each independent checkpoint.
	time.Sleep(10 * time.Millisecond)
	return &ate.SuspendActorResponse{}, nil
}

func BenchmarkIndependentSnapshots(b *testing.B) {
	for _, count := range []int{1, 2, 4, 8} {
		b.Run(fmt.Sprintf("%d workspaces", count), func(b *testing.B) {
			control := &snapshotControl{memoryControl: &memoryControl{}}
			adapter, err := New(control, "n8n", "template", "https://router.example")
			if err != nil {
				b.Fatal(err)
			}
			requests := make([]*pb.StopSandboxRequest, count)
			for index := range requests {
				id := uuid.NewString()
				name, err := actorName(id, "runner-0", false)
				if err != nil {
					b.Fatal(err)
				}
				requests[index] = &pb.StopSandboxRequest{SandboxId: id}
				control.others = append(control.others, &ate.Actor{
					Metadata: &ate.ResourceMetadata{Atespace: "n8n", Name: name},
					Status:   &ate.ActorStatus{State: ate.ActorState_ACTOR_STATE_RUNNING},
				})
			}
			for b.Loop() {
				var pending sync.WaitGroup
				for _, req := range requests {
					pending.Go(func() {
						if _, err := adapter.StopSandbox(b.Context(), req); err != nil {
							b.Error(err)
						}
					})
				}
				pending.Wait()
			}
		})
	}
}
