// Coordinate lifecycle changes within one adapter process.
package substrateadapter

import (
	"context"

	"google.golang.org/grpc/status"
)

// Both egress modes share one UUID. Never lock by the derived Actor name.
func (s *Server) lockWorkspace(ctx context.Context, id string) (func(), error) {
	done := make(chan struct{})
	for {
		if err := ctx.Err(); err != nil {
			return nil, status.FromContextError(err).Err()
		}
		// Closing the channel wakes all waiters. Only one can claim this UUID.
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
