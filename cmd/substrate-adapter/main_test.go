package main

import (
	"testing"

	"github.com/jseguillon/n8n-ate-sandbox-adapater/internal/substrateadapter"
)

func TestConfigureEgressPolicy(t *testing.T) {
	for _, test := range []struct {
		name, egress     string
		offline, invalid bool
	}{
		{name: "defaults"},
		{name: "explicit rejection", egress: "reject"},
		{name: "offline only", egress: "force-offline", offline: true},
		{name: "invalid egress", egress: "true", invalid: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Setenv("SUBSTRATE_EGRESS_POLICY", test.egress)
			adapter := &substrateadapter.Server{}
			err := configureEgressPolicy(adapter)
			if (err != nil) != test.invalid || adapter.ForceOfflineEgress != test.offline {
				t.Fatalf("offline=%v err=%v", adapter.ForceOfflineEgress, err)
			}
		})
	}
}
