package rolelease_test

import (
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/envoy/rolelease"
)

func TestKeysOfSuspendedRolesFollowTheLeases(t *testing.T) {
	lines := map[string][]string{
		"suspended":                                    {"write"},
		"suspended, seen now":                          {"write"},
		"suspended, presence unread":                   {"write"},
		"suspended, handed back 1 h ago":               {"write"},
		"key, mark ended 300 s ago":                    {"delete"},
		"key, no mark":                                 {"note"},
		"key, no mark, noted 300 s ago":                {"delete"},
		"key and lease of one, no mark":                {"note"},
		"key and lease of one, noted 300 s ago":        {"delete"},
		"key of a former holder, released":             {"delete"},
		"key and lease of one, suspended":              {"write"},
		"read service away, key, mark ended 300 s ago": {"delete"},
	}
	for state := range states {
		if _, ok := lines[state]; !ok {
			lines[state] = []string{"keep"}
		}
	}
	tidies := map[string]rolelease.Tidy{"keep": rolelease.Keep, "write": rolelease.Write, "delete": rolelease.Delete}
	want := rolelease.SuspendedRole{Role: architect, Session: "s1", Process: "p1", Principal: "ann", Owner: "watch-1", Sees: seeing("ACME"), Epoch: oldEpoch, Mark: "mark-5"}
	table(t, []string{"key"}, lines, func(t *testing.T, f rolelease.Facts, _, word string) {
		key, tidy := rolelease.TidyKey(f)
		if word == "note" {
			if noted := *f.Key; tidy != rolelease.Write || !key.EndedAt.Equal(now) || key.Epoch != noted.Epoch || key.Mark != noted.Mark {
				t.Errorf("%v with %+v, want %+v with the time", tidy, key, noted)
			}
			return
		}
		if tidy != tidies[word] || tidy == rolelease.Write && !reflect.DeepEqual(key, want) {
			t.Errorf("%v with %+v, want %s", tidy, key, word)
		}
		if tidy != rolelease.Write {
			return
		}
		f.Key = &key
		if again, tidy := rolelease.TidyKey(f); tidy != rolelease.Keep {
			t.Errorf("a second pass: %v with %+v", tidy, again)
		}
		f.Mark.ID = "mark-6"
		if again, tidy := rolelease.TidyKey(f); tidy != rolelease.Write || again.Mark != "mark-6" {
			t.Errorf("the session is suspended again: %v with %+v", tidy, again)
		}
	})
	ofS2 := func(l *rolelease.Lease) { l.Holder.Session = "s2" }
	for what, row := range map[string]struct {
		f    rolelease.Facts
		tidy rolelease.Tidy
	}{
		"another session holds the role":                             {facts(heldBy(ofS2), keyOfS1), rolelease.Delete},
		"another session holds it, and nobody knows its mark":        {facts(heldBy(ofS2), keyOfS1, markUnknown), rolelease.Delete},
		"another suspended session holds it":                         {facts(heldBy(ofS2), keyOfS1, suspended), rolelease.Write},
		"the session claimed, and its mark has just ended":           {facts(heldBy(), keyOfS1, markEnded(minute)), rolelease.Keep},
		"the session claimed, and its mark ended a while ago":        {facts(heldBy(), keyOfS1, markEnded(time.Hour)), rolelease.Delete},
		"the session released the role, and its mark has just ended": {facts(released(ago(minute), time.Time{}), keyOfS1, markEnded(minute)), rolelease.Delete},
	} {
		if key, tidy := rolelease.TidyKey(row.f); tidy != row.tidy || tidy == rolelease.Write && key.Session != "s2" {
			t.Errorf("%s: %v with %+v", what, tidy, key)
		}
	}
}

func TestWhichKeyKeepsARole(t *testing.T) {
	key := func(change func(k *rolelease.SuspendedRole)) func(*rolelease.Facts) {
		return func(f *rolelease.Facts) {
			f.Key = &rolelease.SuspendedRole{
				Role: f.Lease.Role, Session: f.Lease.Holder.Session, Process: f.Lease.Holder.Process, Principal: f.Lease.Holder.Principal,
				Owner: f.Lease.Holder.Owner, Sees: f.Lease.Holder.Sees, Epoch: f.Lease.Epoch, Mark: "mark-4",
			}
			change(f.Key)
		}
	}
	for what, row := range map[string]struct {
		f    rolelease.Facts
		kept bool
	}{
		"nobody holds it":               {facts(released(ago(minute), time.Time{}), suspended), false},
		"no key":                        {facts(heldBy(), markUnknown), false},
		"no key yet, under a mark":      {facts(heldBy(), suspended), true},
		"the key alone":                 {facts(leaseless(), keyOfS1, markUnknown), true},
		"the key says what it says":     {facts(heldBy(), key(func(*rolelease.SuspendedRole) {}), markUnknown), true},
		"another session":               {facts(heldBy(), key(func(k *rolelease.SuspendedRole) { k.Session = "s2" }), markUnknown), false},
		"another process":               {facts(heldBy(), key(func(k *rolelease.SuspendedRole) { k.Process = "p2" }), markUnknown), false},
		"another principal":             {facts(heldBy(), key(func(k *rolelease.SuspendedRole) { k.Principal = "bob" }), markUnknown), false},
		"another owner":                 {facts(heldBy(), key(func(k *rolelease.SuspendedRole) { k.Owner = "watch-2" }), markUnknown), false},
		"other projects":                {facts(heldBy(), key(func(k *rolelease.SuspendedRole) { k.Sees = seeing("CORE") }), markUnknown), false},
		"an older epoch":                {facts(heldBy(), key(func(k *rolelease.SuspendedRole) { k.Epoch-- }), markUnknown), false},
		"the end of its mark was noted": {facts(heldBy(), key(func(k *rolelease.SuspendedRole) { k.EndedAt = ago(minute) }), markUnknown), false},
	} {
		if got := row.f.Kept(); got != row.kept {
			t.Errorf("%s: kept %t, want %t", what, got, row.kept)
		}
	}
}

func TestAKeyWithoutALeaseFollowsTheNextMark(t *testing.T) {
	f := facts(leaseless(), noted(minute), suspended)
	f.Mark.ID = "mark-6"
	want := *f.Key
	want.Mark, want.EndedAt = "mark-6", time.Time{}
	if key, tidy := rolelease.TidyKey(f); tidy != rolelease.Write || !reflect.DeepEqual(key, want) {
		t.Errorf("%v with %+v, want %+v", tidy, key, want)
	}
}

func TestSuspendedRolesAreReadWholeOrNotAtAll(t *testing.T) {
	good := rolelease.SuspendedRole{Role: architect, Session: "s1", Process: "p1", Principal: "ann", Owner: "watch-1", Sees: seeing("ACME"), Epoch: oldEpoch, Mark: "mark-5"}
	changed := func(change func(*rolelease.SuspendedRole)) rolelease.SuspendedRole {
		s := good
		change(&s)
		return s
	}
	codec(t, rolelease.EncodeSuspendedRole, func(raw []byte) (rolelease.SuspendedRole, error) {
		return rolelease.DecodeSuspendedRole(architect, raw)
	},
		[]rolelease.SuspendedRole{good, changed(func(s *rolelease.SuspendedRole) { s.EndedAt = now }), changed(func(s *rolelease.SuspendedRole) { s.Process, s.Owner, s.Sees = "", "", rolelease.Visibility{} })},
		map[string]rolelease.SuspendedRole{
			"nothing":               {},
			"no session":            changed(func(s *rolelease.SuspendedRole) { s.Session = "" }),
			"no epoch":              changed(func(s *rolelease.SuspendedRole) { s.Epoch = 0 }),
			"an owner that is none": changed(func(s *rolelease.SuspendedRole) { s.Owner = "watch.1" }),
			"no mark":               changed(func(s *rolelease.SuspendedRole) { s.Mark = "" }),
			"projects out of order": changed(func(s *rolelease.SuspendedRole) { s.Sees = seeing("CORE", "ACME") }),
		})
	if key := rolelease.SuspendedKey(rolelease.Role{Project: "ACME", Name: "reviewer"}); key != "suspended.ACME.reviewer" {
		t.Errorf("the key is %q", key)
	}
	raw, err := rolelease.EncodeSuspendedRole(good)
	if err != nil {
		t.Fatal(err)
	}
	if s, err := rolelease.DecodeSuspendedRole(rolelease.Role{Project: "ACME", Name: "reviewer"}, raw); err == nil {
		t.Errorf("the key of another role is read as %+v", s)
	}
}
