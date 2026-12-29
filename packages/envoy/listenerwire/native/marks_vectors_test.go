//go:build natslive

package native_test

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

type markVectors struct {
	Types map[string]struct {
		Valid []struct {
			Name    string          `json:"name"`
			Encoded string          `json:"encoded"`
			Decoded json.RawMessage `json:"decoded"`
			Bytes   *int            `json:"bytes"`
		} `json:"valid"`
		Refused []struct {
			Name    string `json:"name"`
			Encoded string `json:"encoded"`
			Names   string `json:"names"`
		} `json:"refused"`
	} `json:"types"`
	Keys struct {
		Valid []struct {
			Key     string `json:"key"`
			Kind    string `json:"kind"`
			Owner   string `json:"owner"`
			Session string `json:"session"`
		} `json:"valid"`
		Refused []string `json:"refused"`
	} `json:"keys"`
}

type markCodec struct {
	max    int
	decode func([]byte) (any, error)
	encode func(any) ([]byte, error)
	value  func(t *testing.T, decoded json.RawMessage) any
}

func markTime(t *testing.T, text string) time.Time {
	t.Helper()
	if text == "" {
		return time.Time{}
	}
	at, err := time.Parse(time.RFC3339Nano, text)
	if err != nil {
		t.Fatalf("the vector's time %q: %v", text, err)
	}
	return at.UTC()
}

func markValue[W any](t *testing.T, decoded json.RawMessage) W {
	t.Helper()
	var wire W
	decoder := json.NewDecoder(strings.NewReader(string(decoded)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&wire); err != nil {
		t.Fatalf("the vector's decoded value %s: %v", decoded, err)
	}
	return wire
}

func codecOf[V any](max int, decode func([]byte) (V, error), encode func(V) ([]byte, error), value func(*testing.T, json.RawMessage) V) markCodec {
	return markCodec{
		max:    max,
		decode: func(raw []byte) (any, error) { return decode(raw) },
		encode: func(v any) ([]byte, error) { return encode(v.(V)) },
		value:  func(t *testing.T, decoded json.RawMessage) any { return value(t, decoded) },
	}
}

var markCodecs = map[string]markCodec{
	"Mark": codecOf(native.MarkMaxBytes, native.DecodeMark, native.EncodeMark, func(t *testing.T, decoded json.RawMessage) native.Mark {
		w := markValue[struct {
			State, ID, At, Host, Title, Reason string
		}](t, decoded)
		return native.Mark{State: w.State, ID: w.ID, At: markTime(t, w.At), Host: w.Host, Title: w.Title, Reason: w.Reason}
	}),
	"Complete": codecOf(native.CompleteMaxBytes, native.DecodeComplete, native.EncodeComplete, func(t *testing.T, decoded json.RawMessage) native.Complete {
		w := markValue[struct {
			Store     string
			OwnerGone bool `json:"owner_gone"`
		}](t, decoded)
		return native.Complete{Store: w.Store, IsOwnerGone: w.OwnerGone}
	}),
	"Answer": codecOf(native.AnswerMaxBytes, native.DecodeAnswer, native.EncodeAnswer, func(t *testing.T, decoded json.RawMessage) native.Answer {
		w := markValue[struct {
			ID, State, Since, Reason string
			UpTo                     *struct {
				Copy   uint64
				Stores string
			} `json:"up_to"`
		}](t, decoded)
		a := native.Answer{ID: w.ID, State: w.State, Since: markTime(t, w.Since), Reason: w.Reason}
		if w.UpTo != nil {
			a.UpTo = &native.MailCopy{Copy: w.UpTo.Copy, Stores: w.UpTo.Stores}
		}
		return a
	}),
	"Projects": codecOf(native.ProjectsMaxBytes, native.DecodeProjects, native.EncodeProjects, func(t *testing.T, decoded json.RawMessage) native.Projects {
		w := markValue[struct {
			ID       string
			Projects []string
		}](t, decoded)
		return native.Projects{ID: w.ID, Projects: w.Projects}
	}),
}

func TestTheMarkVectorsDecodeAndEncodeAsTheContractsDo(t *testing.T) {
	var vectors markVectors
	readVectors(t, "marks", &vectors)
	if len(vectors.Types) != len(markCodecs) {
		t.Fatalf("the shared vectors hold %d types, want the %d of the codec", len(vectors.Types), len(markCodecs))
	}
	for name, codec := range markCodecs {
		rows, ok := vectors.Types[name]
		if !ok {
			t.Fatalf("the shared vectors hold no %s", name)
		}
		atLeast(t, name+" values", len(rows.Valid), 2)
		atLeast(t, name+" refusals", len(rows.Refused), 4)
		var largest []int
		for _, row := range rows.Valid {
			t.Run(name+"/"+row.Name, func(t *testing.T) {
				want := codec.value(t, row.Decoded)
				got, err := codec.decode([]byte(row.Encoded))
				if err != nil {
					t.Fatalf("decode %s: %v", row.Encoded, err)
				}
				if !reflect.DeepEqual(got, want) {
					t.Errorf("decoded %+v, want %+v", got, want)
				}
				encoded, err := codec.encode(want)
				if err != nil || string(encoded) != row.Encoded {
					t.Errorf("encoded %s (%v), want %s", encoded, err, row.Encoded)
				}
				if len(row.Encoded) > codec.max {
					t.Errorf("the value has %d bytes, past the type's %d", len(row.Encoded), codec.max)
				}
			})
			if row.Bytes != nil {
				largest = append(largest, *row.Bytes, len(row.Encoded))
			}
		}
		if want := []int{codec.max, codec.max}; !reflect.DeepEqual(largest, want) {
			t.Errorf("%s: its largest rows give bytes %v, want one row of the type's %d", name, largest, codec.max)
		}
		for _, row := range rows.Refused {
			t.Run(name+"/refuses "+row.Name, func(t *testing.T) {
				got, err := codec.decode([]byte(row.Encoded))
				if err == nil {
					t.Fatalf("decoded %+v, want a refusal that names %q", got, row.Names)
				}
				if !strings.Contains(err.Error(), row.Names) {
					t.Errorf("refused with %q, want a refusal that names %q", err, row.Names)
				}
			})
		}
	}
}

func TestTheMarkKeysParseAndBuildAsTheContractsDo(t *testing.T) {
	var vectors markVectors
	readVectors(t, "marks", &vectors)
	atLeast(t, "mark keys", len(vectors.Keys.Valid), 5)
	atLeast(t, "texts that are no mark key", len(vectors.Keys.Refused), 10)
	build := map[string]func(owner, session string) (string, error){
		native.MarkKindMark:     native.MarkKey,
		native.MarkKindMail:     native.MailKey,
		native.MarkKindProjects: native.ProjectsKey,
		native.MarkKindRoles:    native.RolesKey,
		native.MarkKindComplete: func(owner, _ string) (string, error) { return native.CompleteKey(owner) },
	}
	for _, row := range vectors.Keys.Valid {
		want := native.MarkKeyName{Kind: row.Kind, Owner: row.Owner, Session: row.Session}
		if got, ok := native.ParseMarkKey(row.Key); !ok || got != want {
			t.Errorf("ParseMarkKey(%q) = %+v, %t; want %+v", row.Key, got, ok, want)
		}
		if got, err := build[row.Kind](row.Owner, row.Session); err != nil || got != row.Key {
			t.Errorf("the %s key of %s and %q is %q (%v), want %q", row.Kind, row.Owner, row.Session, got, err, row.Key)
		}
	}
	for _, key := range vectors.Keys.Refused {
		if got, ok := native.ParseMarkKey(key); ok || got != (native.MarkKeyName{}) {
			t.Errorf("ParseMarkKey(%q) = %+v, %t; want no key", key, got, ok)
		}
	}
	for _, refused := range []struct{ kind, owner, session string }{
		{native.MarkKindMark, "a.b", "ses_a"},
		{native.MarkKindMail, "owner", "ses_a.ses_b"},
		{native.MarkKindComplete, "owner.ses_a", ""},
	} {
		if got, err := build[refused.kind](refused.owner, refused.session); err == nil {
			t.Errorf("the %s key of %q and %q is %q, want a refusal", refused.kind, refused.owner, refused.session, got)
		}
	}
}

func TestAnEncoderRefusesAFieldItsStateDoesNotHave(t *testing.T) {
	id, at := strings.Repeat("0123456789abcdef", 2), time.Date(2026, 12, 27, 22, 0, 0, 0, time.UTC)
	if out, err := native.EncodeMark(native.Mark{State: native.MarkStateStands, ID: id, At: at, Reason: native.MarkEndResumed}); err == nil {
		t.Errorf("a standing mark with a reason encodes to %s, want a refusal", out)
	}
	for name, answer := range map[string]native.Answer{
		"waits with a copy":    {ID: id, State: native.AnswerStateWaits, Since: at, UpTo: &native.MailCopy{Copy: 1, Stores: id}},
		"none with a time":     {ID: id, State: native.AnswerStateNone, Since: at},
		"none with a reason":   {ID: id, State: native.AnswerStateNone, Reason: native.AnswerRefusalNotOwner},
		"refused with a time":  {ID: id, State: native.AnswerStateRefused, Reason: native.AnswerRefusalNotOwner, Since: at},
		"waits with no time":   {ID: id, State: native.AnswerStateWaits},
		"refused, no reason":   {ID: id, State: native.AnswerStateRefused},
		"an answer of no mark": {State: native.AnswerStateNone},
	} {
		if out, err := native.EncodeAnswer(answer); err == nil {
			t.Errorf("%s encodes to %s, want a refusal", name, out)
		}
	}
}
