"""python3 -I repair_tests.py <tree>: the tests of the repair of part 4 (#23279), on the files of e0b235759b7e"""
import sys

E = sys.argv[1] + "/packages/envoy/"


def change(path, *pairs):
    text = open(path, encoding="utf-8").read()
    for old, new in pairs:
        if text.count(old) != 1:
            sys.exit(f"{path}: {text.count(old)} times: {old[:90]!r}")
        text = text.replace(old, new)
    open(path, "w", encoding="utf-8").write(text)


change(
    E + "internal/cipher/signinlog/compare_test.go",
    (
        """	unread := func(words string) change { return func(l *signinlog.Line) { l.Unread = words } }
""",
        """	unread := func(words string) change { return func(l *signinlog.Line) { l.Unread = words } }
	noRights := func(l *signinlog.Line) { l.Unread, l.Rights, l.Labels = "labels", "", "" }
	link := func(label string) change { return func(l *signinlog.Line) { l.Link = label } }
	another := func(program string, after int64, label string) signinlog.Line {
		return session(program, "UANOTHER", at+after, link(label), func(l *signinlog.Line) { l.Name = "session/ses_b" })
	}
""",
    ),
    (
        """		"no labels, known before this stretch":""",
        """		"a link that Cipher never had":         {cipher: lines{cipher(session)}, judge: lines{judge(session, link("envoy-path:2"))}, want: []signinlog.Row{different(native, 0)}, fields: []string{"cipher envoy-login: link"}},
		"the link of another session":          {cipher: lines{another(signinlog.Cipher, -minute, "envoy-path:2"), cipher(session)}, judge: lines{another(signinlog.Judge, -minute, "envoy-path:2"), judge(session, link("envoy-path:2"))}, want: []signinlog.Row{different(native, 1)}, fields: []string{"cipher envoy-login: link"}},
		"the link of a later session":          {cipher: lines{knownSince(minute), cipher(session), another(signinlog.Cipher, 4*second, "envoy-path:2")}, judge: lines{knownToJudge(minute), judge(session, link("envoy-path:2")), another(signinlog.Judge, 4*second, "envoy-path:2")}, want: []signinlog.Row{different(native, 2)}, fields: []string{"cipher envoy-login: link"}},
		"the session's link before a new one":  {cipher: lines{knownSince(minute), cipher(session, link("envoy-path:2"))}, judge: lines{knownToJudge(minute), judge(session)}, want: []signinlog.Row{same(native, 2)}},
		"no labels, known before this stretch":""",
    ),
    (
        """		"only Cipher has a line": """,
        """		"neither could read the labels":      {cipher: lines{cipher(service, noRights)}, judge: lines{judge(service, noRights)}, want: []signinlog.Row{undecided(listener)}, undecided: []signinlog.Undecided{{Program: "cipher", Label: "let in, unread: labels", Count: 1}, {Program: "envoy-login", Label: "let in, unread: labels", Count: 1}}},
		"only Cipher has a line": """,
    ),
    (
        """		"Cipher decides twice and not alike": """,
        """		"Cipher refuses, then reads no ends":       {cipher: lines{cipher(service, refused("service_ended", false)), cipher(service, unread("ends"))}, judge: lines{judge(service, refused("service_ended", false))}, want: []signinlog.Row{undecided(listener)}, undecided: []signinlog.Undecided{{Program: "cipher", Label: "let in, unread: ends", Count: 1}}},
		"Cipher decides twice and not alike": """,
    ),
    (
        """func TestEachExitCode(t *testing.T) {
""",
        """func TestSessionsThatWereNeverComparedAreNamed(t *testing.T) {
	t.Parallel()
	var cipher, judge []signinlog.Line
	for i := range int64(400) {
		connection := fmt.Sprintf("U%d", i)
		cipher = append(cipher, session(signinlog.Cipher, connection, minute+i*second))
		judge = append(judge, session(signinlog.Judge, connection, minute+i*second))
	}
	for i := range int64(5) {
		named := func(l *signinlog.Line) {
			l.Name, l.Link = fmt.Sprintf("session/ses_%d", i), fmt.Sprintf("envoy-path:new-%d", i)
		}
		cipher = append(cipher, session(signinlog.Cipher, fmt.Sprintf("UNEW%d", i), 8*minute-i*second, named))
		if i == 4 {
			judge = append(judge, session(signinlog.Judge, "UNEW4", 8*minute-i*second, named, func(l *signinlog.Line) { l.Link = "" }))
		}
	}
	got := compare(t, overTenMinutes(signinlog.Cipher, cipher...), overTenMinutes(signinlog.Judge, judge...))
	text := got.Text()
	require.Equal(t, signinlog.ExitSame, got.Code(), text)
	require.Contains(t, text, "never compared with a yes of both: 4, the first session/ses_3, session/ses_2, session/ses_1\\n")
	require.Contains(t, text, "excused: 1 sign-ins ")
}

func TestEachExitCode(t *testing.T) {
""",
    ),
    (
        """	named := signinlog.Who{Name: "listener/a", User: "service"}
""",
        """	calledNative := func(program string) signinlog.Line {
		return session(program, "UCALLED", 2*minute, func(l *signinlog.Line) { l.Name, l.User, l.Path = "session/native", "", "" })
	}
	newLinkAt := func(program, link string) signinlog.Line {
		return session(program, "UNEW", 2*minute, func(l *signinlog.Line) { l.Link = link })
	}
	named := signinlog.Who{Name: "listener/a", User: "service"}
""",
    ),
    (
        """		"one session is named": """,
        """		"a path's link was excused":     {cipher: append(slices.Clone(cipher), newLinkAt(signinlog.Cipher, "envoy-path:1")), judge: append(slices.Clone(judge), newLinkAt(signinlog.Judge, "")), want: signinlog.ExitTooLittle, notCompared: []signinlog.Who{signinlog.SessionOn("native")}},
		"a session has a path's name":   {cipher: append(slices.Clone(cipher), calledNative(signinlog.Cipher)), judge: append(slices.Clone(judge), calledNative(signinlog.Judge)), expected: []signinlog.Who{signinlog.SessionOn("native")}, want: signinlog.ExitTooLittle, notCompared: []signinlog.Who{signinlog.SessionOn("native")}},
		"one session is named": """,
    ),
    (
        """		"a count with no time":   `{"message":"natscallout: sign-ins without a line","program":"cipher","let_in":1,"refused":0}`,
""",
        """		"a count with no time":   `{"message":"natscallout: sign-ins without a line","program":"cipher","let_in":1,"refused":0}`,

		"a count with no program":        `{"time":"2027-01-02T00:05:00Z","message":"natscallout: sign-ins without a line","let_in":1,"refused":0}`,
		"a count under another name":     `{"time":"2027-01-02T00:05:00Z","message":"natscallout: sign-ins without a line","program":"cipher","letin":1,"refused":0}`,
		"a count of null":                `{"time":"2027-01-02T00:05:00Z","message":"natscallout: sign-ins without a line","program":"cipher","let_in":1,"refused":null}`,
		"a count below nothing":          `{"time":"2027-01-02T00:05:00Z","message":"natscallout: sign-ins without a line","program":"cipher","let_in":-1,"refused":0}`,
		"a sign-in with no connection":   `{"message":"natscallout: decided a sign-in","sign_in":{"at_ms":1,"program":"cipher","answer":"yes"}}`,
		"a sign-in that has no decision": `{"message":"natscallout: decided a sign-in","sign_in":{"at_ms":1,"program":"cipher","connection":"UONE"}}`,
""",
    ),
)

change(
    E + "cmd/envoy-admin/hub_test.go",
    (
        """	for name, row := range map[string]struct {
		args []string
""",
        """	onNative := func(name, program string) string {
		return file(name, strings.ReplaceAll(logOf(program, "r1", 0), `"path":"legacy"`, `"path":"native"`))
	}
	native := []string{"--cipher", onNative("cipher-native", "cipher"), "--judge", onNative("judge-native", "envoy-login")}
	for name, row := range map[string]struct {
		args []string
""",
    ),
    (
        """		"a difference":               {""",
        """		"native alone":               {append([]string{"--paths", "native"}, native...), 0, "result: the two decide the same\\n"},
		"native alone, not told":     {native, 3, "not compared with a yes of both: session/legacy\\n"},
		"a difference":               {""",
    ),
    (
        """		"native alone":           {with("--paths", "native"), 2, "--paths takes legacy,native or legacy"},
""",
        """		"an unknown path":        {with("--paths", "new"), 2, "--paths takes legacy,native, legacy or native"},
""",
    ),
    (
        """		"no file of names":       {""",
        """		"names of no file":       {with("--paths", "legacy", "--expect", ""), 2, "--expect needs a value"},
		"no file of names":       {""",
    ),
)

change(
    E + "internal/cipher/natscallout/decision_log_test.go",
    (
        """func linesIn(t *testing.T, log string) []signinlog.Line {
""",
        """func TestAnUnreadHoldStaysTheCauseOfTheRefusal(t *testing.T) {
	t.Parallel()
	refusals := 0
	for _, row := range signIns(t) {
		if row.want.Answer != labelOperatorNotHeld || row.deps.Hold == nil {
			continue
		}
		refusals++
		_, err := Decide(t.Context(), row.deps, holdServices, row.req)
		var refused *Refusal
		require.ErrorAs(t, err, &refused, row.name)
		require.ErrorContains(t, refused.Cause, "the database gives no answer", row.name)
		require.Equal(t, row.want.Undecided, undecided(refused), row.name)
	}
	require.Equal(t, 2, refusals)
}

func TestTheComparisonReadsTheCountOfSignInsWithoutALine(t *testing.T) {
	t.Parallel()
	written := &logtest.Buffer{}
	a := &answerer{
		deps:      Deps{Program: signinlog.Judge, Log: slog.New(logging.NewCloudHandlerThrough(written, logmask.Writer))},
		decisions: newWaitingLines(1, 0),
	}
	for _, answer := range []string{signinlog.Yes, signinlog.Yes, signinlog.Yes, labelNoCredential} {
		a.decisions.add(signinlog.Line{Program: signinlog.Judge, Connection: "UUSER", Answer: answer})
	}
	a.reportDecisions()
	log, err := signinlog.ReadLog(strings.NewReader(written.String()), signinlog.Judge)
	require.NoError(t, err)
	require.Len(t, log.Lines, 1)
	require.Len(t, log.WithoutLine, 1)
	require.Equal(t, []int64{2, 1}, []int64{log.WithoutLine[0].LetIn, log.WithoutLine[0].Refused})
}

func linesIn(t *testing.T, log string) []signinlog.Line {
""",
    ),
)
