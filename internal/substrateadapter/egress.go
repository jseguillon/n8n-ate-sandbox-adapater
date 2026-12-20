// Native Actor policies enforce the runner's workspace egress choice.
package substrateadapter

import (
	"context"
	_ "embed"
	"fmt"
	"net"
	"slices"
	"strings"

	"github.com/jseguillon/n8n-ate-sandbox-adapater/internal/pb"
	ate "go.ate.dev/substrate/api/ateapi/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

// The Kind installer adds these exclusions to ATE's resolved address filter.
//
//go:embed blocked-cidrs.txt
var blockedCIDRs string

// StartSandbox carries only an ID. Keep the original offline names and persist
// public mode in the Actor name so retries cannot elevate older workspaces.
const webPrefix = "web-"

func validateEgress(request *pb.CreateSandboxRequest) error {
	switch request.GetEgress() {
	case pb.Egress_EGRESS_NONE:
	case pb.Egress_EGRESS_PUBLIC:
		ranges := strings.Fields(blockedCIDRs)
		for _, cidr := range request.GetBlockedCidrs() {
			if !slices.Contains(ranges, cidr) {
				return status.Error(codes.InvalidArgument, "unsupported blocked CIDR")
			}
		}
	default:
		return status.Error(codes.InvalidArgument, "expected none or public egress")
	}
	return nil
}

func (s *Server) actorRules(ref *ate.ObjectRef) []*ate.EgressRule {
	if !strings.HasPrefix(ref.GetName(), webPrefix) {
		return nil
	}
	return []*ate.EgressRule{
		{Http: &ate.HttpRule{Hostnames: slices.Clone(s.publicHosts), Ports: &ate.Ports{Numbers: []int32{80}}}},
		{TlsPassthrough: &ate.TlsPassthroughRule{Hostnames: slices.Clone(s.publicHosts), Ports: &ate.Ports{Numbers: []int32{443}}}},
	}
}

func (s *Server) checkPolicy(ctx context.Context, ref *ate.ObjectRef) error {
	policy, err := s.control.GetActorEgressPolicy(ctx, &ate.GetActorEgressPolicyRequest{Actor: ref, Name: "default"})
	if err != nil {
		return err
	}
	rules := s.actorRules(ref)
	actual := policy.GetRules()
	equal := func(first, second *ate.EgressRule) bool { return proto.Equal(first, second) }
	if slices.EqualFunc(actual, rules, equal) {
		return nil
	}
	// ATE can return the two disjoint protocol rules in either order.
	slices.Reverse(rules)
	if slices.EqualFunc(actual, rules, equal) {
		return nil
	}
	return status.Error(codes.FailedPrecondition, "Actor egress policy differs from workspace mode")
}

// SetPublicHosts configures HTTP and TLS destinations before serving.
func (s *Server) SetPublicHosts(raw string) error {
	hosts := strings.Split(raw, ",")
	if len(hosts) > 256 {
		return fmt.Errorf("too many public hostnames")
	}
	for i, h := range hosts {
		h = strings.ToLower(strings.TrimSpace(h))
		hosts[i] = h
		if h == "*" {
			continue
		}
		name := strings.TrimPrefix(h, "*.")
		if len(name) > 253 || net.ParseIP(name) != nil {
			return fmt.Errorf("invalid public hostname %q", h)
		}
		for part := range strings.SplitSeq(name, ".") {
			if !label.MatchString(part) {
				return fmt.Errorf("invalid public hostname %q", h)
			}
		}
	}
	slices.Sort(hosts)
	s.publicHosts = slices.Compact(hosts)
	return nil
}
