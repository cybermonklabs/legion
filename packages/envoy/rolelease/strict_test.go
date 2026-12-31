package rolelease_test

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/rolelease"
)

func codec[T any](t *testing.T, encode func(T) ([]byte, error), decode func([]byte) (T, error), good []T, bad map[string]T) {
	t.Helper()
	for i, value := range good {
		raw, err := encode(value)
		if err != nil {
			t.Errorf("value %d is not written: %v", i, err)
			continue
		}
		if strings.ContainsAny(string(raw), "\r\n") {
			t.Errorf("value %d takes more than one line: %s", i, raw)
		}
		if back, err := decode(raw); err != nil || !reflect.DeepEqual(back, value) {
			t.Errorf("value %d comes back as %+v, %v\nfrom %s", i, back, err, raw)
		}
		for what, text := range damaged(t, raw) {
			if back, err := decode([]byte(text)); !errors.Is(err, rolelease.ErrUnreadable) {
				t.Errorf("value %d, %s: read as %+v, %v\nfrom %s", i, what, back, err, text)
			}
		}
	}
	for what, value := range bad {
		if raw, err := encode(value); err == nil {
			t.Errorf("%s: written as %s", what, raw)
		}
	}
}

func storesLimited[T any](t *testing.T, encode func(T) ([]byte, error), decode func([]byte) (T, error), full, limited T) {
	t.Helper()
	plain, err := encode(full)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := encode(limited)
	if err != nil {
		t.Fatal(err)
	}
	if without := strings.Replace(string(raw), `"limited":true,`, "", 1); without != string(plain) || without == string(raw) {
		t.Errorf("a limited member's record is %s, want that of a full one's with the word limited: %s", raw, plain)
	}
	if back, err := decode(raw); err != nil || !reflect.DeepEqual(back, limited) {
		t.Errorf("a limited member's record comes back as %+v, %v\nfrom %s", back, err, raw)
	}
	for _, word := range []string{"false", "null", "1"} {
		text := strings.Replace(string(raw), `"limited":true`, `"limited":`+word, 1)
		if back, err := decode([]byte(text)); !errors.Is(err, rolelease.ErrUnreadable) {
			t.Errorf("read as %+v, %v\nfrom %s", back, err, text)
		}
	}
}

func damaged(t *testing.T, raw []byte) map[string]string {
	t.Helper()
	texts := map[string]string{
		"empty": "", "no object": "[]", "cut": string(raw[:len(raw)-1]), "text behind it": string(raw) + "{}",
		"a field twice": `{"v":1,` + string(raw[1:]),
	}
	var walk func(path string, object map[string]any, write func() string)
	walk = func(path string, object map[string]any, write func() string) {
		object["other"] = 1
		texts[path+" with an unknown field"] = write()
		delete(object, "other")
		for name, value := range object {
			delete(object, name)
			texts[path+" without "+name] = write()
			object[name] = []any{[]any{}}
			texts[path+" with a list for "+name] = write()
			object[name] = value
			if inner, ok := value.(map[string]any); ok {
				walk(path+"."+name, inner, write)
			}
		}
	}
	var root map[string]any
	if err := json.Unmarshal(raw, &root); err != nil {
		t.Fatalf("%s: %v", raw, err)
	}
	write := func() string {
		text, err := json.Marshal(root)
		if err != nil {
			t.Fatal(err)
		}
		return string(text)
	}
	walk("record", root, write)
	root["v"] = 2
	texts["of version 2"] = write()
	return texts
}

func TestLeasesAreReadWholeOrNotAtAll(t *testing.T) {
	gap := ago(time.Minute)
	codec(t, rolelease.EncodeLease, func(raw []byte) (rolelease.Lease, error) { return rolelease.DecodeLease(architect, raw) },
		[]rolelease.Lease{
			heldBy(),
			heldBy(func(l *rolelease.Lease) { l.Holder.Principal = "" }),
			heldBy(func(l *rolelease.Lease) {
				l.GapAt, l.GoneAt, l.Holder.HandedBackAt = gap, ago(time.Second), gap
				l.Holder.Process, l.Holder.Context, l.Holder.Sees = "", "", seeing()
			}),
			heldBy(func(l *rolelease.Lease) { l.Holder.Sees.Known, l.Holder.Sees.Projects = false, nil }),
			released(gap, time.Time{}),
			{Role: architect, GapAt: gap},
		},
		map[string]rolelease.Lease{
			"nothing":                                    {Role: architect},
			"no role":                                    heldBy(func(l *rolelease.Lease) { l.Role = rolelease.Role{} }),
			"a holder without an epoch":                  heldBy(func(l *rolelease.Lease) { l.Epoch = 0 }),
			"an epoch above 2^53":                        heldBy(func(l *rolelease.Lease) { l.Epoch = 1 << 53 }),
			"a holder and a release":                     heldBy(func(l *rolelease.Lease) { l.ReleasedAt = gap }),
			"neither holder nor release":                 released(time.Time{}, gap),
			"a gap with a release":                       {Role: architect, GapAt: gap, ReleasedAt: gap},
			"a release whose holder went":                {Role: architect, Epoch: 1, ReleasedAt: gap, GoneAt: gap},
			"a holder without a session":                 heldBy(func(l *rolelease.Lease) { l.Holder.Session = "" }),
			"a holder with another word for its context": heldBy(func(l *rolelease.Lease) { l.Holder.Context = "ctx" }),
			"a holder that never claimed":                heldBy(func(l *rolelease.Lease) { l.Holder.ClaimedAt = time.Time{} }),
			"projects out of order":                      heldBy(func(l *rolelease.Lease) { l.Holder.Sees = seeing("CORE", "ACME") }),
			"a project twice":                            heldBy(func(l *rolelease.Lease) { l.Holder.Sees = seeing("ACME", "ACME") }),
			"what is no project":                         heldBy(func(l *rolelease.Lease) { l.Holder.Sees = seeing("acme") }),
			"a time before 1970":                         {Role: architect, GapAt: time.UnixMilli(-1)},
		})
	storesLimited(t, rolelease.EncodeLease, func(raw []byte) (rolelease.Lease, error) { return rolelease.DecodeLease(architect, raw) },
		heldBy(), heldBy(func(l *rolelease.Lease) { l.Holder.Sees.Limited = true }))
	raw, err := rolelease.EncodeLease(heldBy())
	if err != nil {
		t.Fatal(err)
	}
	if l, err := rolelease.DecodeLease(rolelease.Role{Project: "ACME", Name: "reviewer"}, raw); !errors.Is(err, rolelease.ErrUnreadable) {
		t.Errorf("the lease of another role is read as %+v, %v", l, err)
	}
}
