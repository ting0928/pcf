package factory

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/free5gc/openapi/models"
)

// UsageMonitoring configures the policy the PCF applies with usage monitoring control (TS 29.512
// clause 4.2.6.5.3), which 3GPP leaves to the operator: the Session-AMBR enforced as the remaining
// allowed usage of a subscriber's usage limit (TS 29.519 "umDataLimits") decreases.
type UsageMonitoring struct {
	// ThrottlingRules apply each a Session-AMBR once the remaining allowed usage is down to a
	// percentage of the usage limit. The rule with the lowest percentage reached applies.
	ThrottlingRules []ThrottlingRule `yaml:"throttlingRules,omitempty" valid:"-"`
	// ThrottlingProfiles are checked in order. The first profile whose DNN and S-NSSAI match
	// selects its complete throttling rule list.
	ThrottlingProfiles []ThrottlingProfile `yaml:"throttlingProfiles,omitempty" valid:"-"`
}

// ThrottlingProfile applies a complete throttling rule list to a DNN, an S-NSSAI, or both.
// Profiles with the same scope are invalid. Overlapping scopes use declaration order.
type ThrottlingProfile struct {
	Dnn             string           `yaml:"dnn,omitempty" valid:"-"`
	Snssai          *models.Snssai   `yaml:"snssai,omitempty" valid:"-"`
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

var sdPattern = regexp.MustCompile(`^[0-9A-Fa-f]{6}$`)

func (u *UsageMonitoring) validate() error {
	if err := validateThrottlingRules("usageMonitoring.throttlingRules", u.ThrottlingRules); err != nil {
		return err
	}

	seenScopes := make(map[string]struct{}, len(u.ThrottlingProfiles))
	for i, profile := range u.ThrottlingProfiles {
		if profile.Dnn == "" && profile.Snssai == nil {
			return fmt.Errorf("usageMonitoring.throttlingProfiles[%d]: dnn or snssai is required", i)
		}
		if snssai := profile.Snssai; snssai != nil {
			if snssai.Sst < 0 || snssai.Sst > 255 {
				return fmt.Errorf("usageMonitoring.throttlingProfiles[%d].snssai.sst %d not in 0..255",
					i, snssai.Sst)
			}
			if snssai.Sd != "" && !sdPattern.MatchString(snssai.Sd) {
				return fmt.Errorf("usageMonitoring.throttlingProfiles[%d].snssai.sd %q is not a 3-byte hex string",
					i, snssai.Sd)
			}
		}
		scopeKey := profile.scopeKey()
		if _, ok := seenScopes[scopeKey]; ok {
			return fmt.Errorf("usageMonitoring.throttlingProfiles[%d]: scope is repeated", i)
		}
		seenScopes[scopeKey] = struct{}{}
		if err := validateThrottlingRules(
			fmt.Sprintf("usageMonitoring.throttlingProfiles[%d].throttlingRules", i),
			profile.ThrottlingRules,
		); err != nil {
			return err
		}
	}
	return nil
}

func validateThrottlingRules(path string, rules []ThrottlingRule) error {
	seen := make(map[int64]bool)
	for i, rule := range rules {
		if rule.RemainingPercent < 0 || rule.RemainingPercent > 100 {
			return fmt.Errorf("%s[%d]: remainingPercent %d not in 0..100",
				path, i, rule.RemainingPercent)
		}
		if seen[rule.RemainingPercent] {
			return fmt.Errorf("%s[%d]: remainingPercent %d repeated",
				path, i, rule.RemainingPercent)
		}
		seen[rule.RemainingPercent] = true
		for name, bitRate := range map[string]string{
			"uplink": rule.SessionAmbr.Uplink, "downlink": rule.SessionAmbr.Downlink,
		} {
			if !bitRatePattern.MatchString(bitRate) {
				return fmt.Errorf("%s[%d]: sessionAmbr.%s %q is not a bit rate "+
					"such as \"1 Mbps\"", path, i, name, bitRate)
			}
		}
	}
	return nil
}

func (p ThrottlingProfile) scopeKey() string {
	key := strings.ToLower(p.Dnn) + "|"
	if p.Snssai != nil {
		key += fmt.Sprintf("%d|%s", p.Snssai.Sst, strings.ToLower(p.Snssai.Sd))
	}
	return key
}

func (p ThrottlingProfile) matches(dnn string, snssai *models.Snssai) bool {
	if p.Dnn != "" && !strings.EqualFold(p.Dnn, dnn) {
		return false
	}
	if p.Snssai == nil {
		return true
	}
	if snssai == nil || p.Snssai.Sst != snssai.Sst {
		return false
	}
	return p.Snssai.Sd == "" || strings.EqualFold(p.Snssai.Sd, snssai.Sd)
}

// GetThrottlingRules returns the unscoped throttling rules of usage monitoring, none if not configured.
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

// GetThrottlingRulesForSession returns the first matching scoped profile, or the unscoped rules
// when no profile matches the session's DNN and S-NSSAI.
func (c *Config) GetThrottlingRulesForSession(dnn string, snssai *models.Snssai) []ThrottlingRule {
	if c == nil {
		return nil
	}
	c.RLock()
	defer c.RUnlock()
	if c.Configuration == nil || c.Configuration.UsageMonitoring == nil {
		return nil
	}
	usageMonitoring := c.Configuration.UsageMonitoring
	for _, profile := range usageMonitoring.ThrottlingProfiles {
		if profile.matches(dnn, snssai) {
			return profile.ThrottlingRules
		}
	}
	return usageMonitoring.ThrottlingRules
}
