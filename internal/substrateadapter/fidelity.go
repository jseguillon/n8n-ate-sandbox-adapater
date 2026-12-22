// Infer workspace continuity from ATE's snapshot and worker assignment.
package substrateadapter

import (
	"context"
	"math/big"
	"regexp"

	"github.com/jseguillon/n8n-ate-sandbox-adapater/internal/pb"
	ate "go.ate.dev/substrate/api/ateapi/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const (
	rootfs  = ate.SnapshotFidelity_SNAPSHOT_FIDELITY_ROOTFS
	memory  = ate.SnapshotFidelity_SNAPSHOT_FIDELITY_MEMORY
	volumes = ate.SnapshotFidelity_SNAPSHOT_FIDELITY_VOLUMES
)

// ATE resumes the newest local or durably completed generation. The generation
// counter alone can point at a discarded or incomplete checkpoint.
func resumeSnapshot(actor *ate.Actor) *ate.Snapshot {
	var latest *ate.Snapshot
	for _, snapshot := range actor.GetStatus().GetSnapshots() {
		if snapshot.GetLocality() == "" && snapshot.GetDurableSnapshot().GetState() != ate.SnapshotStorageState_SNAPSHOT_STORAGE_STATE_COMPLETED {
			continue
		}
		if snapshot.GetGeneration() > latest.GetGeneration() {
			latest = snapshot
		}
	}
	return latest
}

// A golden tag predates the workspace. An Actor-owned snapshot remains after
// resume, so a retried Start can reconstruct the first result without a cache.
func (s *Server) kept(ctx context.Context, actor *ate.Actor) (pb.StopKeeps, error) {
	snapshot := resumeSnapshot(actor)
	if snapshot.GetOwner() == ate.SnapshotOwner_SNAPSHOT_OWNER_TAG || (snapshot == nil && actor.GetStatus().GetLastAssignedGeneration() == 0) {
		return pb.StopKeeps_STOP_KEEPS_MEMORY, nil
	}
	if snapshot.GetOwner() != ate.SnapshotOwner_SNAPSHOT_OWNER_ACTOR {
		return 0, status.Error(codes.Unavailable, "cannot identify the restored snapshot")
	}
	if uid := snapshot.GetActorTemplateUid(); uid != "" {
		// A migrated Actor may still use the previous template.
		template, err := s.control.GetActorTemplate(ctx, &ate.GetActorTemplateRequest{ActorTemplate: actor.GetActorTemplate()})
		if err != nil {
			return 0, status.Error(codes.Unavailable, "cannot verify snapshot template")
		}
		if template.GetMetadata().GetUid() == "" {
			return 0, status.Error(codes.Unavailable, "missing template UID")
		}
		if template.GetMetadata().GetUid() != uid {
			// ATE restores volumes only. The workspace lives on the root filesystem.
			return pb.StopKeeps_STOP_KEEPS_NOTHING, nil
		}
	}
	switch snapshot.GetFidelity() {
	case memory:
		if compatibleRuntime(snapshot.GetSandboxRuntime(), actor.GetStatus().GetWorkerAssignment().GetSandboxRuntime()) {
			return pb.StopKeeps_STOP_KEEPS_MEMORY, nil
		}
		// An incompatible assignment forces a cold boot from the saved rootfs.
		return pb.StopKeeps_STOP_KEEPS_FILES, nil
	case rootfs:
		return pb.StopKeeps_STOP_KEEPS_FILES, nil
	case volumes:
		return pb.StopKeeps_STOP_KEEPS_NOTHING, nil
	default:
		return 0, status.Error(codes.Unavailable, "unknown snapshot fidelity")
	}
}

// Mirror ATE v1.0's internal hardware.Matches until the API exposes the
// effective restore fidelity (agent-substrate/substrate#4523).
func compatibleRuntime(saved, assigned *ate.ActorSandboxRuntime) bool {
	required, actual := saved.GetVersion(), assigned.GetVersion()
	if saved.GetSandboxClass() == "" || saved.GetSandboxClass() != assigned.GetSandboxClass() || required.GetSchemaVersion() == "" || required.GetSchemaVersion() != actual.GetSchemaVersion() {
		return false
	}
	attrsByKey := make(map[string]string)
	for _, attr := range actual.GetAttributes() {
		attrsByKey[attr.GetKey()] = attr.GetValue()
	}
	for _, attr := range required.GetAttributes() {
		value, ok := attrsByKey[attr.GetKey()]
		if !ok {
			return false
		}
		if attr.GetKey() == "cpu_features" {
			if !includesFeatures(value, attr.GetValue()) {
				return false
			}
		} else if value != attr.GetValue() {
			return false
		}
	}
	return true
}

// ATE encodes up to 384 CPU feature bits as canonical lowercase hex.
var featureMask = regexp.MustCompile("^(0|[1-9a-f][0-9a-f]{0,95})$")

func includesFeatures(worker, snapshot string) bool {
	if !featureMask.MatchString(worker) || !featureMask.MatchString(snapshot) {
		return false
	}
	available, _ := new(big.Int).SetString(worker, 16)
	required, _ := new(big.Int).SetString(snapshot, 16)
	return new(big.Int).AndNot(required, available).Sign() == 0
}
