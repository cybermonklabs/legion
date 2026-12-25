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

// profileRecipientKinds are the recipient kinds of recipients_per_message_by_kind, the values of
// recipients.go's RecipientSession, RecipientRole and RecipientServiceDurable. profiles.go names
// nothing declared in another file of the package: TestHarnessControlsApplyBeforeTheHarnessBuild
// builds it alone, the h-v-profiles control's copy.
var profileRecipientKinds = [...]string{"session", "role", "service_durable"}

// The families of bus.SubjectFamily by the class fan-out routes them as (internal/fanout/protocol's
// Classify): a topic family reaches the contexts that follow its subject; direct mail and a sender
// notice reach the addressed session's contexts, so a message of a session family reaches one
// session; GitHub reaches the followers its repository's authority permits; every other family is
// copied nowhere, so a native run offers it at its stored rate with no recipients. The native plan
// routes by these classes, and the fanout stress doubles no session family's draws.
var (
	nativeTopicFamilies   = []string{"dispatch", "slack", "legion", "ghostwispr", "whatsapp", "team"}
	nativeSessionFamilies = []string{"agent", "envoy_kept"}
	nativeGitHubFamily    = "github"
)

// nativeRoutedFamily reports whether fan-out copies a message of family to any context.
func nativeRoutedFamily(family string) bool {
	return slices.Contains(nativeTopicFamilies, family) || slices.Contains(nativeSessionFamilies, family) || family == nativeGitHubFamily
}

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
	Name        string      `yaml:"name" json:"name"`
	Provisional bool        `yaml:"provisional" json:"provisional"`
	BuiltFrom   string      `yaml:"built_from" json:"built_from"`
	Axes        ProfileAxes `yaml:"axes" json:"axes"`
	// NativeInputs are the settings of fan-out a native run takes from the version's reading
	// (profiles_native.go); a version that no native run reads holds none.
	NativeInputs *NativeInputs `yaml:"native_inputs,omitempty" json:"native_inputs,omitempty"`
}

// ProfileAxes holds every axis. The last four are the native path's: a version that no native run
// reads may leave them out, and a native run refuses a version that does (profiles_native.go).
type ProfileAxes struct {
	LiveSessions                 ScalarAxis            `yaml:"live_sessions" json:"live_sessions"`
	SessionStartsAndEndsPerMin   ScalarAxis            `yaml:"session_starts_and_ends_per_min" json:"session_starts_and_ends_per_min"`
	StoredPerSByFamily           MapAxis               `yaml:"stored_per_s_by_family" json:"stored_per_s_by_family"`
	RecipientsPerMessageByKind   RecipientsAxis        `yaml:"recipients_per_message_by_kind" json:"recipients_per_message_by_kind"`
	RegistrationsPerS            ScalarAxis            `yaml:"registrations_per_s" json:"registrations_per_s"`
	TopicsPerSession             TopicsAxis            `yaml:"topics_per_session" json:"topics_per_session"`
	RolesHeld                    ScalarAxis            `yaml:"roles_held" json:"roles_held"`
	RoleSendsPerS                ScalarAxis            `yaml:"role_sends_per_s" json:"role_sends_per_s"`
	WebhookDeliveriesPerS        WebhooksAxis          `yaml:"webhook_deliveries_per_s" json:"webhook_deliveries_per_s"`
	Burst                        ScalarAxis            `yaml:"burst" json:"burst"`
	QuestionMapPerS              ScalarAxis            `yaml:"question_map_per_s" json:"question_map_per_s"`
	RecipientsPerMessageByFamily *FamilyRecipientsAxis `yaml:"recipients_per_message_by_family,omitempty" json:"recipients_per_message_by_family,omitempty"`
	// AbsentSessions counts sessions: each absent session's contexts are drawn from
	// contexts_per_session, as a live session's are.
	AbsentSessions     *ScalarAxis   `yaml:"absent_sessions,omitempty" json:"absent_sessions,omitempty"`
	ContextsPerSession *ContextsAxis `yaml:"contexts_per_session,omitempty" json:"contexts_per_session,omitempty"`
	// CopiedBodyBytesPerSByFamily is each family's bytes a second copied to session recipients:
	// the sum over its stored messages of each one's data bytes times its session recipients.
	CopiedBodyBytesPerSByFamily *MapAxis `yaml:"copied_body_bytes_per_s_by_family,omitempty" json:"copied_body_bytes_per_s_by_family,omitempty"`
}

// Each axis holds its value and exactly one of source and assumed; capture, beside a source
// alone, names the stored capture the value was read from.
type ScalarAxis struct {
	Value   float64 `yaml:"value" json:"value"`
	Source  string  `yaml:"source,omitempty" json:"source,omitempty"`
	Assumed string  `yaml:"assumed,omitempty" json:"assumed,omitempty"`
	Capture string  `yaml:"capture,omitempty" json:"capture,omitempty"`
}

type MapAxis struct {
	Value   map[string]float64 `yaml:"value" json:"value"`
	Source  string             `yaml:"source,omitempty" json:"source,omitempty"`
	Assumed string             `yaml:"assumed,omitempty" json:"assumed,omitempty"`
	Capture string             `yaml:"capture,omitempty" json:"capture,omitempty"`
}

type RecipientsAxis struct {
	Value   map[string][]RecipientBucket `yaml:"value" json:"value"`
	Source  string                       `yaml:"source,omitempty" json:"source,omitempty"`
	Assumed string                       `yaml:"assumed,omitempty" json:"assumed,omitempty"`
	Capture string                       `yaml:"capture,omitempty" json:"capture,omitempty"`
}

// FamilyRecipientsAxis is one recipient histogram for each subject family.
type FamilyRecipientsAxis struct {
	Value   map[string][]RecipientBucket `yaml:"value" json:"value"`
	Source  string                       `yaml:"source,omitempty" json:"source,omitempty"`
	Assumed string                       `yaml:"assumed,omitempty" json:"assumed,omitempty"`
	Capture string                       `yaml:"capture,omitempty" json:"capture,omitempty"`
}

type TopicsAxis struct {
	Value   []TopicBucket `yaml:"value" json:"value"`
	Source  string        `yaml:"source,omitempty" json:"source,omitempty"`
	Assumed string        `yaml:"assumed,omitempty" json:"assumed,omitempty"`
	Capture string        `yaml:"capture,omitempty" json:"capture,omitempty"`
}

// ContextsAxis is the distribution of the contexts each session holds.
type ContextsAxis struct {
	Value   []ContextBucket `yaml:"value" json:"value"`
	Source  string          `yaml:"source,omitempty" json:"source,omitempty"`
	Assumed string          `yaml:"assumed,omitempty" json:"assumed,omitempty"`
	Capture string          `yaml:"capture,omitempty" json:"capture,omitempty"`
}

type WebhooksAxis struct {
	Value   map[string]map[string]float64 `yaml:"value" json:"value"`
	Source  string                        `yaml:"source,omitempty" json:"source,omitempty"`
	Assumed string                        `yaml:"assumed,omitempty" json:"assumed,omitempty"`
	Capture string                        `yaml:"capture,omitempty" json:"capture,omitempty"`
}

type RecipientBucket struct {
	Recipients float64 `yaml:"recipients" json:"recipients"`
	Share      float64 `yaml:"share" json:"share"`
}

type TopicBucket struct {
	Topics float64 `yaml:"topics" json:"topics"`
	Share  float64 `yaml:"share" json:"share"`
}

type ContextBucket struct {
	Contexts float64 `yaml:"contexts" json:"contexts"`
	Share    float64 `yaml:"share" json:"share"`
}

// NativeInputs are the settings a native run takes from the reading its version is built from
// (profiles_native.go), each with no default: fan-out's context cap and replicas, and the byte
// limit of each stream fan-out writes on the run's hub.
type NativeInputs struct {
	ContextCap   *NativeInput            `yaml:"context_cap,omitempty" json:"context_cap,omitempty"`
	Replicas     *NativeInput            `yaml:"replicas,omitempty" json:"replicas,omitempty"`
	StreamLimits map[string]*NativeInput `yaml:"stream_limits,omitempty" json:"stream_limits,omitempty"`
}

// NativeInput is one input as its reading states it: the value as written, its source and its
// capture.
type NativeInput struct {
	Value   string `yaml:"value" json:"value"`
	Source  string `yaml:"source" json:"source"`
	Capture string `yaml:"capture" json:"capture"`
}

// The native path's axes, which only a native run requires.
const (
	axisRecipientsByFamily = "recipients_per_message_by_family"
	axisAbsentSessions     = "absent_sessions"
	axisContextsPerSession = "contexts_per_session"
	axisCopiedBodyBytes    = "copied_body_bytes_per_s_by_family"
)

// profileAxisNames is each axis's name, in the order of ProfileAxes.fields, the native path's
// last.
var profileAxisNames = axisNames(&ProfileAxes{RecipientsPerMessageByFamily: &FamilyRecipientsAxis{}, AbsentSessions: &ScalarAxis{},
	ContextsPerSession: &ContextsAxis{}, CopiedBodyBytesPerSByFamily: &MapAxis{}})

// listenerProfileAxisNames is the axes every profile version holds. A listener run offers none of
// the native path's axes: only a native run's measured inputs hold them (RequireMeasuredNative).
var listenerProfileAxisNames = axisNames(&ProfileAxes{})

// axisNames is the name of each axis a holds, in the order of ProfileAxes.fields.
func axisNames(a *ProfileAxes) []string {
	fields := a.fields()
	names := make([]string, len(fields))
	for i, field := range fields {
		names[i] = field.name
	}
	return names
}

// profileAxisField gives validation and scaling one exhaustive view of the typed axes. An axis
// whose zero is a measured value (absent_sessions, a family's copied bytes) sets zero.
type profileAxisField struct {
	name, source, assumed, capture string
	value                          any
	zero                           bool
}

// fields is each axis a holds: the eleven every version holds, and each of the native path's that
// a holds.
func (a *ProfileAxes) fields() []profileAxisField {
	fields := []profileAxisField{
		{"live_sessions", a.LiveSessions.Source, a.LiveSessions.Assumed, a.LiveSessions.Capture, &a.LiveSessions.Value, false},
		{"session_starts_and_ends_per_min", a.SessionStartsAndEndsPerMin.Source, a.SessionStartsAndEndsPerMin.Assumed, a.SessionStartsAndEndsPerMin.Capture, &a.SessionStartsAndEndsPerMin.Value, false},
		{"stored_per_s_by_family", a.StoredPerSByFamily.Source, a.StoredPerSByFamily.Assumed, a.StoredPerSByFamily.Capture, a.StoredPerSByFamily.Value, false},
		{"recipients_per_message_by_kind", a.RecipientsPerMessageByKind.Source, a.RecipientsPerMessageByKind.Assumed, a.RecipientsPerMessageByKind.Capture, a.RecipientsPerMessageByKind.Value, false},
		{"registrations_per_s", a.RegistrationsPerS.Source, a.RegistrationsPerS.Assumed, a.RegistrationsPerS.Capture, &a.RegistrationsPerS.Value, false},
		{"topics_per_session", a.TopicsPerSession.Source, a.TopicsPerSession.Assumed, a.TopicsPerSession.Capture, a.TopicsPerSession.Value, false},
		{"roles_held", a.RolesHeld.Source, a.RolesHeld.Assumed, a.RolesHeld.Capture, &a.RolesHeld.Value, false},
		{"role_sends_per_s", a.RoleSendsPerS.Source, a.RoleSendsPerS.Assumed, a.RoleSendsPerS.Capture, &a.RoleSendsPerS.Value, false},
		{"webhook_deliveries_per_s", a.WebhookDeliveriesPerS.Source, a.WebhookDeliveriesPerS.Assumed, a.WebhookDeliveriesPerS.Capture, a.WebhookDeliveriesPerS.Value, false},
		{"burst", a.Burst.Source, a.Burst.Assumed, a.Burst.Capture, &a.Burst.Value, false},
		{"question_map_per_s", a.QuestionMapPerS.Source, a.QuestionMapPerS.Assumed, a.QuestionMapPerS.Capture, &a.QuestionMapPerS.Value, false},
	}
	if f := a.RecipientsPerMessageByFamily; f != nil {
		fields = append(fields, profileAxisField{axisRecipientsByFamily, f.Source, f.Assumed, f.Capture, familyRecipients(f.Value), false})
	}
	if c := a.AbsentSessions; c != nil {
		fields = append(fields, profileAxisField{axisAbsentSessions, c.Source, c.Assumed, c.Capture, &c.Value, true})
	}
	if c := a.ContextsPerSession; c != nil {
		fields = append(fields, profileAxisField{axisContextsPerSession, c.Source, c.Assumed, c.Capture, c.Value, false})
	}
	if c := a.CopiedBodyBytesPerSByFamily; c != nil {
		fields = append(fields, profileAxisField{axisCopiedBodyBytes, c.Source, c.Assumed, c.Capture, c.Value, true})
	}
	return fields
}

// familyRecipients is a family histogram's value as its own type, so the fields' switches tell it
// from the histogram by recipient kind.
type familyRecipients map[string][]RecipientBucket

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

// recipientShares is the recipient count and the share of each of buckets, in their order.
func recipientShares(buckets []RecipientBucket) (values, shares []float64) {
	values, shares = make([]float64, len(buckets)), make([]float64, len(buckets))
	for i, bucket := range buckets {
		values[i], shares[i] = bucket.Recipients, bucket.Share
	}
	return values, shares
}

// topicShares is the topic count and the share of each of buckets, in their order.
func topicShares(buckets []TopicBucket) (values, shares []float64) {
	values, shares = make([]float64, len(buckets)), make([]float64, len(buckets))
	for i, bucket := range buckets {
		values[i], shares[i] = bucket.Topics, bucket.Share
	}
	return values, shares
}

// contextShares is the context count and the share of each of buckets, in their order.
func contextShares(buckets []ContextBucket) (values, shares []float64) {
	values, shares = make([]float64, len(buckets)), make([]float64, len(buckets))
	for i, bucket := range buckets {
		values[i], shares[i] = bucket.Contexts, bucket.Share
	}
	return values, shares
}

// validateFamilyHistogram refuses a family's histogram whose recipient counts are not finite and
// at least 0 or whose shares are not positive and summing to 1. A family whose every message has
// no recipient is a measured histogram, so its mean may be 0.
func validateFamilyHistogram(buckets []RecipientBucket) error {
	if len(buckets) == 0 {
		return errors.New("value must hold a non-empty distribution")
	}
	sum := 0.0
	for _, bucket := range buckets {
		if !(bucket.Recipients >= 0) || math.IsInf(bucket.Recipients, 0) || !positiveProfileNumber(bucket.Share) {
			return errors.New("recipient counts must be finite and at least 0, and shares finite and positive")
		}
		sum += bucket.Share
	}
	if math.Abs(sum-1) > 1e-6 {
		return fmt.Errorf("distribution shares sum to %g, want 1", sum)
	}
	return nil
}

func validateProfileMap(values map[string]float64, zero bool) error {
	if len(values) == 0 {
		return errors.New("value must hold a non-empty map")
	}
	for _, key := range slices.Sorted(maps.Keys(values)) {
		if strings.TrimSpace(key) == "" || !(positiveProfileNumber(values[key]) || zero && values[key] == 0) {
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
		if field.capture != "" && field.assumed != "" {
			problems = append(problems, fmt.Errorf("%s: a capture belongs beside a source, never beside an assumed basis", field.name))
		}
		var err error
		switch value := field.value.(type) {
		case *float64:
			if field.zero {
				if !(*value >= 0) || math.IsInf(*value, 0) {
					err = errors.New("value is not finite and at least 0")
				}
			} else if !positiveProfileNumber(*value) {
				err = errors.New("value is missing or is not finite and positive")
			}
		case familyRecipients:
			if len(value) == 0 {
				err = errors.New("value must hold a histogram for each subject family")
			}
			for _, family := range slices.Sorted(maps.Keys(value)) {
				if strings.TrimSpace(family) == "" {
					err = errors.Join(err, errors.New("a family name is empty"))
				}
				if e := validateFamilyHistogram(value[family]); e != nil {
					err = errors.Join(err, fmt.Errorf("%s: %w", family, e))
				}
			}
		case []ContextBucket:
			values, shares := contextShares(value)
			err = validateProfileShares(values, shares, false)
			if err == nil && slices.ContainsFunc(values, func(v float64) bool { return v < 1 }) {
				err = errors.New("a session holds at least 1 context")
			}
		case map[string]float64:
			err = validateProfileMap(value, field.zero)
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
				if e := validateProfileMap(value[route], false); e != nil {
					err = errors.Join(err, fmt.Errorf("%s: %w", route, e))
				}
			}
		}
		if err != nil {
			problems = append(problems, fmt.Errorf("%s: %w", field.name, err))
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
			case "capture":
			default:
				return fmt.Errorf("%s: unknown field %q", name, key)
			}
		}
		// A null value is a missing one, never a measured zero.
		if value == nil || value.Tag == "!!null" || (source == nil) == (assumed == nil) {
			return fmt.Errorf("%s: requires value and exactly one source or assumed basis", name)
		}
		switch name {
		case "recipients_per_message_by_kind", axisRecipientsByFamily:
			if value.Kind != yaml.MappingNode {
				return fmt.Errorf("%s: value must map names to distributions", name)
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
		case axisContextsPerSession:
			if err := checkProfileBucketYAML(name, value, "contexts"); err != nil {
				return err
			}
		}
	}
	type plainAxes ProfileAxes
	return node.Decode((*plainAxes)(a))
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
	kept := make(map[string]bool)
	for _, axis := range pf.Rules.TenTimes.Keep {
		if !slices.Contains(profileAxisNames, axis) || kept[axis] {
			return nil, fmt.Errorf("profiles: unknown or repeated ten_times keep axis %q", axis)
		}
		kept[axis] = true
	}
	for _, name := range []string{"fanout", "topics"} {
		rule, ok := pf.Rules.Stress[name]
		if !ok || !slices.Contains(profileAxisNames, rule.Axis) || !positiveProfileNumber(rule.Multiplier) {
			return nil, fmt.Errorf("profiles: stress %s requires a known axis and a finite positive multiplier", name)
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
		if err := v.Axes.validate(); err != nil {
			problems = append(problems, fmt.Errorf("profiles version %q: %w", v.Name, err))
		}
	}
	if err := errors.Join(problems...); err != nil {
		return nil, err
	}
	return &pf, nil
}

func CommittedProfiles() (*ProfilesFile, error) { return LoadProfiles(committedProfilesYAML) }

type ResolvedProfile struct {
	Version      string        `json:"version"`
	Scale        string        `json:"scale"`
	Provisional  bool          `json:"provisional"`
	BuiltFrom    string        `json:"built_from"`
	Axes         ProfileAxes   `json:"axes"`
	NativeInputs *NativeInputs `json:"native_inputs,omitempty"`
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
	resolved := ResolvedProfile{Version: version.Name, Scale: scale, Provisional: version.Provisional, BuiltFrom: version.BuiltFrom, Axes: version.Axes, NativeInputs: version.NativeInputs}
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
	if f := version.Axes.RecipientsPerMessageByFamily; f != nil {
		copied := *f
		copied.Value = make(map[string][]RecipientBucket, len(f.Value))
		for family, buckets := range f.Value {
			copied.Value[family] = slices.Clone(buckets)
		}
		a.RecipientsPerMessageByFamily = &copied
	}
	if c := version.Axes.AbsentSessions; c != nil {
		copied := *c
		a.AbsentSessions = &copied
	}
	if c := version.Axes.ContextsPerSession; c != nil {
		copied := *c
		copied.Value = slices.Clone(c.Value)
		a.ContextsPerSession = &copied
	}
	if c := version.Axes.CopiedBodyBytesPerSByFamily; c != nil {
		copied := *c
		copied.Value = maps.Clone(c.Value)
		a.CopiedBodyBytesPerSByFamily = &copied
	}
	fields := a.fields()
	for _, axis := range slices.Sorted(maps.Keys(axisMultipliers)) {
		if !slices.ContainsFunc(fields, func(f profileAxisField) bool { return f.name == axis }) {
			return ResolvedProfile{}, fmt.Errorf("profiles: version %s holds no axis %s to multiply", version.Name, axis)
		}
	}
	for _, field := range fields {
		factor := multiplier
		if slices.Contains(pf.Rules.TenTimes.Keep, field.name) {
			factor = 1
		}
		if extra, ok := axisMultipliers[field.name]; ok {
			factor *= extra
		}
		unstressed := factor
		if isStress && stress.Axis == field.name {
			factor *= stress.Multiplier
		}
		switch value := field.value.(type) {
		case *float64:
			*value *= factor
		case map[string]float64:
			for key := range value {
				value[key] *= factor
			}
		case map[string][]RecipientBucket:
			for _, buckets := range value {
				for i := range buckets {
					buckets[i].Recipients *= factor
				}
			}
		case familyRecipients:
			for family, buckets := range value {
				f := factor
				if slices.Contains(nativeSessionFamilies, family) {
					f = unstressed
				}
				for i := range buckets {
					buckets[i].Recipients *= f
				}
			}
		case []TopicBucket:
			for i := range value {
				value[i].Topics *= factor
			}
		case []ContextBucket:
			for i := range value {
				value[i].Contexts *= factor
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

// Schedule is an executable offered-load record, not a copy of its target measures.
// Times are offsets in [0, Duration). Churn replaces a session in the same slot,
// transferring its roles, so population and role occupancy do not change with turnover.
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
	// AbsentSessions is how many contexts each registered session that reads nothing holds, 0
	// where the profile holds no contexts_per_session; nil where it holds no absent_sessions.
	AbsentSessions []int
	// CopyBytes is the data bytes of one copy of a source of each family with copies
	// (familyCopyBytes), nil where the profile holds no copied_body_bytes_per_s_by_family.
	CopyBytes map[string]float64
}

// ProfileSession is one session; Contexts, 0 where the profile holds no contexts_per_session, is
// how many contexts it holds.
type ProfileSession struct {
	ID                   int
	Topics               int
	AnswerPolicy         string
	RegistrationInterval time.Duration
	Contexts             int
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

// ProfileMessage is one stored message. FamilyRecipients, where the profile holds a histogram of
// its family, is how many recipient sessions it is drawn to reach; Subject, set by a native run's plan, is
// the subject it is stored on there.
type ProfileMessage struct {
	At               time.Duration
	Family           string
	Recipients       []ProfileRecipients
	FamilyRecipients *int
	Subject          string
}

type ProfileRoleSend struct {
	At   time.Duration
	Role int
}
type ProfileWebhook struct {
	At           time.Duration
	Route, Event string
}

// registrationInterval keeps total registrations independent of population:
// each live session registers once per live_sessions / registrations_per_s seconds.
func registrationInterval(liveSessions, registrationsPerSec float64) time.Duration {
	return time.Duration(liveSessions / registrationsPerSec * float64(time.Second))
}

// profileRNG isolates each draw stream, so changing one axis cannot consume the
// random draws of another. Sorting map keys also makes schedules process-independent.
func profileRNG(seed int64, stream string) *rand.Rand {
	h := fnv.New64a()
	_, _ = h.Write([]byte(stream))
	return rand.New(rand.NewPCG(uint64(seed), h.Sum64()))
}

// profileTimes jitters one event within each stratum: integer event counts, not
// Poisson sampling error, determine the offered rate. Rounding is at most half an event.
func profileTimes(count int, duration time.Duration, rng *rand.Rand) []time.Duration {
	times := make([]time.Duration, count)
	for i := range times {
		times[i] = time.Duration((float64(i) + rng.Float64()) / float64(count) * float64(duration))
	}
	return times
}

func profileBucketDraws(values, shares []float64, count int, rng *rand.Rand) []int {
	draws := make([]int, count)
	phase := rng.Float64()
	bucket, cumulative := 0, shares[0]
	for i := range draws {
		q := (float64(i) + phase) / float64(count)
		for bucket < len(shares)-1 && q >= cumulative {
			bucket++
			cumulative += shares[bucket]
		}
		v := values[bucket]
		draws[i] = int(math.Floor(v))
		if rng.Float64() < v-math.Floor(v) {
			draws[i]++
		}
	}
	rng.Shuffle(len(draws), func(i, j int) { draws[i], draws[j] = draws[j], draws[i] })
	return draws
}

// familyCopyBytes is the data bytes of one copy of a source of each family with copies that a's
// copied_body_bytes_per_s_by_family names: the family's copied bytes a second over κ_f, its copies
// a second, which are its stored_per_s_by_family times the mean of its
// recipients_per_message_by_family, in the sessions a schedule draws. It refuses a family that
// copies bytes with no copies, and a family with copies the axis names no bytes of. It is nil where
// a holds no copied_body_bytes_per_s_by_family.
func familyCopyBytes(a *ProfileAxes) (map[string]float64, error) {
	copied := a.CopiedBodyBytesPerSByFamily
	if copied == nil {
		return nil, nil
	}
	copies := map[string]float64{}
	if f := a.RecipientsPerMessageByFamily; f != nil {
		for family, buckets := range f.Value {
			mean := 0.0
			for _, bucket := range buckets {
				mean += bucket.Recipients * bucket.Share
			}
			copies[family] = a.StoredPerSByFamily.Value[family] * mean
		}
	}
	sizes := map[string]float64{}
	var problems []error
	for _, family := range slices.Sorted(maps.Keys(copies)) {
		if copies[family] == 0 {
			continue
		}
		rate, named := copied.Value[family]
		if !named {
			problems = append(problems, fmt.Errorf("%s[%s] is missing: the family's %g copies a second carry bytes", axisCopiedBodyBytes, family, copies[family]))
			continue
		}
		sizes[family] = rate / copies[family]
	}
	for _, family := range slices.Sorted(maps.Keys(copied.Value)) {
		if copied.Value[family] > 0 && copies[family] == 0 {
			problems = append(problems, fmt.Errorf("%s[%s] is %g bytes a second, and the family has no copies", axisCopiedBodyBytes, family, copied.Value[family]))
		}
	}
	return sizes, errors.Join(problems...)
}

// scheduleSessions are the sessions a schedule of a holds (BuildSchedule): its live sessions, and
// its absent ones, none where a names no absent_sessions.
func scheduleSessions(a *ProfileAxes) (live, absent int) {
	live = int(math.Round(a.LiveSessions.Value))
	if c := a.AbsentSessions; c != nil {
		absent = int(math.Round(c.Value))
	}
	return live, absent
}

// scheduleSessionDraws are the draws seed's streams make of a's sessions: each of the n live
// sessions' topic count (session-topics) and contexts (session-contexts, nil where a holds no
// contexts_per_session), and each of the absent sessions' contexts (absent-contexts, nil where a
// holds no absent_sessions, and 0 each where it holds no contexts_per_session).
func scheduleSessionDraws(a *ProfileAxes, seed int64, n, absent int) (topics, contexts, absentContexts []int) {
	values, shares := topicShares(a.TopicsPerSession.Value)
	topics = profileBucketDraws(values, shares, n, profileRNG(seed, "session-topics"))
	if c := a.ContextsPerSession; c != nil {
		values, shares := contextShares(c.Value)
		contexts = profileBucketDraws(values, shares, n, profileRNG(seed, "session-contexts"))
	}
	if a.AbsentSessions != nil {
		absentContexts = make([]int, absent)
		if c := a.ContextsPerSession; c != nil {
			values, shares := contextShares(c.Value)
			absentContexts = profileBucketDraws(values, shares, absent, profileRNG(seed, "absent-contexts"))
		}
	}
	return topics, contexts, absentContexts
}

// BuildSchedule redistributes stored messages between minutes to produce the
// requested busiest minute without adding messages to the steady-window mean.
// A duration shorter than a minute, or a peak below the required mean, cannot
// represent both quantities and is refused rather than silently coupling them.
func BuildSchedule(resolved ResolvedProfile, seed int64, duration time.Duration) (Schedule, error) {
	if seed == 0 {
		return Schedule{}, errors.New("profiles schedule: seed must not be zero")
	}
	if duration < time.Minute {
		return Schedule{}, errors.New("profiles schedule: duration must contain a complete burst minute")
	}
	a := &resolved.Axes
	if err := a.validate(); err != nil {
		return Schedule{}, err
	}
	copyBytes, err := familyCopyBytes(a)
	if err != nil {
		return Schedule{}, fmt.Errorf("profiles schedule: %w", err)
	}
	s := Schedule{Version: resolved.Version, Scale: resolved.Scale, Seed: seed, Duration: duration, CopyBytes: copyBytes}
	n, absent := scheduleSessions(a)
	roles := int(math.Round(a.RolesHeld.Value))
	interval := registrationInterval(float64(n), a.RegistrationsPerS.Value)
	if n < 1 || roles < 1 || interval < 1 {
		return Schedule{}, errors.New("profiles schedule: sessions, roles, and registration interval must be representable")
	}
	topics, contexts, absentContexts := scheduleSessionDraws(a, seed, n, absent)
	answers := [...]string{"received", "progress", "done", "nak"}
	answerRNG := profileRNG(seed, "answers")
	s.Sessions = make([]ProfileSession, n)
	for i := range s.Sessions {
		s.Sessions[i] = ProfileSession{ID: i, Topics: topics[i], AnswerPolicy: answers[answerRNG.IntN(len(answers))], RegistrationInterval: interval}
		if contexts != nil {
			s.Sessions[i].Contexts = contexts[i]
		}
	}
	s.AbsentSessions = absentContexts
	// Role i is held by session i (modulo the sessions), so a session that a stepped run carries
	// from step to step keeps its roles at every scale whose roles do not outnumber its sessions.
	s.Roles = make([]ProfileRole, roles)
	for i := range s.Roles {
		s.Roles[i] = ProfileRole{i, i % n}
	}
	churnRNG := profileRNG(seed, "churn")
	for _, at := range profileTimes(int(math.Round(a.SessionStartsAndEndsPerMin.Value*duration.Minutes())), duration, churnRNG) {
		s.Churn = append(s.Churn, ProfileChurn{at, churnRNG.IntN(n)})
	}
	registrationRNG := profileRNG(seed, "registration-times")
	values, shares := topicShares(a.TopicsPerSession.Value)
	phase := registrationRNG.Float64()
	order := registrationRNG.Perm(n)
	for i, session := range order {
		start := time.Duration((float64(i) + phase) / float64(n) * float64(interval))
		for at := start; at < duration; {
			s.Registrations = append(s.Registrations, ProfileRegistration{At: at, Session: session})
			if duration-at <= interval {
				break
			}
			at += interval
		}
	}
	slices.SortFunc(s.Registrations, func(a, b ProfileRegistration) int { return cmp.Compare(a.At, b.At) })
	registrationTopics := profileBucketDraws(values, shares, len(s.Registrations), profileRNG(seed, "registration-topics"))
	for i := range s.Registrations {
		s.Registrations[i].Topics = registrationTopics[i]
	}
	var families []string
	for _, family := range slices.Sorted(maps.Keys(a.StoredPerSByFamily.Value)) {
		count := int(math.Round(a.StoredPerSByFamily.Value[family] * duration.Seconds()))
		for range count {
			families = append(families, family)
		}
	}
	burst := int(math.Round(a.Burst.Value))
	minuteCount := int((duration-1)/time.Minute) + 1
	burstRNG := profileRNG(seed, "burst-minute")
	burstMinute := burstRNG.IntN(int(duration / time.Minute))
	remainingDuration := duration - time.Minute
	if len(families) < burst || (remainingDuration == 0 && len(families) != burst) {
		return Schedule{}, errors.New("profiles schedule: burst minute exceeds the available stored messages")
	}
	minuteCounts := make([]int, minuteCount)
	minuteCounts[burstMinute] = burst
	var elapsed time.Duration
	assigned := 0
	for minute := range minuteCounts {
		if minute == burstMinute {
			continue
		}
		span := min(time.Minute, duration-time.Duration(minute)*time.Minute)
		elapsed += span
		cumulative := int(math.Round(float64(len(families)-burst) * float64(elapsed) / float64(remainingDuration)))
		minuteCounts[minute] = cumulative - assigned
		assigned = cumulative
		if minuteCounts[minute] > burst {
			return Schedule{}, errors.New("profiles schedule: burst is below the busiest minute required by stored_per_s_by_family")
		}
	}
	messageRNG := profileRNG(seed, "message-times")
	messageRNG.Shuffle(len(families), func(i, j int) { families[i], families[j] = families[j], families[i] })
	s.Messages = make([]ProfileMessage, 0, len(families))
	for minute, count := range minuteCounts {
		start := time.Duration(minute) * time.Minute
		for _, at := range profileTimes(count, min(time.Minute, duration-start), messageRNG) {
			s.Messages = append(s.Messages, ProfileMessage{At: start + at, Family: families[len(s.Messages)]})
		}
	}
	kinds := slices.Sorted(maps.Keys(a.RecipientsPerMessageByKind.Value))
	for i := range s.Messages {
		s.Messages[i].Recipients = make([]ProfileRecipients, len(kinds))
	}
	for k, kind := range kinds {
		values, shares := recipientShares(a.RecipientsPerMessageByKind.Value[kind])
		universe := 1
		for _, v := range values {
			universe = max(universe, int(math.Ceil(v)))
		}
		if kind == "session" {
			universe = n
		} else if kind == "role" {
			universe = roles
		}
		rng := profileRNG(seed, "recipients/"+kind)
		counts := profileBucketDraws(values, shares, len(s.Messages), rng)
		for i, count := range counts {
			if count > universe {
				return Schedule{}, fmt.Errorf("profiles schedule: %s recipients %d exceed eligible population %d", kind, count, universe)
			}
			ids := make([]int, count)
			start := rng.IntN(universe)
			for j := range ids {
				ids[j] = (start + j) % universe
			}
			// Explicit recipient counts, not population or topic counts, choose fanout.
			s.Messages[i].Recipients[k] = ProfileRecipients{kind, ids}
		}
	}
	if f := a.RecipientsPerMessageByFamily; f != nil {
		byFamily := map[string][]int{}
		for i, message := range s.Messages {
			byFamily[message.Family] = append(byFamily[message.Family], i)
		}
		for _, family := range slices.Sorted(maps.Keys(byFamily)) {
			buckets, ok := f.Value[family]
			if !ok {
				continue
			}
			values, shares := recipientShares(buckets)
			draws := profileBucketDraws(values, shares, len(byFamily[family]), profileRNG(seed, "recipients-by-family/"+family))
			for j, i := range byFamily[family] {
				s.Messages[i].FamilyRecipients = &draws[j]
			}
		}
	}
	roleSendRNG := profileRNG(seed, "role-sends")
	for _, at := range profileTimes(int(math.Round(a.RoleSendsPerS.Value*duration.Seconds())), duration, roleSendRNG) {
		s.RoleSends = append(s.RoleSends, ProfileRoleSend{at, roleSendRNG.IntN(roles)})
	}
	for _, route := range slices.Sorted(maps.Keys(a.WebhookDeliveriesPerS.Value)) {
		for _, event := range slices.Sorted(maps.Keys(a.WebhookDeliveriesPerS.Value[route])) {
			rng := profileRNG(seed, "webhooks/"+route+"/"+event)
			for _, at := range profileTimes(int(math.Round(a.WebhookDeliveriesPerS.Value[route][event]*duration.Seconds())), duration, rng) {
				s.Webhooks = append(s.Webhooks, ProfileWebhook{at, route, event})
			}
		}
	}
	slices.SortFunc(s.Webhooks, func(a, b ProfileWebhook) int { return cmp.Compare(a.At, b.At) })
	s.QuestionMaps = profileTimes(int(math.Round(a.QuestionMapPerS.Value*duration.Seconds())), duration, profileRNG(seed, "question-map"))
	return s, nil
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
	Burst                      float64                       `json:"burst"`
	QuestionMapPerS            float64                       `json:"question_map_per_s"`
	KeepAlivesPerS             float64                       `json:"keep_alives_per_s"`
	// The native path's axes, each absent where the profile holds none.
	RecipientsPerMessageByFamily map[string]OfferedHistogram `json:"recipients_per_message_by_family,omitempty"`
	AbsentSessions               *float64                    `json:"absent_sessions,omitempty"`
	ContextsPerSession           *float64                    `json:"contexts_per_session,omitempty"`
	CopiedBodyBytesPerSByFamily  map[string]float64          `json:"copied_body_bytes_per_s_by_family,omitempty"`
}

// OfferedHistogram is the recipients a family's messages were offered to: each count's share of
// the family's messages, by ascending count, and their mean.
type OfferedHistogram struct {
	Mean    float64           `json:"mean"`
	Buckets []RecipientBucket `json:"buckets"`
}

// offeredHistogram is the histogram of counts.
func offeredHistogram(counts []int) OfferedHistogram {
	byCount := map[int]int{}
	total := 0
	for _, count := range counts {
		byCount[count]++
		total += count
	}
	h := OfferedHistogram{Mean: float64(total) / float64(len(counts)), Buckets: []RecipientBucket{}}
	for _, count := range slices.Sorted(maps.Keys(byCount)) {
		h.Buckets = append(h.Buckets, RecipientBucket{Recipients: float64(count), Share: float64(byCount[count]) / float64(len(counts))})
	}
	return h
}

// MeasureOffered uses only generated populations, assignments and in-window
// events. No resolved target is stored in Schedule or consulted by this method.
func (s Schedule) MeasureOffered() OfferedMeasures {
	m := OfferedMeasures{
		StoredPerSByFamily:         make(map[string]float64),
		RecipientsPerMessageByKind: make(map[string]float64),
		WebhookDeliveriesPerS:      make(map[string]map[string]float64),
	}
	if s.Duration <= 0 {
		return m
	}
	seconds := s.Duration.Seconds()
	// Paired end/start churn preserves each slot and transfers each role at once.
	// Thus every 10-second population sample sees these actual assignments.
	m.LiveSessions = float64(len(s.Sessions))
	m.RolesHeld = float64(len(s.Roles))
	for _, churn := range s.Churn {
		if churn.At >= 0 && churn.At < s.Duration {
			m.SessionStartsAndEndsPerMin.Starts++
			m.SessionStartsAndEndsPerMin.Ends++
		}
	}
	m.SessionStartsAndEndsPerMin.Starts /= s.Duration.Minutes()
	m.SessionStartsAndEndsPerMin.Ends /= s.Duration.Minutes()
	for _, registration := range s.Registrations {
		if registration.At >= 0 && registration.At < s.Duration {
			m.RegistrationsPerS++
			m.TopicsPerSession += float64(registration.Topics)
		}
	}
	if m.RegistrationsPerS > 0 {
		m.TopicsPerSession /= m.RegistrationsPerS
	}
	m.RegistrationsPerS /= seconds
	minutes := make(map[time.Duration]int)
	messages := 0.0
	familyCounts := map[string][]int{}
	if s.CopyBytes != nil {
		m.CopiedBodyBytesPerSByFamily = map[string]float64{}
	}
	for _, message := range s.Messages {
		if message.At < 0 || message.At >= s.Duration {
			continue
		}
		messages++
		m.StoredPerSByFamily[message.Family]++
		minute := message.At / time.Minute
		minutes[minute]++
		m.Burst = max(m.Burst, float64(minutes[minute]))
		for _, recipients := range message.Recipients {
			m.RecipientsPerMessageByKind[recipients.Kind] += float64(len(recipients.IDs))
		}
		if message.FamilyRecipients != nil {
			familyCounts[message.Family] = append(familyCounts[message.Family], *message.FamilyRecipients)
		}
		if m.CopiedBodyBytesPerSByFamily != nil {
			copies := 0
			if message.FamilyRecipients != nil {
				copies = *message.FamilyRecipients
			}
			m.CopiedBodyBytesPerSByFamily[message.Family] += s.CopyBytes[message.Family] * float64(copies)
		}
	}
	if len(familyCounts) > 0 {
		m.RecipientsPerMessageByFamily = map[string]OfferedHistogram{}
		for family, counts := range familyCounts {
			m.RecipientsPerMessageByFamily[family] = offeredHistogram(counts)
		}
	}
	if s.AbsentSessions != nil {
		m.AbsentSessions = new(float64(len(s.AbsentSessions)))
	}
	if contexts := 0; len(s.Sessions) > 0 && s.Sessions[0].Contexts > 0 {
		for _, session := range s.Sessions {
			contexts += session.Contexts
		}
		m.ContextsPerSession = new(float64(contexts) / float64(len(s.Sessions)))
	}
	for family := range m.StoredPerSByFamily {
		m.StoredPerSByFamily[family] /= seconds
	}
	for family := range m.CopiedBodyBytesPerSByFamily {
		m.CopiedBodyBytesPerSByFamily[family] /= seconds
	}
	for kind := range m.RecipientsPerMessageByKind {
		m.RecipientsPerMessageByKind[kind] /= messages
	}
	for _, send := range s.RoleSends {
		if send.At >= 0 && send.At < s.Duration {
			m.RoleSendsPerS++
		}
	}
	m.RoleSendsPerS /= seconds
	for _, webhook := range s.Webhooks {
		if webhook.At >= 0 && webhook.At < s.Duration {
			if m.WebhookDeliveriesPerS[webhook.Route] == nil {
				m.WebhookDeliveriesPerS[webhook.Route] = make(map[string]float64)
			}
			m.WebhookDeliveriesPerS[webhook.Route][webhook.Event]++
		}
	}
	for _, events := range m.WebhookDeliveriesPerS {
		for event := range events {
			events[event] /= seconds
		}
	}
	for _, at := range s.QuestionMaps {
		if at >= 0 && at < s.Duration {
			m.QuestionMapPerS++
		}
	}
	m.QuestionMapPerS /= seconds
	return m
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
		case familyRecipients:
			for family, buckets := range value {
				for statistic, number := range profileDistributionStatistics(recipientShares(buckets)) {
					values[family+"/"+statistic] = number
				}
			}
		case []TopicBucket:
			values = profileDistributionStatistics(topicShares(value))
		case []ContextBucket:
			values = profileDistributionStatistics(contextShares(value))
		case map[string]map[string]float64:
			for route, events := range value {
				for event, number := range events {
					values[route+"/"+event] = number
				}
			}
		}
		stats[field.name] = values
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
		if busiest && (q.ID == "T1" || q.ID == "T14") {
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
	// The native path's axes come from readings of their own, not the traffic table.
	comparisons := make([]AxisComparison, 0, len(listenerProfileAxisNames))
	for _, axis := range listenerProfileAxisNames {
		actual := observed[axis]
		if len(actual) == 0 {
			return nil, fmt.Errorf("traffic: missing %s", axis)
		}
		comparison := AxisComparison{Axis: axis, Profile: make(map[string]float64), Traffic: actual, RelativeDifferences: make(map[string]float64)}
		// Distribution readings may report a subset of mean/quantiles/max; compare
		// every statistic supplied, but require each recipient kind to be represented.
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
	if len(args) > 0 && args[0] == "from-queries" {
		return runFromQueries(args[1:], output)
	}
	if len(args) == 0 || (args[0] != "show" && args[0] != "compare") {
		return errors.New("usage: envoy-profiles show -version <v> [-scale <1|10|fanout|topics>] [-profiles <path>]; envoy-profiles compare -version <v> -traffic <file> [-profiles <path>]; " + fromQueriesUsage)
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
