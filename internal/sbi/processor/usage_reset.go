package processor

import (
	"time"

	"github.com/free5gc/openapi/models"
	pcf_context "github.com/free5gc/pcf/internal/context"
)

// TS 29.519 requires startDate when resetPeriod is present.
func monthlyResetPeriod(limit models.Udr_DR_UsageMonDataLimit) (time.Time, bool) {
	if limit.ResetPeriod == nil || limit.ResetPeriod.Period != models.Udr_DR_Periodicity_MONTHLY ||
		limit.StartDate == nil {
		return time.Time{}, false
	}
	return *limit.StartDate, true
}

func usageLimitActive(limit models.Udr_DR_UsageMonDataLimit, now time.Time) bool {
	now = now.UTC()
	if limit.StartDate != nil && now.Before(limit.StartDate.UTC()) {
		return false
	}
	if limit.EndDate != nil && !now.Before(limit.EndDate.UTC()) {
		return false
	}
	start, monthly := monthlyResetPeriod(limit)
	if monthly && limit.ResetPeriod.MaxNumPeriod > 0 {
		expires := addCalendarMonths(start, int(limit.ResetPeriod.MaxNumPeriod))
		if !now.Before(expires) {
			return false
		}
	}
	return true
}

// Clamp January 31 to February 28 or 29 without moving the March anchor.
func nextMonthlyReset(start, now time.Time) *time.Time {
	now = now.In(start.Location())
	period := max(1, 12*(now.Year()-start.Year())+int(now.Month()-start.Month()))
	candidate := addCalendarMonths(start, period)
	if !candidate.After(now) {
		candidate = addCalendarMonths(start, period+1)
	}
	return &candidate
}

func addCalendarMonths(anchor time.Time, periods int) time.Time {
	first := time.Date(anchor.Year(), anchor.Month(), 1, anchor.Hour(), anchor.Minute(), anchor.Second(), anchor.Nanosecond(), anchor.Location()).AddDate(0, periods, 0)
	day := anchor.Day()
	lastDay := time.Date(first.Year(), first.Month()+1, 0, 0, 0, 0, 0, first.Location()).Day()
	if day > lastDay {
		day = lastDay
	}
	return time.Date(first.Year(), first.Month(), day, anchor.Hour(), anchor.Minute(), anchor.Second(), anchor.Nanosecond(), first.Location())
}

func (p *Processor) prepareSessionUsage(smPolicy *pcf_context.UeSmPolicyData) (*sessionUsage, error) {
	smPolicy.PcfUe.SmPolicyUsageMu.Lock()
	defer smPolicy.PcfUe.SmPolicyUsageMu.Unlock()

	usage := findSessionUsage(smPolicy.SmPolicyData, smPolicy.PolicyContext.SliceInfo, smPolicy.PolicyContext.Dnn)
	if usage == nil || !usage.ResetNeeded {
		return usage, nil
	}
	if err := p.storeRemainingUsage(smPolicy, usage); err != nil {
		return nil, err
	}
	usage.ResetNeeded = false
	usage.ResetPending = false
	return usage, nil
}
