package processor

import (
	"maps"
	"slices"
	"strings"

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
	Limit     int64 // total volume of the usage limit, in bytes
	Remaining int64 // remaining allowed total volume, in bytes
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
			continue
		}

		limitID := limit.LimitId
		if limitID == "" {
			limitID = key
		}
		usage := &sessionUsage{
			LimitID: limitID, UmLevel: limit.UmLevel, Scopes: limit.Scopes,
			Limit: limit.UsageLimit.TotalVolume, Remaining: limit.UsageLimit.TotalVolume,
		}
		// Remaining allowed usage takes precedence over the configured limit.
		if remain, ok := smData.UmData[limitID]; ok && remain.AllowedUsage != nil {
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
