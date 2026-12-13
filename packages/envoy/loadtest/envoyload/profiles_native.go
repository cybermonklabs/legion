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

// NativeSettings are a version's native inputs as the run applies them: M of each reserved stream
// on the run's hub, S and fan-out's B_w of each as fan-out's settings, fan-out's declared writer
// count on each, and τ; ρ is checked and recorded only, since fan-out's admitter takes no
// clock-rate error.
type NativeSettings struct {
	ContextCap                 int
	Replicas                   int
	MailboxesHardLimit         int64
	NotificationsHardLimit     int64
	MailboxesSoftLimit         uint64
	NotificationsSoftLimit     uint64
	ReadingAge                 time.Duration
	ClockRateError             float64
	MailboxesWriterBytes       uint64
	NotificationsWriterBytes   uint64
	MailboxesFanoutWriters     uint64
	NotificationsFanoutWriters uint64
}

// fanoutWriterShortfalls refuses, by stream and path, a declared fan-out writer count below the
// writers setup starts on that stream. B_w bounds one declared writer, which is one partition
// owner on one stream, and on the read-once arm also the router's writer on ENVOY_NOTIFICATIONS
// (plan v29, decision 26); a service replica's count never stands for them.
func fanoutWriterShortfalls(setup NativeSetup, s NativeSettings) []error {
	router := uint64(0)
	if setup.Layout == NativeLayoutRouter {
		router = 1
	}
	var errs []error
	for _, w := range []struct {
		stream             string
		declared, required uint64
	}{
		{native.MailboxStream, s.MailboxesFanoutWriters, uint64(setup.Partitions)},
		{bus.Stream, s.NotificationsFanoutWriters, uint64(setup.Partitions) + router},
	} {
		if w.declared < w.required {
			errs = append(errs, fmt.Errorf("native_inputs.reserved_streams.%s.writers[%s].cells %d is below the %d fan-out writers a %s run of %d partitions starts on that stream",
				w.stream, fanoutWriterClass, w.declared, w.required, setup.Layout, setup.Partitions))
		}
	}
	return errs
}

// RequireMeasuredNative is the native inputs of version, the version a native run reads, once it
// holds every measured input the run needs. It refuses, naming each: a provisional version; an
// axis a native run offers whose value is assumed, or that names no capture; each native axis it
// lacks; a family histogram for a family bus.SubjectFamily does not name, a stored family a routed
// class carries with no histogram, and a family fan-out copies nowhere whose histogram names a
// recipient; and each of native_inputs that is missing, has no source or capture, is not a value
// fan-out's settings table takes, or is a soft limit its terms do not give (readReservedStream).
// It never puts a value in place of a missing one.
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

// nativeSettings reads inputs, refusing by name each that is missing, unsourced or not such a
// value. τ has a recorded default of 2 seconds, which the profile must still declare.
func nativeSettings(inputs *NativeInputs) (NativeSettings, error) {
	if inputs == nil {
		inputs = &NativeInputs{}
	}
	var s NativeSettings
	var errs []error
	read := func(name string, input *NativeInput, parse func(string) error) {
		raw, err := readNativeInput("native_inputs."+name, input)
		if err == nil {
			err = parse(raw)
			if err != nil {
				err = fmt.Errorf("native_inputs.%s %q: %w", name, raw, err)
			}
		}
		errs = append(errs, err)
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
	read("context_cap", inputs.ContextCap, whole(&s.ContextCap, 1, native.SessionContextsMaxIDs))
	read("replicas", inputs.Replicas, whole(&s.Replicas, 1, math.MaxInt32))
	read("reading_age", inputs.ReadingAge, func(raw string) error {
		d, err := time.ParseDuration(raw)
		if err != nil || d <= 0 {
			return errors.New("want a Go duration above 0")
		}
		s.ReadingAge = d
		return nil
	})
	read("clock_rate_error", inputs.ClockRateError, func(raw string) error {
		n, err := strconv.ParseFloat(raw, 64)
		if err != nil || n < 0 || n >= 1 || math.IsNaN(n) || math.IsInf(n, 0) {
			return errors.New("want a finite clock-rate error from 0 inclusive to 1 exclusive")
		}
		s.ClockRateError = n
		return nil
	})
	for _, stream := range slices.Sorted(maps.Keys(inputs.ReservedStreams)) {
		if stream != native.MailboxStream && stream != bus.Stream {
			errs = append(errs, fmt.Errorf("native_inputs.reserved_streams.%s: the run writes no such reserved stream", stream))
		}
	}
	mailboxes, err := readReservedStream(native.MailboxStream, inputs.ReservedStreams[native.MailboxStream])
	errs = append(errs, err)
	notifications, err := readReservedStream(bus.Stream, inputs.ReservedStreams[bus.Stream])
	errs = append(errs, err)
	s.MailboxesHardLimit, s.MailboxesSoftLimit, s.MailboxesWriterBytes, s.MailboxesFanoutWriters = mailboxes.hard, mailboxes.soft, mailboxes.writer, mailboxes.writerCells
	s.NotificationsHardLimit, s.NotificationsSoftLimit, s.NotificationsWriterBytes, s.NotificationsFanoutWriters = notifications.hard, notifications.soft, notifications.writer, notifications.writerCells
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
