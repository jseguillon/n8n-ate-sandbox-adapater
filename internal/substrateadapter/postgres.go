// PostgreSQL stores workspace identities. ATE supplies live Actor state.
package substrateadapter

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jseguillon/n8n-ate-sandbox-adapater/internal/pb"
	ate "go.ate.dev/substrate/api/ateapi/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// UsePostgres selects a dedicated mapping database before serving requests.
// The caller owns the pool. Never fall back to name parsing on database errors.
func (s *Server) UsePostgres(ctx context.Context, pool *pgxpool.Pool) error {
	s.db = pool
	return s.checkMappingTable(ctx)
}

func (s *Server) checkMappingTable(ctx context.Context) error {
	_, err := s.db.Exec(ctx, "SELECT atespace, sandbox_id, actor_name, actor_uid, labels, has_stopped FROM sandbox_mapping LIMIT 0")
	return databaseError(ctx, err)
}

func databaseError(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		return status.FromContextError(ctx.Err()).Err()
	}
	// Connection errors can contain credentials. Do not forward them to runners.
	return status.Error(codes.Unavailable, "workspace mapping unavailable")
}

type mapping struct {
	ID, Name, UID string
	HasStopped    bool
	Labels        map[string]string
}

const mappingColumns = "sandbox_id::text, actor_name, coalesce(actor_uid, ''), labels, has_stopped"

func scanMapping(row pgx.Row) (mapping, error) {
	var m mapping
	err := row.Scan(&m.ID, &m.Name, &m.UID, &m.Labels, &m.HasStopped)
	return m, err
}

// Persist the name before calling ATE. A lost CreateActor reply leaves the
// same unpredictable name available to a retry on any replica.
func (s *Server) reserve(ctx context.Context, request *pb.CreateSandboxRequest) error {
	prefix := offlinePrefix
	if request.GetEgress() == pb.Egress_EGRESS_PUBLIC {
		prefix = webPrefix
	}
	name := prefix + "pg-" + strings.ReplaceAll(uuid.NewString(), "-", "")
	labels := request.GetLabels()
	if labels == nil {
		labels = map[string]string{}
	}
	_, err := s.db.Exec(ctx, `INSERT INTO sandbox_mapping (atespace,sandbox_id,actor_name,labels)
        VALUES ($1, $2::text::uuid, $3, $4)
        ON CONFLICT (atespace,sandbox_id) DO NOTHING`, s.space, request.GetSandboxId(), name, labels)
	return databaseError(ctx, err)
}

// Lock only the affected mapping across replicas. The reservation survives
// rollback if the adapter exits during an ATE operation.
func (s *Server) lockMapping(ctx context.Context, id string) (pgx.Tx, mapping, error) {
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, mapping{}, databaseError(ctx, err)
	}
	m, err := scanMapping(tx.QueryRow(ctx, "SELECT "+mappingColumns+" FROM sandbox_mapping WHERE atespace=$1 AND sandbox_id=$2::text::uuid FOR UPDATE", s.space, id))
	if err != nil {
		rollbackMapping(tx)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, mapping{}, status.Error(codes.NotFound, "sandbox not found")
		}
		return nil, mapping{}, databaseError(ctx, err)
	}
	return tx, m, nil
}

func rollbackMapping(tx pgx.Tx) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = tx.Rollback(ctx)
}

func (s *Server) mappedActor(ctx context.Context, m mapping) (*ate.Actor, *ate.ObjectRef, error) {
	ref := &ate.ObjectRef{Atespace: s.space, Name: m.Name}
	actor, err := s.control.GetActor(ctx, &ate.GetActorRequest{Actor: ref})
	if err != nil {
		return nil, ref, err
	}
	if err = checkIdentity(actor, ref, m.UID); err != nil {
		return nil, ref, err
	}
	return actor, ref, nil
}

func checkIdentity(actor *ate.Actor, ref *ate.ObjectRef, uid string) error {
	meta := actor.GetMetadata()
	if meta.GetAtespace() != ref.GetAtespace() || meta.GetName() != ref.GetName() || meta.GetUid() == "" || (uid != "" && meta.GetUid() != uid) {
		return status.Error(codes.FailedPrecondition, "Actor identity differs from workspace mapping")
	}
	return nil
}

func (s *Server) mappedLookup(ctx context.Context, id string) (*ate.Actor, *ate.ObjectRef, error) {
	m, err := scanMapping(s.db.QueryRow(ctx, "SELECT "+mappingColumns+" FROM sandbox_mapping WHERE atespace=$1 AND sandbox_id=$2::text::uuid", s.space, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil, status.Error(codes.NotFound, "sandbox not found")
	}
	if err != nil {
		return nil, nil, databaseError(ctx, err)
	}
	if m.UID == "" {
		return nil, nil, status.Error(codes.Unavailable, "workspace creation incomplete")
	}
	return s.mappedActor(ctx, m)
}

func (s *Server) createMapped(ctx context.Context, request *pb.CreateSandboxRequest) (*pb.CreateSandboxResponse, error) {
	if err := s.reserve(ctx, request); err != nil {
		return nil, err
	}
	tx, m, err := s.lockMapping(ctx, request.GetSandboxId())
	if err != nil {
		return nil, err
	}
	defer rollbackMapping(tx)
	if strings.HasPrefix(m.Name, webPrefix) != (request.GetEgress() == pb.Egress_EGRESS_PUBLIC) {
		return nil, status.Error(codes.FailedPrecondition, "cannot change workspace egress")
	}
	actor, ref, err := s.mappedActor(ctx, m)
	if status.Code(err) == codes.NotFound && m.UID == "" {
		actor, err = s.createActor(ctx, ref)
		if status.Code(err) == codes.AlreadyExists {
			actor, ref, err = s.mappedActor(ctx, m)
		}
	}
	if err != nil {
		return nil, err
	}
	if err = checkIdentity(actor, ref, m.UID); err != nil {
		return nil, err
	}
	if m.UID == "" {
		_, err = tx.Exec(ctx, "UPDATE sandbox_mapping SET actor_uid=$3 WHERE atespace=$1 AND sandbox_id=$2::text::uuid", s.space, m.ID, actor.GetMetadata().GetUid())
		if err != nil {
			return nil, databaseError(ctx, err)
		}
	}
	// Keep the observed UID even if policy installation or resume fails.
	// Cleanup must never delete a replacement with the same name.
	response, createErr := s.finishCreate(ctx, actor, ref)
	if err := tx.Commit(ctx); err != nil {
		return nil, databaseError(ctx, err)
	}
	return response, createErr
}

func (s *Server) deleteMapped(ctx context.Context, id string) error {
	if err := validateSandboxID(id); err != nil {
		return err
	}
	tx, m, err := s.lockMapping(ctx, id)
	if status.Code(err) == codes.NotFound {
		return nil
	}
	if err != nil {
		return err
	}
	defer rollbackMapping(tx)
	actor, ref, err := s.mappedActor(ctx, m)
	if err == nil {
		_, err = s.control.DeleteActor(ctx, &ate.DeleteActorRequest{Actor: ref, Options: &ate.DeleteOptions{Uid: actor.GetMetadata().GetUid()}})
	}
	if err != nil && status.Code(err) != codes.NotFound {
		return err
	}
	_, err = tx.Exec(ctx, "DELETE FROM sandbox_mapping WHERE atespace=$1 AND sandbox_id=$2::text::uuid", s.space, id)
	if err != nil {
		return databaseError(ctx, err)
	}
	return databaseError(ctx, tx.Commit(ctx))
}

func (s *Server) listMapped(ctx context.Context, filter map[string]string) (*pb.ListSandboxesResponse, error) {
	if filter == nil {
		filter = map[string]string{}
	}
	// The protobuf requires every requested key and value. An empty object matches all.
	rows, err := s.db.Query(ctx, "SELECT "+mappingColumns+" FROM sandbox_mapping WHERE atespace=$1 AND labels @> $2::jsonb", s.space, filter)
	if err != nil {
		return nil, databaseError(ctx, err)
	}
	mappings, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (mapping, error) { return scanMapping(row) })
	if err != nil {
		return nil, databaseError(ctx, err)
	}
	result := &pb.ListSandboxesResponse{}
	for _, m := range mappings {
		actor, _, err := s.mappedActor(ctx, m)
		if status.Code(err) == codes.NotFound {
			continue
		}
		if err != nil {
			return nil, err
		}
		state, err := actorState(actor)
		if err != nil {
			return nil, err
		}
		result.Sandboxes = append(result.Sandboxes, &pb.SandboxSummary{SandboxId: m.ID, Labels: m.Labels, State: state})
	}
	return result, nil
}

// Serialize lifecycle changes on one sandbox across all replicas.
func (s *Server) transition(ctx context.Context, id string, target pb.SandboxState) (*pb.StartSandboxResponse, error) {
	if err := validateSandboxID(id); err != nil {
		return nil, err
	}
	tx, m, err := s.lockMapping(ctx, id)
	if err != nil {
		return nil, err
	}
	defer rollbackMapping(tx)
	if m.UID == "" {
		return nil, status.Error(codes.Unavailable, "workspace creation incomplete")
	}
	actor, ref, err := s.mappedActor(ctx, m)
	if err != nil {
		return nil, err
	}
	stopped := actor.GetStatus().GetState() == ate.ActorState_ACTOR_STATE_SUSPENDED
	var response *pb.StartSandboxResponse
	if target == pb.SandboxState_SANDBOX_STATE_STOPPED {
		_, err = s.stopActor(ctx, actor, ref)
	} else {
		response, err = s.startActor(ctx, actor, ref)
	}
	if err != nil {
		return nil, err
	}
	if !m.HasStopped {
		if stopped || target == pb.SandboxState_SANDBOX_STATE_STOPPED {
			_, err = tx.Exec(ctx, "UPDATE sandbox_mapping SET has_stopped=true WHERE atespace=$1 AND sandbox_id=$2::text::uuid", s.space, id)
			if err != nil {
				return nil, databaseError(ctx, err)
			}
		} else {
			response.Kept = pb.StopKeeps_STOP_KEEPS_MEMORY
		}
	}
	return response, databaseError(ctx, tx.Commit(ctx))
}
