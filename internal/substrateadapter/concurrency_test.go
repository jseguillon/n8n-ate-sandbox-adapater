package substrateadapter

import (
	"context"
	"testing"
	"testing/synctest"

	"github.com/google/uuid"
	"github.com/jseguillon/n8n-ate-sandbox-adapater/internal/pb"
	ate "go.ate.dev/substrate/api/ateapi/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type checkpointControl struct {
	ate.ControlClient
	actors  []*ate.Actor
	entered chan string
	proceed chan struct{}
}

func (control *checkpointControl) ListActors(context.Context, *ate.ListActorsRequest, ...grpc.CallOption) (*ate.ListActorsResponse, error) {
	return &ate.ListActorsResponse{Actors: control.actors}, nil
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
		adapter, err := New(control, "n8n", "template", "https://router.example")
		if err != nil {
			t.Fatal(err)
		}
		first, second := uuid.NewString(), uuid.NewString()
		for _, id := range []string{first, second} {
			name, err := actorName(id, "runner-0", false)
			if err != nil {
				t.Fatal(err)
			}
			control.actors = append(control.actors, &ate.Actor{
				Metadata:      &ate.ResourceMetadata{Atespace: "n8n", Name: name},
				ActorTemplate: adapter.templateRef(),
				Status:        &ate.ActorStatus{State: ate.ActorState_ACTOR_STATE_RUNNING},
			})
		}
		results := make(chan error, 3)
		stop := func(ctx context.Context, id string) {
			_, err := adapter.StopSandbox(ctx, &pb.StopSandboxRequest{SandboxId: id})
			results <- err
		}
		// Hold the snapshot for A open while two more requests arrive.
		go stop(t.Context(), first)
		synctest.Wait()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		// Only B should reach ATE. The second request for A must wait.
		go stop(ctx, first)
		go stop(t.Context(), second)
		synctest.Wait()
		if len(control.entered) != 2 {
			t.Fatalf("expected two independent checkpoints, got %d", len(control.entered))
		}
		firstActor, secondActor := <-control.entered, <-control.entered
		if firstActor != control.actors[0].Metadata.Name || secondActor != control.actors[1].Metadata.Name {
			t.Fatal("overlapping checkpoints on one workspace")
		}
		// The waiter can leave before either snapshot completes.
		cancel()
		synctest.Wait()
		if len(results) != 1 || status.Code(<-results) != codes.Canceled {
			t.Fatal("canceled waiter did not exit promptly")
		}
		close(control.proceed)
		for range 2 {
			if err := <-results; err != nil {
				t.Fatal(err)
			}
		}
		adapter.mutationsByID.Range(func(key, value any) bool {
			t.Errorf("workspace lock leaked for %v", key)
			return true
		})
	})
}
