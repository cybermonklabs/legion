//go:build intake_harness && unix

package harness

import (
	"os"
	"reflect"
	"strconv"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/intake/proctest"
)

// ciEventsMaxBytesEnv is the run descriptor's test-only byte limit of the provisional CI sink,
// ENVOY_CI_EVENTS. The tests' declaration (proctest.CIEvents) keeps its small default for every
// ordinary rig; a native run whose prescribed CI publications exceed it names its own limit here,
// derived from measured stored bytes and the run's publication count, and the launcher provisions
// the stream with it before any program starts. No serving process changes the stream.
const ciEventsMaxBytesEnv = "INTAKE_CI_EVENTS_MAX_BYTES"

// ciEventsMaxBytes is the byte limit the launcher provisions: the option where set, else the
// descriptor's input, else zero, which keeps the declaration's.
func ciEventsMaxBytes(t testing.TB, option int64) int64 {
	t.Helper()
	if option < 0 {
		t.Fatalf("CIEventsMaxBytes %d: a byte limit is positive, or zero for the declaration's", option)
	}
	if option > 0 {
		return option
	}
	raw := os.Getenv(ciEventsMaxBytesEnv)
	if raw == "" {
		return 0
	}
	value, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || value <= 0 {
		t.Fatalf("%s=%q: a positive whole number of bytes", ciEventsMaxBytesEnv, raw)
	}
	return value
}

// ciEventsDeclaration is the stream the launcher provisions: the tests' one declaration, with
// three copies, and the run's byte limit where it names one.
func (s *Stack) ciEventsDeclaration() nats.StreamConfig {
	want := proctest.CIEvents(3)
	if s.ciEventsMaxBytes > 0 {
		want.MaxBytes = s.ciEventsMaxBytes
	}
	return want
}

// ciStreamMatches reports whether a provisioned stream holds every setting the declaration sets:
// its name, subjects, retention, storage, copies, discard policy, byte limit and duplicate window.
// The server fills the settings the declaration leaves unset with its defaults.
func ciStreamMatches(got, want nats.StreamConfig) bool {
	return got.Name == want.Name && reflect.DeepEqual(got.Subjects, want.Subjects) && got.Retention == want.Retention &&
		got.Storage == want.Storage && got.Replicas == want.Replicas && got.Discard == want.Discard &&
		got.MaxBytes == want.MaxBytes && got.Duplicates == want.Duplicates
}

// recordCIEvents records the provisional CI sink as the run provisioned it, beside the
// declaration it came from, and registers the reading of its use when the test ends. The stream
// keeps every message it accepts (limits retention, no age, discard new), so its final stored bytes
// are the run's largest use of it.
func (s *Stack) recordCIEvents(t testing.TB, v *Verdict) {
	t.Helper()
	_, js := s.Provisioning(t)
	info, err := js.StreamInfo(bus.CIEventsStream)
	if err != nil {
		t.Fatalf("read %s: %v", bus.CIEventsStream, err)
	}
	declared, want := proctest.CIEvents(3), s.ciEventsDeclaration()
	v.Assert(t, "ci-events-provisioned-before-programs", ciStreamMatches(info.Config, want), map[string]any{
		"input":                         ciEventsMaxBytesEnv,
		"declaration_max_bytes":         declared.MaxBytes,
		"selected_max_bytes":            want.MaxBytes,
		"provisioned_max_bytes":         info.Config.MaxBytes,
		"provisioned_copies":            info.Config.Replicas,
		"provisioned_discard":           info.Config.Discard.String(),
		"provisioned_retention":         info.Config.Retention.String(),
		"provisioned_duplicates":        info.Config.Duplicates.String(),
		"non_byte_settings_as_declared": ciStreamMatches(info.Config, func() nats.StreamConfig { d := declared; d.MaxBytes = info.Config.MaxBytes; return d }()),
	})
	t.Cleanup(func() {
		info, err := js.StreamInfo(bus.CIEventsStream)
		if err != nil {
			v.Assert(t, "ci-events-largest-use-read", false, map[string]any{"error": err.Error()})
			return
		}
		v.Assert(t, "ci-events-largest-use-read", info.State.Bytes <= uint64(info.Config.MaxBytes), map[string]any{
			"stored_bytes": info.State.Bytes, "messages": info.State.Msgs, "max_bytes": info.Config.MaxBytes,
			"use": float64(info.State.Bytes) / float64(info.Config.MaxBytes),
		})
	})
}
