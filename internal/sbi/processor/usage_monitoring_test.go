package processor

import (
	"testing"
	"time"

	"github.com/free5gc/openapi/models"
)

func TestFindSessionUsage(t *testing.T) {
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
		name          string
		smData        *models.Udr_DR_SmPolicyData
		slice         *models.Snssai
		dnn           string
		wantNil       bool
		wantRemaining int64
	}{
		{
			name:          "limit applies, no remaining usage yet",
			smData:        &models.Udr_DR_SmPolicyData{UmDataLimits: limits},
			slice:         slice,
			dnn:           "internet",
			wantRemaining: 52428800,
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
			slice:         slice,
			dnn:           "internet",
			wantRemaining: 1000,
		},
		{
			name: "exhausted remaining usage",
			smData: &models.Udr_DR_SmPolicyData{
				UmDataLimits: limits,
				UmData: map[string]models.Udr_DR_UsageMonData{
					"umc-limit-1": {LimitId: "umc-limit-1", AllowedUsage: &models.Nef_UsageThreshold{}},
				},
			},
			slice:         slice,
			dnn:           "internet",
			wantRemaining: 0,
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
			got := findSessionUsage(tt.smData, tt.slice, tt.dnn)
			if tt.wantNil {
				if got != nil {
					t.Fatalf("expected no usage limit, got %+v", got)
				}
				return
			}
			if got == nil {
				t.Fatal("expected a usage limit, got nil")
			}
			if got.Dnn != tt.dnn || got.SliceInfo != tt.slice {
				t.Errorf("scope = DNN %q, S-NSSAI %+v; want DNN %q, S-NSSAI %+v",
					got.Dnn, got.SliceInfo, tt.dnn, tt.slice)
			}
			if got.LimitID != "umc-limit-1" {
				t.Errorf("LimitID = %q, want umc-limit-1", got.LimitID)
			}
			if got.Limit != 52428800 {
				t.Errorf("Limit = %d, want 52428800", got.Limit)
			}
			if got.Remaining != tt.wantRemaining {
				t.Errorf("Remaining = %d, want %d", got.Remaining, tt.wantRemaining)
			}
		})
	}
}
func TestMonthlyUsageResetBoundaries(t *testing.T) {
	slice := &models.Snssai{Sst: 1, Sd: "010203"}
	start := time.Date(2026, time.January, 31, 12, 0, 0, 0, time.UTC)
	period := &models.Udr_DR_TimePeriod{Period: models.Udr_DR_Periodicity_MONTHLY}
	limit := models.Udr_DR_UsageMonDataLimit{
		LimitId:     "monthly",
		UmLevel:     models.Udr_DR_UsageMonLevel_SESSION_LEVEL,
		StartDate:   &start,
		ResetPeriod: period,
		UsageLimit:  &models.Nef_UsageThreshold{TotalVolume: 5000},
	}

	t.Run("no rollover before boundary", func(t *testing.T) {
		reset := time.Date(2027, time.January, 31, 12, 0, 0, 0, time.UTC)
		smData := &models.Udr_DR_SmPolicyData{
			UmDataLimits: map[string]models.Udr_DR_UsageMonDataLimit{"monthly": limit},
			UmData: map[string]models.Udr_DR_UsageMonData{
				"monthly": {
					LimitId:      "monthly",
					AllowedUsage: &models.Nef_UsageThreshold{TotalVolume: 1000},
					ResetTime:    &reset,
				},
			},
		}
		got := findSessionUsageAt(smData, slice, "internet",
			time.Date(2027, time.January, 30, 12, 0, 0, 0, time.UTC))
		if got == nil || got.Remaining != 1000 || got.ResetPending {
			t.Fatalf("unexpected pre-boundary usage: %+v", got)
		}
	})

	t.Run("rollover at boundary", func(t *testing.T) {
		reset := time.Date(2027, time.January, 31, 12, 0, 0, 0, time.UTC)
		smData := &models.Udr_DR_SmPolicyData{
			UmDataLimits: map[string]models.Udr_DR_UsageMonDataLimit{"monthly": limit},
			UmData: map[string]models.Udr_DR_UsageMonData{
				"monthly": {
					LimitId:      "monthly",
					AllowedUsage: &models.Nef_UsageThreshold{TotalVolume: 1000},
					ResetTime:    &reset,
				},
			},
		}
		got := findSessionUsageAt(smData, slice, "internet", reset)
		if got == nil || got.Remaining != 5000 || !got.ResetPending || !got.ResetNeeded {
			t.Fatalf("unexpected boundary usage: %+v", got)
		}
		wantNext := time.Date(2027, time.February, 28, 12, 0, 0, 0, time.UTC)
		if got.ResetTime == nil || !got.ResetTime.Equal(wantNext) {
			t.Fatalf("ResetTime = %v, want %v", got.ResetTime, wantNext)
		}
	})

	t.Run("first access persists future boundary", func(t *testing.T) {
		smData := &models.Udr_DR_SmPolicyData{
			UmDataLimits: map[string]models.Udr_DR_UsageMonDataLimit{"monthly": limit},
		}
		got := findSessionUsageAt(smData, slice, "internet",
			time.Date(2026, time.February, 1, 0, 0, 0, 0, time.UTC))
		if got == nil || got.Remaining != 5000 || !got.ResetNeeded || got.ResetPending {
			t.Fatalf("unexpected first-access usage: %+v", got)
		}
		wantNext := time.Date(2026, time.February, 28, 12, 0, 0, 0, time.UTC)
		if got.ResetTime == nil || !got.ResetTime.Equal(wantNext) {
			t.Fatalf("ResetTime = %v, want %v", got.ResetTime, wantNext)
		}
	})
	t.Run("first access after a missed boundary", func(t *testing.T) {
		smData := &models.Udr_DR_SmPolicyData{
			UmDataLimits: map[string]models.Udr_DR_UsageMonDataLimit{"monthly": limit},
		}
		got := findSessionUsageAt(smData, slice, "internet",
			time.Date(2026, time.March, 1, 0, 0, 0, 0, time.UTC))
		if got == nil || got.Remaining != 5000 || !got.ResetNeeded || got.ResetPending {
			t.Fatalf("unexpected post-boundary first-access usage: %+v", got)
		}
		wantNext := time.Date(2026, time.March, 31, 12, 0, 0, 0, time.UTC)
		if got.ResetTime == nil || !got.ResetTime.Equal(wantNext) {
			t.Fatalf("ResetTime = %v, want %v", got.ResetTime, wantNext)
		}
	})

}
