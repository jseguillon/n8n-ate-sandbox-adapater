// Coordinate lifecycle changes within one adapter process.
package substrateadapter

import (
	"context"
	"maps"
	"strings"
	"time"

	"github.com/jseguillon/n8n-ate-sandbox-adapater/internal/pb"
	ate "go.ate.dev/substrate/api/ateapi/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Both egress modes share one UUID. Never lock by the derived Actor name.
func (s *Server) lockWorkspace(ctx context.Context, id string) (release func(), err error) {
	if s.metrics != nil {
		start := time.Now()
		defer func() { s.metrics.observeWait("workspace", start, err) }()
	}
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
func (s *Server) createWithinCapacity(ctx context.Context, request *pb.CreateSandboxRequest) (*ate.Actor, string, error) {
	if s.capacity > 0 {
		if err := s.acquireAdmission(ctx); err != nil {
			return nil, "", err
		}
		defer func() { <-s.admission }()
	}
	workspaces, err := s.inventory(ctx)
	if err != nil {
		return nil, "", err
	}
	public := request.GetEgress() == pb.Egress_EGRESS_PUBLIC
	for _, entry := range workspaces {
		if entry.id != request.GetSandboxId() {
			continue
		}
		if strings.HasPrefix(entry.actor.GetMetadata().GetName(), webPrefix) != public {
			s.metrics.reject("egress_change")
			return nil, "", status.Error(codes.FailedPrecondition, "cannot change workspace egress")
		}
		return entry.actor, "existing", nil
	}
	if s.capacity > 0 && len(workspaces) >= int(s.capacity) {
		s.metrics.reject("capacity")
		return nil, "", capacityError()
	}
	name, err := actorName(request.GetSandboxId(), request.GetLabels()["runner_id"], public)
	if err != nil {
		return nil, "", err
	}
	actor, err := s.control.CreateActor(ctx, &ate.CreateActorRequest{Actor: &ate.Actor{
		Metadata: &ate.ResourceMetadata{Atespace: s.space, Name: name}, ActorTemplate: s.templateRef(),
	}})
	if err != nil {
		return nil, "", err
	}
	uid := actor.GetMetadata().GetUid()
	if uid == "" {
		return nil, "", status.Error(codes.FailedPrecondition, "Actor UID is missing")
	}
	extraLabels := maps.Clone(request.GetLabels())
	delete(extraLabels, "runner_id")
	if len(extraLabels) > 0 {
		s.labelsMu.Lock()
		s.extraLabelsByUID[uid] = extraLabels
		s.labelsMu.Unlock()
	}
	return actor, "new", nil
}

func (s *Server) acquireAdmission(ctx context.Context) (err error) {
	if s.metrics != nil {
		start := time.Now()
		defer func() { s.metrics.observeWait("admission", start, err) }()
	}
	select {
	case <-ctx.Done():
		return status.FromContextError(ctx.Err()).Err()
	case s.admission <- struct{}{}:
		return nil
	}
}
