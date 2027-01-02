package rolelease_test

import (
	"errors"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

const (
	nonce  = "0123456789abcdef0123456789abcdef"
	event  = "fedcba9876543210fedcba9876543210"
	origin = "envoy.roles.v1.send.session.s9.c9"
)

var (
	fromSession  = rolelease.Sender{Kind: rolelease.CallerSession, Principal: "ann", Session: "s9"}
	fromDispatch = rolelease.Sender{Kind: rolelease.CallerDispatch, Principal: "dispatch"}
	fromDaemon   = rolelease.Sender{Kind: rolelease.CallerDaemon, Principal: "legion-daemon:ACME", Session: "legion-daemon:ACME"}
	fromOperator = rolelease.Sender{Kind: rolelease.CallerOperator, Principal: "sam"}
	fromUnnamed  = rolelease.Sender{Kind: rolelease.CallerUnnamed}
)

func answers(known map[string]rolelease.Answer) rolelease.Public {
	return func(project string) rolelease.Answer { return known[project] }
}

func message(from rolelease.Sender, projects ...string) rolelease.Message {
	return rolelease.Message{
		To: architect, Public: answers(nil), From: from, ID: "m1", Origin: origin, Mentions: rolelease.Mentions{Projects: projects, Placed: true},
		NoticeID: nonce, NoticeEventID: event, DaemonLane: "notifications.legion.ACME.reports",
	}
}

func copyOf(t *testing.T, m rolelease.Message) rolelease.CopyRecord {
	t.Helper()
	c, err := rolelease.NewCopy(m)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestACopyIDNamesOneMessageOfOneCaller(t *testing.T) {
	id := rolelease.CopyID(fromSession, "m1", architect)
	if !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(id) || id != rolelease.CopyID(fromSession, "m1", architect) {
		t.Fatalf("the id is %q", id)
	}
	ids := map[string]string{id: "the message"}
	for what, other := range map[string]string{
		"another message":                rolelease.CopyID(fromSession, "m2", architect),
		"another role":                   rolelease.CopyID(fromSession, "m1", rolelease.Role{Project: "ACME", Name: "reviewer"}),
		"the role's name elsewhere":      rolelease.CopyID(fromSession, "m1", rolelease.Role{Project: "CORE", Name: "reviewer"}),
		"another session":                rolelease.CopyID(rolelease.Sender{Kind: rolelease.CallerSession, Principal: "ann", Session: "s8"}, "m1", architect),
		"another principal":              rolelease.CopyID(rolelease.Sender{Kind: rolelease.CallerSession, Principal: "bob", Session: "s9"}, "m1", architect),
		"another kind of caller":         rolelease.CopyID(rolelease.Sender{Kind: rolelease.CallerOperator, Principal: "ann", Session: "s9"}, "m1", architect),
		"the border of two texts moved":  rolelease.CopyID(rolelease.Sender{Kind: rolelease.CallerSession, Principal: "anns", Session: "9"}, "m1", architect),
		"another border of two texts":    rolelease.CopyID(rolelease.Sender{Kind: rolelease.CallerSession, Principal: "ann", Session: "s9m"}, "1", architect),
		"an operator without a session":  rolelease.CopyID(fromOperator, "m1", architect),
		"a second one without a session": rolelease.CopyID(rolelease.Sender{Kind: rolelease.CallerOperator, Principal: "eve"}, "m1", architect),
	} {
		if first, twice := ids[other]; twice {
			t.Errorf("%s and %s have one id", what, first)
		}
		ids[other] = what
	}
}

func TestWhatACopyKeeps(t *testing.T) {
	outside := message(fromSession)
	outside.To = rolelease.Role{Project: "_", Name: "reviewer"}
	open, openOperator := message(fromSession), message(rolelease.Sender{Kind: rolelease.CallerOperator, Principal: "sam", Session: "s7"})
	open.Public = answers(map[string]rolelease.Answer{"ACME": rolelease.Yes})
	openOperator.Public = open.Public
	private := message(fromSession)
	private.Public = answers(map[string]rolelease.Answer{"ACME": rolelease.No})
	toNoSession := func(from rolelease.Sender) rolelease.Message {
		m := message(from)
		m.Public = func(project string) rolelease.Answer {
			t.Errorf("a message of %+v waits for an answer about %s", from, project)
			return rolelease.Unknown
		}
		return m
	}
	operatorFor := fromOperator
	operatorFor.Session = "s7"
	for _, row := range []struct {
		what     string
		m        rolelease.Message
		projects []string
		noticeTo string
	}{
		{"a session's message", message(fromSession), []string{"ACME"}, "notifications.envoy.notice.ACME.s9"},
		{"one that names other projects", message(fromSession, "ZED", "CORE", "ZED", "_", "ACME"), []string{"ACME", "CORE", "ZED"}, "notifications.envoy.notice.ACME.s9"},
		{"one to a role outside every project", outside, []string{}, "notifications.envoy.notice._.s9"},
		{"one to a role of a public project", open, []string{"ACME"}, "notifications.envoy.notice._.s9"},
		{"an operator's for a session, to one of a public project", openOperator, []string{"ACME"}, "notifications.envoy.notice._.s7"},
		{"one to a role of a private project", private, []string{"ACME"}, "notifications.envoy.notice.ACME.s9"},
		{"Dispatch's", toNoSession(fromDispatch), []string{"ACME"}, "notifications.envoy.kept.expired.legion-acme-acme-12-architect"},
		{"a daemon's", toNoSession(fromDaemon), []string{"ACME"}, "notifications.legion.ACME.reports"},
		{"an operator's", toNoSession(fromOperator), []string{"ACME"}, ""},
		{"an unnamed sender's", toNoSession(fromUnnamed), []string{"ACME"}, ""},
		{"an operator's for a session", message(operatorFor), []string{"ACME"}, "notifications.envoy.notice.ACME.s7"},
	} {
		c, err := rolelease.NewCopy(row.m)
		if err != nil || !reflect.DeepEqual(c.Projects, row.projects) || c.NoticeTo != row.noticeTo || c.From != row.m.From || !c.Placed || c.Origin != origin || c.NoticeID != nonce || c.NoticeEventID != event {
			t.Errorf("%s: %+v, %v", row.what, c, err)
		}
	}
	changed := func(from rolelease.Sender, change func(*rolelease.Message)) rolelease.Message {
		m := message(from)
		change(&m)
		return m
	}
	for _, row := range []struct {
		what string
		m    rolelease.Message
		want error
	}{
		{"a daemon without a lane", changed(fromDaemon, func(m *rolelease.Message) { m.DaemonLane = "" }), rolelease.ErrNoReader},
		{"a session without its id", changed(rolelease.Sender{Kind: rolelease.CallerSession, Principal: "ann"}, func(*rolelease.Message) {}), rolelease.ErrNoReader},
		{"a session whose id is a pattern", changed(rolelease.Sender{Kind: rolelease.CallerSession, Principal: "ann", Session: "*"}, func(*rolelease.Message) {}), nil},
		{"no message id", changed(fromSession, func(m *rolelease.Message) { m.ID = "" }), nil},
		{"no principal", changed(rolelease.Sender{Kind: rolelease.CallerDispatch}, func(*rolelease.Message) {}), nil},
		{"no kind of caller", changed(rolelease.Sender{Kind: "listener", Principal: "l"}, func(*rolelease.Message) {}), nil},
		{"one random id twice", changed(fromSession, func(m *rolelease.Message) { m.NoticeEventID = m.NoticeID }), nil},
		{"a random id that is none", changed(fromSession, func(m *rolelease.Message) { m.NoticeID = "1" }), nil},
		{"no origin", changed(fromSession, func(m *rolelease.Message) { m.Origin = "" }), nil},
		{"what is no project", changed(fromSession, func(m *rolelease.Message) { m.Projects = []string{"acme"} }), nil},
	} {
		if c, err := rolelease.NewCopy(row.m); err == nil || row.want != nil && !errors.Is(err, row.want) {
			t.Errorf("%s: %+v, %v", row.what, c, err)
		}
	}
}

func TestCopiesAreReadWholeOrNotAtAll(t *testing.T) {
	unplaced := message(fromSession)
	unplaced.Placed = false
	good := copyOf(t, message(fromSession, "CORE"))
	changed := func(change func(*rolelease.CopyRecord)) rolelease.CopyRecord {
		c := good
		change(&c)
		return c
	}
	codec(t, rolelease.EncodeCopy, rolelease.DecodeCopy,
		[]rolelease.CopyRecord{
			good, copyOf(t, unplaced), copyOf(t, message(fromDispatch)), copyOf(t, message(fromDaemon)), copyOf(t, message(fromOperator)),
			copyOf(t, message(fromUnnamed)), copyOf(t, message(rolelease.Sender{Kind: rolelease.CallerUnnamed, Principal: "a-verified-one"})),
		},
		map[string]rolelease.CopyRecord{
			"nothing":                    {},
			"a sender whom nobody tells": changed(func(c *rolelease.CopyRecord) { c.NoticeTo = "" }),
			"a digest that is none":      changed(func(c *rolelease.CopyRecord) { c.Digest = "x" }),
			"a lane with a wildcard":     changed(func(c *rolelease.CopyRecord) { c.NoticeTo = "notifications.>" }),
			"projects out of order":      changed(func(c *rolelease.CopyRecord) { c.Projects = []string{"CORE", "ACME"} }),
			"no form of a login's entry": changed(func(c *rolelease.CopyRecord) { c.Login = "CORE" }),
			"a move above 2^53":          changed(func(c *rolelease.CopyRecord) { c.Move = 1 << 53 }),
		})
	for _, asked := range []string{"login:", "login:ACME,CORE"} {
		m := message(fromSession, "CORE")
		m.Login = native.LoginEntry(asked)
		kept := copyOf(t, m)
		raw, err := rolelease.EncodeCopy(kept)
		if err != nil {
			t.Fatal(err)
		}
		if back, err := rolelease.DecodeCopy(raw); err != nil || back.Login != m.Login || !reflect.DeepEqual(back, kept) {
			t.Errorf("a copy that asks %q comes back as %+v, %v\nfrom %s", asked, back, err, raw)
		}
		for _, damaged := range []string{"", "ACME", "login:CORE,ACME", "login:ACME,"} {
			text := strings.Replace(string(raw), `"login":"`+asked+`"`, `"login":"`+damaged+`"`, 1)
			if back, err := rolelease.DecodeCopy([]byte(text)); text == string(raw) || !errors.Is(err, rolelease.ErrUnreadable) {
				t.Errorf("a copy that asks %q instead of %q is read as %+v, %v\nfrom %s", damaged, asked, back, err, text)
			}
		}
	}
}

func TestOnlyACopyOfAMoverNamesAMove(t *testing.T) {
	t.Parallel()
	sent := copyOf(t, message(fromSession))
	text := `{"v":1,"origin":"` + origin + `","digest":"` + sent.Digest + `","projects":["ACME"],"placed":true,"sender_kind":"session","sender_principal":"ann","sender_session":"s9",` +
		`"notice_to":"notifications.envoy.notice.ACME.s9","notice_id":"` + nonce + `","notice_event_id":"` + event + `"`
	for move, end := range map[uint64]string{0: `}`, 1798387200: `,"move":1798387200}`, 1<<53 - 1: `,"move":9007199254740991}`} {
		c := sent
		c.Move = move
		if raw, err := rolelease.EncodeCopy(c); err != nil || string(raw) != text+end {
			t.Errorf("a copy of move %d is written as %s (%v), want %s", move, raw, err, text+end)
		}
		if back, err := rolelease.DecodeCopy([]byte(text + end)); err != nil || back.Move != move {
			t.Errorf("a copy of move %d comes back with move %d (%v)", move, back.Move, err)
		}
	}
	for _, end := range []string{`,"move":0}`, `,"move":null}`, `,"move":9007199254740992}`, `,"move":"7"}`} {
		if back, err := rolelease.DecodeCopy([]byte(text + end)); !errors.Is(err, rolelease.ErrUnreadable) {
			t.Errorf("a copy that ends with %s is read as %+v, %v", end, back, err)
		}
	}
}

func TestWhoSeesACopy(t *testing.T) {
	service := rolelease.Caller{Kind: rolelease.CallerDispatch, Principal: "dispatch", SeesAll: true}
	for _, row := range []struct {
		what   string
		names  []string
		by     rolelease.Caller
		public map[string]rolelease.Answer
		want   rolelease.Answer
	}{
		{"it names no project", nil, session("s1"), nil, rolelease.Yes},
		{"the token names each one", []string{"ACME", "CORE"}, session("s1", "ACME", "CORE"), nil, rolelease.Yes},
		{"the other one is public", []string{"ACME", "CORE"}, session("s1", "ACME"), map[string]rolelease.Answer{"CORE": rolelease.Yes}, rolelease.Yes},
		{"the other one is private", []string{"ACME", "CORE"}, session("s1", "ACME"), map[string]rolelease.Answer{"CORE": rolelease.No}, rolelease.No},
		{"nobody can say", []string{"ACME", "CORE"}, session("s1", "ACME"), nil, rolelease.Unknown},
		{"one is private, and nobody can say of the other", []string{"CORE", "ZED"}, session("s1"), map[string]rolelease.Answer{"ZED": rolelease.No}, rolelease.No},
		{"the other one is public, and the reader limited", []string{"ACME", "CORE"}, limited("s1", "ACME"), map[string]rolelease.Answer{"CORE": rolelease.Yes}, rolelease.No},
		{"the token of a limited reader names each one", []string{"ACME", "CORE"}, limited("s1", "ACME", "CORE"), nil, rolelease.Yes},
		{"a service", []string{"CORE", "ZED"}, service, nil, rolelease.Yes},
	} {
		c := rolelease.Mentions{Projects: row.names, Placed: true}
		if got := rolelease.MaySee(c, row.by, answers(row.public)); got != row.want {
			t.Errorf("%s: %v, want %v", row.what, got, row.want)
		}
		holder := heldBy(func(l *rolelease.Lease) {
			l.Holder.Sees = rolelease.Visibility{Known: !row.by.SeesAll, Projects: row.by.Projects, Limited: row.by.Limited}
		})
		if got := facts(holder, seen(0)).Held().LiveSees(c, answers(row.public)); got != row.want {
			t.Errorf("%s, as the holder that its lease says: %v, want %v", row.what, got, row.want)
		}
		c.Placed = false
		if got := rolelease.MaySee(c, row.by, answers(row.public)); got != rolelease.No {
			t.Errorf("%s, and the copy could not be placed: %v", row.what, got)
		}
	}
}

func TestACopyAsksItsReadersLoginToNameAProject(t *testing.T) {
	service := rolelease.Caller{Kind: rolelease.CallerDispatch, Principal: "dispatch", SeesAll: true}
	throughEdge := session("s1", "CORE")
	throughEdge.Ceiling = rolelease.Visibility{Known: true, Projects: []string{"ACME"}}
	for _, row := range []struct {
		what  string
		login native.LoginEntry
		names []string
		by    rolelease.Caller
		want  rolelease.Answer
	}{
		{"the login names the public project", "login:CORE", nil, session("s1", "CORE"), rolelease.Yes},
		{"the login names another project", "login:CORE", nil, session("s1", "ACME"), rolelease.No},
		{"the login names no project", "login:CORE", nil, session("s1"), rolelease.No},
		{"the login names one of the two", "login:CORE,ZED", nil, session("s1", "ZED"), rolelease.Yes},
		{"no login is enough", "login:", nil, session("s1", "ACME", "CORE", "ZED"), rolelease.No},
		{"an entry in no known form", "CORE", nil, session("s1", "CORE"), rolelease.No},
		{"a private project beside the entry, and the login names the entry's alone", "login:CORE", []string{"HIDE"}, session("s1", "CORE"), rolelease.No},
		{"a private project beside the entry, and the login names that one alone", "login:CORE", []string{"HIDE"}, session("s1", "HIDE"), rolelease.No},
		{"a private project beside the entry, and the login names both", "login:CORE", []string{"HIDE"}, session("s1", "CORE", "HIDE"), rolelease.Yes},
		{"a service that sees every project and names none", "login:CORE", nil, service, rolelease.No},
		{"a project that the edge listener does not serve", "login:CORE", nil, throughEdge, rolelease.No},
	} {
		public := answers(map[string]rolelease.Answer{"ACME": rolelease.Yes, "CORE": rolelease.Yes, "ZED": rolelease.Yes, "HIDE": rolelease.No})
		if got := rolelease.MaySee(rolelease.Mentions{Projects: row.names, Placed: true, Login: row.login}, row.by, public); got != row.want {
			t.Errorf("%s: %v, want %v", row.what, got, row.want)
		}
	}
}

func TestWhatASenderIsToldOfAnEnd(t *testing.T) {
	for _, row := range []struct {
		what    string
		from    rolelease.Sender
		reason  string
		reader  rolelease.CallerKind
		subject string
	}{
		{"a session, of an expired message", fromSession, rolelease.EndExpired, rolelease.CallerSession, "notifications.envoy.notice.ACME.s9"},
		{"a session, of a refused one", fromSession, rolelease.EndRefused, rolelease.CallerSession, "notifications.envoy.notice.ACME.s9"},
		{"Dispatch", fromDispatch, rolelease.EndExpired, rolelease.CallerDispatch, "notifications.envoy.kept.expired.legion-acme-acme-12-architect"},
		{"a daemon", fromDaemon, rolelease.EndRefused, rolelease.CallerDaemon, "notifications.legion.ACME.reports"},
		{"the session that an operator named", rolelease.Sender{Kind: rolelease.CallerOperator, Principal: "sam", Session: "s7"}, rolelease.EndExpired, rolelease.CallerSession, "notifications.envoy.notice.ACME.s7"},
	} {
		n, told := rolelease.NoticeOf(copyOf(t, message(row.from)), row.reason)
		if want := (rolelease.Notice{Reader: row.reader, Subject: row.subject, ID: "notice.role." + nonce, EventID: event, Reason: row.reason}); !told || n != want {
			t.Errorf("%s: %+v, %v", row.what, n, told)
		}
		if row.reader == rolelease.CallerSession && !native.LaneMessageIDAllowed(n.Subject, n.ID) {
			t.Errorf("%s: the listener refuses the id %s on %s", row.what, n.ID, n.Subject)
		}
	}
	for _, from := range []rolelease.Sender{fromOperator, fromUnnamed} {
		if n, told := rolelease.NoticeOf(copyOf(t, message(from)), rolelease.EndExpired); told {
			t.Errorf("a %s without a session is told %+v", from.Kind, n)
		}
	}
	for _, reason := range []string{rolelease.EndConfirmed, "", "a reason of a later release"} {
		if n, told := rolelease.NoticeOf(copyOf(t, message(fromSession)), reason); told {
			t.Errorf("a message that ended with %q tells its sender %+v", reason, n)
		}
		want, _ := rolelease.NoticeOf(copyOf(t, message(fromSession)), rolelease.EndExpired)
		want.Reason = reason
		if n, told := rolelease.NoticeOfDrop(copyOf(t, message(fromSession)), reason); !told || n != want {
			t.Errorf("a message that a listener dropped for %q tells its sender %+v, %v", reason, n, told)
		}
		if n, told := rolelease.NoticeOfDrop(copyOf(t, message(fromUnnamed)), reason); told {
			t.Errorf("a dropped message of nobody tells %+v", n)
		}
	}
}

func TestAWordForWhoCanReadTheTextDecidesNothing(t *testing.T) {
	plain, err := rolelease.EncodeCopy(copyOf(t, message(fromSession)))
	if err != nil {
		t.Fatal(err)
	}
	for _, word := range []string{"full_member", "a word of a later release"} {
		text := strings.TrimSuffix(string(plain), "}") + `,"only_for":"` + word + `"}`
		c, err := rolelease.DecodeCopy([]byte(text))
		if err != nil || c.OnlyFor != word {
			t.Errorf("%s is read as %q (%v), want the word %q", text, c.OnlyFor, err, word)
			continue
		}
		if again, err := rolelease.EncodeCopy(c); err != nil || string(again) != text {
			t.Errorf("%s is written again as %s (%v)", text, again, err)
		}
		without := c.Mentions
		without.OnlyFor = ""
		for _, by := range []rolelease.Caller{session("s1", "ACME"), session("s1", "OTHER"), session("s1")} {
			for _, public := range []rolelease.Answer{rolelease.Yes, rolelease.No, rolelease.Unknown} {
				says := func(string) rolelease.Answer { return public }
				if got, want := rolelease.MaySee(c.Mentions, by, says), rolelease.MaySee(without, by, says); got != want {
					t.Errorf("with the word %q a caller of %v may see the copy: %v, and without it %v", word, by.Projects, got, want)
				}
			}
		}
	}
}

func TestAnOutcomeTellsTheSenderAsItsCopyDoes(t *testing.T) {
	for _, from := range []rolelease.Sender{fromSession, fromDispatch, fromDaemon, fromOperator, fromUnnamed, {Kind: rolelease.CallerOperator, Principal: "sam", Session: "s7"}} {
		for _, reason := range []string{rolelease.EndExpired, rolelease.EndRefused, rolelease.EndConfirmed} {
			c := copyOf(t, message(from))
			want, told := rolelease.NoticeOf(c, reason)
			if got, tells := c.Sent("key", "source").Notice(reason); got != want || tells != told {
				t.Errorf("a %s is told %+v (%t) by the outcome, and %+v (%t) by the copy", from.Kind, got, tells, want, told)
			}
		}
	}
}
