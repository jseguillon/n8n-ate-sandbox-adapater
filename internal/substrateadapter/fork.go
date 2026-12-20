package substrateadapter

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	ate "go.ate.dev/substrate/api/ateapi/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

var forkTagName = regexp.MustCompile(`^fork-[a-f0-9]{40}$`)

// Only enable on a dedicated, trusted single-tenant runner. The remote
// protocol exposes no tenant or agent identity. UUIDs are not authorization.
type forkAPI struct{ origin, key string }

func (s *Server) EnableAgentForks(origin, key string) error {
	u, err := url.Parse(origin)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" || u.User != nil || u.RequestURI() != "/" || u.Fragment != "" || key == "" {
		return fmt.Errorf("agent forks require a Sandbox Service origin and API key")
	}
	s.forks = &forkAPI{strings.TrimSuffix(origin, "/"), key}
	return nil
}

// n8n 3.5.4 uses the base workspace UUID for public and derives its
// offline twin with UUIDv5. Reverse lookup only scans the owned runner.
func offlineID(id string) string {
	u, err := uuid.Parse(id)
	if err != nil || u.Version() != 5 {
		return ""
	}
	return uuid.NewSHA1(u, []byte("egress:none")).String()
}

func (s *Server) peer(target *ate.ObjectRef, workspaces []workspace) *ate.ObjectRef {
	id, runner, ok := parseActorName(target.Name)
	if !ok || runner == "" || offlineID(id) == "" {
		return nil
	}
	public := strings.HasPrefix(target.Name, webPrefix)
	for _, item := range workspaces {
		name := item.actor.GetMetadata().GetName()
		if item.runner != runner || public == strings.HasPrefix(name, webPrefix) {
			continue
		}
		if (public && offlineID(id) == item.id) || (!public && offlineID(item.id) == id) {
			return &ate.ObjectRef{Atespace: s.space, Name: name}
		}
	}
	return nil
}

func (s *Server) get(ctx context.Context, ref *ate.ObjectRef) (*ate.Actor, error) {
	actor, err := s.control.GetActor(ctx, &ate.GetActorRequest{Actor: ref})
	if err != nil {
		return nil, err
	}
	if _, _, ok := s.actorIdentity(actor); !ok || actor.GetMetadata().GetName() != ref.GetName() {
		return nil, status.Error(codes.FailedPrecondition, "unexpected fork Actor")
	}
	return actor, nil
}

func tagFor(a *ate.Actor) string {
	var latest *ate.Snapshot
	for _, snap := range a.GetStatus().GetSnapshots() {
		if latest == nil || snap.GetGeneration() > latest.GetGeneration() {
			latest = snap
		}
	}
	if latest.GetUuid() == "" || a.GetMetadata().GetUid() == "" {
		return ""
	}
	return fmt.Sprintf("fork-%x", sha256.Sum256([]byte(a.Metadata.Uid+"/"+latest.Uuid)))[:45]
}

func (s *Server) checkpoint(ctx context.Context, src *ate.ObjectRef) (*ate.ObjectRef, error) {
	a, err := s.get(ctx, src)
	if err != nil {
		return nil, err
	}
	if a.GetActorTemplate().GetName() != s.template {
		return nil, status.Error(codes.FailedPrecondition, "fork requires the same template")
	}
	if a.GetStatus().GetState() == ate.ActorState_ACTOR_STATE_RUNNING {
		_, err = s.control.SuspendActor(ctx, &ate.SuspendActorRequest{Actor: src, Options: &ate.SuspendOptions{Mode: ate.DurabilityMode_DURABILITY_MODE_SYNCHRONOUS}})
		if err != nil {
			return nil, err
		}
		a, err = s.get(ctx, src)
		if err != nil {
			return nil, err
		}
	}
	name := tagFor(a)
	if a.GetStatus().GetState() != ate.ActorState_ACTOR_STATE_SUSPENDED || name == "" {
		return nil, status.Error(codes.FailedPrecondition, "no suspended source snapshot")
	}
	ref := &ate.ObjectRef{Atespace: s.space, Name: name}
	tag, err := s.control.CreateTag(ctx, &ate.CreateTagRequest{Tag: &ate.Tag{
		Metadata: &ate.ResourceMetadata{Atespace: s.space, Name: name}, Scope: ate.TagScope_TAG_SCOPE_ATESPACE, SourceActor: src}})
	if status.Code(err) == codes.AlreadyExists {
		tag, err = s.control.GetTag(ctx, &ate.GetTagRequest{Tag: ref})
	}
	if err != nil {
		return nil, err
	}
	if !proto.Equal(tag.GetSourceActor(), src) || tag.GetScope() != ate.TagScope_TAG_SCOPE_ATESPACE {
		return nil, status.Error(codes.FailedPrecondition, "unexpected fork tag")
	}
	return ref, nil
}

type record struct {
	ID     string
	Egress string
	Tenant string `json:"tenant_id"`
}

func (api *forkAPI) call(ctx context.Context, method, id string) (record, error) {
	var r record
	req, err := http.NewRequestWithContext(ctx, method, api.origin+"/sandboxes/"+id, nil)
	if err != nil {
		return r, err
	}
	req.Header.Set("X-Api-Key", api.key)
	client := http.Client{Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := client.Do(req)
	if err != nil {
		return r, err
	}
	defer func() { _ = res.Body.Close() }()
	if method == http.MethodDelete && res.StatusCode == 204 {
		return r, nil
	}
	if method == http.MethodGet && res.StatusCode == 200 {
		err = json.NewDecoder(res.Body).Decode(&r)
		if err == nil && r.ID == id && r.Tenant != "" {
			return r, nil
		}
	}
	return r, fmt.Errorf("sandbox service %s returned %d or invalid data", method, res.StatusCode)
}

// Wait for the runner to probe the daemon and the API to commit the new row.
// DELETE calls back through the runner, so never hold mutations during HTTP.
func (s *Server) retire(ctx context.Context, src, dst *ate.ObjectRef) error {
	sourceID, sourceRunner, sourceOK := parseActorName(src.Name)
	targetID, targetRunner, targetOK := parseActorName(dst.Name)
	if !sourceOK || !targetOK || sourceRunner == "" || sourceRunner != targetRunner {
		return fmt.Errorf("invalid fork identities")
	}
	old, err := s.forks.call(ctx, http.MethodGet, sourceID)
	if err != nil {
		return err
	}
	next, err := s.forks.call(ctx, http.MethodGet, targetID)
	if err != nil {
		return err
	}
	mode := func(ref *ate.ObjectRef) string {
		if strings.HasPrefix(ref.Name, webPrefix) {
			return "public"
		}
		return "none"
	}
	if old.Tenant != next.Tenant || old.Egress != mode(src) || next.Egress != mode(dst) {
		return fmt.Errorf("fork tenant or mode mismatch")
	}
	a, err := s.get(ctx, src)
	if err != nil {
		return err
	}
	b, err := s.get(ctx, dst)
	if err != nil {
		return err
	}
	name := tagFor(a)
	if a.GetStatus().GetState() != ate.ActorState_ACTOR_STATE_SUSPENDED ||
		b.GetStatus().GetState() != ate.ActorState_ACTOR_STATE_RUNNING ||
		name == "" || b.GetSourceTag().GetName() != name || b.GetSourceTag().GetAtespace() != s.space {
		return fmt.Errorf("fork state changed")
	}
	if err = s.checkPolicy(ctx, dst); err != nil {
		return err
	}
	_, err = s.forks.call(ctx, http.MethodDelete, sourceID)
	return err
}

// Recover pending cleanup after a restart. Independent pre-existing
// workspaces have no matching source tag and are never merged or deleted.
func (s *Server) ReconcileForks(ctx context.Context) {
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	gc := time.NewTicker(30 * time.Second)
	defer gc.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-gc.C:
			if err := s.collectForkTags(ctx); err != nil {
				slog.Warn("Cannot clean up old fork tags", "error", err)
			}
			continue
		case <-ticker.C:
		}
		list, err := s.inventory(ctx)
		if err != nil {
			slog.Warn("Cannot list forks", "error", err)
			continue
		}
		for _, entry := range list {
			actor := entry.actor
			if actor.GetStatus().GetState() != ate.ActorState_ACTOR_STATE_RUNNING || !forkTagName.MatchString(actor.GetSourceTag().GetName()) {
				continue
			}
			dst := &ate.ObjectRef{Atespace: s.space, Name: actor.GetMetadata().GetName()}
			src := s.peer(dst, list)
			if src != nil {
				if err = s.retire(ctx, src, dst); err != nil {
					slog.Warn("Fork cleanup deferred", "error", err)
				}
			}
		}
	}
}

// A tag owns the child's rootfs until the first durable suspend. Retain
// it as long as any Actor in this Atespace references it. Only collect
// private, adapter-generated tags from this dedicated runner.
func (s *Server) collectForkTags(ctx context.Context) error {
	s.mutations.Lock()
	defer s.mutations.Unlock()
	live := make(map[string]bool)
	actors := &ate.ListActorsRequest{Atespace: s.space, Options: &ate.ListOptions{PageSize: 100}}
	for {
		page, err := s.control.ListActors(ctx, actors)
		if err != nil {
			return err
		}
		for _, a := range page.GetActors() {
			if ref := a.GetSourceTag(); ref.GetAtespace() == s.space {
				live[ref.GetName()] = true
			}
		}
		actors.Options.PageToken = page.GetNextPageToken()
		if actors.Options.PageToken == "" {
			break
		}
	}
	tags := &ate.ListTagsRequest{Atespace: s.space, Options: &ate.ListOptions{PageSize: 100}}
	for {
		page, err := s.control.ListTags(ctx, tags)
		if err != nil {
			return err
		}
		for _, tag := range page.GetTags() {
			meta, src := tag.GetMetadata(), tag.GetSourceActor()
			name := meta.GetName()
			if live[name] || !forkTagName.MatchString(name) || meta.GetUid() == "" || meta.GetAtespace() != s.space || tag.GetScope() != ate.TagScope_TAG_SCOPE_ATESPACE || src.GetAtespace() != s.space {
				continue
			}
			sourceID, runner, ok := parseActorName(src.GetName())
			if !ok || runner == "" || offlineID(sourceID) == "" {
				continue
			}
			// Don't race a failed CreateActor that can still retry using the tag.
			if _, err = s.get(ctx, src); status.Code(err) != codes.NotFound {
				continue
			}
			_, err = s.control.DeleteTag(ctx, &ate.DeleteTagRequest{Tag: &ate.ObjectRef{Atespace: s.space, Name: name}, Options: &ate.DeleteOptions{Uid: meta.GetUid()}})
			if err != nil && status.Code(err) != codes.NotFound {
				return err
			}
		}
		tags.Options.PageToken = page.GetNextPageToken()
		if tags.Options.PageToken == "" {
			return nil
		}
	}
}
