package factory

import (
	"testing"

	"github.com/free5gc/openapi/models"
)

func TestUsageMonitoringValidateRejectsAmbiguousProfiles(t *testing.T) {
	monitoring := &UsageMonitoring{ThrottlingProfiles: []ThrottlingProfile{
		{Dnn: "internet", Snssai: &models.Snssai{Sst: 1, Sd: "010203"}},
		{Dnn: "INTERNET", Snssai: &models.Snssai{Sst: 1, Sd: "010203"}},
	}}
	if err := monitoring.validate(); err == nil {
		t.Fatal("expected repeated profile scope to be rejected")
	}
}

func TestUsageMonitoringValidateRejectsProfileWithoutScope(t *testing.T) {
	if err := (&UsageMonitoring{ThrottlingProfiles: []ThrottlingProfile{{}}}).validate(); err == nil {
		t.Fatal("expected profile without DNN or S-NSSAI to be rejected")
	}
}
