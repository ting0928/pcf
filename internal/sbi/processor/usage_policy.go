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
	rules := factory.PcfConfig.GetThrottlingRulesForSession(usage.Dnn, usage.SliceInfo)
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

func deductUsageReport(usage *sessionUsage, report models.Pcf_SMPolCtrl_AccuUsageReport) bool {
	if usage == nil || report.RefUmIds != usage.LimitID {
		return false
	}
	usage.Remaining = max(usage.Remaining-max(report.VolUsage, 0), 0)
	return true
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
) error {
	smPolicy.PcfUe.SmPolicyUsageMu.Lock()
	defer smPolicy.PcfUe.SmPolicyUsageMu.Unlock()

	decision, policyContext := smPolicy.PolicyDecision, smPolicy.PolicyContext
	sessRule := decision.SessRules[sessionRuleID(policyContext.PduSessionId)]
	usage := findSessionUsage(smPolicy.SmPolicyData, policyContext.SliceInfo, policyContext.Dnn)
	settled := usage
	if usage != nil && usage.ResetPending {
		logger.SmPolicyLog.Infof("UMC: SM policy [%s]: ignoring usage from before monthly reset boundary", smPolicyID)
		return nil
	}
	if usage != nil {
		copy := *usage
		settled = &copy
	}
	matched := false
	for _, report := range reports {
		if sessRule == nil || !deductUsageReport(settled, report) {
			logger.SmPolicyLog.Warnf("UMC: SM policy [%s]: usage report of unknown usage monitoring data [%s]",
				smPolicyID, report.RefUmIds)
			continue
		}
		matched = true
		logger.SmPolicyLog.Infof("UMC: SM policy [%s]: %d bytes used, %d of %d bytes of [%s] remaining",
			smPolicyID, report.VolUsage, settled.Remaining, settled.Limit, settled.LimitID)
	}
	if !matched {
		return nil
	}
	if err := p.storeRemainingUsage(smPolicy, settled); err != nil {
		return err
	}
	if threshold := applySessionUsagePolicy(decision, sessRule, settled, smPolicyID); threshold > 0 {
		logger.SmPolicyLog.Infof("UMC: SM policy [%s]: next volume threshold of [%s] %d bytes",
			smPolicyID, settled.LimitID, threshold)
		reprovideUsageMonitoringData(before, settled.LimitID)
	}
	return nil
}

func usageAfterReports(
	smPolicy *pcf_context.UeSmPolicyData, reports []models.Pcf_SMPolCtrl_AccuUsageReport,
) *sessionUsage {
	if len(reports) == 0 {
		return nil
	}
	policyContext := smPolicy.PolicyContext
	usage := findSessionUsage(smPolicy.SmPolicyData, policyContext.SliceInfo, policyContext.Dnn)
	if usage == nil || usage.ResetPending {
		return nil
	}
	settled := *usage
	for _, report := range reports {
		deductUsageReport(&settled, report)
	}
	if settled.Remaining == usage.Remaining {
		return nil
	}
	return &settled
}

// settleUsageAtDeletion deducts the final reports without changing the QoS policy. It computes an
// absolute remaining value before the UDR PATCH, so retrying an ambiguous PATCH sends the same
// value instead of subtracting the report twice.
func (p *Processor) settleUsageAtDeletion(
	smPolicy *pcf_context.UeSmPolicyData, reports []models.Pcf_SMPolCtrl_AccuUsageReport,
) error {
	smPolicy.PcfUe.SmPolicyUsageMu.Lock()
	defer smPolicy.PcfUe.SmPolicyUsageMu.Unlock()

	usage := usageAfterReports(smPolicy, reports)
	if usage == nil {
		return nil
	}
	if err := p.persistRemainingUsage(smPolicy, usage); err != nil {
		return err
	}
	p.commitRemainingUsage(smPolicy, usage)
	logger.SmPolicyLog.Infof("UMC: final usage settlement stored in the UDR: %d bytes of [%s] remaining",
		usage.Remaining, usage.LimitID)
	return nil
}

func remainingUsageData(usage *sessionUsage) models.Udr_DR_UsageMonData {
	return models.Udr_DR_UsageMonData{
		LimitId:      usage.LimitID,
		Scopes:       usage.Scopes,
		UmLevel:      usage.UmLevel,
		AllowedUsage: &models.Nef_UsageThreshold{TotalVolume: usage.Remaining},
		ResetTime:    usage.ResetTime,
		ResetIds:     usage.ResetIds,
	}
}

func (p *Processor) persistRemainingUsage(
	smPolicy *pcf_context.UeSmPolicyData, usage *sessionUsage,
) error {
	umData := remainingUsageData(usage)
	ue := smPolicy.PcfUe
	pd, err := p.Consumer().UpdateSessionManagementPolicyData(p.getUdrUri(ue), ue.Supi,
		models.Udr_DR_SmPolicyDataPatch{UmData: map[string]models.Udr_DR_UsageMonData{
			usage.LimitID: umData,
		}})
	if err != nil {
		return err
	}
	if pd != nil {
		return fmt.Errorf("UDR rejected remaining usage: %s", pd.Detail)
	}
	return nil
}

func (p *Processor) commitRemainingUsage(
	smPolicy *pcf_context.UeSmPolicyData, usage *sessionUsage,
) {
	if smPolicy.SmPolicyData.UmData == nil {
		smPolicy.SmPolicyData.UmData = make(map[string]models.Udr_DR_UsageMonData)
	}
	smPolicy.SmPolicyData.UmData[usage.LimitID] = remainingUsageData(usage)
}

// storeRemainingUsage persists before changing the in-memory value. This keeps a failed
// persistence attempt retryable with the same absolute target.
func (p *Processor) storeRemainingUsage(smPolicy *pcf_context.UeSmPolicyData, usage *sessionUsage) error {
	if err := p.persistRemainingUsage(smPolicy, usage); err != nil {
		logger.SmPolicyLog.Errorf("UMC: store remaining usage of [%s] in the UDR: %v", usage.LimitID, err)
		return err
	}
	p.commitRemainingUsage(smPolicy, usage)
	logger.SmPolicyLog.Infof("UMC: remaining usage of [%s] stored in the UDR: %d bytes",
		usage.LimitID, usage.Remaining)
	return nil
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
