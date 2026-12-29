// Package substrateadapter maps the experimental n8n remote runtime to ATE Actors.
package substrateadapter

import (
	"context"
	"fmt"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jseguillon/n8n-ate-sandbox-adapater/internal/pb"
	ate "go.ate.dev/substrate/api/ateapi/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

var label = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// Server is a shared adapter backed by a dedicated ActorTemplate.
type Server struct {
	pb.UnimplementedRemoteRuntimeServer
	control                 ate.ControlClient
	db                      *pgxpool.Pool
	space, template, router string
	mutations               sync.Mutex
	labelsMu                sync.RWMutex
	extraLabelsByUID        map[string]map[string]string
}

// New binds a server to one Atespace and template.
func New(control ate.ControlClient, space, template, router string) (*Server, error) {
	endpoint, err := url.Parse(router)
	if !label.MatchString(space) || !label.MatchString(template) ||
		err != nil || endpoint.Scheme != "https" || endpoint.Hostname() == "" || endpoint.User != nil ||
		(endpoint.Path != "" && endpoint.Path != "/") || endpoint.RawQuery != "" || endpoint.Fragment != "" {
		return nil, fmt.Errorf("invalid Atespace, template or router origin")
	}
	return &Server{
		control: control, space: space, template: template,
		router:           strings.TrimSuffix(router, "/"),
		extraLabelsByUID: make(map[string]map[string]string),
	}, nil
}

func (s *Server) templateRef() *ate.ObjectRef {
	return &ate.ObjectRef{Atespace: s.space, Name: s.template}
}
func validateSandboxID(id string) error {
	parsed, err := uuid.Parse(id)
	if err != nil || parsed.String() != id {
		return status.Error(codes.InvalidArgument, "expected a canonical sandbox UUID")
	}
	return nil
}

// ATE limits names to 63 characters. The UUID uses 32 hex digits so the
// runner ID fits without truncation. An absent runner label has no suffix.
func actorName(id, runner string, public bool) (string, error) {
	prefix := offlinePrefix
	if public {
		prefix = webPrefix
	}
	name := prefix + strings.ReplaceAll(id, "-", "")
	if runner != "" {
		if !label.MatchString(runner) || len(runner) > 26 {
			return "", status.Error(codes.InvalidArgument, "runner_id must be a DNS label of at most 26 characters")
		}
		name += "-" + runner
	}
	return name, nil
}

func (s *Server) endpoint(ref *ate.ObjectRef) *pb.DaemonEndpoint {
	return &pb.DaemonEndpoint{BaseUrl: s.router, Headers: map[string]string{"ate-target-actor": ref.GetAtespace() + "/" + ref.GetName()}}
}

// Existing Actors keep their identity when the creation template changes.
func (s *Server) actorIdentity(actor *ate.Actor) (id, runner string, ok bool) {
	meta := actor.GetMetadata()
	if meta.GetAtespace() != s.space {
		return "", "", false
	}
	name := meta.GetName()
	// Normalize only for parsing. Routing uses the actual Actor name.
	if suffix, ok := strings.CutPrefix(name, "nr-"); ok {
		name = offlinePrefix + suffix
	}
	raw, public := strings.CutPrefix(name, webPrefix)
	if !public {
		raw = strings.TrimPrefix(name, offlinePrefix)
	}
	compact, runner, _ := strings.Cut(raw, "-")
	parsed, err := uuid.Parse(compact)
	if err != nil {
		return "", "", false
	}
	expected, err := actorName(parsed.String(), runner, public)
	return parsed.String(), runner, err == nil && expected == name
}

type workspace struct {
	actor  *ate.Actor
	id     string
	runner string
}

func (s *Server) inventory(ctx context.Context) ([]workspace, error) {
	var workspaces []workspace
	query := &ate.ListActorsRequest{Atespace: s.space, Options: &ate.ListOptions{PageSize: 100}}
	for {
		page, err := s.control.ListActors(ctx, query)
		if err != nil {
			return nil, err
		}
		for _, actor := range page.GetActors() {
			id, runner, ok := s.actorIdentity(actor)
			if !ok {
				continue
			}
			workspaces = append(workspaces, workspace{actor: actor, id: id, runner: runner})
		}
		query.Options.PageToken = page.GetNextPageToken()
		if query.Options.PageToken == "" {
			return workspaces, nil
		}
	}
}

func (s *Server) lookup(ctx context.Context, id string) (*ate.Actor, *ate.ObjectRef, error) {
	if err := validateSandboxID(id); err != nil {
		return nil, nil, err
	}
	if s.db != nil {
		return s.mappedLookup(ctx, id)
	}
	workspaces, err := s.inventory(ctx)
	if err != nil {
		return nil, nil, err
	}
	for _, entry := range workspaces {
		if entry.id == id {
			return entry.actor, &ate.ObjectRef{Atespace: s.space, Name: entry.actor.GetMetadata().GetName()}, nil
		}
	}
	return nil, nil, status.Error(codes.NotFound, "sandbox not found")
}

func (s *Server) getTemplate(ctx context.Context) (*ate.ActorTemplate, error) {
	template, err := s.control.GetActorTemplate(ctx, &ate.GetActorTemplateRequest{ActorTemplate: s.templateRef()})
	if err != nil {
		return nil, err
	}
	if err = checkTemplate(template); err != nil {
		return nil, err
	}
	return template, nil
}
func checkTemplate(template *ate.ActorTemplate) error {
	containers := template.GetContainers()
	if len(containers) != 1 || template.GetSnapshotConfig().GetPreferredFidelity() != ate.SnapshotFidelity_SNAPSHOT_FIDELITY_ROOTFS ||
		template.GetSnapshotConfig().GetGoldenSnapshotConfig().GetMode() == ate.GoldenSnapshotMode_GOLDEN_SNAPSHOT_MODE_DISABLED {
		return status.Error(codes.FailedPrecondition, "expected one container and ROOTFS fidelity with golden snapshots enabled")
	}
	golden := template.GetStatus().GetGoldenSnapshotStatus()
	if golden.GetErrorMessage() != "" {
		return status.Error(codes.FailedPrecondition, "golden ROOTFS snapshot build failed")
	}
	if golden.GetGoldenTag().GetName() == "" {
		return status.Error(codes.Unavailable, "waiting for golden ROOTFS snapshot")
	}
	container := containers[0]
	probe := container.GetWakeupProbe().GetHttpGet()
	caps := container.GetSecurityContext().GetCapabilities()
	if !slices.Equal(container.GetCommand(), []string{"/usr/local/bin/sandbox-daemon"}) || !slices.Equal(container.GetArgs(), []string{"--listen-addr", ":80"}) || probe.GetPort() != 80 || probe.GetPath() != "/healthz" ||
		!slices.Equal(caps.GetAdd(), []string{"NET_BIND_SERVICE"}) || !slices.Contains(caps.GetDrop(), "ALL") {
		return status.Error(codes.FailedPrecondition, "expected port 80 daemon with only NET_BIND_SERVICE")
	}
	return nil
}
func (s *Server) validateRequest(request *pb.CreateSandboxRequest, template *ate.ActorTemplate) error {
	if request.GetKind() != pb.SandboxKind_SANDBOX_KIND_WORKSPACE ||
		len(request.GetVolumes()) != 0 {
		return status.Error(codes.InvalidArgument, "expected a workspace without volumes")
	}
	if err := validateEgress(request); err != nil {
		return err
	}
	configured := template.GetContainers()[0]
	image := request.GetImage()
	if image.GetReference() == "" || !strings.HasPrefix(image.GetDigest(), "sha256:") || configured.GetImage() != image.GetReference()+"@"+image.GetDigest() {
		return status.Error(codes.InvalidArgument, "sandbox image differs from the pinned template digest")
	}
	usedEnv := make(map[string]string)
	for _, item := range configured.GetEnv() {
		usedEnv[item.GetName()] = item.GetValue()
	}
	for key, value := range request.GetEnv() {
		if available, ok := usedEnv[key]; !ok || available != value {
			return status.Error(codes.InvalidArgument, "requested environment is not provided by the template")
		}
	}
	// Accept the remote runner default because ActorTemplate has no PID field.
	limits := template.GetResources().GetLimits()
	resources := request.GetResources()
	if limits.GetMemoryBytes() != resources.GetMemoryBytes() || limits.GetCpuMillicores() != 10*int64(resources.GetCpuPercent()) ||
		resources.GetDiskBytes() != 0 || (resources.GetPidsLimit() != 0 && resources.GetPidsLimit() != 256) {
		return status.Error(codes.InvalidArgument, "requested resource limits do not match the template; unsupported disk or PID request")
	}
	return nil
}

// GetInfo checks the template before returning protocol capabilities.
func (s *Server) GetInfo(ctx context.Context, _ *pb.GetInfoRequest) (*pb.GetInfoResponse, error) {
	if _, err := s.getTemplate(ctx); err != nil {
		return nil, err
	}
	if s.db != nil {
		if err := s.checkMappingTable(ctx); err != nil {
			return nil, err
		}
	}
	// Zero delegates workspace limits to each runner. ATE handles worker placement.
	return &pb.GetInfoResponse{ProtocolVersion: 1, StopKeeps: pb.StopKeeps_STOP_KEEPS_FILES, CapacityTotal: 0}, nil
}

// CreateSandbox installs the requested egress policy before the first resume.
func (s *Server) CreateSandbox(ctx context.Context, request *pb.CreateSandboxRequest) (*pb.CreateSandboxResponse, error) {
	if err := validateSandboxID(request.GetSandboxId()); err != nil {
		return nil, err
	}
	if s.db == nil {
		s.mutations.Lock()
		defer s.mutations.Unlock()
	}
	if err := ctx.Err(); err != nil {
		return nil, status.FromContextError(err).Err()
	}
	template, err := s.getTemplate(ctx)
	if err != nil {
		return nil, err
	}
	if err = s.validateRequest(request, template); err != nil {
		return nil, err
	}
	if s.db != nil {
		return s.createMapped(ctx, request)
	}
	workspaces, err := s.inventory(ctx)
	if err != nil {
		return nil, err
	}
	public := request.GetEgress() == pb.Egress_EGRESS_PUBLIC
	var actor *ate.Actor
	ref := &ate.ObjectRef{Atespace: s.space}
	for _, entry := range workspaces {
		if entry.id == request.GetSandboxId() {
			actor = entry.actor
			ref.Name = actor.GetMetadata().GetName()
			if strings.HasPrefix(ref.Name, webPrefix) != public {
				return nil, status.Error(codes.FailedPrecondition, "cannot change workspace egress")
			}
			break
		}
	}
	if actor == nil {
		ref.Name, err = actorName(request.GetSandboxId(), request.GetLabels()["runner_id"], public)
		if err != nil {
			return nil, err
		}
		actor, err = s.createActor(ctx, ref)
		if err == nil {
			uid := actor.GetMetadata().GetUid()
			if uid == "" {
				return nil, status.Error(codes.FailedPrecondition, "Actor UID is missing")
			}
			extraLabels := maps.Clone(request.GetLabels())
			delete(extraLabels, "runner_id")
			if len(extraLabels) > 0 {
				s.labelsMu.Lock()
				s.extraLabelsByUID[uid] = extraLabels
				s.labelsMu.Unlock()
			}
		}
	}
	if err != nil {
		return nil, err
	}
	return s.finishCreate(ctx, actor, ref)
}

func (s *Server) createActor(ctx context.Context, ref *ate.ObjectRef) (*ate.Actor, error) {
	return s.control.CreateActor(ctx, &ate.CreateActorRequest{Actor: &ate.Actor{
		Metadata: &ate.ResourceMetadata{Atespace: s.space, Name: ref.GetName()}, ActorTemplate: s.templateRef(),
	}})
}

func (s *Server) finishCreate(ctx context.Context, actor *ate.Actor, ref *ate.ObjectRef) (*pb.CreateSandboxResponse, error) {
	if actor.GetStatus().GetState() == ate.ActorState_ACTOR_STATE_CRASHED {
		return nil, status.Error(codes.FailedPrecondition, "Actor crashed; refusing to restore stale workspace")
	}
	err := s.checkPolicy(ctx, ref)
	if status.Code(err) == codes.NotFound {
		_, err = s.control.CreateActorEgressPolicy(ctx, &ate.CreateActorEgressPolicyRequest{Actor: ref, EgressPolicy: &ate.EgressPolicy{Metadata: &ate.ResourceMetadata{Atespace: s.space, Name: "default"}, Rules: actorRules(ref)}})
		if err == nil {
			err = s.checkPolicy(ctx, ref)
		}
	}
	if err != nil {
		return nil, err
	}
	if actor.GetStatus().GetState() != ate.ActorState_ACTOR_STATE_RUNNING {
		if _, err = s.control.ResumeActor(ctx, &ate.ResumeActorRequest{Actor: ref}); err != nil {
			return nil, err
		}
	}
	return &pb.CreateSandboxResponse{DaemonEndpoint: s.endpoint(ref)}, nil
}

func actorState(actor *ate.Actor) (pb.SandboxState, error) {
	switch actor.GetStatus().GetState() {
	case ate.ActorState_ACTOR_STATE_RUNNING:
		return pb.SandboxState_SANDBOX_STATE_RUNNING, nil
	case ate.ActorState_ACTOR_STATE_SUSPENDED:
		return pb.SandboxState_SANDBOX_STATE_STOPPED, nil
	case ate.ActorState_ACTOR_STATE_CRASHED, ate.ActorState_ACTOR_STATE_DELETING:
		return pb.SandboxState_SANDBOX_STATE_GONE, nil
	default:
		return pb.SandboxState_SANDBOX_STATE_UNSPECIFIED, status.Error(codes.Unavailable, "Actor is transitioning")
	}
}

// GetSandbox reports the state without waking an Actor.
func (s *Server) GetSandbox(ctx context.Context, request *pb.GetSandboxRequest) (*pb.GetSandboxResponse, error) {
	actor, ref, err := s.lookup(ctx, request.GetSandboxId())
	if status.Code(err) == codes.NotFound {
		return &pb.GetSandboxResponse{State: pb.SandboxState_SANDBOX_STATE_GONE}, nil
	}
	if err != nil {
		return nil, err
	}
	state, err := actorState(actor)
	if err != nil {
		return nil, err
	}
	result := &pb.GetSandboxResponse{State: state}
	if state == pb.SandboxState_SANDBOX_STATE_RUNNING {
		result.DaemonEndpoint = s.endpoint(ref)
	}
	return result, nil
}

// StopSandbox waits for durable storage when it checkpoints a running Actor.
func (s *Server) StopSandbox(ctx context.Context, request *pb.StopSandboxRequest) (*pb.StopSandboxResponse, error) {
	if s.db != nil {
		_, err := s.transition(ctx, request.GetSandboxId(), pb.SandboxState_SANDBOX_STATE_STOPPED)
		if err != nil {
			return nil, err
		}
		return &pb.StopSandboxResponse{}, nil
	}
	s.mutations.Lock()
	defer s.mutations.Unlock()
	actor, ref, err := s.lookup(ctx, request.GetSandboxId())
	if err != nil {
		return nil, err
	}
	return s.stopActor(ctx, actor, ref)
}

func (s *Server) stopActor(ctx context.Context, actor *ate.Actor, ref *ate.ObjectRef) (*pb.StopSandboxResponse, error) {
	state, err := actorState(actor)
	if err != nil {
		return nil, err
	}
	if state == pb.SandboxState_SANDBOX_STATE_GONE {
		return nil, status.Error(codes.NotFound, "Actor is gone")
	}
	if state != pb.SandboxState_SANDBOX_STATE_STOPPED {
		_, err = s.control.SuspendActor(ctx, &ate.SuspendActorRequest{Actor: ref, Options: &ate.SuspendOptions{Mode: ate.DurabilityMode_DURABILITY_MODE_SYNCHRONOUS}})
		if err != nil {
			return nil, err
		}
	}
	return &pb.StopSandboxResponse{}, nil
}

// StartSandbox resumes a stopped Actor without claiming process restoration.
func (s *Server) StartSandbox(ctx context.Context, request *pb.StartSandboxRequest) (*pb.StartSandboxResponse, error) {
	if s.db != nil {
		return s.transition(ctx, request.GetSandboxId(), pb.SandboxState_SANDBOX_STATE_RUNNING)
	}
	s.mutations.Lock()
	defer s.mutations.Unlock()
	actor, ref, err := s.lookup(ctx, request.GetSandboxId())
	if err != nil {
		return nil, err
	}
	return s.startActor(ctx, actor, ref)
}

func (s *Server) startActor(ctx context.Context, actor *ate.Actor, ref *ate.ObjectRef) (*pb.StartSandboxResponse, error) {
	state, err := actorState(actor)
	if err != nil {
		return nil, err
	}
	if state == pb.SandboxState_SANDBOX_STATE_GONE {
		return nil, status.Error(codes.NotFound, "Actor is gone")
	}
	if err = s.checkPolicy(ctx, ref); err != nil {
		return nil, err
	}
	kept := pb.StopKeeps_STOP_KEEPS_FILES
	if state == pb.SandboxState_SANDBOX_STATE_STOPPED {
		_, err = s.control.ResumeActor(ctx, &ate.ResumeActorRequest{Actor: ref})
		if err != nil {
			return nil, err
		}
	}
	return &pb.StartSandboxResponse{DaemonEndpoint: s.endpoint(ref), Kept: kept}, nil
}

// DeleteSandbox supplies the observed UID to avoid deleting a replacement.
func (s *Server) DeleteSandbox(ctx context.Context, request *pb.DeleteSandboxRequest) (*pb.DeleteSandboxResponse, error) {
	if s.db != nil {
		if err := s.deleteMapped(ctx, request.GetSandboxId()); err != nil {
			return nil, err
		}
		return &pb.DeleteSandboxResponse{}, nil
	}
	s.mutations.Lock()
	defer s.mutations.Unlock()
	actor, ref, err := s.lookup(ctx, request.GetSandboxId())
	if status.Code(err) == codes.NotFound {
		return &pb.DeleteSandboxResponse{}, nil
	}
	if err != nil {
		return nil, err
	}
	uid := actor.GetMetadata().GetUid()
	if uid == "" {
		return nil, status.Error(codes.FailedPrecondition, "Actor UID is missing")
	}
	_, err = s.control.DeleteActor(ctx, &ate.DeleteActorRequest{Actor: ref, Options: &ate.DeleteOptions{Uid: uid}})
	if err != nil && status.Code(err) != codes.NotFound {
		return nil, err
	}
	s.labelsMu.Lock()
	delete(s.extraLabelsByUID, uid)
	s.labelsMu.Unlock()
	return &pb.DeleteSandboxResponse{}, nil
}

// ListSandboxes returns only Actors owned by this adapter, including stopped ones.
func (s *Server) ListSandboxes(ctx context.Context, request *pb.ListSandboxesRequest) (*pb.ListSandboxesResponse, error) {
	if s.db != nil {
		return s.listMapped(ctx, request.GetLabels())
	}
	result := &pb.ListSandboxesResponse{}
	workspaces, err := s.inventory(ctx)
	if err != nil {
		return nil, err
	}
	for _, entry := range workspaces {
		s.labelsMu.RLock()
		labels := maps.Clone(s.extraLabelsByUID[entry.actor.GetMetadata().GetUid()])
		s.labelsMu.RUnlock()
		if labels == nil {
			labels = make(map[string]string)
		}
		if entry.runner != "" {
			labels["runner_id"] = entry.runner
		}
		if !matches(labels, request.GetLabels()) {
			continue
		}
		state, stateErr := actorState(entry.actor)
		if stateErr != nil {
			state = pb.SandboxState_SANDBOX_STATE_STOPPED
		}
		result.Sandboxes = append(result.Sandboxes, &pb.SandboxSummary{
			SandboxId: entry.id, State: state, Labels: labels,
		})
	}
	return result, nil
}

func matches(labels, filter map[string]string) bool {
	for key, value := range filter {
		if actual, ok := labels[key]; !ok || actual != value {
			return false
		}
	}
	return true
}
