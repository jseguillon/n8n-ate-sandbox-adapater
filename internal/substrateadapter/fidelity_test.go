package substrateadapter

import (
	"testing"

	"github.com/jseguillon/n8n-ate-sandbox-adapater/internal/pb"
	ate "go.ate.dev/substrate/api/ateapi/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func checkpoint(fidelity ate.SnapshotFidelity) *ate.Snapshot {
	return &ate.Snapshot{Owner: ate.SnapshotOwner_SNAPSHOT_OWNER_ACTOR, Generation: 2, Fidelity: fidelity, DurableSnapshot: &ate.SnapshotStorage{State: ate.SnapshotStorageState_SNAPSHOT_STORAGE_STATE_COMPLETED}}
}

func runtimeStamp(features string) *ate.ActorSandboxRuntime {
	return &ate.ActorSandboxRuntime{SandboxClass: "gvisor", Version: &ate.VersionedSandboxCompat{SchemaVersion: "v1", Attributes: []*ate.AttributeEntry{{Key: "cpu_features", Value: features}}}}
}

func TestStartFidelity(t *testing.T) {
	const id = "f11d5c09-c059-4471-97b2-d8dc22c29861"
	const files = pb.StopKeeps_STOP_KEEPS_FILES
	const processes = pb.StopKeeps_STOP_KEEPS_MEMORY
	const nothing = pb.StopKeeps_STOP_KEEPS_NOTHING
	for _, tc := range []struct {
		name        string
		fidelity    ate.SnapshotFidelity
		worker, uid string
		want        pb.StopKeeps
	}{
		{"compatible CPU superset", memory, "ff", "original", processes},
		{"missing CPU feature", memory, "1", "original", files},
		{"captured rootfs only", rootfs, "f", "original", files},
		{"replaced template", memory, "f", "replacement", nothing},
		{"volumes cannot preserve workspace", volumes, "f", "original", nothing},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := &memoryControl{template: &ate.ActorTemplate{Metadata: &ate.ResourceMetadata{Uid: tc.uid}}, policy: &ate.EgressPolicy{}}
			server, err := New(fake, "n8n", "template", "runner", "https://router.example", 2)
			if err != nil {
				t.Fatal(err)
			}
			ref, err := server.ref(id)
			if err != nil {
				t.Fatal(err)
			}
			golden := checkpoint(rootfs)
			golden.Owner = ate.SnapshotOwner_SNAPSHOT_OWNER_TAG
			golden.Generation = 1
			state := &ate.ActorStatus{State: ate.ActorState_ACTOR_STATE_RUNNING, Snapshots: []*ate.Snapshot{golden}, WorkerAssignment: &ate.WorkerAssignment{SandboxRuntime: runtimeStamp(tc.worker)}}
			fake.actor = &ate.Actor{Metadata: &ate.ResourceMetadata{Name: ref.Name, Atespace: "n8n"}, ActorTemplate: server.templateRef(), Status: state}
			start := func(want pb.StopKeeps) {
				t.Helper()
				got, err := server.StartSandbox(t.Context(), &pb.StartSandboxRequest{SandboxId: id})
				if err != nil || got.GetKept() != want {
					t.Fatalf("want %v, got %v, err %v", want, got.GetKept(), err)
				}
			}
			start(processes)
			saved := checkpoint(tc.fidelity)
			saved.ActorTemplateUid = "original"
			saved.SandboxRuntime = runtimeStamp("f")
			incomplete := &ate.Snapshot{Generation: 3, Fidelity: memory}
			state.Snapshots = []*ate.Snapshot{incomplete, saved, golden}
			state.LastAssignedGeneration = 3
			state.State = ate.ActorState_ACTOR_STATE_SUSPENDED
			start(tc.want)
			start(tc.want)
			state.Snapshots = []*ate.Snapshot{incomplete}
			if _, err := server.StartSandbox(t.Context(), &pb.StartSandboxRequest{SandboxId: id}); status.Code(err) != codes.Unavailable {
				t.Fatal("missing snapshot misreported as a successful wake")
			}
		})
	}
}

func TestRuntimeCompatibility(t *testing.T) {
	saved := runtimeStamp("1")
	saved.Version.Attributes = append(saved.Version.Attributes, &ate.AttributeEntry{Key: "arch", Value: "amd64"})
	assigned := runtimeStamp("3")
	if compatibleRuntime(saved, assigned) {
		t.Fatal("missing architecture")
	}
	assigned.Version.Attributes = append(assigned.Version.Attributes, &ate.AttributeEntry{Key: "arch", Value: "arm64"})
	if compatibleRuntime(saved, assigned) {
		t.Fatal("wrong architecture")
	}
	assigned.Version.Attributes[1].Value = "amd64"
	if !compatibleRuntime(saved, assigned) {
		t.Fatal("compatible worker rejected")
	}
	assigned.Version.SchemaVersion = "v2"
	if compatibleRuntime(saved, assigned) || compatibleRuntime(saved, nil) {
		t.Fatal("unknown compatibility")
	}
	for _, bad := range []string{"", "00", "!", "0x1", "FF"} {
		if includesFeatures(bad, "1") || includesFeatures("f", bad) {
			t.Fatalf("invalid CPU mask %q", bad)
		}
	}
}
