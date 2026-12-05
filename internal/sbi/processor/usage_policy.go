package processor

import (
	"encoding/json"
	"fmt"
	"slices"

	"github.com/free5gc/openapi/models"
	pcf_context "github.com/free5gc/pcf/internal/context"
	"github.com/free5gc/pcf/internal/logger"
	"github.com/free5gc/pcf/pkg/factory"
)

// Usage monitoring policy of the PCF (TS 29.512 clauses 4.2.4.10 and 4.2.6.5.3).
//
// The usage limit of a PDU session is monitored in steps: the volume threshold provided to the SMF
// is the usage left until the remaining allowed usage reaches the next throttling rule of the
// configuration (or is exhausted). On each accumulated usage report, the PCF deducts the reported
// usage from the remaining allowed usage, stores it in the UDR (TS 29.519 "umData"), enforces the
// Session-AMBR of the throttling rule reached, if any, and provides the next threshold, or stops
// the monitoring once the allowed usage is exhausted.

// usageBoundaries returns the remaining allowed usage at which the throttling rules apply.
func usageBoundaries(limit int64, rules []factory.ThrottlingRule) []int64 {
	boundaries := make([]int64, 0, len(rules))
	for _, rule := range rules {
		boundaries = append(boundaries, limit*rule.RemainingPercent/100)
	}
	return boundaries
}

// nextUsageThreshold returns the volume threshold to provide to the SMF: the usage left until the
// remaining allowed usage reaches the next throttling rule, or is exhausted. It is 0 once the
// allowed usage is exhausted: there is nothing left to monitor.
func nextUsageThreshold(usage *sessionUsage, rules []factory.ThrottlingRule) int64 {
	next := int64(0)
	for _, boundary := range usageBoundaries(usage.Limit, rules) {
		if boundary < usage.Remaining && boundary > next {
			next = boundary
		}
	}
	return usage.Remaining - next
}

// throttledSessionAmbr returns the Session-AMBR of the throttling rule reached by the remaining
// allowed usage with the lowest percentage, or nil if none is reached.
func throttledSessionAmbr(usage *sessionUsage, rules []factory.ThrottlingRule) *models.Ambr {
	var reached *factory.ThrottlingRule
	for i, rule := range rules {
		if usage.Remaining <= usage.Limit*rule.RemainingPercent/100 &&
			(reached == nil || rule.RemainingPercent < reached.RemainingPercent) {
			reached = &rules[i]
		}
	}
	if reached == nil {
		return nil
	}
	return &models.Ambr{Uplink: reached.SessionAmbr.Uplink, Downlink: reached.SessionAmbr.Downlink}
}

// applySessionUsagePolicy enforces the usage monitoring policy of usage in decision: the
// Session-AMBR of the throttling rule reached, if any, in the session rule, and the next threshold
// in "umDecs", referred to by the session rule. Once the allowed usage is exhausted, the usage
// monitoring data is removed. It returns the threshold provided, 0 if none.
func applySessionUsagePolicy(
	decision *models.Pcf_SMPolCtrl_SmPolicyDecision, sessRule *models.Pcf_SMPolCtrl_SessionRule,
	usage *sessionUsage, smPolicyID string,
) int64 {
	rules := factory.PcfConfig.GetThrottlingRules()
	if ambr := throttledSessionAmbr(usage, rules); ambr != nil &&
		(sessRule.AuthSessAmbr == nil || *sessRule.AuthSessAmbr != *ambr) {
		sessRule.AuthSessAmbr = ambr
		logger.SmPolicyLog.Infof("UMC: SM policy [%s] throttled: %d of %d bytes of [%s] remaining, "+
			"Session-AMBR UL %s DL %s", smPolicyID, usage.Remaining, usage.Limit, usage.LimitID,
			ambr.Uplink, ambr.Downlink)
	}

	threshold := nextUsageThreshold(usage, rules)
	if threshold <= 0 {
		delete(decision.UmDecs, usage.LimitID)
		sessRule.RefUmData = ""
		logger.SmPolicyLog.Infof("UMC: SM policy [%s]: allowed usage of [%s] exhausted, usage monitoring stopped",
			smPolicyID, usage.LimitID)
		return 0
	}
	if decision.UmDecs == nil {
		decision.UmDecs = make(map[string]*models.Pcf_SMPolCtrl_UsageMonitoringData)
	}
	decision.UmDecs[usage.LimitID] = &models.Pcf_SMPolCtrl_UsageMonitoringData{
		UmId:            usage.LimitID,
		VolumeThreshold: threshold,
	}
	sessRule.RefUmData = usage.LimitID
	usRe := models.Pcf_SMPolCtrl_PolicyControlRequestTrigger_US_RE
	if !slices.Contains(decision.PolicyCtrlReqTriggers, usRe) {
		decision.PolicyCtrlReqTriggers = append(decision.PolicyCtrlReqTriggers, usRe)
	}
	return threshold
}

// handleAccumulatedUsage handles the accumulated usage reported by the SMF for the usage
// monitoring of an SM policy (TS 29.512 clause 4.2.4.10): the reported usage is deducted from the
// remaining allowed usage, which is stored in the UDR, and the usage monitoring policy is enforced
// again. The usage monitoring data provided again to continue the monitoring is removed from
// before, the decision before the request, so that the response carries it even if its threshold
// did not change.
func (p *Processor) handleAccumulatedUsage(
	smPolicy *pcf_context.UeSmPolicyData, smPolicyID string,
	reports []models.Pcf_SMPolCtrl_AccuUsageReport, before smPolicyDecisionSnapshot,
) {
	decision, policyContext := smPolicy.PolicyDecision, smPolicy.PolicyContext
	sessRule := decision.SessRules[sessionRuleID(policyContext.PduSessionId)]
	usage := findSessionUsage(smPolicy.SmPolicyData, policyContext.SliceInfo, policyContext.Dnn)
	for _, report := range reports {
		if usage == nil || sessRule == nil || report.RefUmIds != usage.LimitID {
			logger.SmPolicyLog.Warnf("UMC: SM policy [%s]: usage report of unknown usage monitoring data [%s]",
				smPolicyID, report.RefUmIds)
			continue
		}
		usage.Remaining = max(usage.Remaining-max(report.VolUsage, 0), 0)
		logger.SmPolicyLog.Infof("UMC: SM policy [%s]: %d bytes used, %d of %d bytes of [%s] remaining",
			smPolicyID, report.VolUsage, usage.Remaining, usage.Limit, usage.LimitID)
		p.storeRemainingUsage(smPolicy, usage)

		if threshold := applySessionUsagePolicy(decision, sessRule, usage, smPolicyID); threshold > 0 {
			logger.SmPolicyLog.Infof("UMC: SM policy [%s]: next volume threshold of [%s] %d bytes",
				smPolicyID, usage.LimitID, threshold)
			reprovideUsageMonitoringData(before, usage.LimitID)
		}
	}
}

// storeRemainingUsage stores the remaining allowed usage in the SM policy data of the PCF and in
// the UDR (TS 29.519 clause 5.2.5.3.2, "umData" keyed by limit ID), so that it applies to the
// later PDU sessions of the subscriber.
func (p *Processor) storeRemainingUsage(smPolicy *pcf_context.UeSmPolicyData, usage *sessionUsage) {
	umData := models.Udr_DR_UsageMonData{
		LimitId:      usage.LimitID,
		Scopes:       usage.Scopes,
		UmLevel:      usage.UmLevel,
		AllowedUsage: &models.Nef_UsageThreshold{TotalVolume: usage.Remaining},
	}
	if smPolicy.SmPolicyData.UmData == nil {
		smPolicy.SmPolicyData.UmData = make(map[string]models.Udr_DR_UsageMonData)
	}
	smPolicy.SmPolicyData.UmData[usage.LimitID] = umData

	ue := smPolicy.PcfUe
	udrUri := p.getUdrUri(ue)
	pd, err := p.Consumer().UpdateSessionManagementPolicyData(udrUri, ue.Supi,
		models.Udr_DR_SmPolicyDataPatch{UmData: map[string]models.Udr_DR_UsageMonData{usage.LimitID: umData}})
	switch {
	case err != nil:
		logger.SmPolicyLog.Errorf("UMC: store remaining usage of [%s] in the UDR: %v", usage.LimitID, err)
	case pd != nil:
		logger.SmPolicyLog.Errorf("UMC: store remaining usage of [%s] in the UDR: %s", usage.LimitID, pd.Detail)
	default:
		logger.SmPolicyLog.Infof("UMC: remaining usage of [%s] stored in the UDR: %d bytes",
			usage.LimitID, usage.Remaining)
	}
}

// reprovideUsageMonitoringData removes the usage monitoring data umID from before, so that the
// response to the update carries it even if it did not change: the PCF provides the thresholds
// again to continue the monitoring (TS 29.512 clause 4.2.4.10).
func reprovideUsageMonitoringData(before smPolicyDecisionSnapshot, umID string) {
	encoded, ok := before["umDecs"]
	if !ok {
		return
	}
	var entries map[string]json.RawMessage
	if err := json.Unmarshal(encoded, &entries); err != nil {
		return
	}
	delete(entries, umID)
	if reencoded, err := json.Marshal(entries); err == nil {
		before["umDecs"] = reencoded
	}
}

// sessionRuleID is the ID of the session rule of the PDU session pduSessionID, as created with the
// SM policy.
func sessionRuleID(pduSessionID int32) string {
	return fmt.Sprintf("SessRuleId-%d", pduSessionID)
}
