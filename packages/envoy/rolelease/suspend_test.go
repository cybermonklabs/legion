package rolelease_test

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

func TestKeysOfSuspendedRolesFollowTheLeases(t *testing.T) {
	lines := map[string][]string{
		"suspended":                        {"write"},
		"suspended, seen now":              {"write"},
		"suspended, presence unread":       {"write"},
		"suspended, handed back 1 h ago":   {"write"},
		"key, mark ended 300 s ago":        {"delete"},
		"key, no mark":                     {"delete"},
		"key of a former holder, released": {"delete"},
		"key and lease of one, suspended":  {"write"},
	}
	for state := range states {
		if _, ok := lines[state]; !ok {
			lines[state] = []string{"keep"}
		}
	}
	tidies := map[string]rolelease.Tidy{"keep": rolelease.Keep, "write": rolelease.Write, "delete": rolelease.Delete}
	want := rolelease.SuspendedRole{Role: architect, Session: "s1", Process: "p1", Principal: "ann", Epoch: oldEpoch, Mark: 5}
	table(t, []string{"key"}, lines, func(t *testing.T, f rolelease.Facts, _, word string) {
		key, tidy := rolelease.TidyKey(f)
		if tidy != tidies[word] || tidy == rolelease.Write && key != want {
			t.Errorf("%v with %+v, want %s", tidy, key, word)
		}
		if tidy != rolelease.Write {
			return
		}
		f.Key = &key
		if again, tidy := rolelease.TidyKey(f); tidy != rolelease.Keep {
			t.Errorf("a second pass: %v with %+v", tidy, again)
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

func TestNoneWaitsOnlyWhenNothingWaitsThatTheMarkSees(t *testing.T) {
	mark := rolelease.Mark{Stands: rolelease.Yes, Number: 5, Sees: seeing("ACME")}
	noSight := mark
	noSight.Sees = native.Visibility{}
	own, other := unread("c1", 1, "ACME"), unread("c2", 1, "CORE")
	for _, row := range []struct {
		what   string
		mark   rolelease.Mark
		mail   []rolelease.Unread
		public rolelease.Public
		want   rolelease.Answer
	}{
		{"nothing waits", mark, nil, nobodyKnows, rolelease.Yes},
		{"a message waits", mark, []rolelease.Unread{own}, private, rolelease.No},
		{"a private one waits that the mark does not list", mark, []rolelease.Unread{other}, private, rolelease.Yes},
		{"a public one waits", mark, []rolelease.Unread{other}, everyoneSees, rolelease.No},
		{"nobody can say whether it is public", mark, []rolelease.Unread{other}, nobodyKnows, rolelease.Unknown},
		{"nobody can say, and another one waits", mark, []rolelease.Unread{other, own}, nobodyKnows, rolelease.No},
		{"nobody knows what the mark lists", noSight, []rolelease.Unread{own}, private, rolelease.Unknown},
		{"one waits that nobody can ever see", mark, []rolelease.Unread{unplaced(own)}, private, rolelease.Yes},
		{"the mark cannot be read", rolelease.Mark{}, nil, private, rolelease.Unknown},
		{"the mark has ended", rolelease.Mark{Stands: rolelease.No}, nil, private, rolelease.Unknown},
	} {
		if got := rolelease.NoneWaits(row.mark, row.mail, row.public); got != row.want {
			t.Errorf("%s: %v, want %v", row.what, got, row.want)
		}
	}
}

func TestSuspendedRolesAreReadWholeOrNotAtAll(t *testing.T) {
	good := rolelease.SuspendedRole{Role: architect, Session: "s1", Process: "p1", Principal: "ann", Epoch: oldEpoch, Mark: 5}
	changed := func(change func(*rolelease.SuspendedRole)) rolelease.SuspendedRole {
		s := good
		change(&s)
		return s
	}
	codec(t, rolelease.EncodeSuspendedRole, func(raw []byte) (rolelease.SuspendedRole, error) {
		return rolelease.DecodeSuspendedRole(architect, raw)
	},
		[]rolelease.SuspendedRole{good, changed(func(s *rolelease.SuspendedRole) { s.Process = "" })},
		map[string]rolelease.SuspendedRole{
			"nothing":      {},
			"no session":   changed(func(s *rolelease.SuspendedRole) { s.Session = "" }),
			"no principal": changed(func(s *rolelease.SuspendedRole) { s.Principal = "" }),
			"no epoch":     changed(func(s *rolelease.SuspendedRole) { s.Epoch = 0 }),
			"no mark":      changed(func(s *rolelease.SuspendedRole) { s.Mark = 0 }),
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
