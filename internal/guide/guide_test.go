// The disposable Kind job runs this client with the runner's projected identity.
package guide

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"maps"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jseguillon/n8n-ate-sandbox-adapater/internal/pb"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func health(t *testing.T, endpoint *pb.DaemonEndpoint) {
	t.Helper()
	ca, err := os.ReadFile("/ate/ca.crt")
	check(t, err)
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(ca) {
		t.Fatal("missing CA")
	}
	certificate, err := tls.LoadX509KeyPair("/ate/bundle.pem", "/ate/bundle.pem")
	check(t, err)
	transport := &http.Transport{TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots, Certificates: []tls.Certificate{certificate}}}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: 3 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, strings.TrimSuffix(endpoint.GetBaseUrl(), "/")+"/healthz", nil)
	check(t, err)
	for key, value := range endpoint.GetHeaders() {
		req.Header.Set(key, value)
	}
	deadline := time.Now().Add(25 * time.Second)
	for {
		response, err := client.Do(req)
		if err == nil {
			check(t, response.Body.Close())
			if response.StatusCode == http.StatusOK {
				return
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("daemon health failed: %v, %v", response, err)
		}
		time.Sleep(250 * time.Millisecond)
	}
}

func TestRemoteAdapterGuide(t *testing.T) {
	if os.Getenv("DISPOSABLE_POSTGRES_KIND") != "true" {
		t.Skip("requires disposable Kind")
	}
	creds, err := credentials.NewClientTLSFromFile("/ate/ca.crt", "")
	check(t, err)
	conn, err := grpc.NewClient("substrate-remote-adapter.sandbox-system.svc:9443", grpc.WithTransportCredentials(creds))
	check(t, err)
	defer func() { check(t, conn.Close()) }()
	client := pb.NewRemoteRuntimeClient(conn)
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Minute)
	defer cancel()
	ctx = metadata.AppendToOutgoingContext(ctx, "authorization", "Bearer "+os.Getenv("SANDBOX_RUNNER_REMOTE_ADAPTER_TOKEN"))
	reference, digest, _ := strings.Cut(os.Getenv("SANDBOX_RUNNER_REMOTE_SANDBOX_IMAGE"), "@")
	workspace := func() *pb.CreateSandboxRequest {
		return &pb.CreateSandboxRequest{SandboxId: uuid.NewString(), Kind: pb.SandboxKind_SANDBOX_KIND_WORKSPACE, Egress: pb.Egress_EGRESS_NONE, Labels: map[string]string{"runner_id": "guide", "project": "alpha"}, Image: &pb.Image{Reference: reference, Digest: digest}, Resources: &pb.Resources{CpuPercent: 100, MemoryBytes: 536870912, PidsLimit: 256}}
	}
	state := func(id string) pb.SandboxState {
		t.Helper()
		response, err := client.GetSandbox(ctx, &pb.GetSandboxRequest{SandboxId: id})
		check(t, err)
		return response.GetState()
	}
	remove := func(id string) {
		t.Helper()
		_, err := client.DeleteSandbox(ctx, &pb.DeleteSandboxRequest{SandboxId: id})
		check(t, err)
		if state(id) != pb.SandboxState_SANDBOX_STATE_GONE {
			t.Fatal("sandbox remains after delete")
		}
	}
	request := workspace()
	id := request.SandboxId
	start := &pb.StartSandboxRequest{SandboxId: id}
	stop := &pb.StopSandboxRequest{SandboxId: id}
	inventory := func(want pb.SandboxState) {
		t.Helper()
		list, err := client.ListSandboxes(ctx, &pb.ListSandboxesRequest{Labels: map[string]string{"runner_id": "guide"}})
		check(t, err)
		if len(list.Sandboxes) != 1 || list.Sandboxes[0].SandboxId != id || list.Sandboxes[0].State != want || !maps.Equal(list.Sandboxes[0].Labels, request.Labels) || state(id) != want {
			t.Fatalf("inventory mismatch: %v", list)
		}
	}
	t.Log("04 unknown ID")
	if state(id) != pb.SandboxState_SANDBOX_STATE_GONE {
		t.Fatal("expected GONE")
	}
	if _, err := client.StopSandbox(ctx, stop); status.Code(err) != codes.NotFound {
		t.Fatalf("unknown stop: %v", err)
	}
	if _, err := client.StartSandbox(ctx, start); status.Code(err) != codes.NotFound {
		t.Fatalf("unknown start: %v", err)
	}
	remove(id)
	t.Log("01, 02 concurrent creation and repeated create")
	type result struct {
		response *pb.CreateSandboxResponse
		err      error
	}
	create := func(req *pb.CreateSandboxRequest) <-chan result {
		done := make(chan result, 1)
		go func() { response, err := client.CreateSandbox(ctx, req); done <- result{response, err} }()
		return done
	}
	first, second := create(request), create(request)
	created := <-first
	check(t, created.err)
	for _, other := range []result{<-second, <-create(request)} {
		check(t, other.err)
		if !proto.Equal(created.response, other.response) {
			t.Fatal("create changed endpoint")
		}
	}
	health(t, created.response.GetDaemonEndpoint())
	inventory(pb.SandboxState_SANDBOX_STATE_RUNNING)
	t.Log("07 start before first stop")
	fresh, err := client.StartSandbox(ctx, start)
	check(t, err)
	if fresh.Kept != pb.StopKeeps_STOP_KEEPS_MEMORY {
		t.Fatalf("fresh start: %v", fresh.Kept)
	}
	t.Log("08 overlapping stop and start")
	stopped := make(chan error, 1)
	go func() { _, err := client.StopSandbox(ctx, stop); stopped <- err }()
	concurrent, err := client.StartSandbox(ctx, start)
	check(t, err)
	check(t, <-stopped)
	// MEMORY means start ran first. FILES means it followed the stop.
	switch concurrent.Kept {
	case pb.StopKeeps_STOP_KEEPS_MEMORY:
		inventory(pb.SandboxState_SANDBOX_STATE_STOPPED)
	case pb.StopKeeps_STOP_KEEPS_FILES:
		inventory(pb.SandboxState_SANDBOX_STATE_RUNNING)
	default:
		t.Fatal("unexpected recovery mode")
	}
	t.Log("05 stop twice")
	for range 2 {
		_, err := client.StopSandbox(ctx, stop)
		check(t, err)
	}
	inventory(pb.SandboxState_SANDBOX_STATE_STOPPED)
	t.Log("06 start twice")
	for range 2 {
		response, err := client.StartSandbox(ctx, start)
		check(t, err)
		if response.Kept != pb.StopKeeps_STOP_KEEPS_FILES {
			t.Fatal(response.Kept)
		}
	}
	inventory(pb.SandboxState_SANDBOX_STATE_RUNNING)
	t.Log("02 repeat with all three worker slots in use")
	extra, last := workspace(), workspace()
	check(t, (<-create(extra)).err)
	check(t, (<-create(last)).err)
	repeat := <-create(request)
	check(t, repeat.err)
	if !proto.Equal(created.response, repeat.response) {
		t.Fatal("endpoint changed at capacity")
	}
	remove(extra.SandboxId)
	remove(last.SandboxId)
	t.Log("09 delete twice")
	remove(id)
	remove(id)

	t.Log("03, 10 hold a create transaction open while another sandbox starts")
	slow, fast := workspace(), workspace()
	slow.Labels["guide_delay"] = "yes"
	pending := create(slow)
	// The CI database delays the UID update after ATE creates the Actor.
	for {
		_, err := client.GetSandbox(ctx, &pb.GetSandboxRequest{SandboxId: slow.SandboxId})
		if status.Code(err) == codes.Unavailable && status.Convert(err).Message() == "workspace creation incomplete" {
			break
		}
		check(t, err)
		time.Sleep(50 * time.Millisecond)
	}
	probe, stopProbe := context.WithTimeout(ctx, 5*time.Second)
	defer stopProbe()
	info, err := client.GetInfo(probe, &pb.GetInfoRequest{})
	check(t, err)
	if info.GetStopKeeps() != pb.StopKeeps_STOP_KEEPS_FILES || info.GetCapacityTotal() != 0 {
		t.Fatal(info)
	}
	quick := <-create(fast)
	check(t, quick.err)
	select {
	case finished := <-pending:
		t.Fatalf("slow create finished before delete: %v", finished.err)
	default:
	}
	remove(slow.SandboxId)
	finished := <-pending
	check(t, finished.err)
	if state(slow.SandboxId) != pb.SandboxState_SANDBOX_STATE_GONE {
		t.Fatal("late creation")
	}
	health(t, quick.response.GetDaemonEndpoint())
	remove(fast.SandboxId)
}
