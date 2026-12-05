package factory

import (
	"fmt"
	"regexp"
)

// UsageMonitoring configures the policy the PCF applies with usage monitoring control (TS 29.512
// clause 4.2.6.5.3), which 3GPP leaves to the operator: the Session-AMBR enforced as the remaining
// allowed usage of a subscriber's usage limit (TS 29.519 "umDataLimits") decreases.
type UsageMonitoring struct {
	// ThrottlingRules apply each a Session-AMBR once the remaining allowed usage is down to a
	// percentage of the usage limit. The rule with the lowest percentage reached applies.
	ThrottlingRules []ThrottlingRule `yaml:"throttlingRules,omitempty" valid:"-"`
}

// ThrottlingRule is the Session-AMBR enforced once the remaining allowed usage is down to
// RemainingPercent of the usage limit (0: the allowed usage is exhausted).
type ThrottlingRule struct {
	RemainingPercent int64       `yaml:"remainingPercent" valid:"-"`
	SessionAmbr      SessionAmbr `yaml:"sessionAmbr" valid:"-"`
}

// SessionAmbr is a Session-AMBR, each bit rate in the BitRate format of TS 29.571, e.g. "1 Mbps".
type SessionAmbr struct {
	Uplink   string `yaml:"uplink" valid:"-"`
	Downlink string `yaml:"downlink" valid:"-"`
}

// bitRatePattern is the pattern of the BitRate data type (TS 29.571 table 5.5.2-1).
var bitRatePattern = regexp.MustCompile(`^\d+(\.\d+)? (bps|Kbps|Mbps|Gbps|Tbps)$`)

func (u *UsageMonitoring) validate() error {
	seen := make(map[int64]bool)
	for i, rule := range u.ThrottlingRules {
		if rule.RemainingPercent < 0 || rule.RemainingPercent > 100 {
			return fmt.Errorf("usageMonitoring.throttlingRules[%d]: remainingPercent %d not in 0..100",
				i, rule.RemainingPercent)
		}
		if seen[rule.RemainingPercent] {
			return fmt.Errorf("usageMonitoring.throttlingRules[%d]: remainingPercent %d repeated",
				i, rule.RemainingPercent)
		}
		seen[rule.RemainingPercent] = true
		for name, bitRate := range map[string]string{
			"uplink": rule.SessionAmbr.Uplink, "downlink": rule.SessionAmbr.Downlink,
		} {
			if !bitRatePattern.MatchString(bitRate) {
				return fmt.Errorf("usageMonitoring.throttlingRules[%d]: sessionAmbr.%s %q is not a bit rate "+
					"such as \"1 Mbps\"", i, name, bitRate)
			}
		}
	}
	return nil
}

// GetThrottlingRules returns the throttling rules of usage monitoring, none if not configured.
func (c *Config) GetThrottlingRules() []ThrottlingRule {
	if c == nil {
		return nil
	}
	c.RLock()
	defer c.RUnlock()
	if c.Configuration == nil || c.Configuration.UsageMonitoring == nil {
		return nil
	}
	return c.Configuration.UsageMonitoring.ThrottlingRules
}
