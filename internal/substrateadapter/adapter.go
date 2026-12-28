// Package substrateadapter maps the experimental n8n remote runtime to ATE Actors.
package substrateadapter

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/google/uuid"
	"github.com/jseguillon/n8n-ate-sandbox-adapater/internal/pb"
	ate "go.ate.dev/substrate/api/ateapi/v1"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

var label = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// Server is a shared adapter backed by a dedicated ActorTemplate.
type Server struct {
	pb.UnimplementedRemoteRuntimeServer
	control                                           ate.ControlClient
	space, template, previousTemplate, prefix, router string
	capacity                                          int32
	mutations                                         sync.Mutex
	labelsMu                                          sync.RWMutex
	labelsByUID                                       map[string]map[string]string
}

// New binds a server to one Atespace and template.
func New(control ate.ControlClient, space, template, router string, capacity int32) (*Server, error) {
	endpoint, err := url.Parse(router)
	if !label.MatchString(space) || !label.MatchString(template) || capacity < 1 ||
		err != nil || endpoint.Scheme != "https" || endpoint.Hostname() == "" || endpoint.User != nil ||
		(endpoint.Path != "" && endpoint.Path != "/") || endpoint.RawQuery != "" || endpoint.Fragment != "" {
		return nil, fmt.Errorf("invalid Atespace, template, router origin or capacity")
	}
	prefix := actorPrefix(space, template)
	return &Server{
		control: control, space: space, template: template, prefix: prefix,
		router: strings.TrimSuffix(router, "/"), capacity: capacity,
		labelsByUID: make(map[string]map[string]string),
	}, nil
}

// MigrateTemplate keeps the original Actor names during a template change.
// Call it before serving requests.
func (s *Server) MigrateTemplate(previous string) error {
	if !label.MatchString(previous) || previous == s.template {
		return errors.New("invalid previous ActorTemplate")
	}
	s.previousTemplate = previous
	s.prefix = actorPrefix(s.space, previous)
	return nil
}

func actorPrefix(space, template string) string {
	return fmt.Sprintf("nr-%x-", sha256.Sum256([]byte(space+"/"+template)))[:19] + "-"
}

func (s *Server) templateRef() *ate.ObjectRef {
	return &ate.ObjectRef{Atespace: s.space, Name: s.template}
}
func (s *Server) ref(id string) (*ate.ObjectRef, error) {
	parsed, err := uuid.Parse(id)
	if err != nil || parsed.String() != id {
		return nil, status.Error(codes.InvalidArgument, "expected a canonical sandbox UUID")
	}
	return &ate.ObjectRef{Atespace: s.space, Name: s.prefix + id}, nil
}
func (s *Server) endpoint(ref *ate.ObjectRef) *pb.DaemonEndpoint {
	return &pb.DaemonEndpoint{BaseUrl: s.router, Headers: map[string]string{"ate-target-actor": ref.GetAtespace() + "/" + ref.GetName()}}
}
func (s *Server) owns(actor *ate.Actor) bool {
	name := strings.TrimPrefix(actor.GetMetadata().GetName(), webPrefix)
	if !strings.HasPrefix(name, s.prefix) {
		return false
	}
	if _, err := s.ref(strings.TrimPrefix(name, s.prefix)); err != nil {
		return false
	}
	template := actor.GetActorTemplate()
	return actor.GetMetadata().GetAtespace() == s.space && template.GetAtespace() == s.space && (template.GetName() == s.template || (s.previousTemplate != "" && template.GetName() == s.previousTemplate))
}
func (s *Server) get(ctx context.Context, ref *ate.ObjectRef) (*ate.Actor, error) {
	actor, err := s.control.GetActor(ctx, &ate.GetActorRequest{Actor: ref})
	if err == nil && (!s.owns(actor) || actor.GetMetadata().GetName() != ref.GetName()) {
		return nil, status.Error(codes.FailedPrecondition, "Actor is not owned by this adapter")
	}
	return actor, err
}

func (s *Server) lookup(ctx context.Context, offline *ate.ObjectRef) (*ate.Actor, *ate.ObjectRef, error) {
	actor, err := s.get(ctx, offline)
	if status.Code(err) != codes.NotFound {
		return actor, offline, err
	}
	web := &ate.ObjectRef{Atespace: s.space, Name: webPrefix + offline.GetName()}
	actor, err = s.get(ctx, web)
	return actor, web, err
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
	return &pb.GetInfoResponse{ProtocolVersion: 1, StopKeeps: pb.StopKeeps_STOP_KEEPS_FILES, CapacityTotal: s.capacity}, nil
}

func capacityError() error {
	base := status.New(codes.ResourceExhausted, "adapter capacity exhausted")
	detailed, err := base.WithDetails(&errdetails.ErrorInfo{Domain: "remote-runtime.n8n.io", Reason: "CAPACITY_EXHAUSTED"})
	if err == nil {
		return detailed.Err()
	}
	return base.Err()
}

// CreateSandbox installs the requested egress policy before the first resume.
func (s *Server) CreateSandbox(ctx context.Context, request *pb.CreateSandboxRequest) (*pb.CreateSandboxResponse, error) {
	ref, err := s.ref(request.GetSandboxId())
	if err != nil {
		return nil, err
	}
	s.mutations.Lock()
	defer s.mutations.Unlock()
	if err = ctx.Err(); err != nil {
		return nil, status.FromContextError(err).Err()
	}
	template, err := s.getTemplate(ctx)
	if err != nil {
		return nil, err
	}
	if err = s.validateRequest(request, template); err != nil {
		return nil, err
	}
	actor, existingRef, err := s.lookup(ctx, ref)
	if request.GetEgress() == pb.Egress_EGRESS_PUBLIC {
		ref = &ate.ObjectRef{Atespace: s.space, Name: webPrefix + ref.Name}
	}
	if err == nil && existingRef.GetName() != ref.GetName() {
		return nil, status.Error(codes.FailedPrecondition, "cannot change workspace egress")
	}
	if status.Code(err) == codes.NotFound {
		existing, listErr := s.ListSandboxes(ctx, &pb.ListSandboxesRequest{})
		if listErr != nil {
			return nil, listErr
		}
		if len(existing.GetSandboxes()) >= int(s.capacity) {
			return nil, capacityError()
		}
		actor, err = s.control.CreateActor(ctx, &ate.CreateActorRequest{Actor: &ate.Actor{
			Metadata: &ate.ResourceMetadata{Atespace: s.space, Name: ref.GetName()}, ActorTemplate: s.templateRef(),
		}})
		if err == nil {
			uid := actor.GetMetadata().GetUid()
			if uid == "" {
				return nil, status.Error(codes.FailedPrecondition, "Actor UID is missing")
			}
			s.labelsMu.Lock()
			s.labelsByUID[uid] = maps.Clone(request.GetLabels())
			s.labelsMu.Unlock()
		}
	}
	if err != nil {
		return nil, err
	}
	if actor.GetStatus().GetState() == ate.ActorState_ACTOR_STATE_CRASHED {
		return nil, status.Error(codes.FailedPrecondition, "Actor crashed; refusing to restore stale workspace")
	}
	err = s.checkPolicy(ctx, ref)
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
	ref, err := s.ref(request.GetSandboxId())
	if err != nil {
		return nil, err
	}
	actor, ref, err := s.lookup(ctx, ref)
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
	s.mutations.Lock()
	defer s.mutations.Unlock()
	ref, err := s.ref(request.GetSandboxId())
	if err != nil {
		return nil, err
	}
	actor, ref, err := s.lookup(ctx, ref)
	if err != nil {
		return nil, err
	}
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
	s.mutations.Lock()
	defer s.mutations.Unlock()
	ref, err := s.ref(request.GetSandboxId())
	if err != nil {
		return nil, err
	}
	actor, ref, err := s.lookup(ctx, ref)
	if err != nil {
		return nil, err
	}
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
	s.mutations.Lock()
	defer s.mutations.Unlock()
	ref, err := s.ref(request.GetSandboxId())
	if err != nil {
		return nil, err
	}
	actor, ref, err := s.lookup(ctx, ref)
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
	delete(s.labelsByUID, uid)
	s.labelsMu.Unlock()
	return &pb.DeleteSandboxResponse{}, nil
}

// ListSandboxes returns only Actors owned by this adapter, including stopped ones.
func (s *Server) ListSandboxes(ctx context.Context, request *pb.ListSandboxesRequest) (*pb.ListSandboxesResponse, error) {
	result := &pb.ListSandboxesResponse{}
	query := &ate.ListActorsRequest{Atespace: s.space, Options: &ate.ListOptions{PageSize: 100}}
	for {
		page, err := s.control.ListActors(ctx, query)
		if err != nil {
			return nil, err
		}
		for _, actor := range page.GetActors() {
			if !s.owns(actor) {
				continue
			}
			// ATE has no Actor labels. Never infer an unknown owner from the
			// caller's filter: the runner deletes its listed sandboxes on startup.
			s.labelsMu.RLock()
			labels := s.labelsByUID[actor.GetMetadata().GetUid()]
			s.labelsMu.RUnlock()
			if !matches(labels, request.GetLabels()) {
				continue
			}
			state, stateErr := actorState(actor)
			if stateErr != nil {
				state = pb.SandboxState_SANDBOX_STATE_STOPPED
			}
			result.Sandboxes = append(result.Sandboxes, &pb.SandboxSummary{
				SandboxId: strings.TrimPrefix(strings.TrimPrefix(actor.GetMetadata().GetName(), webPrefix), s.prefix), State: state, Labels: maps.Clone(labels),
			})
		}
		query.Options.PageToken = page.GetNextPageToken()
		if query.Options.PageToken == "" {
			return result, nil
		}
	}
}
func matches(labels, filter map[string]string) bool {
	for key, value := range filter {
		if actual, ok := labels[key]; !ok || actual != value {
			return false
		}
	}
	return true
}
