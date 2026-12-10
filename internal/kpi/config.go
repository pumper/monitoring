// Package kpi holds the call model and KPI definitions (section 7). It is
// pure: no database, no network. The processor feeds it legs and calls and
// persists the results; the accuracy tests use it directly and end to end.
package kpi

import (
	"bufio"
	"fmt"
	"net/netip"
	"os"
	"path"
	"sort"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Config is config/kpi.yaml.
type Config struct {
	Slots struct {
		BaseSeconds int           `yaml:"base_seconds"`
		Rollups     []int         `yaml:"rollups"`
		LateWindow  time.Duration `yaml:"late_window"`
	} `yaml:"slots"`
	Trunks struct {
		InboundProfiles []string `yaml:"inbound_profiles"`
		Peers           []struct {
			Name string `yaml:"name"`
			CIDR string `yaml:"cidr"`
		} `yaml:"peers"`
		MaxGateways int `yaml:"max_gateways"`
	} `yaml:"trunks"`
	NER struct {
		Answer         []int `yaml:"answer"`
		UserBusy       []int `yaml:"user_busy"`
		RingNoAnswer   []int `yaml:"ring_no_answer"`
		TerminalReject []int `yaml:"terminal_reject"`
	} `yaml:"ner"`
	CauseToSIP map[string]int `yaml:"cause_to_sip"`
	Blocking   struct {
		NotEligibleCauses []string            `yaml:"not_eligible_causes"`
		Reasons           map[string][]string `yaml:"reasons"`
	} `yaml:"blocking"`
	ResponseClasses   []string `yaml:"response_classes"`
	DestinationGroups struct {
		File      string            `yaml:"file"`
		MaxGroups int               `yaml:"max_groups"`
		Prefixes  map[string]string `yaml:"prefixes"`
	} `yaml:"destination_groups"`
	Media struct {
		MOSThreshold         float64            `yaml:"mos_threshold"`
		AssumedOneWayDelayMs float64            `yaml:"assumed_one_way_delay_ms"`
		Bpl                  map[string]float64 `yaml:"bpl"`
	} `yaml:"media"`
	CapacityKnee KneeThresholds `yaml:"capacity_knee"`
	Privacy      struct {
		Mode        string `yaml:"mode"`
		KeepPrefix  int    `yaml:"mask_keep_prefix"`
		KeepSuffix  int    `yaml:"mask_keep_suffix"`
		HashKeyFile string `yaml:"hash_key_file"`
	} `yaml:"privacy"`

	peers      []peer
	nerCat     map[int]string
	blockCause map[string]string
	notElig    map[string]bool
	prefixes   []prefixGroup
}

// KneeThresholds for capacity-knee detection.
type KneeThresholds struct {
	CarriedRatioMin float64 `yaml:"carried_ratio_min"`
	BlockingPctMax  float64 `yaml:"blocking_pct_max"`
	P99DCreateMsMax float64 `yaml:"p99_dcreate_ms_max"`
	P99SRDMsMax     float64 `yaml:"p99_srd_ms_max"`
	Fail5xxPctMax   float64 `yaml:"fail_5xx_pct_max"`
	TimeoutPctMax   float64 `yaml:"timeout_pct_max"`
	RTPLossPctMax   float64 `yaml:"rtp_loss_pct_max"`
	MOSMin          float64 `yaml:"mos_min"`
}

type peer struct {
	name string
	pfx  netip.Prefix
}

type prefixGroup struct{ prefix, group string }

// LoadConfig reads and validates a kpi.yaml file.
func LoadConfig(p string) (*Config, error) {
	b, err := os.ReadFile(p)
	if err != nil {
		return nil, err
	}
	return ParseConfig(b)
}

// ParseConfig parses YAML.
func ParseConfig(b []byte) (*Config, error) {
	var c Config
	dec := yaml.NewDecoder(strings.NewReader(string(b)))
	dec.KnownFields(true)
	if err := dec.Decode(&c); err != nil {
		return nil, fmt.Errorf("kpi config: %w", err)
	}
	return &c, c.init()
}

// DefaultConfig returns the built-in defaults (same as config/kpi.yaml).
func DefaultConfig() *Config {
	c := &Config{}
	c.CauseToSIP = map[string]int{}
	_ = c.init()
	return c
}

func (c *Config) init() error {
	if c.Slots.BaseSeconds == 0 {
		c.Slots.BaseSeconds = 300
	}
	if len(c.Slots.Rollups) == 0 {
		c.Slots.Rollups = []int{900, 3600, 86400}
	}
	for _, r := range c.Slots.Rollups {
		if r%c.Slots.BaseSeconds != 0 || 86400%r != 0 {
			return fmt.Errorf("rollup %ds must be a multiple of the base slot and divide one day", r)
		}
	}
	if c.Slots.LateWindow == 0 {
		c.Slots.LateWindow = 10 * time.Minute
	}
	if c.Trunks.InboundProfiles == nil {
		c.Trunks.InboundProfiles = []string{"external", "gw_*"}
	}
	if c.Trunks.MaxGateways == 0 {
		c.Trunks.MaxGateways = 200
	}
	for _, p := range c.Trunks.Peers {
		pfx, err := netip.ParsePrefix(p.CIDR)
		if err != nil {
			if a, err2 := netip.ParseAddr(p.CIDR); err2 == nil {
				pfx = netip.PrefixFrom(a, a.BitLen())
			} else {
				return fmt.Errorf("peer %s: %w", p.Name, err)
			}
		}
		c.peers = append(c.peers, peer{p.Name, pfx})
	}
	if c.NER.Answer == nil {
		c.NER.Answer = []int{200}
		c.NER.UserBusy = []int{486, 600}
		c.NER.RingNoAnswer = []int{480, 408}
		c.NER.TerminalReject = []int{403, 404, 484, 485, 603, 604, 410}
	}
	c.nerCat = map[int]string{}
	for cat, codes := range map[string][]int{"answer": c.NER.Answer, "user_busy": c.NER.UserBusy,
		"ring_no_answer": c.NER.RingNoAnswer, "terminal_reject": c.NER.TerminalReject} {
		for _, code := range codes {
			if prev, dup := c.nerCat[code]; dup {
				return fmt.Errorf("SIP code %d in NER categories %s and %s", code, prev, cat)
			}
			c.nerCat[code] = cat
		}
	}
	if len(c.CauseToSIP) == 0 {
		c.CauseToSIP = map[string]int{"NORMAL_CLEARING": 200, "USER_BUSY": 486, "NO_ANSWER": 480, "NO_USER_RESPONSE": 408,
			"CALL_REJECTED": 603, "UNALLOCATED_NUMBER": 404, "NO_ROUTE_DESTINATION": 404, "INVALID_NUMBER_FORMAT": 484,
			"NORMAL_TEMPORARY_FAILURE": 503, "SWITCH_CONGESTION": 503, "NORMAL_CIRCUIT_CONGESTION": 503,
			"DESTINATION_OUT_OF_ORDER": 502, "RECOVERY_ON_TIMER_EXPIRE": 408, "ORIGINATOR_CANCEL": 487,
			"SUBSCRIBER_ABSENT": 480, "EXCHANGE_ROUTING_ERROR": 483, "SERVICE_UNAVAILABLE": 503, "NETWORK_OUT_OF_ORDER": 500}
	}
	if c.Blocking.NotEligibleCauses == nil {
		c.Blocking.NotEligibleCauses = []string{"ORIGINATOR_CANCEL", "NORMAL_CLEARING"}
	}
	if c.Blocking.Reasons == nil {
		c.Blocking.Reasons = map[string][]string{
			"capacity":        {"SWITCH_CONGESTION", "NORMAL_CIRCUIT_CONGESTION", "RESOURCE_UNAVAILABLE", "OUTGOING_CALL_BARRED"},
			"routing_failure": {"NO_ROUTE_DESTINATION", "UNALLOCATED_NUMBER", "INVALID_NUMBER_FORMAT", "EXCHANGE_ROUTING_ERROR", "NO_ROUTE_TRANSIT_NET"},
			"pbx_rejection":   {"CALL_REJECTED", "FACILITY_REJECTED", "INCOMING_CALL_BARRED", "BEARERCAPABILITY_NOTAUTH", "USER_BUSY"},
		}
	}
	c.notElig = map[string]bool{}
	for _, s := range c.Blocking.NotEligibleCauses {
		c.notElig[s] = true
	}
	c.blockCause = map[string]string{}
	for r, causes := range c.Blocking.Reasons {
		for _, s := range causes {
			c.blockCause[s] = r
		}
	}
	if c.DestinationGroups.MaxGroups == 0 {
		c.DestinationGroups.MaxGroups = 50
	}
	for p, g := range c.DestinationGroups.Prefixes {
		c.prefixes = append(c.prefixes, prefixGroup{p, g})
	}
	if f := c.DestinationGroups.File; f != "" {
		if err := c.loadPrefixFile(f); err != nil {
			return err
		}
	}
	groups := map[string]bool{}
	for _, p := range c.prefixes {
		groups[p.group] = true
	}
	if len(groups) > c.DestinationGroups.MaxGroups {
		return fmt.Errorf("%d destination groups exceed max_groups %d", len(groups), c.DestinationGroups.MaxGroups)
	}
	sort.Slice(c.prefixes, func(i, j int) bool { return len(c.prefixes[i].prefix) > len(c.prefixes[j].prefix) })
	if c.Media.MOSThreshold == 0 {
		c.Media.MOSThreshold = 3.5
	}
	if c.CapacityKnee.CarriedRatioMin == 0 {
		c.CapacityKnee = KneeThresholds{CarriedRatioMin: 0.95, BlockingPctMax: 1, P99DCreateMsMax: 500, P99SRDMsMax: 3000,
			Fail5xxPctMax: 2, TimeoutPctMax: 1, RTPLossPctMax: 1, MOSMin: 3.8}
	}
	switch c.Privacy.Mode {
	case "":
		c.Privacy.Mode = "masked"
	case "full", "masked", "hash":
	default:
		return fmt.Errorf("privacy.mode must be full, masked or hash")
	}
	if c.Privacy.KeepPrefix == 0 && c.Privacy.KeepSuffix == 0 {
		c.Privacy.KeepPrefix, c.Privacy.KeepSuffix = 4, 2
	}
	return nil
}

// loadPrefixFile reads "prefix,group" lines; '#' comments allowed.
func (c *Config) loadPrefixFile(p string) error {
	f, err := os.Open(p)
	if err != nil {
		return err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	n := 0
	for sc.Scan() {
		n++
		l := strings.TrimSpace(sc.Text())
		if l == "" || l[0] == '#' {
			continue
		}
		pf, g, ok := strings.Cut(l, ",")
		pf, g = strings.TrimSpace(pf), strings.TrimSpace(g)
		if !ok || pf == "" || g == "" || strings.Trim(pf, "+0123456789") != "" {
			return fmt.Errorf("%s:%d: expected 'prefix,group'", p, n)
		}
		c.prefixes = append(c.prefixes, prefixGroup{pf, g})
	}
	return sc.Err()
}

// DestinationGroup returns the group for a dialed number (longest prefix wins).
func (c *Config) DestinationGroup(num string) string {
	if len(c.prefixes) == 0 {
		return ""
	}
	for _, p := range c.prefixes {
		if strings.HasPrefix(num, p.prefix) {
			return p.group
		}
	}
	return "other"
}

// PeerName returns the configured trunk peer name for an IP, or "".
func (c *Config) PeerName(ip string) string {
	a, err := netip.ParseAddr(ip)
	if err != nil {
		return ""
	}
	for _, p := range c.peers {
		if p.pfx.Contains(a) {
			return p.name
		}
	}
	return ""
}

// InboundProfile reports whether a sofia profile is a trunk-facing profile.
func (c *Config) InboundProfile(p string) bool {
	for _, pat := range c.Trunks.InboundProfiles {
		if ok, _ := path.Match(pat, p); ok {
			return true
		}
	}
	return false
}

// NERCategory returns answer, user_busy, ring_no_answer, terminal_reject or "".
func (c *Config) NERCategory(code int) string { return c.nerCat[code] }

// SIPForCause maps a hangup cause to a SIP code (0 when unknown).
func (c *Config) SIPForCause(cause string) int { return c.CauseToSIP[cause] }

// ResponseClass groups a SIP code into the configured classes.
func ResponseClass(code int) string {
	switch {
	case code == 0:
		return "none"
	case code >= 200 && code < 300:
		return "2xx"
	case code >= 300 && code < 400:
		return "3xx"
	case code == 401 || code == 407:
		return "401/407"
	case code == 403, code == 404, code == 408, code == 480, code == 486, code == 487,
		code == 500, code == 503, code == 504:
		return fmt.Sprint(code)
	case code >= 600:
		return "6xx"
	case code >= 400 && code < 500:
		return "4xx-other"
	case code >= 500:
		return "5xx-other"
	}
	return "other"
}
