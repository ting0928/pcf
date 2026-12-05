package processor

import (
	"encoding/json"
	"testing"

	"github.com/free5gc/openapi/models"
	"github.com/free5gc/pcf/pkg/factory"
)

const testLimit = 52428800 // 50 MiB

var testThrottlingRules = []factory.ThrottlingRule{
	{RemainingPercent: 50, SessionAmbr: factory.SessionAmbr{Uplink: "10 Mbps", Downlink: "10 Mbps"}},
	{RemainingPercent: 0, SessionAmbr: factory.SessionAmbr{Uplink: "1 Mbps", Downlink: "1 Mbps"}},
}

// withThrottlingRules makes rules the throttling rules of the configuration during the test.
func withThrottlingRules(t *testing.T, rules []factory.ThrottlingRule) {
	t.Helper()
	saved := factory.PcfConfig
	factory.PcfConfig = &factory.Config{Configuration: &factory.Configuration{
		UsageMonitoring: &factory.UsageMonitoring{ThrottlingRules: rules},
	}}
	t.Cleanup(func() { factory.PcfConfig = saved })
}

func TestNextUsageThresholdAndThrottling(t *testing.T) {
	tests := []struct {
		name          string
		rules         []factory.ThrottlingRule
		remaining     int64
		wantThreshold int64
		wantAmbr      string // downlink, "" if none
	}{
		{"no rule: up to exhaustion", nil, testLimit, testLimit, ""},
		{"no rule: exhausted", nil, 0, 0, ""},
		{"full: up to the 50% rule", testThrottlingRules, testLimit, testLimit / 2, ""},
		{"above 50%", testThrottlingRules, testLimit/2 + 100, 100, ""},
		{"50% reached: up to exhaustion", testThrottlingRules, testLimit / 2, testLimit / 2, "10 Mbps"},
		{"below 50%", testThrottlingRules, 1000, 1000, "10 Mbps"},
		{"exhausted", testThrottlingRules, 0, 0, "1 Mbps"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			usage := &sessionUsage{LimitID: "umc-limit-1", Limit: testLimit, Remaining: tt.remaining}
			if got := nextUsageThreshold(usage, tt.rules); got != tt.wantThreshold {
				t.Errorf("nextUsageThreshold = %d, want %d", got, tt.wantThreshold)
			}
			ambr := throttledSessionAmbr(usage, tt.rules)
			switch {
			case tt.wantAmbr == "" && ambr != nil:
				t.Errorf("throttledSessionAmbr = %+v, want none", ambr)
			case tt.wantAmbr != "" && (ambr == nil || ambr.Downlink != tt.wantAmbr || ambr.Uplink != tt.wantAmbr):
				t.Errorf("throttledSessionAmbr = %+v, want %s", ambr, tt.wantAmbr)
			}
		})
	}
}

func TestApplySessionUsagePolicy(t *testing.T) {
	withThrottlingRules(t, testThrottlingRules)
	newDecision := func() (*models.Pcf_SMPolCtrl_SmPolicyDecision, *models.Pcf_SMPolCtrl_SessionRule) {
		sessRule := &models.Pcf_SMPolCtrl_SessionRule{
			SessRuleId:   "SessRuleId-4",
			AuthSessAmbr: &models.Ambr{Uplink: "1 Gbps", Downlink: "1 Gbps"},
		}
		return &models.Pcf_SMPolCtrl_SmPolicyDecision{
			SessRules: map[string]*models.Pcf_SMPolCtrl_SessionRule{"SessRuleId-4": sessRule},
		}, sessRule
	}

	t.Run("monitoring with the subscribed Session-AMBR", func(t *testing.T) {
		decision, sessRule := newDecision()
		usage := &sessionUsage{LimitID: "umc-limit-1", Limit: testLimit, Remaining: testLimit}
		if threshold := applySessionUsagePolicy(decision, sessRule, usage, "p"); threshold != testLimit/2 {
			t.Fatalf("threshold = %d, want %d", threshold, testLimit/2)
		}
		if um := decision.UmDecs["umc-limit-1"]; um == nil || um.VolumeThreshold != testLimit/2 {
			t.Errorf("umDecs = %+v", decision.UmDecs)
		}
		if sessRule.RefUmData != "umc-limit-1" || sessRule.AuthSessAmbr.Downlink != "1 Gbps" {
			t.Errorf("session rule = %+v", sessRule)
		}
		if len(decision.PolicyCtrlReqTriggers) != 1 ||
			decision.PolicyCtrlReqTriggers[0] != models.Pcf_SMPolCtrl_PolicyControlRequestTrigger_US_RE {
			t.Errorf("triggers = %v, want [US_RE]", decision.PolicyCtrlReqTriggers)
		}
	})

	t.Run("throttled, monitoring goes on", func(t *testing.T) {
		decision, sessRule := newDecision()
		usage := &sessionUsage{LimitID: "umc-limit-1", Limit: testLimit, Remaining: 1000}
		if threshold := applySessionUsagePolicy(decision, sessRule, usage, "p"); threshold != 1000 {
			t.Fatalf("threshold = %d, want 1000", threshold)
		}
		if sessRule.AuthSessAmbr.Downlink != "10 Mbps" || sessRule.AuthSessAmbr.Uplink != "10 Mbps" {
			t.Errorf("Session-AMBR = %+v, want 10 Mbps", sessRule.AuthSessAmbr)
		}
	})

	t.Run("exhausted: throttled, monitoring stopped", func(t *testing.T) {
		decision, sessRule := newDecision()
		decision.UmDecs = map[string]*models.Pcf_SMPolCtrl_UsageMonitoringData{
			"umc-limit-1": {UmId: "umc-limit-1", VolumeThreshold: 1000},
		}
		sessRule.RefUmData = "umc-limit-1"
		usage := &sessionUsage{LimitID: "umc-limit-1", Limit: testLimit, Remaining: 0}
		if threshold := applySessionUsagePolicy(decision, sessRule, usage, "p"); threshold != 0 {
			t.Fatalf("threshold = %d, want 0", threshold)
		}
		if _, ok := decision.UmDecs["umc-limit-1"]; ok || sessRule.RefUmData != "" {
			t.Errorf("usage monitoring not removed: umDecs %+v, refUmData %q", decision.UmDecs, sessRule.RefUmData)
		}
		if sessRule.AuthSessAmbr.Downlink != "1 Mbps" {
			t.Errorf("Session-AMBR = %+v, want 1 Mbps", sessRule.AuthSessAmbr)
		}
	})
}

func TestReprovidedUsageMonitoringDataInUpdate(t *testing.T) {
	decision := &models.Pcf_SMPolCtrl_SmPolicyDecision{
		UmDecs: map[string]*models.Pcf_SMPolCtrl_UsageMonitoringData{
			"umc-limit-1": {UmId: "umc-limit-1", VolumeThreshold: 1000},
		},
	}
	before, err := snapshotSmPolicyDecision(decision)
	if err != nil {
		t.Fatal(err)
	}

	// Same threshold provided again: without reprovideUsageMonitoringData, nothing would be sent.
	reprovideUsageMonitoringData(before, "umc-limit-1")
	updated, err := updatedSmPolicyDecision(before, decision)
	if err != nil {
		t.Fatal(err)
	}
	var got models.Pcf_SMPolCtrl_SmPolicyDecision
	if err = json.Unmarshal(updated, &got); err != nil {
		t.Fatal(err)
	}
	if um := got.UmDecs["umc-limit-1"]; um == nil || um.VolumeThreshold != 1000 {
		t.Errorf("update %s does not carry the usage monitoring data", updated)
	}
}
