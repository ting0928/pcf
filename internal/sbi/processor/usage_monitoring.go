package processor

import (
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/free5gc/openapi/models"
	"github.com/free5gc/pcf/internal/util"
)

// umcFeatureNumber is the number of the "UMC" feature of Npcf_SMPolicyControl (TS 29.512 clause 5.8).
const umcFeatureNumber = 5

// sessionUsage is the usage limit applying to a PDU session and its remaining allowed usage.
type sessionUsage struct {
	LimitID   string
	UmLevel   models.Udr_DR_UsageMonLevel
	Scopes    map[string]models.Udr_DR_UsageMonDataScope
	Dnn       string
	SliceInfo *models.Snssai
	Limit     int64 // total volume of the usage limit, in bytes
	Remaining int64 // remaining allowed total volume, in bytes

	ResetTime *time.Time
	ResetIds  []string

	// ResetNeeded means the newly computed ResetTime and remaining usage must be
	// persisted before this usage can be used for a new policy.
	ResetNeeded bool
	// ResetPending means a report belongs to a policy snapshot from a period that
	// has ended. It must not debit the newly started period.
	ResetPending bool
}

// findSessionUsage returns the PDU session level usage limit applying to the S-NSSAI and DNN of a
// PDU session, with its remaining allowed usage, or nil if none applies.
//
// The limit comes from the subscriber's SM policy data in the UDR (TS 29.519): "umDataLimits"
// holds the usage limits, keyed by limit ID, and "umData" holds the remaining allowed usage of
// each limit. The limit ID is reused as the usage monitoring ID (umId), so that a later usage
// report can be mapped back to the UDR record. Only total volume limits are supported.
func findSessionUsage(
	smData *models.Udr_DR_SmPolicyData,
	sliceInfo *models.Snssai,
	dnn string,
) *sessionUsage {
	return findSessionUsageAt(smData, sliceInfo, dnn, time.Now())
}

func findSessionUsageAt(
	smData *models.Udr_DR_SmPolicyData,
	sliceInfo *models.Snssai,
	dnn string,
	now time.Time,
) *sessionUsage {
	if smData == nil || len(smData.UmDataLimits) == 0 {
		return nil
	}

	// Iterate in key order so that the selected limit is deterministic.
	for _, key := range slices.Sorted(maps.Keys(smData.UmDataLimits)) {
		limit := smData.UmDataLimits[key]
		if limit.UmLevel != "" && limit.UmLevel != models.Udr_DR_UsageMonLevel_SESSION_LEVEL {
			continue
		}
		if !usageMonScopeMatches(limit.Scopes, sliceInfo, dnn) {
			continue
		}
		if limit.UsageLimit == nil || limit.UsageLimit.TotalVolume <= 0 {
			// gtp5g on this branch has no duration measurement implementation.
			// A duration-only limit must not be advertised as monitored.
			continue
		}
		if _, monthly := monthlyResetPeriod(limit); monthly && !usageLimitActive(limit, now) {
			continue
		}

		limitID := limit.LimitId
		if limitID == "" {
			limitID = key
		}
		usage := &sessionUsage{
			LimitID:   limitID,
			UmLevel:   limit.UmLevel,
			Scopes:    limit.Scopes,
			Dnn:       dnn,
			SliceInfo: sliceInfo,
			Limit:     limit.UsageLimit.TotalVolume,
			Remaining: limit.UsageLimit.TotalVolume,
		}

		remain, hasRemain := smData.UmData[limitID]
		if hasRemain {
			usage.ResetIds = append([]string(nil), remain.ResetIds...)
			if remain.ResetTime != nil {
				resetTime := remain.ResetTime.UTC()
				usage.ResetTime = &resetTime
			}
		}

		if resetPeriod, ok := monthlyResetPeriod(limit); ok {
			nextReset := nextMonthlyReset(resetPeriod, now)
			switch {
			case usage.ResetTime != nil && usage.ResetTime.After(now):
				if hasRemain && remain.AllowedUsage != nil {
					usage.Remaining = max(remain.AllowedUsage.TotalVolume, 0)
				}
			case hasRemain && remain.AllowedUsage != nil:
				// ResetTime is absent or in the past. The old policy snapshot
				// cannot debit the new period.
				usage.ResetPending = true
				usage.Remaining = usage.Limit
				usage.ResetTime = nextReset
				usage.ResetNeeded = true
			default:
				// The first access has no prior usage to reset. Persist the
				// computed future reset time so reconnects observe one schedule.
				if hasRemain && usage.ResetTime != nil {
					usage.ResetPending = true
				}
				usage.ResetTime = nextReset
				usage.ResetNeeded = true
			}
		} else if hasRemain && remain.AllowedUsage != nil {
			// Preserve the existing volume-only behavior when no reset period
			// is configured.
			usage.Remaining = max(remain.AllowedUsage.TotalVolume, 0)
		}
		return usage
	}
	return nil
}

// usageMonScopeMatches reports whether a usage monitoring data limit applies to the PDU session's
// S-NSSAI and DNN. A limit without scopes applies to every S-NSSAI and DNN.
func usageMonScopeMatches(
	scopes map[string]models.Udr_DR_UsageMonDataScope,
	sliceInfo *models.Snssai,
	dnn string,
) bool {
	if len(scopes) == 0 {
		return true
	}
	for key, scope := range scopes {
		if !usageMonSnssaiMatches(key, scope.Snssai, sliceInfo) {
			continue
		}
		if len(scope.Dnn) == 0 {
			return true
		}
		for _, scopeDnn := range scope.Dnn {
			if strings.EqualFold(scopeDnn, dnn) {
				return true
			}
		}
	}
	return false
}

func usageMonSnssaiMatches(key string, scopeSnssai, sliceInfo *models.Snssai) bool {
	if sliceInfo == nil {
		return false
	}
	if scopeSnssai != nil {
		return scopeSnssai.Sst == sliceInfo.Sst && strings.EqualFold(scopeSnssai.Sd, sliceInfo.Sd)
	}
	// The map key is the S-NSSAI in the same encoding as the SM policy S-NSSAI data.
	return strings.EqualFold(key, util.SnssaiModelsToHex(*sliceInfo))
}
