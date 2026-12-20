// Coordinate lifecycle changes within one adapter process.
package substrateadapter

import (
	"context"

	"github.com/jseguillon/n8n-ate-sandbox-adapater/internal/pb"
	ate "go.ate.dev/substrate/api/ateapi/v1"
	"google.golang.org/grpc/status"
)

// Both egress modes share one UUID. Never lock by the derived Actor name.
func (s *Server) lockWorkspace(ctx context.Context, id string) (func(), error) {
	done := make(chan struct{})
	for {
		if err := ctx.Err(); err != nil {
			return nil, status.FromContextError(err).Err()
		}
		previous, busy := s.mutationsByID.LoadOrStore(id, done)
		if !busy {
			return func() {
				s.mutationsByID.Delete(id)
				close(done)
			}, nil
		}
		select {
		case <-ctx.Done():
			return nil, status.FromContextError(ctx.Err()).Err()
		case <-previous.(chan struct{}):
		}
	}
}

// Keep the capacity check and allocation together. Policy setup, resume and
// durable checkpoints can proceed independently on other workspaces.
func (s *Server) createWithinCapacity(ctx context.Context, ref *ate.ObjectRef) (*ate.Actor, error) {
	select {
	case <-ctx.Done():
		return nil, status.FromContextError(ctx.Err()).Err()
	case s.admission <- struct{}{}:
		defer func() { <-s.admission }()
	}
	existing, err := s.ListSandboxes(ctx, &pb.ListSandboxesRequest{})
	if err != nil {
		return nil, err
	}
	if len(existing.GetSandboxes()) >= int(s.capacity) {
		return nil, capacityError()
	}
	return s.control.CreateActor(ctx, &ate.CreateActorRequest{Actor: &ate.Actor{
		Metadata: &ate.ResourceMetadata{Atespace: s.space, Name: ref.GetName()}, ActorTemplate: s.templateRef(),
	}})
}
