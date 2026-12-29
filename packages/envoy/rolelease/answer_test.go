package rolelease_test

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

const (
	firstMark  = "11111111111111111111111111111111"
	secondMark = "22222222222222222222222222222222"
)

func answer(id, state string, since time.Time) *native.Answer {
	return &native.Answer{ID: id, State: state, Since: since}
}

// over is a reading that ends the mark with this id.
type over string

func (id over) Ends(mark string) bool { return mark == string(id) }

// An answer in this table is "none", "waits since" a time, or the one that stands.
func TestWhatTheOwnerOfAMarkHears(t *testing.T) {
	none, waits, noMark := answer(firstMark, "none", time.Time{}), answer(firstMark, "waits", ago(80*time.Hour)), answer(rolelease.NoMark, "waits", ago(2*minute))
	empty := rolelease.MarkedRole{Owner: "o1", Kept: true, Waits: rolelease.No}
	unread := rolelease.MarkedRole{Owner: "o1", Kept: true, Waits: rolelease.Yes, Since: ago(minute)}
	unsure := rolelease.MarkedRole{Owner: "o1", Kept: true, Waits: rolelease.Unknown}
	foreign := rolelease.MarkedRole{Owner: "o2", Kept: true, Waits: rolelease.Yes, Since: ago(3 * minute)}
	quiet := rolelease.AnswerInput{
		Owner: "o1", Mark: rolelease.Mark{Stands: rolelease.Yes, ID: firstMark, SetAt: ago(time.Hour)},
		Roles: []rolelease.MarkedRole{empty}, Whole: true, Served: true, Now: now,
	}
	has := func(roles ...rolelease.MarkedRole) func(*rolelease.AnswerInput) {
		return func(in *rolelease.AnswerInput) { in.Roles = roles }
	}
	mail := has(unread)
	fresh := func(in *rolelease.AnswerInput) { in.Fresh, in.Whole = true, false }
	keyless := has(rolelease.MarkedRole{Owner: "o1", Waits: rolelease.No})
	given := func(a *native.Answer) func(*rolelease.AnswerInput) {
		return func(in *rolelease.AnswerInput) { in.Given = a }
	}
	ended := func(in *rolelease.AnswerInput) {
		in.Mark = rolelease.Mark{Stands: rolelease.No, ID: firstMark, EndedAt: now, StoredAt: now, By: over(firstMark)}
	}
	unknown := func(in *rolelease.AnswerInput) { in.Mark = rolelease.Mark{} }
	missing := func(in *rolelease.AnswerInput) { in.Mark = rolelease.Mark{Stands: rolelease.No} }
	other := func(stands rolelease.Answer) func(*rolelease.AnswerInput) {
		return func(in *rolelease.AnswerInput) {
			in.Mark.Stands, in.Mark.ID, in.Mark.By = stands, secondMark, over(secondMark)
		}
	}
	spoiled := func(in *rolelease.AnswerInput) { in.Mark = rolelease.Mark{Spoiled: true} }
	ownerGone := func(in *rolelease.AnswerInput) { in.Mark.OwnerGone = true }
	notServed := func(in *rolelease.AnswerInput) { in.Served = false }
	restored := func(age time.Duration) func(*rolelease.AnswerInput) {
		return func(in *rolelease.AnswerInput) { in.RestoredAt = ago(age) }
	}
	undecodable := func(names *native.Answer) func(*rolelease.AnswerInput) {
		return func(in *rolelease.AnswerInput) { in.Given, in.Undecodable = names, true }
	}
	named := &native.Answer{ID: firstMark}
	for _, row := range []struct {
		what   string
		change []func(*rolelease.AnswerInput)
		tidy   rolelease.Tidy
		id     string
		since  time.Time
	}{
		{"nothing waits", nil, rolelease.Write, firstMark, time.Time{}},
		{"mail waits", []func(*rolelease.AnswerInput){mail}, rolelease.Write, firstMark, ago(minute)},
		{"nobody can say whether mail waits", []func(*rolelease.AnswerInput){has(unsure)}, rolelease.Keep, "", time.Time{}},
		{"the session has no role", []func(*rolelease.AnswerInput){has()}, rolelease.Write, firstMark, time.Time{}},
		{"not every role is known", []func(*rolelease.AnswerInput){func(in *rolelease.AnswerInput) { in.Whole = false }}, rolelease.Keep, "", time.Time{}},
		{"not every role is known, and mail waits", []func(*rolelease.AnswerInput){func(in *rolelease.AnswerInput) { in.Whole = false }, mail}, rolelease.Write, firstMark, ago(minute)},
		{"a role has no key", []func(*rolelease.AnswerInput){has(empty, rolelease.MarkedRole{Owner: "o1", Waits: rolelease.No})}, rolelease.Keep, "", time.Time{}},
		{"mail waits at a role without a key", []func(*rolelease.AnswerInput){has(empty, rolelease.MarkedRole{Owner: "o1", Waits: rolelease.Yes, Since: ago(minute)})}, rolelease.Write, firstMark, ago(minute)},
		{"a role names another owner", []func(*rolelease.AnswerInput){has(empty, rolelease.MarkedRole{Owner: "o2", Kept: true, Waits: rolelease.No})}, rolelease.Keep, "", time.Time{}},
		{"a role names no owner", []func(*rolelease.AnswerInput){has(empty, rolelease.MarkedRole{Kept: true, Waits: rolelease.No})}, rolelease.Keep, "", time.Time{}},
		{"mail waits at a role of another owner", []func(*rolelease.AnswerInput){has(empty, foreign)}, rolelease.Keep, "", time.Time{}},
		{"mail waits at a role of another owner alone", []func(*rolelease.AnswerInput){has(foreign)}, rolelease.Keep, "", time.Time{}},
		{"nothing waited, and a role names another owner", []func(*rolelease.AnswerInput){given(none), has(empty, rolelease.MarkedRole{Owner: "o2", Kept: true, Waits: rolelease.No})}, rolelease.Write, firstMark, now},
		{"nothing waited, and a role names no owner", []func(*rolelease.AnswerInput){given(none), has(empty, rolelease.MarkedRole{Kept: true, Waits: rolelease.No})}, rolelease.Write, firstMark, now},
		{"nothing waited, and mail waits at a role of another owner", []func(*rolelease.AnswerInput){given(none), has(empty, foreign)}, rolelease.Write, firstMark, now},
		{"mail waits at two roles, and earlier at one of another owner", []func(*rolelease.AnswerInput){has(foreign, unread, rolelease.MarkedRole{Owner: "o1", Waits: rolelease.Yes, Since: ago(2 * minute)})}, rolelease.Write, firstMark, ago(2 * minute)},
		{"mail waits beside a role that nobody can look into", []func(*rolelease.AnswerInput){has(unsure, unread, unsure)}, rolelease.Write, firstMark, ago(minute)},
		{"nothing waits beside a role that nobody can look into", []func(*rolelease.AnswerInput){has(unsure, empty)}, rolelease.Keep, "", time.Time{}},
		{"the leases were lost 299 s ago", []func(*rolelease.AnswerInput){func(in *rolelease.AnswerInput) { in.LeasesLostAt = ago(299 * time.Second) }}, rolelease.Keep, "", time.Time{}},
		{"the leases were lost 300 s ago", []func(*rolelease.AnswerInput){func(in *rolelease.AnswerInput) { in.LeasesLostAt = ago(live) }}, rolelease.Write, firstMark, time.Time{}},
		{"nothing waits, as it was told", []func(*rolelease.AnswerInput){given(none)}, rolelease.Keep, "", time.Time{}},
		{"mail waits after nothing did", []func(*rolelease.AnswerInput){given(none), mail}, rolelease.Write, firstMark, ago(minute)},
		{"nothing waits any more", []func(*rolelease.AnswerInput){given(waits)}, rolelease.Keep, "", time.Time{}},
		{"later mail waits", []func(*rolelease.AnswerInput){given(waits), mail}, rolelease.Keep, "", time.Time{}},
		{"another mark stands beside one for which mail waited", []func(*rolelease.AnswerInput){given(waits), other(rolelease.Yes)}, rolelease.Keep, "", time.Time{}},
		{"another mark stands beside one for which nothing waited", []func(*rolelease.AnswerInput){given(none), other(rolelease.Yes)}, rolelease.Keep, "", time.Time{}},
		{"another mark stands beside one for which nothing waited, and mail comes", []func(*rolelease.AnswerInput){given(none), other(rolelease.Yes), mail}, rolelease.Write, firstMark, ago(minute)},
		{"another mark stands beside one for which nothing waited, and is older than a restore", []func(*rolelease.AnswerInput){given(none), other(rolelease.Yes), restored(minute)}, rolelease.Write, firstMark, ago(minute)},
		{"another mark stands beside one for which nothing waited, and is younger than a restore", []func(*rolelease.AnswerInput){given(none), other(rolelease.Yes), restored(2 * time.Hour)}, rolelease.Keep, "", time.Time{}},
		{"another mark stands beside one for which nothing waited, and a group left", []func(*rolelease.AnswerInput){given(none), other(rolelease.Yes), notServed}, rolelease.Write, firstMark, now},
		{"another mark stands beside one for which nothing waited, and a role names another owner", []func(*rolelease.AnswerInput){given(none), other(rolelease.Yes), has(empty, foreign)}, rolelease.Write, firstMark, now},
		{"another mark stands beside the answer to no mark", []func(*rolelease.AnswerInput){given(noMark), other(rolelease.Yes)}, rolelease.Write, secondMark, time.Time{}},
		{"the mark is missing, and nothing waited", []func(*rolelease.AnswerInput){given(none), missing}, rolelease.Keep, "", time.Time{}},
		{"the mark is missing, and mail comes", []func(*rolelease.AnswerInput){given(none), missing, mail}, rolelease.Write, firstMark, ago(minute)},
		{"the mark is missing, and a group left", []func(*rolelease.AnswerInput){given(none), missing, notServed}, rolelease.Write, firstMark, now},
		{"the mark is missing, and there was a restore", []func(*rolelease.AnswerInput){given(none), missing, restored(80 * time.Hour)}, rolelease.Write, firstMark, now},
		{"the mark is missing, and a role names another owner", []func(*rolelease.AnswerInput){given(none), missing, has(empty, foreign)}, rolelease.Write, firstMark, now},
		{"the mark is missing, and mail waited", []func(*rolelease.AnswerInput){given(waits), missing, mail}, rolelease.Keep, "", time.Time{}},
		{"another mark ended, and mail comes", []func(*rolelease.AnswerInput){given(none), other(rolelease.No), mail}, rolelease.Write, firstMark, ago(minute)},
		{"a group is not with the service", []func(*rolelease.AnswerInput){notServed}, rolelease.Write, firstMark, now},
		{"a group left after nothing waited", []func(*rolelease.AnswerInput){given(none), notServed}, rolelease.Write, firstMark, now},
		{"the mail was restored after the mark", []func(*rolelease.AnswerInput){given(none), restored(minute)}, rolelease.Write, firstMark, ago(minute)},
		{"the mail was restored 9 s before the mark, by the owner's clock", []func(*rolelease.AnswerInput){restored(time.Hour + 9*time.Second)}, rolelease.Write, firstMark, ago(time.Hour + 9*time.Second)},
		{"the mail was restored well before the mark", []func(*rolelease.AnswerInput){restored(time.Hour + 10*time.Second)}, rolelease.Write, firstMark, time.Time{}},
		{"nothing waits, and the owner is said to be gone", []func(*rolelease.AnswerInput){ownerGone}, rolelease.Keep, "", time.Time{}},
		{"nothing waits beside the answer to no mark, and the owner is said to be gone", []func(*rolelease.AnswerInput){given(noMark), ownerGone}, rolelease.Keep, "", time.Time{}},
		{"mail waits, and the owner is said to be gone", []func(*rolelease.AnswerInput){ownerGone, mail}, rolelease.Write, firstMark, ago(minute)},
		{"nothing waited, and the owner is said to be gone", []func(*rolelease.AnswerInput){given(none), ownerGone}, rolelease.Keep, "", time.Time{}},
		{"nothing waited, the owner is said to be gone, and mail comes", []func(*rolelease.AnswerInput){given(none), ownerGone, mail}, rolelease.Write, firstMark, ago(minute)},
		{"nobody can decode the answer to the mark", []func(*rolelease.AnswerInput){undecodable(named)}, rolelease.Keep, "", time.Time{}},
		{"nobody can decode the answer to the mark, and mail waits", []func(*rolelease.AnswerInput){undecodable(named), mail}, rolelease.Write, firstMark, ago(minute)},
		{"nobody can decode the answer to the mark, and a role names another owner", []func(*rolelease.AnswerInput){undecodable(named), has(empty, foreign)}, rolelease.Write, firstMark, now},
		{"nobody can decode the answer to the mark, and the mail was restored", []func(*rolelease.AnswerInput){undecodable(named), restored(minute)}, rolelease.Write, firstMark, ago(minute)},
		{"a call finds a role that it cannot look into beside an answer that nobody can decode", []func(*rolelease.AnswerInput){undecodable(named), has(empty, unsure), fresh}, rolelease.Write, firstMark, now},
		{"nobody can decode an answer, nor read the mark, and mail waits", []func(*rolelease.AnswerInput){undecodable(named), unknown, mail}, rolelease.Write, firstMark, ago(minute)},
		{"nobody can decode an answer whose mark ended", []func(*rolelease.AnswerInput){undecodable(named), ended}, rolelease.Delete, "", time.Time{}},
		{"nobody can decode an answer, and another mark ended", []func(*rolelease.AnswerInput){undecodable(named), other(rolelease.No)}, rolelease.Keep, "", time.Time{}},
		{"nobody can decode an answer, and another mark stands", []func(*rolelease.AnswerInput){undecodable(named), other(rolelease.Yes)}, rolelease.Keep, "", time.Time{}},
		{"nobody can decode an answer whose mark is missing", []func(*rolelease.AnswerInput){undecodable(named), missing}, rolelease.Keep, "", time.Time{}},
		{"nobody can decode an answer whose mark is missing, and a group left", []func(*rolelease.AnswerInput){undecodable(named), missing, notServed}, rolelease.Write, firstMark, now},
		{"an answer names no mark, and one stands", []func(*rolelease.AnswerInput){undecodable(nil)}, rolelease.Write, firstMark, now},
		{"an answer names no mark, and one ended", []func(*rolelease.AnswerInput){undecodable(nil), ended}, rolelease.Delete, "", time.Time{}},
		{"an answer names no mark, and none is there", []func(*rolelease.AnswerInput){undecodable(nil), missing}, rolelease.Delete, "", time.Time{}},
		{"an answer names no mark, and nobody can read the mark", []func(*rolelease.AnswerInput){undecodable(nil), unknown, mail, fresh}, rolelease.Keep, "", time.Time{}},
		{"an answer names no mark, and the mark is spoiled", []func(*rolelease.AnswerInput){undecodable(nil), spoiled}, rolelease.Keep, "", time.Time{}},
		{"the mark ended", []func(*rolelease.AnswerInput){given(waits), ended}, rolelease.Delete, "", time.Time{}},
		{"the mark ended without an answer, and mail waits", []func(*rolelease.AnswerInput){ended, mail}, rolelease.Keep, "", time.Time{}},
		{"nobody can read the mark", []func(*rolelease.AnswerInput){unknown}, rolelease.Keep, "", time.Time{}},
		{"nobody can read the mark, and mail waits", []func(*rolelease.AnswerInput){unknown, mail}, rolelease.Keep, "", time.Time{}},
		{"nobody can read a mark for which nothing waited", []func(*rolelease.AnswerInput){given(none), unknown, restored(minute)}, rolelease.Keep, "", time.Time{}},
		{"nobody can read a mark for which nothing waited, and mail comes", []func(*rolelease.AnswerInput){given(none), unknown, mail}, rolelease.Write, firstMark, ago(minute)},
		{"nobody can read a mark for which nothing waited, and a group left", []func(*rolelease.AnswerInput){given(none), unknown, notServed}, rolelease.Write, firstMark, now},
		{"nothing waits, and only the answer to no mark stands", []func(*rolelease.AnswerInput){given(noMark)}, rolelease.Write, firstMark, time.Time{}},
		{"nobody can read the mark beside the answer to no mark", []func(*rolelease.AnswerInput){given(noMark), unknown}, rolelease.Keep, "", time.Time{}},
		{"nobody can read the mark beside the answer to no mark, and a pass finds mail", []func(*rolelease.AnswerInput){given(noMark), unknown, mail}, rolelease.Keep, "", time.Time{}},
		{"a call finds mail and an unknown mark beside the answer to no mark", []func(*rolelease.AnswerInput){given(noMark), unknown, mail, fresh}, rolelease.Write, rolelease.NoMark, ago(2 * minute)},
		{"a call finds mail and an unknown mark beside the answer to an older one", []func(*rolelease.AnswerInput){given(waits), unknown, mail, fresh}, rolelease.Write, firstMark, ago(80 * time.Hour)},
		{"a call finds mail and an unknown mark, and nothing waited", []func(*rolelease.AnswerInput){given(none), unknown, mail, fresh}, rolelease.Write, firstMark, ago(minute)},
		{"a call finds mail and an unknown mark, and no answer stands", []func(*rolelease.AnswerInput){unknown, mail, fresh}, rolelease.Keep, "", time.Time{}},
		{"a call finds a role without a key and an unknown mark beside the answer to no mark", []func(*rolelease.AnswerInput){given(noMark), unknown, keyless, fresh}, rolelease.Write, rolelease.NoMark, ago(2 * minute)},
		{"a call finds a role without a key and an unknown mark, and nothing waited", []func(*rolelease.AnswerInput){given(none), unknown, keyless, fresh}, rolelease.Write, firstMark, time.Time{}},
		{"a call finds a role without a key", []func(*rolelease.AnswerInput){given(none), keyless, fresh}, rolelease.Write, firstMark, time.Time{}},
		{"a call finds a role that it cannot look into, and nothing waited", []func(*rolelease.AnswerInput){given(none), has(empty, unsure), fresh}, rolelease.Write, firstMark, time.Time{}},
		{"a call finds a role that it cannot look into beside the answer to no mark", []func(*rolelease.AnswerInput){given(noMark), has(empty, unsure), fresh}, rolelease.Write, rolelease.NoMark, ago(2 * minute)},
		{"a call finds an unknown mark, and no doubt", []func(*rolelease.AnswerInput){given(none), unknown, fresh}, rolelease.Keep, "", time.Time{}},
		{"a call finds mail, as the owner has heard", []func(*rolelease.AnswerInput){given(waits), mail, fresh}, rolelease.Keep, "", time.Time{}},
		{"the mark is spoiled", []func(*rolelease.AnswerInput){spoiled}, rolelease.Keep, "", time.Time{}},
		{"a mark is spoiled for which nothing waited", []func(*rolelease.AnswerInput){given(none), spoiled, restored(minute)}, rolelease.Write, firstMark, now},
		{"a mark is spoiled for which nothing waited, and mail comes", []func(*rolelease.AnswerInput){given(none), spoiled, mail}, rolelease.Write, firstMark, ago(minute)},
		{"a mark is spoiled for which mail waited", []func(*rolelease.AnswerInput){given(waits), spoiled}, rolelease.Keep, "", time.Time{}},
	} {
		in := quiet
		for _, change := range row.change {
			change(&in)
		}
		got, tidy := rolelease.AnswerMark(in)
		if tidy != row.tidy {
			t.Errorf("%s: %v with %+v, want %v", row.what, tidy, got, row.tidy)
		}
		if tidy != rolelease.Write {
			continue
		}
		state := native.AnswerStateNone
		if !row.since.IsZero() {
			state = native.AnswerStateWaits
		}
		if got.ID != row.id || got.State != state || !got.Since.Equal(row.since) {
			t.Errorf("%s: %+v, want %s since %v for %s", row.what, got, state, row.since, row.id)
		}
		if _, err := native.EncodeAnswer(got); err != nil {
			t.Errorf("%s: %v", row.what, err)
		}
	}
}

func TestWhichMailWaitsForASuspendedSession(t *testing.T) {
	at := func(age time.Duration, u rolelease.Unread) rolelease.Unread {
		u.First = ago(age)
		return u
	}
	hidden, shown, later := at(3*minute, unread("hidden", "ACME", "CORE")), at(2*minute, unread("shown", "ACME")), at(minute, unread("later", "ACME"))
	for _, row := range []struct {
		what   string
		sees   rolelease.Visibility
		mail   []rolelease.Unread
		public rolelease.Public
		waits  rolelease.Answer
		since  time.Time
	}{
		{"none", seeing("ACME"), nil, private, rolelease.No, time.Time{}},
		{"the first that it may see", seeing("ACME"), []rolelease.Unread{later, hidden, shown}, private, rolelease.Yes, ago(2 * minute)},
		{"one of a private project that it does not see", seeing("ACME"), []rolelease.Unread{hidden}, private, rolelease.No, time.Time{}},
		{"one of a public project", seeing("ACME"), []rolelease.Unread{hidden}, everyoneSees, rolelease.Yes, ago(3 * minute)},
		{"one of a project that nobody can judge", seeing("ACME"), []rolelease.Unread{hidden}, nobodyKnows, rolelease.Unknown, time.Time{}},
		{"one that nobody can judge, and one that it sees", seeing("ACME"), []rolelease.Unread{hidden, shown}, nobodyKnows, rolelease.Yes, ago(2 * minute)},
		{"one, and nobody knows what the session sees", rolelease.Visibility{}, []rolelease.Unread{hidden}, private, rolelease.Yes, ago(3 * minute)},
		{"one that nobody can ever see", seeing("ACME"), []rolelease.Unread{unplaced(shown)}, private, rolelease.No, time.Time{}},
	} {
		if waits, since := rolelease.Waiting(rolelease.Holder{Session: "s1", Sees: row.sees}, row.mail, row.public); waits != row.waits || !since.Equal(row.since) {
			t.Errorf("%s: %v since %v, want %v since %v", row.what, waits, since, row.waits, row.since)
		}
	}
}
