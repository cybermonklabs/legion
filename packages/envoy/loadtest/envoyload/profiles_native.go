package envoyload

import (
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// nativeNotOffered are the axes a native run does not offer, each with its reason: the run starts
// no listener, role service or Dispatch, which serve them. The record names each as not offered,
// never as a measured zero.
var nativeNotOffered = map[string]string{
	"recipients_per_message_by_kind": "its session, role and service-durable kinds are the listener's and the role service's paths, which a native run does not start; recipients_per_message_by_family is its native measure",
	"roles_held":                     "a native run starts no role service",
	"role_sends_per_s":               "a native run starts no role service",
	"webhook_deliveries_per_s":       "a native run starts no listener",
	"question_map_per_s":             "a native run starts no Dispatch",
}

// The families of bus.SubjectFamily by the class fan-out routes them as (internal/fanout/protocol's
// Classify): a topic family reaches the contexts that follow its subject; direct mail and a sender
// notice reach the addressed session's contexts; GitHub reaches the followers its repository's
// authority permits; every other family is copied nowhere, so a native run offers it at its stored
// rate with no recipients.
var (
	nativeTopicFamilies   = []string{"dispatch", "slack", "legion", "ghostwispr", "whatsapp", "team"}
	nativeSessionFamilies = []string{"agent", "envoy_kept"}
	nativeGitHubFamily    = "github"
)

// nativeRoutedFamily reports whether fan-out copies a message of family to any context.
func nativeRoutedFamily(family string) bool {
	return slices.Contains(nativeTopicFamilies, family) || slices.Contains(nativeSessionFamilies, family) || family == nativeGitHubFamily
}

// NativeSettings are a version's native inputs as fan-out's settings table takes them.
type NativeSettings struct {
	ContextCap             int
	Replicas               int
	MailboxesSoftLimit     uint64
	NotificationsSoftLimit uint64
	ReadingAge             time.Duration
	WriterBytes            uint64
}

// RequireMeasuredNative is the native inputs of version, the version a native run reads, once it
// holds every measured input the run needs. It refuses, naming each: a provisional version; an
// axis a native run offers whose value is assumed, or that names no capture; each native axis it
// lacks; a family histogram for a family bus.SubjectFamily does not name, a stored family a routed
// class carries with no histogram, and a family fan-out copies nowhere whose histogram names a
// recipient; and each of native_inputs that is missing, has no source or capture, or is not a
// value fan-out's settings table takes. It never puts a value in place of a missing one.
func RequireMeasuredNative(version ProfileVersion) (NativeSettings, error) {
	var errs []error
	refuse := func(format string, args ...any) { errs = append(errs, fmt.Errorf(format, args...)) }
	if version.Provisional {
		refuse("version %s is provisional: a native run reads only a version built from a measured reading", version.Name)
	}
	a := &version.Axes
	for _, field := range a.fields() {
		if _, ok := nativeNotOffered[field.name]; ok {
			continue
		}
		switch {
		case strings.TrimSpace(field.assumed) != "":
			refuse("%s is assumed (%s): a native run reads only measured values", field.name, field.assumed)
		case strings.TrimSpace(field.capture) == "":
			refuse("%s names no capture of its source", field.name)
		}
	}
	if a.RecipientsPerMessageByFamily == nil {
		refuse("%s is missing: a native run reads the measured histogram of each subject family", axisRecipientsByFamily)
	}
	if a.AbsentContexts == nil {
		refuse("%s is missing: a native run reads the measured absent population", axisAbsentContexts)
	}
	if a.ContextsPerSession == nil {
		refuse("%s is missing: a native run reads the measured contexts of each session", axisContextsPerSession)
	}
	if f := a.RecipientsPerMessageByFamily; f != nil {
		families := bus.SubjectFamilies()
		for _, family := range slices.Sorted(maps.Keys(f.Value)) {
			switch {
			case !slices.Contains(families, family):
				refuse("%s names family %q, which bus.SubjectFamily does not give", axisRecipientsByFamily, family)
			case !nativeRoutedFamily(family) && slices.ContainsFunc(f.Value[family], func(b RecipientBucket) bool { return b.Recipients > 0 }):
				refuse("%s[%s] names recipients, and fan-out copies that family to no context", axisRecipientsByFamily, family)
			}
		}
		for _, family := range slices.Sorted(maps.Keys(a.StoredPerSByFamily.Value)) {
			if _, ok := f.Value[family]; !ok && nativeRoutedFamily(family) {
				refuse("%s[%s] is missing: stored_per_s_by_family stores that family, and fan-out routes it", axisRecipientsByFamily, family)
			}
		}
	}
	settings, err := nativeSettings(version.NativeInputs)
	errs = append(errs, err)
	if err := errors.Join(errs...); err != nil {
		return NativeSettings{}, fmt.Errorf("profiles version %s: %w", version.Name, err)
	}
	return settings, nil
}

// nativeSettings reads each of inputs as fan-out's settings table reads its row (cmd/fanoutproto's
// readSettings), refusing by name each that is missing, unsourced or not such a value.
func nativeSettings(inputs *NativeInputs) (NativeSettings, error) {
	if inputs == nil {
		inputs = &NativeInputs{}
	}
	var s NativeSettings
	var errs []error
	read := func(name string, input *NativeInput, parse func(string) error) {
		switch {
		case input == nil || strings.TrimSpace(input.Value) == "":
			errs = append(errs, fmt.Errorf("native_inputs.%s is missing: fan-out's setting has no default", name))
		case strings.TrimSpace(input.Source) == "" || strings.TrimSpace(input.Capture) == "":
			errs = append(errs, fmt.Errorf("native_inputs.%s needs its source and its capture", name))
		default:
			if err := parse(strings.TrimSpace(input.Value)); err != nil {
				errs = append(errs, fmt.Errorf("native_inputs.%s %q: %w", name, input.Value, err))
			}
		}
	}
	whole := func(into *int, low, high int) func(string) error {
		return func(raw string) error {
			n, err := strconv.Atoi(raw)
			if err != nil || n < low || n > high || strings.ContainsAny(raw, "+-") {
				return fmt.Errorf("want a whole number from %d to %d", low, high)
			}
			*into = n
			return nil
		}
	}
	bytes := func(into *uint64) func(string) error {
		return func(raw string) error {
			n, err := strconv.ParseUint(raw, 10, 64)
			if err != nil || n == 0 {
				return errors.New("want a positive whole number of bytes")
			}
			*into = n
			return nil
		}
	}
	read("context_cap", inputs.ContextCap, whole(&s.ContextCap, 1, native.SessionContextsMaxIDs))
	read("replicas", inputs.Replicas, whole(&s.Replicas, 1, math.MaxInt32))
	read("mailboxes_soft_limit", inputs.MailboxesSoftLimit, bytes(&s.MailboxesSoftLimit))
	read("notifications_soft_limit", inputs.NotificationsSoftLimit, bytes(&s.NotificationsSoftLimit))
	read("reading_age", inputs.ReadingAge, func(raw string) error {
		d, err := time.ParseDuration(raw)
		if err != nil || d <= 0 {
			return errors.New("want a Go duration above 0")
		}
		s.ReadingAge = d
		return nil
	})
	read("writer_bytes", inputs.WriterBytes, bytes(&s.WriterBytes))
	return s, errors.Join(errs...)
}

// checkNativeProfile refuses a resolved profile a native run cannot offer within settings, naming
// each: a session family's histogram that draws more recipients than one session's contexts can
// be (the context cap), and a session drawn more contexts than the cap.
func checkNativeProfile(profile ResolvedProfile, settings NativeSettings) error {
	var errs []error
	if f := profile.Axes.RecipientsPerMessageByFamily; f != nil {
		for _, family := range nativeSessionFamilies {
			for _, bucket := range f.Value[family] {
				if most := int(math.Ceil(bucket.Recipients)); most > settings.ContextCap {
					errs = append(errs, fmt.Errorf("%s[%s] draws up to %d recipients at scale %s, above native_inputs.context_cap %d: a message of that family reaches one session's contexts", axisRecipientsByFamily, family, most, profile.Scale, settings.ContextCap))
				}
			}
		}
	}
	if c := profile.Axes.ContextsPerSession; c != nil {
		for _, bucket := range c.Value {
			if most := int(math.Ceil(bucket.Contexts)); most > settings.ContextCap {
				errs = append(errs, fmt.Errorf("%s draws up to %d contexts at scale %s, above native_inputs.context_cap %d", axisContextsPerSession, most, profile.Scale, settings.ContextCap))
			}
		}
	}
	return errors.Join(errs...)
}
