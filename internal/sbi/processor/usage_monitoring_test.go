package processor

import (
	"testing"

	"github.com/free5gc/openapi/models"
)

func TestBuildSessionUsageMonitoring(t *testing.T) {
	slice := &models.Snssai{Sst: 1, Sd: "010203"}
	limits := map[string]models.Udr_DR_UsageMonDataLimit{
		"umc-limit-1": {
			LimitId: "umc-limit-1",
			UmLevel: models.Udr_DR_UsageMonLevel_SESSION_LEVEL,
			Scopes: map[string]models.Udr_DR_UsageMonDataScope{
				"01010203": {Snssai: &models.Snssai{Sst: 1, Sd: "010203"}, Dnn: []string{"internet"}},
			},
			UsageLimit: &models.Nef_UsageThreshold{TotalVolume: 52428800},
		},
	}

	tests := []struct {
		name       string
		smData     *models.Udr_DR_SmPolicyData
		slice      *models.Snssai
		dnn        string
		wantNil    bool
		wantVolume int64
	}{
		{
			name:       "limit applies, no remaining usage yet",
			smData:     &models.Udr_DR_SmPolicyData{UmDataLimits: limits},
			slice:      slice,
			dnn:        "internet",
			wantVolume: 52428800,
		},
		{
			name: "remaining usage takes precedence",
			smData: &models.Udr_DR_SmPolicyData{
				UmDataLimits: limits,
				UmData: map[string]models.Udr_DR_UsageMonData{
					"umc-limit-1": {
						LimitId:      "umc-limit-1",
						AllowedUsage: &models.Nef_UsageThreshold{TotalVolume: 1000},
					},
				},
			},
			slice:      slice,
			dnn:        "internet",
			wantVolume: 1000,
		},
		{
			name:    "other DNN",
			smData:  &models.Udr_DR_SmPolicyData{UmDataLimits: limits},
			slice:   slice,
			dnn:     "ims",
			wantNil: true,
		},
		{
			name:    "other S-NSSAI",
			smData:  &models.Udr_DR_SmPolicyData{UmDataLimits: limits},
			slice:   &models.Snssai{Sst: 1, Sd: "112233"},
			dnn:     "internet",
			wantNil: true,
		},
		{
			name:    "no limits",
			smData:  &models.Udr_DR_SmPolicyData{},
			slice:   slice,
			dnn:     "internet",
			wantNil: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := buildSessionUsageMonitoring(tt.smData, tt.slice, tt.dnn)
			if tt.wantNil {
				if got != nil {
					t.Fatalf("expected no usage monitoring, got %+v", got)
				}
				return
			}
			if got == nil {
				t.Fatal("expected usage monitoring, got nil")
			}
			if got.UmId != "umc-limit-1" {
				t.Errorf("UmId = %q, want umc-limit-1", got.UmId)
			}
			if got.VolumeThreshold != tt.wantVolume {
				t.Errorf("VolumeThreshold = %d, want %d", got.VolumeThreshold, tt.wantVolume)
			}
		})
	}
}
