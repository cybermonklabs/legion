//go:build natslive

// The presence vectors, packages/contracts/fixtures/envoy-native/presence.json, which
// src/envoy-native-records.test.ts runs too.

package native_test

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// recordVector is a valid record vector: its key, the bytes Go's encoder writes and the record a
// decoder reads from them, kept as JSON so that each test reads it apart from the codec.
type recordVector struct {
	Name   string          `json:"name"`
	SID    string          `json:"sid"`
	Ctx    string          `json:"ctx"`
	Key    string          `json:"key"`
	Value  string          `json:"value"`
	Record json.RawMessage `json:"record"`
}

// refusedVector is a value every decoder of its record refuses, for its reason where it names one.
type refusedVector struct {
	Kind   string      `json:"kind"`
	Name   string      `json:"name"`
	Value  string      `json:"value"`
	Splice *byteSplice `json:"splice"`
	Reason string      `json:"reason"`
}

func (v refusedVector) body() []byte {
	return spliced(v.Value, v.Splice)
}

// byteSplice is raw bytes a refused vector puts in place of the first At of its text: bytes that
// are not UTF-8, which a fixture's JSON string cannot hold. src/envoy-native-vectors.test-support.ts
// reads it alike.
type byteSplice struct {
	At    string `json:"at"`
	Bytes []byte `json:"bytes"`
}

// spliced is text with s's bytes in place of its first s.At, and text itself where s is nil.
func spliced(text string, s *byteSplice) []byte {
	if s == nil {
		return []byte(text)
	}
	return bytes.Replace([]byte(text), []byte(s.At), s.Bytes, 1)
}

// refusedFor reports whether err refuses a vector whose reason is reason: any refusal where the
// vector names none, else one whose text ends with it.
func refusedFor(err error, reason string) bool {
	return err != nil && strings.HasSuffix(err.Error(), reason)
}

// fields is a vector's record as plain JSON values, to compare with what a decoder read.
func fields(t *testing.T, raw json.RawMessage) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("decode a vector's record: %v", err)
	}
	return m
}

// texts is a list as plain JSON values.
func texts(list []string) []any {
	out := make([]any, len(list))
	for i, s := range list {
		out[i] = s
	}
	return out
}

// presenceFields is what DecodePresence read, as plain JSON values in the record's names.
func presenceFields(p native.Presence) map[string]any {
	m := map[string]any{
		"protocol":           float64(native.PresenceProtocol),
		"session_id":         p.SessionID,
		"client_instance_id": p.ClientInstanceID,
		"instance_missing":   p.InstanceMissing(),
		"plugin":             p.Plugin,
		"plugin_version":     p.PluginVersion,
		"machine_id":         p.MachineID,
		"host":               p.Host,
		"dir":                p.Dir,
		"title":              p.Title,
		"capabilities":       texts(p.Capabilities),
	}
	if place := p.TmuxPlace; place != nil {
		tmux := map[string]any{
			"socket":       place.Socket,
			"server_pid":   place.ServerPID,
			"session_name": place.SessionName,
			"window_id":    place.WindowID,
			"window_index": float64(place.WindowIndex),
			"window_name":  place.WindowName,
			"pane_id":      place.PaneID,
			"pane_index":   float64(place.PaneIndex),
			"zoomed":       place.Zoomed,
		}
		if place.Layout != "" {
			tmux["layout"] = place.Layout
		}
		m["tmux_place"] = tmux
	}
	return m
}

// Each presence decodes to its record and encodes back to its exact bytes; two instances of one
// session have two keys, and a missing instance id keeps <sid>._ and instance_missing with no id
// made up; every refused value, a client timestamp among them, is refused, for its reason where it
// names one, a body that is not UTF-8 and two unknown fields among them; and a refusal names the
// first of two unknown fields in sorted order on every read, whatever order Go's map yields.
func TestPresenceVectors(t *testing.T) {
	t.Parallel()
	var vectors struct {
		Valid   []recordVector  `json:"valid"`
		Refused []refusedVector `json:"refused"`
	}
	readVectors(t, "presence", &vectors)
	atLeast(t, "presences", len(vectors.Valid), 4)
	atLeast(t, "presence refusals", len(vectors.Refused), 22)
	keys := map[string]string{}
	for _, row := range vectors.Valid {
		p, err := native.DecodePresence([]byte(row.Value))
		if err != nil {
			t.Errorf("%s: DecodePresence = %v", row.Name, err)
			continue
		}
		if got, want := presenceFields(p), fields(t, row.Record); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: DecodePresence read %v, want %v", row.Name, got, want)
		}
		if key, err := native.PresenceKey(p.SessionID, p.ClientInstanceID); err != nil || key != row.Key {
			t.Errorf("%s: PresenceKey = %q, %v; want %q", row.Name, key, err, row.Key)
		}
		if other, taken := keys[row.Key]; taken {
			t.Errorf("%s and %s share the key %s", row.Name, other, row.Key)
		}
		keys[row.Key] = row.Name
		if raw, err := native.EncodePresence(p); err != nil || string(raw) != row.Value {
			t.Errorf("%s: EncodePresence = %s, %v; want %s", row.Name, raw, err, row.Value)
		}
	}
	for _, row := range vectors.Refused {
		if p, err := native.DecodePresence(row.body()); !refusedFor(err, row.Reason) {
			t.Errorf("%s: DecodePresence = %+v, %v; want a refusal %s", row.Name, p, err, row.Reason)
		}
	}
	t.Run("two unknown fields are refused for the first in sorted order", func(t *testing.T) {
		raw := []byte(strings.Replace(vectors.Valid[0].Value, "{", `{"zz":1,"aa":1,`, 1))
		for range 64 {
			if _, err := native.DecodePresence(raw); err == nil || !strings.HasSuffix(err.Error(), "unknown field aa") {
				t.Fatalf("DecodePresence = %v, want the refusal of unknown field aa", err)
			}
		}
	})
}
