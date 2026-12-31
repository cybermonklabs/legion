//go:build natslive

package native_test

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

type recordVector struct {
	Name   string          `json:"name"`
	SID    string          `json:"sid"`
	Ctx    string          `json:"ctx"`
	Key    string          `json:"key"`
	Value  string          `json:"value"`
	Record json.RawMessage `json:"record"`
}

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

type byteSplice struct {
	At    string `json:"at"`
	Bytes []byte `json:"bytes"`
}

func spliced(text string, s *byteSplice) []byte {
	if s == nil {
		return []byte(text)
	}
	return bytes.Replace([]byte(text), []byte(s.At), s.Bytes, 1)
}

func refusedFor(err error, reason string) bool {
	return err != nil && strings.HasSuffix(err.Error(), reason)
}

func fields(t *testing.T, raw json.RawMessage) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("decode a vector's record: %v", err)
	}
	return m
}

func texts(list []string) []any {
	out := make([]any, len(list))
	for i, s := range list {
		out[i] = s
	}
	return out
}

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
	if p.MachineLabel != "" {
		m["machine_label"] = p.MachineLabel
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

func TestPresenceVectors(t *testing.T) {
	t.Parallel()
	var vectors struct {
		Valid         []recordVector  `json:"valid"`
		UnknownFields []recordVector  `json:"unknown_fields"`
		Refused       []refusedVector `json:"refused"`
	}
	readVectors(t, "presence", &vectors)
	atLeast(t, "presences", len(vectors.Valid), 4)
	atLeast(t, "presences with an unknown field", len(vectors.UnknownFields), 4)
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
	for _, row := range vectors.UnknownFields {
		p, err := native.DecodePresence([]byte(row.Value))
		if err != nil {
			t.Errorf("%s: DecodePresence = %v", row.Name, err)
			continue
		}
		if got, want := presenceFields(p), fields(t, row.Record); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: DecodePresence read %v, want %v", row.Name, got, want)
		}
	}
	for _, row := range vectors.Refused {
		if p, err := native.DecodePresence(row.body()); !refusedFor(err, row.Reason) {
			t.Errorf("%s: DecodePresence = %+v, %v; want a refusal %s", row.Name, p, err, row.Reason)
		}
	}
}
