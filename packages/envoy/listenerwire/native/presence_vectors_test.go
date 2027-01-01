//go:build natslive

package native_test

import (
	"bytes"
	"encoding/json"
	"reflect"
	"slices"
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

type ignoredMail struct {
	Name string `json:"name"`
	Mail string `json:"mail"`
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
	if mail := p.Mail; mail != nil {
		read := map[string]any{}
		if mail.MailboxID != "" {
			read["mailbox_id"] = mail.MailboxID
		}
		if mail.AtHost != nil {
			copies := map[string]any{}
			for session, seq := range mail.AtHost {
				copies[session] = float64(seq)
			}
			read["at_host"] = copies
		}
		m["mail"] = read
	}
	return m
}

func TestPresenceVectors(t *testing.T) {
	t.Parallel()
	var vectors struct {
		Valid         []recordVector  `json:"valid"`
		Mail          []recordVector  `json:"mail"`
		UnknownFields []recordVector  `json:"unknown_fields"`
		Refused       []refusedVector `json:"refused"`
		MailIgnored   []ignoredMail   `json:"mail_ignored"`
	}
	readVectors(t, "presence", &vectors)
	keys := map[string]string{}
	for _, row := range slices.Concat(vectors.Valid, vectors.Mail) {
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
	sound := vectors.Valid[0]
	for _, row := range vectors.MailIgnored {
		p, err := native.DecodePresence([]byte(strings.TrimSuffix(sound.Value, "}") + `,"mail":` + row.Mail + "}"))
		if err != nil {
			t.Errorf("%s: DecodePresence = %v, want the presence with no mail", row.Name, err)
			continue
		}
		if got, want := presenceFields(p), fields(t, sound.Record); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: DecodePresence read %v, want %v", row.Name, got, want)
		}
		if raw, err := native.EncodePresence(p); err != nil || string(raw) != sound.Value {
			t.Errorf("%s: EncodePresence = %s, %v; want %s", row.Name, raw, err, sound.Value)
		}
	}
}
