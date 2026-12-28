package envoyload

import (
	"bytes"
	"cmp"
	_ "embed"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"hash/fnv"
	"io"
	"maps"
	"math"
	"math/rand/v2"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

//go:embed profiles.yaml
var committedProfilesYAML []byte

var profileRecipientKinds = [...]string{"session", "role", "service_durable"}

// ProfilesFile holds the shared scaling rules and every measured profile version.
type ProfilesFile struct {
	Schema   int              `yaml:"schema" json:"schema"`
	Rules    ProfileRules     `yaml:"rules" json:"rules"`
	Versions []ProfileVersion `yaml:"versions" json:"versions"`
}

type ProfileRules struct {
	TenTimes TenTimesRule          `yaml:"ten_times" json:"ten_times"`
	Stress   map[string]StressRule `yaml:"stress" json:"stress"`
}

type TenTimesRule struct {
	Multiplier float64  `yaml:"multiplier" json:"multiplier"`
	Keep       []string `yaml:"keep" json:"keep"`
}

type StressRule struct {
	Axis       string  `yaml:"axis" json:"axis"`
	Multiplier float64 `yaml:"multiplier" json:"multiplier"`
}

type ProfileVersion struct {
	Name            string              `yaml:"name" json:"name"`
	Provisional     bool                `yaml:"provisional" json:"provisional"`
	BuiltFrom       string              `yaml:"built_from" json:"built_from"`
	SevenDayReading *ProfileReading     `yaml:"seven_day_reading,omitempty" json:"seven_day_reading,omitempty"`
	Axes            ProfileAxes         `yaml:"axes" json:"axes"`
	Construction    ProfileConstruction `yaml:"construction" json:"construction"`
}

// ProfileReading is the 7-day reading of production that a version is built from: the times it
// covers and the document that holds it. A version without one is provisional.
type ProfileReading struct {
	From   time.Time `yaml:"from" json:"from"`
	To     time.Time `yaml:"to" json:"to"`
	Source string    `yaml:"source" json:"source"`
}

func (v *ProfileVersion) validateReading() error {
	reading := v.SevenDayReading
	if reading == nil {
		if !v.Provisional {
			return errors.New("a version with no seven_day_reading must be marked provisional")
		}
		return nil
	}
	if reading.From.IsZero() || reading.To.Sub(reading.From) < 7*24*time.Hour || strings.TrimSpace(reading.Source) == "" {
		return errors.New("seven_day_reading requires from, to at least 7 days later, and a source")
	}
	return nil
}

type ProfileConstruction struct {
	RoleOutcomes            MapAxis    `yaml:"role_outcomes" json:"role_outcomes"`
	DirectPerS              ScalarAxis `yaml:"direct_per_s" json:"direct_per_s"`
	NotifyingShares         MapAxis    `yaml:"notifying_shares" json:"notifying_shares"`
	NonNotifyingShares      MapAxis    `yaml:"nonnotifying_shares" json:"nonnotifying_shares"`
	Projects                int        `yaml:"projects" json:"projects"`
	StoresFamilyFactor      ScalarAxis `yaml:"stores_family_factor" json:"stores_family_factor"`
	StoresRoleFactor        ScalarAxis `yaml:"stores_role_factor" json:"stores_role_factor"`
	RecipientsFamilyFactor  ScalarAxis `yaml:"recipients_family_factor" json:"recipients_family_factor"`
	RecipientsRoleFactor    ScalarAxis `yaml:"recipients_role_factor" json:"recipients_role_factor"`
	WebhooksFixedFactor     ScalarAxis `yaml:"webhooks_fixed_factor" json:"webhooks_fixed_factor"`
	WebhooksFamilyFactor    ScalarAxis `yaml:"webhooks_family_factor" json:"webhooks_family_factor"`
	TurnoverResumeFactor    ScalarAxis `yaml:"turnover_resume_factor" json:"turnover_resume_factor"`
	RecipientsQuietRatePerS ScalarAxis `yaml:"recipients_quiet_rate_per_s" json:"recipients_quiet_rate_per_s"`
	GitHubBurstMinute       int        `yaml:"github_burst_minute" json:"github_burst_minute"`
	ListenerReadySeconds    []float64  `yaml:"listener_ready_seconds" json:"listener_ready_seconds"`
	ListenerSweepSeconds    []float64  `yaml:"listener_sweep_seconds" json:"listener_sweep_seconds"`
	RatePhaseSeconds        float64    `yaml:"rate_phase_seconds" json:"rate_phase_seconds"`
}

func (c ProfileConstruction) clone() ProfileConstruction {
	c.RoleOutcomes.Value = maps.Clone(c.RoleOutcomes.Value)
	c.NotifyingShares.Value = maps.Clone(c.NotifyingShares.Value)
	c.NonNotifyingShares.Value = maps.Clone(c.NonNotifyingShares.Value)
	c.ListenerReadySeconds = slices.Clone(c.ListenerReadySeconds)
	c.ListenerSweepSeconds = slices.Clone(c.ListenerSweepSeconds)
	return c
}

func (c *ProfileConstruction) validate() error {
	var problems []error
	for name, axis := range map[string]MapAxis{
		"role_outcomes": c.RoleOutcomes, "notifying_shares": c.NotifyingShares, "nonnotifying_shares": c.NonNotifyingShares,
	} {
		if err := validateProfileMap(axis.Value); err != nil {
			problems = append(problems, fmt.Errorf("%s: %w", name, err))
		}
		if (strings.TrimSpace(axis.Source) == "") == (strings.TrimSpace(axis.Assumed) == "") {
			problems = append(problems, fmt.Errorf("%s: requires exactly one source or assumed basis", name))
		}
	}
	for _, outcome := range []string{"delivered", "kept", "refused"} {
		if !positiveProfileNumber(c.RoleOutcomes.Value[outcome]) {
			problems = append(problems, fmt.Errorf("role_outcomes: missing %s", outcome))
		}
	}
	for name, axis := range map[string]ScalarAxis{
		"direct_per_s": c.DirectPerS, "stores_family_factor": c.StoresFamilyFactor,
		"stores_role_factor": c.StoresRoleFactor, "recipients_family_factor": c.RecipientsFamilyFactor,
		"recipients_role_factor": c.RecipientsRoleFactor, "webhooks_fixed_factor": c.WebhooksFixedFactor,
		"webhooks_family_factor": c.WebhooksFamilyFactor, "turnover_resume_factor": c.TurnoverResumeFactor,
		"recipients_quiet_rate_per_s": c.RecipientsQuietRatePerS,
	} {
		if !positiveProfileNumber(axis.Value) || (strings.TrimSpace(axis.Source) == "") == (strings.TrimSpace(axis.Assumed) == "") {
			problems = append(problems, fmt.Errorf("%s: requires a positive value and exactly one source or assumed basis", name))
		}
	}
	if c.Projects != 4 || c.GitHubBurstMinute < 0 || c.GitHubBurstMinute >= 20 {
		problems = append(problems, errors.New("construction requires four projects and a GitHub burst minute in [0,20)"))
	}
	for name, phases := range map[string][]float64{"listener_ready_seconds": c.ListenerReadySeconds, "listener_sweep_seconds": c.ListenerSweepSeconds} {
		if len(phases) == 0 {
			problems = append(problems, fmt.Errorf("%s: requires declared provisional phases", name))
		}
		for _, phase := range phases {
			if !positiveProfileNumber(phase) || phase >= 300 {
				problems = append(problems, fmt.Errorf("%s: phases must be finite and inside (0,300)", name))
			}
		}
	}
	if !positiveProfileNumber(c.RatePhaseSeconds) || c.RatePhaseSeconds >= 60 {
		problems = append(problems, errors.New("rate_phase_seconds: requires a phase inside (0,60)"))
	}
	return errors.Join(problems...)
}

type ProfileAxes struct {
	LiveSessions               ScalarAxis     `yaml:"live_sessions" json:"live_sessions"`
	SessionStartsAndEndsPerMin ScalarAxis     `yaml:"session_starts_and_ends_per_min" json:"session_starts_and_ends_per_min"`
	StoredPerSByFamily         MapAxis        `yaml:"stored_per_s_by_family" json:"stored_per_s_by_family"`
	RecipientsPerMessageByKind RecipientsAxis `yaml:"recipients_per_message_by_kind" json:"recipients_per_message_by_kind"`
	RegistrationsPerS          ScalarAxis     `yaml:"registrations_per_s" json:"registrations_per_s"`
	TopicsPerSession           TopicsAxis     `yaml:"topics_per_session" json:"topics_per_session"`
	RolesHeld                  ScalarAxis     `yaml:"roles_held" json:"roles_held"`
	RoleSendsPerS              ScalarAxis     `yaml:"role_sends_per_s" json:"role_sends_per_s"`
	WebhookDeliveriesPerS      WebhooksAxis   `yaml:"webhook_deliveries_per_s" json:"webhook_deliveries_per_s"`
	Burst                      ScalarAxis     `yaml:"burst" json:"burst"`
	QuestionMapPerS            ScalarAxis     `yaml:"question_map_per_s" json:"question_map_per_s"`
}

type ScalarAxis struct {
	Value         float64 `yaml:"value" json:"value"`
	Source        string  `yaml:"source,omitempty" json:"source,omitempty"`
	Assumed       string  `yaml:"assumed,omitempty" json:"assumed,omitempty"`
	TwoMinutePerS float64 `yaml:"two_minute_per_s,omitempty" json:"two_minute_per_s,omitempty"`
}

type MapAxis struct {
	Value   map[string]float64 `yaml:"value" json:"value"`
	Source  string             `yaml:"source,omitempty" json:"source,omitempty"`
	Assumed string             `yaml:"assumed,omitempty" json:"assumed,omitempty"`
}

type RecipientsAxis struct {
	Value       map[string][]RecipientBucket `yaml:"value" json:"value"`
	Source      string                       `yaml:"source,omitempty" json:"source,omitempty"`
	Assumed     string                       `yaml:"assumed,omitempty" json:"assumed,omitempty"`
	ServiceMean ScalarAxis                   `yaml:"service_mean" json:"service_mean"`
}

type TopicsAxis struct {
	Value   []TopicBucket `yaml:"value" json:"value"`
	Source  string        `yaml:"source,omitempty" json:"source,omitempty"`
	Assumed string        `yaml:"assumed,omitempty" json:"assumed,omitempty"`
}

type WebhooksAxis struct {
	Value               map[string]map[string]float64 `yaml:"value" json:"value"`
	Source              string                        `yaml:"source,omitempty" json:"source,omitempty"`
	Assumed             string                        `yaml:"assumed,omitempty" json:"assumed,omitempty"`
	GitHubBusiestMinute ScalarAxis                    `yaml:"github_busiest_minute" json:"github_busiest_minute"`
}

type RecipientBucket struct {
	Recipients float64 `yaml:"recipients" json:"recipients"`
	Share      float64 `yaml:"share" json:"share"`
}

type TopicBucket struct {
	Topics float64 `yaml:"topics" json:"topics"`
	Share  float64 `yaml:"share" json:"share"`
}

var profileAxisNames = func() []string {
	fields := (&ProfileAxes{}).fields()
	names := make([]string, len(fields))
	for i, field := range fields {
		names[i] = field.name
	}
	return names
}()

type profileAxisField struct {
	name, source, assumed string
	value                 any
}

func (a *ProfileAxes) fields() [11]profileAxisField {
	return [11]profileAxisField{
		{"live_sessions", a.LiveSessions.Source, a.LiveSessions.Assumed, &a.LiveSessions.Value},
		{"session_starts_and_ends_per_min", a.SessionStartsAndEndsPerMin.Source, a.SessionStartsAndEndsPerMin.Assumed, &a.SessionStartsAndEndsPerMin.Value},
		{"stored_per_s_by_family", a.StoredPerSByFamily.Source, a.StoredPerSByFamily.Assumed, a.StoredPerSByFamily.Value},
		{"recipients_per_message_by_kind", a.RecipientsPerMessageByKind.Source, a.RecipientsPerMessageByKind.Assumed, a.RecipientsPerMessageByKind.Value},
		{"registrations_per_s", a.RegistrationsPerS.Source, a.RegistrationsPerS.Assumed, &a.RegistrationsPerS.Value},
		{"topics_per_session", a.TopicsPerSession.Source, a.TopicsPerSession.Assumed, a.TopicsPerSession.Value},
		{"roles_held", a.RolesHeld.Source, a.RolesHeld.Assumed, &a.RolesHeld.Value},
		{"role_sends_per_s", a.RoleSendsPerS.Source, a.RoleSendsPerS.Assumed, &a.RoleSendsPerS.Value},
		{"webhook_deliveries_per_s", a.WebhookDeliveriesPerS.Source, a.WebhookDeliveriesPerS.Assumed, a.WebhookDeliveriesPerS.Value},
		{"burst", a.Burst.Source, a.Burst.Assumed, &a.Burst.Value},
		{"question_map_per_s", a.QuestionMapPerS.Source, a.QuestionMapPerS.Assumed, &a.QuestionMapPerS.Value},
	}
}

func positiveProfileNumber(v float64) bool { return v > 0 && !math.IsInf(v, 0) && !math.IsNaN(v) }

func validateProfileShares(values, shares []float64, allowZero bool) error {
	if len(values) == 0 {
		return errors.New("value must hold a non-empty distribution")
	}
	var sum, mean float64
	for i, v := range values {
		if (!positiveProfileNumber(v) && !(allowZero && v == 0)) || !positiveProfileNumber(shares[i]) {
			return errors.New("distribution values and shares must be finite and positive (zero recipients is allowed)")
		}
		sum += shares[i]
		mean += v * shares[i]
	}
	if math.Abs(sum-1) > 1e-6 || !positiveProfileNumber(mean) {
		return fmt.Errorf("distribution shares sum to %g, want 1; its mean must be positive", sum)
	}
	return nil
}

func recipientShares(buckets []RecipientBucket) (values, shares []float64) {
	values, shares = make([]float64, len(buckets)), make([]float64, len(buckets))
	for i, bucket := range buckets {
		values[i], shares[i] = bucket.Recipients, bucket.Share
	}
	return values, shares
}

func topicShares(buckets []TopicBucket) (values, shares []float64) {
	values, shares = make([]float64, len(buckets)), make([]float64, len(buckets))
	for i, bucket := range buckets {
		values[i], shares[i] = bucket.Topics, bucket.Share
	}
	return values, shares
}

func validateProfileMap(values map[string]float64) error {
	if len(values) == 0 {
		return errors.New("value must hold a non-empty map")
	}
	for _, key := range slices.Sorted(maps.Keys(values)) {
		if strings.TrimSpace(key) == "" || !positiveProfileNumber(values[key]) {
			return fmt.Errorf("value[%q] must have a name and a finite positive value", key)
		}
	}
	return nil
}

func (a *ProfileAxes) validate() error {
	var problems []error
	for _, field := range a.fields() {
		if (strings.TrimSpace(field.source) == "") == (strings.TrimSpace(field.assumed) == "") {
			problems = append(problems, fmt.Errorf("%s: requires exactly one non-empty source or assumed basis", field.name))
		}
		var err error
		switch value := field.value.(type) {
		case *float64:
			if !positiveProfileNumber(*value) {
				err = errors.New("value is missing or is not finite and positive")
			}
		case map[string]float64:
			err = validateProfileMap(value)
		case map[string][]RecipientBucket:
			for _, kind := range profileRecipientKinds {
				if len(value[kind]) == 0 {
					err = errors.Join(err, fmt.Errorf("missing recipient kind %s", kind))
				}
			}
			for _, kind := range slices.Sorted(maps.Keys(value)) {
				if !slices.Contains(profileRecipientKinds[:], kind) {
					err = errors.Join(err, fmt.Errorf("unknown recipient kind %q", kind))
				}
				values, shares := recipientShares(value[kind])
				if e := validateProfileShares(values, shares, true); e != nil {
					err = errors.Join(err, fmt.Errorf("%s: %w", kind, e))
				}
			}
		case []TopicBucket:
			values, shares := topicShares(value)
			err = validateProfileShares(values, shares, false)
		case map[string]map[string]float64:
			if len(value) == 0 {
				err = errors.New("value must hold a non-empty route map")
			}
			for _, route := range slices.Sorted(maps.Keys(value)) {
				if strings.TrimSpace(route) == "" {
					err = errors.Join(err, errors.New("route name is empty"))
				}
				if e := validateProfileMap(value[route]); e != nil {
					err = errors.Join(err, fmt.Errorf("%s: %w", route, e))
				}
			}
		}
		if err != nil {
			problems = append(problems, fmt.Errorf("%s: %w", field.name, err))
		}
	}
	for name, scalar := range map[string]ScalarAxis{
		"webhook_deliveries_per_s.github_busiest_minute": a.WebhookDeliveriesPerS.GitHubBusiestMinute,
		"recipients_per_message_by_kind.service_mean":    a.RecipientsPerMessageByKind.ServiceMean,
	} {
		if scalar.Value == 0 && scalar.Source == "" && scalar.Assumed == "" {
			continue
		}
		if !positiveProfileNumber(scalar.Value) || (strings.TrimSpace(scalar.Source) == "") == (strings.TrimSpace(scalar.Assumed) == "") {
			problems = append(problems, fmt.Errorf("%s: requires a positive value and exactly one source or assumed basis", name))
		}
	}
	return errors.Join(problems...)
}

// UnmarshalYAML checks key presence as well as decoded values: an explicitly
// empty assumed key beside source still violates the source XOR assumed rule.
func (a *ProfileAxes) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind != yaml.MappingNode {
		return errors.New("profiles axes must be a mapping")
	}
	for i := 0; i < len(node.Content); i += 2 {
		name, axis := node.Content[i].Value, node.Content[i+1]
		if !slices.Contains(profileAxisNames, name) {
			return fmt.Errorf("profiles: unknown axis %q", name)
		}
		if axis.Kind != yaml.MappingNode {
			return fmt.Errorf("%s: requires value and source or assumed", name)
		}
		var source, assumed, value *yaml.Node
		for j := 0; j < len(axis.Content); j += 2 {
			key, field := axis.Content[j].Value, axis.Content[j+1]
			switch key {
			case "source":
				source = field
			case "assumed":
				assumed = field
			case "value":
				value = field
			case "github_busiest_minute", "service_mean":
				if key == "github_busiest_minute" && name != "webhook_deliveries_per_s" ||
					key == "service_mean" && name != "recipients_per_message_by_kind" {
					return fmt.Errorf("%s: unknown field %q", name, key)
				}
				if err := checkProfileScalarYAML(name+"."+key, field); err != nil {
					return err
				}
			case "two_minute_per_s":
				if name != "burst" {
					return fmt.Errorf("%s: unknown field %q", name, key)
				}
			default:
				return fmt.Errorf("%s: unknown field %q", name, key)
			}
		}
		if value == nil || (source == nil) == (assumed == nil) {
			return fmt.Errorf("%s: requires value and exactly one source or assumed basis", name)
		}
		switch name {
		case "recipients_per_message_by_kind":
			if value.Kind != yaml.MappingNode {
				return fmt.Errorf("%s: value must map recipient kinds to distributions", name)
			}
			for j := 0; j < len(value.Content); j += 2 {
				if err := checkProfileBucketYAML(name+"/"+value.Content[j].Value, value.Content[j+1], "recipients"); err != nil {
					return err
				}
			}
		case "topics_per_session":
			if err := checkProfileBucketYAML(name, value, "topics"); err != nil {
				return err
			}
		}
	}
	type plainAxes ProfileAxes
	return node.Decode((*plainAxes)(a))
}

func checkProfileScalarYAML(name string, node *yaml.Node) error {
	if node.Kind != yaml.MappingNode {
		return fmt.Errorf("%s: requires value and source or assumed", name)
	}
	fields := map[string]bool{}
	for i := 0; i < len(node.Content); i += 2 {
		key := node.Content[i].Value
		if key != "value" && key != "source" && key != "assumed" {
			return fmt.Errorf("%s: unknown field %q", name, key)
		}
		fields[key] = true
	}
	if !fields["value"] || fields["source"] == fields["assumed"] {
		return fmt.Errorf("%s: requires value and exactly one source or assumed basis", name)
	}
	return nil
}

func checkProfileBucketYAML(axis string, distribution *yaml.Node, countKey string) error {
	if distribution.Kind != yaml.SequenceNode {
		return fmt.Errorf("%s: value must be a distribution", axis)
	}
	for _, bucket := range distribution.Content {
		if bucket.Kind != yaml.MappingNode {
			return fmt.Errorf("%s: each bucket must hold %s and share", axis, countKey)
		}
		count, share := false, false
		for i := 0; i < len(bucket.Content); i += 2 {
			switch key := bucket.Content[i].Value; key {
			case countKey:
				count = true
			case "share":
				share = true
			default:
				return fmt.Errorf("%s: unknown bucket field %q", axis, key)
			}
		}
		if !count || !share {
			return fmt.Errorf("%s: each bucket requires %s and share", axis, countKey)
		}
	}
	return nil
}

// LoadProfiles rejects unknown YAML fields, incomplete axes, and ungrounded values.
func LoadProfiles(data []byte) (*ProfilesFile, error) {
	var pf ProfilesFile
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)
	if err := decoder.Decode(&pf); err != nil {
		return nil, fmt.Errorf("profiles: %w", err)
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return nil, errors.New("profiles: expected exactly one YAML document")
	}
	if pf.Schema != 1 {
		return nil, fmt.Errorf("profiles: schema = %d, want 1", pf.Schema)
	}
	if len(pf.Versions) == 0 {
		return nil, errors.New("profiles: no versions")
	}
	if !positiveProfileNumber(pf.Rules.TenTimes.Multiplier) {
		return nil, errors.New("profiles: ten_times multiplier must be finite and positive")
	}
	if keep := slices.Sorted(slices.Values(pf.Rules.TenTimes.Keep)); !slices.Equal(keep, []string{"recipients_per_message_by_kind", "topics_per_session"}) {
		return nil, fmt.Errorf("profiles: ten_times keeps %v, want recipients_per_message_by_kind and topics_per_session alone", pf.Rules.TenTimes.Keep)
	}
	for _, name := range []string{"fanout", "topics"} {
		rule, ok := pf.Rules.Stress[name]
		if !ok || !slices.Contains(profileAxisNames, rule.Axis) || !positiveProfileNumber(rule.Multiplier) || rule.Multiplier <= 1 {
			return nil, fmt.Errorf("profiles: stress %s requires a known axis and a finite multiplier above 1", name)
		}
	}
	var problems []error
	names := make(map[string]bool)
	for i := range pf.Versions {
		v := &pf.Versions[i]
		if strings.TrimSpace(v.Name) == "" || names[v.Name] {
			problems = append(problems, fmt.Errorf("profiles: empty or repeated version name %q", v.Name))
		}
		names[v.Name] = true
		if strings.TrimSpace(v.BuiltFrom) == "" {
			problems = append(problems, fmt.Errorf("profiles version %q: built_from is empty", v.Name))
		}
		if err := v.validateReading(); err != nil {
			problems = append(problems, fmt.Errorf("profiles version %q: %w", v.Name, err))
		}
		if err := v.Axes.validate(); err != nil {
			problems = append(problems, fmt.Errorf("profiles version %q: %w", v.Name, err))
		}
		if err := v.Construction.validate(); err != nil {
			problems = append(problems, fmt.Errorf("profiles version %q construction: %w", v.Name, err))
		}
	}
	if err := errors.Join(problems...); err != nil {
		return nil, err
	}
	return &pf, nil
}

func CommittedProfiles() (*ProfilesFile, error) { return LoadProfiles(committedProfilesYAML) }

type ResolvedProfile struct {
	Version            string      `json:"version"`
	Scale              string      `json:"scale"`
	Provisional        bool        `json:"provisional"`
	BuiltFrom          string      `json:"built_from"`
	Axes               ProfileAxes `json:"axes"`
	construction       ProfileConstruction
	constructionAxes   map[string]float64
	constructionScale  float64
	constructionStress float64
}

// ResolveProfile copies every map and distribution before applying any multipliers.
// Numeric stepped scales, like 10, preserve the two distributions in ten_times.keep.
func ResolveProfile(pf *ProfilesFile, versionName, scale string, axisMultipliers map[string]float64) (ResolvedProfile, error) {
	if pf == nil {
		return ResolvedProfile{}, errors.New("profiles: nil profiles file")
	}
	var version *ProfileVersion
	for i := range pf.Versions {
		if pf.Versions[i].Name == versionName {
			version = &pf.Versions[i]
			break
		}
	}
	if version == nil {
		return ResolvedProfile{}, fmt.Errorf("profiles: unknown version %q", versionName)
	}
	multiplier, err := strconv.ParseFloat(scale, 64)
	stress, isStress := pf.Rules.Stress[scale]
	if scale == "10" || isStress {
		multiplier, err = pf.Rules.TenTimes.Multiplier, nil
	}
	if err != nil || !positiveProfileNumber(multiplier) || (isStress && scale != "fanout" && scale != "topics") {
		return ResolvedProfile{}, fmt.Errorf("profiles: unknown scale %q (want 1, 10, fanout, topics, or a positive number)", scale)
	}
	for _, axis := range slices.Sorted(maps.Keys(axisMultipliers)) {
		if !slices.Contains(profileAxisNames, axis) {
			return ResolvedProfile{}, fmt.Errorf("profiles: unknown axis %q", axis)
		}
		if !positiveProfileNumber(axisMultipliers[axis]) {
			return ResolvedProfile{}, fmt.Errorf("profiles: %s multiplier must be finite and positive", axis)
		}
	}
	if err := checkPeakAxesApart(axisMultipliers); err != nil {
		return ResolvedProfile{}, err
	}
	resolved := ResolvedProfile{Version: version.Name, Scale: scale, Provisional: version.Provisional, BuiltFrom: version.BuiltFrom, Axes: version.Axes,
		construction: version.Construction.clone(), constructionAxes: maps.Clone(axisMultipliers), constructionScale: multiplier, constructionStress: 1}
	if isStress && stress.Axis == "recipients_per_message_by_kind" {
		resolved.constructionStress = stress.Multiplier
	}
	a := &resolved.Axes
	a.StoredPerSByFamily.Value = maps.Clone(a.StoredPerSByFamily.Value)
	a.RecipientsPerMessageByKind.Value = make(map[string][]RecipientBucket, len(version.Axes.RecipientsPerMessageByKind.Value))
	for kind, buckets := range version.Axes.RecipientsPerMessageByKind.Value {
		a.RecipientsPerMessageByKind.Value[kind] = slices.Clone(buckets)
	}
	a.TopicsPerSession.Value = slices.Clone(a.TopicsPerSession.Value)
	a.WebhookDeliveriesPerS.Value = make(map[string]map[string]float64, len(version.Axes.WebhookDeliveriesPerS.Value))
	for route, rates := range version.Axes.WebhookDeliveriesPerS.Value {
		a.WebhookDeliveriesPerS.Value[route] = maps.Clone(rates)
	}
	for _, field := range a.fields() {
		factor := multiplier
		if slices.Contains(pf.Rules.TenTimes.Keep, field.name) {
			factor = 1
		}
		if isStress && stress.Axis == field.name {
			factor *= stress.Multiplier
		}
		if extra, ok := axisMultipliers[field.name]; ok {
			factor *= extra
		}
		if field.name == "webhook_deliveries_per_s" {
			a.WebhookDeliveriesPerS.GitHubBusiestMinute.Value *= factor
		}
		if field.name == "recipients_per_message_by_kind" {
			a.RecipientsPerMessageByKind.ServiceMean.Value *= factor
		}
		if field.name == "burst" {
			a.Burst.TwoMinutePerS *= factor
		}
		switch value := field.value.(type) {
		case *float64:
			*value *= factor
		case map[string]float64:
			for key := range value {
				value[key] *= factor
			}
		case map[string][]RecipientBucket:
			for kind, buckets := range value {
				kindFactor := factor
				if scale == "fanout" && stress.Axis == field.name && kind == "role" {
					kindFactor /= stress.Multiplier
				}
				for i := range buckets {
					if kind == "role" && buckets[i].Recipients == 1 && kindFactor != 1 {
						buckets[i].Share *= kindFactor
					} else if kind == "role" && buckets[i].Recipients == 0 && kindFactor != 1 {
						continue
					} else {
						buckets[i].Recipients *= kindFactor
					}
				}
				if kind == "role" && kindFactor != 1 {
					var nonzero float64
					for _, bucket := range buckets {
						if bucket.Recipients != 0 {
							nonzero += bucket.Share
						}
					}
					for i := range buckets {
						if buckets[i].Recipients == 0 {
							buckets[i].Share = 1 - nonzero
						}
					}
				}
			}
		case []TopicBucket:
			for i := range value {
				value[i].Topics *= factor
			}
		case map[string]map[string]float64:
			for _, rates := range value {
				for event := range rates {
					rates[event] *= factor
				}
			}
		}
	}
	if err := a.validate(); err != nil {
		return ResolvedProfile{}, err
	}
	return resolved, nil
}

// Schedule holds generated populations and operations with offsets in [0, Duration).
// buildRampedSchedule attaches the private physical construction required for execution. A schedule
// without that construction cannot run.
type Schedule struct {
	Version       string
	Scale         string
	Seed          int64
	Duration      time.Duration
	Sessions      []ProfileSession
	Roles         []ProfileRole
	Churn         []ProfileChurn
	Registrations []ProfileRegistration
	Messages      []ProfileMessage
	RoleSends     []ProfileRoleSend
	Webhooks      []ProfileWebhook
	QuestionMaps  []time.Duration
	resolved      *resolvedSchedule
}

type ProfileSession struct {
	ID                   int
	Topics               int
	RegistrationInterval time.Duration
}

type ProfileRole struct{ ID, Session int }
type ProfileChurn struct {
	At      time.Duration
	Session int
}
type ProfileRegistration struct {
	At      time.Duration
	Session int
	Topics  int
}
type ProfileRecipients struct {
	Kind string
	IDs  []int
}
type ProfileMessage struct {
	At         time.Duration
	Family     string
	Recipients []ProfileRecipients
}
type ProfileRoleSend struct {
	At   time.Duration
	Role int
}
type ProfileWebhook struct {
	At           time.Duration
	Route, Event string
	recipe       *peakWebhook
}

type peakWebhook struct {
	action           string
	notifying        bool
	target, serial   int
	retryOf, retries int
}

func registrationInterval(liveSessions, registrationsPerSec float64) time.Duration {
	return time.Duration(liveSessions / registrationsPerSec * float64(time.Second))
}

func profileRNG(seed int64, stream string) *rand.Rand {
	h := fnv.New64a()
	_, _ = h.Write([]byte(stream))
	return rand.New(rand.NewPCG(uint64(seed), h.Sum64()))
}

type OfferedTurnover struct {
	Starts float64 `json:"starts"`
	Ends   float64 `json:"ends"`
}

type OfferedMeasures struct {
	LiveSessions               float64                       `json:"live_sessions"`
	SessionStartsAndEndsPerMin OfferedTurnover               `json:"session_starts_and_ends_per_min"`
	StoredPerSByFamily         map[string]float64            `json:"stored_per_s_by_family"`
	RecipientsPerMessageByKind map[string]float64            `json:"recipients_per_message_by_kind"`
	RegistrationsPerS          float64                       `json:"registrations_per_s"`
	TopicsPerSession           float64                       `json:"topics_per_session"`
	RolesHeld                  float64                       `json:"roles_held"`
	RoleSendsPerS              float64                       `json:"role_sends_per_s"`
	WebhookDeliveriesPerS      map[string]map[string]float64 `json:"webhook_deliveries_per_s"`
	GitHubBusiestMinute        float64                       `json:"github_busiest_minute,omitempty"`
	Burst                      float64                       `json:"burst"`
	QuestionMapPerS            float64                       `json:"question_map_per_s"`
	KeepAlivesPerS             float64                       `json:"keep_alives_per_s"`
}

type TrafficReading struct {
	Quantities []TrafficQuantity `json:"quantities"`
}

// Value is either a number, a recipient distribution (by kind or with Kind), or
// a topic distribution. Statistic can also name a numeric mean/p50/p90/p99/max.
type TrafficQuantity struct {
	ID        string `json:"id"`
	Statistic string `json:"statistic"`
	Family    string `json:"family,omitempty"`
	Kind      string `json:"kind,omitempty"`
	Route     string `json:"route,omitempty"`
	Event     string `json:"event,omitempty"`
	Value     any    `json:"value"`
	Unit      string `json:"unit"`
	Window    string `json:"window"`
	Source    string `json:"source"`
	Command   string `json:"command"`
	Object    string `json:"object"`
}

type AxisComparison struct {
	Axis                 string             `json:"axis"`
	Profile              map[string]float64 `json:"profile"`
	Traffic              map[string]float64 `json:"traffic"`
	RelativeDifferences  map[string]float64 `json:"relative_differences"`
	ExceedsTwentyPercent bool               `json:"exceeds_twenty_percent"`
}

func profileDistributionStatistics(values, shares []float64) map[string]float64 {
	order := make([]int, len(values))
	for i := range order {
		order[i] = i
	}
	slices.SortFunc(order, func(i, j int) int { return cmp.Compare(values[i], values[j]) })
	stats := map[string]float64{"mean": 0, "max": values[order[len(order)-1]]}
	for i, value := range values {
		stats["mean"] += value * shares[i]
	}
	for _, percentile := range []struct {
		name string
		q    float64
	}{{"p50", 0.5}, {"p90", 0.9}, {"p99", 0.99}} {
		cumulative := 0.0
		for _, i := range order {
			cumulative += shares[i]
			if cumulative+1e-12 >= percentile.q {
				stats[percentile.name] = values[i]
				break
			}
		}
	}
	return stats
}

func profileStatistics(a *ProfileAxes) map[string]map[string]float64 {
	stats := make(map[string]map[string]float64, len(profileAxisNames))
	for _, field := range a.fields() {
		values := make(map[string]float64)
		switch value := field.value.(type) {
		case *float64:
			values["value"] = *value
		case map[string]float64:
			values = maps.Clone(value)
		case map[string][]RecipientBucket:
			for kind, buckets := range value {
				for statistic, number := range profileDistributionStatistics(recipientShares(buckets)) {
					values[kind+"/"+statistic] = number
				}
			}
		case []TopicBucket:
			values = profileDistributionStatistics(topicShares(value))
		case map[string]map[string]float64:
			for route, events := range value {
				for event, number := range events {
					values[route+"/"+event] = number
				}
			}
		}
		stats[field.name] = values
		if minute := a.WebhookDeliveriesPerS.GitHubBusiestMinute.Value; field.name == "webhook_deliveries_per_s" && minute > 0 {
			values["github/busiest_minute"] = minute
		}
		if mean := a.RecipientsPerMessageByKind.ServiceMean.Value; field.name == "recipients_per_message_by_kind" && mean > 0 {
			values[RecipientServiceDurable+"/mean"] = mean
		}
	}
	return stats
}

func trafficToken(s string) string {
	return strings.NewReplacer("-", "_", " ", "_").Replace(strings.ToLower(strings.TrimSpace(s)))
}

func trafficNumber(value any) (float64, error) {
	data, err := json.Marshal(value)
	if err != nil {
		return 0, err
	}
	var number float64
	if err := json.Unmarshal(data, &number); err != nil || math.IsNaN(number) || math.IsInf(number, 0) || number < 0 || string(data) == "null" {
		return 0, errors.New("traffic value must be a finite non-negative number")
	}
	return number, nil
}

func trafficDistribution(value any, recipients bool) (map[string]float64, error) {
	data, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	var values, shares []float64
	if recipients {
		var buckets []RecipientBucket
		if err := json.Unmarshal(data, &buckets); err != nil {
			return nil, err
		}
		values, shares = recipientShares(buckets)
	} else {
		var buckets []TopicBucket
		if err := json.Unmarshal(data, &buckets); err != nil {
			return nil, err
		}
		values, shares = topicShares(buckets)
	}
	if err := validateProfileShares(values, shares, recipients); err != nil {
		return nil, err
	}
	return profileDistributionStatistics(values, shares), nil
}

// CompareProfileWithTraffic compares traffic against the unscaled version. The
// relative difference uses the committed profile as denominator: +25% traffic
// is a 25% difference, not a 20% difference against the changed traffic value.
func CompareProfileWithTraffic(pf *ProfilesFile, versionName string, traffic TrafficReading) ([]AxisComparison, error) {
	resolved, err := ResolveProfile(pf, versionName, "1", nil)
	if err != nil {
		return nil, err
	}
	want := profileStatistics(&resolved.Axes)
	observed := make(map[string]map[string]float64, len(want))
	put := func(axis, statistic string, number float64, sum bool) error {
		if _, ok := want[axis][statistic]; !ok {
			return fmt.Errorf("traffic: unknown %s statistic %q", axis, statistic)
		}
		if observed[axis] == nil {
			observed[axis] = make(map[string]float64)
		}
		if _, exists := observed[axis][statistic]; exists && !sum {
			return fmt.Errorf("traffic: repeated %s statistic %s", axis, statistic)
		}
		observed[axis][statistic] += number
		return nil
	}
	for _, q := range traffic.Quantities {
		axis, key := "", "value"
		window, statistic := trafficToken(q.Window), trafficToken(q.Statistic)
		busiest := window == "busiest_minute"
		if busiest && q.ID == "T14" && trafficToken(q.Unit) != "stored_messages" {
			if q.Route != "github" {
				continue
			}
			axis, key = "webhook_deliveries_per_s", "github/busiest_minute"
		} else if busiest && (q.ID == "T1" || q.ID == "T14") {
			axis = "burst"
		} else {
			if window != "peak_hour" && window != "distribution" {
				continue
			}
			maximum := statistic == "max" || statistic == "maximum" || statistic == "peak_hour_maximum"
			switch q.ID {
			case "T5":
				if !maximum {
					continue
				}
				axis = "live_sessions"
			case "T6":
				axis = "session_starts_and_ends_per_min"
			case "T1":
				axis, key = "stored_per_s_by_family", q.Family
			case "T3":
				axis, key = "recipients_per_message_by_kind", q.Kind+"/"+statistic
			case "T10":
				axis = "registrations_per_s"
			case "T7":
				axis, key = "topics_per_session", statistic
			case "T8":
				if !maximum {
					continue
				}
				axis = "roles_held"
			case "T9":
				axis = "role_sends_per_s"
			case "T14":
				axis, key = "webhook_deliveries_per_s", q.Route+"/"+q.Event
			case "T21":
				axis = "question_map_per_s"
			}
		}
		if axis == "" {
			continue
		}
		if strings.TrimSpace(q.Statistic) == "" || strings.TrimSpace(q.Unit) == "" || strings.TrimSpace(q.Source) == "" || strings.TrimSpace(q.Command) == "" || strings.TrimSpace(q.Object) == "" {
			return nil, fmt.Errorf("traffic: %s requires statistic, unit, window, source, command and object", q.ID)
		}
		if (q.ID == "T3" || q.ID == "T7") && statistic == "distribution" {
			byKind := map[string]any{q.Kind: q.Value}
			if q.ID == "T3" && q.Kind == "" {
				data, err := json.Marshal(q.Value)
				if err != nil {
					return nil, err
				}
				byKind = nil
				if err := json.Unmarshal(data, &byKind); err != nil {
					return nil, err
				}
			}
			for _, kind := range slices.Sorted(maps.Keys(byKind)) {
				stats, err := trafficDistribution(byKind[kind], q.ID == "T3")
				if err != nil {
					return nil, fmt.Errorf("traffic %s %s: %w", q.ID, kind, err)
				}
				for _, name := range slices.Sorted(maps.Keys(stats)) {
					key := name
					if q.ID == "T3" {
						key = kind + "/" + name
					}
					if err := put(axis, key, stats[name], false); err != nil {
						return nil, err
					}
				}
			}
			continue
		}
		number, err := trafficNumber(q.Value)
		if err != nil {
			return nil, fmt.Errorf("traffic %s: %w", q.ID, err)
		}
		if err := put(axis, key, number, busiest); err != nil {
			return nil, err
		}
	}
	comparisons := make([]AxisComparison, 0, len(profileAxisNames))
	for _, axis := range profileAxisNames {
		actual := observed[axis]
		if len(actual) == 0 {
			return nil, fmt.Errorf("traffic: missing %s", axis)
		}
		comparison := AxisComparison{Axis: axis, Profile: make(map[string]float64), Traffic: actual, RelativeDifferences: make(map[string]float64)}
		if axis == "recipients_per_message_by_kind" {
			for _, kind := range slices.Sorted(maps.Keys(resolved.Axes.RecipientsPerMessageByKind.Value)) {
				found := false
				for statistic := range actual {
					found = found || strings.HasPrefix(statistic, kind+"/")
				}
				if !found {
					return nil, fmt.Errorf("traffic: missing %s kind %s", axis, kind)
				}
			}
		} else if axis != "topics_per_session" {
			for statistic := range want[axis] {
				if _, ok := actual[statistic]; !ok {
					return nil, fmt.Errorf("traffic: missing %s statistic %s", axis, statistic)
				}
			}
		}
		for _, statistic := range slices.Sorted(maps.Keys(actual)) {
			baseline := want[axis][statistic]
			comparison.Profile[statistic] = baseline
			difference := 0.0
			if baseline != 0 {
				difference = (actual[statistic] - baseline) / baseline
			} else if actual[statistic] != 0 {
				difference = math.Inf(1)
			}
			comparison.RelativeDifferences[statistic] = difference
			comparison.ExceedsTwentyPercent = comparison.ExceedsTwentyPercent || math.Abs(difference) > 0.20+1e-12
		}
		comparisons = append(comparisons, comparison)
	}
	return comparisons, nil
}

func RunProfilesCommand(args []string) error { return runProfilesCommand(args, os.Stdout) }

func runProfilesCommand(args []string, output io.Writer) error {
	if len(args) == 0 || (args[0] != "show" && args[0] != "compare") {
		return errors.New("usage: envoy-profiles show -version <v> [-scale <1|10|fanout|topics>] [-profiles <path>]; envoy-profiles compare -version <v> -traffic <file> [-profiles <path>]")
	}
	flags := flag.NewFlagSet("envoy-profiles "+args[0], flag.ContinueOnError)
	flags.SetOutput(output)
	version := flags.String("version", "", "profile version name (required)")
	path := flags.String("profiles", "", "profiles YAML file (default: committed profiles)")
	var scale, trafficPath string
	if args[0] == "show" {
		flags.StringVar(&scale, "scale", "1", "1, 10, fanout, topics, or a positive numeric scale")
	} else {
		flags.StringVar(&trafficPath, "traffic", "", "traffic JSON file (required)")
	}
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if flags.NArg() != 0 || *version == "" {
		return errors.New("envoy-profiles: -version is required and positional arguments are not accepted")
	}
	data := committedProfilesYAML
	if *path != "" {
		var err error
		data, err = os.ReadFile(*path)
		if err != nil {
			return err
		}
	}
	pf, err := LoadProfiles(data)
	if err != nil {
		return err
	}
	if args[0] == "show" {
		resolved, err := ResolveProfile(pf, *version, scale, nil)
		if err != nil {
			return err
		}
		encoder := json.NewEncoder(output)
		encoder.SetIndent("", "  ")
		return encoder.Encode(resolved)
	}
	if trafficPath == "" {
		return errors.New("envoy-profiles compare: -traffic is required")
	}
	trafficData, err := os.ReadFile(trafficPath)
	if err != nil {
		return err
	}
	var traffic TrafficReading
	if err := json.Unmarshal(trafficData, &traffic); err != nil {
		return err
	}
	comparisons, err := CompareProfileWithTraffic(pf, *version, traffic)
	if err != nil {
		return err
	}
	var exceeded []string
	for _, comparison := range comparisons {
		status := "within 20%"
		if comparison.ExceedsTwentyPercent {
			status = "PAST 20%"
			exceeded = append(exceeded, comparison.Axis)
		}
		if _, err := fmt.Fprintf(output, "%s: %s\n", comparison.Axis, status); err != nil {
			return err
		}
		for _, statistic := range slices.Sorted(maps.Keys(comparison.RelativeDifferences)) {
			if _, err := fmt.Fprintf(output, "  %s profile=%g traffic=%g difference=%+.2f%%\n", statistic, comparison.Profile[statistic], comparison.Traffic[statistic], comparison.RelativeDifferences[statistic]*100); err != nil {
				return err
			}
		}
	}
	if len(exceeded) != 0 {
		return fmt.Errorf("traffic differs by more than 20%% on: %s", strings.Join(exceeded, ", "))
	}
	return nil
}
