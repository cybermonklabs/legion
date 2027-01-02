import sys


def edit(p, *pairs):
    s = open(p).read()
    for a, b in pairs:
        if s.count(a) != 1:
            sys.exit(f"{p}: {s.count(a)} times: {a}")
        s = s.replace(a, b)
    open(p, "w").write(s)


F = "cmd/envoy-follow/follow/"
edit(
    F + "host_test.go",
    (
        '''	"errors"
	"net/http"
''',
        '''	"errors"
	"fmt"
	"net/http"
''',
    ),
    (
        '''				posts("while the list holds the topic of another copy", 0)
				_, ids := saysOf(l.changes)
				l.host.Save(t.Context(), nativeclient.SessionNews{List: at(3, row.left...), Answered: ids}, func(error) {})
				posts("after the answer", 2)
''',
        '''				posts("while the list holds the topic of another copy", 0)
				for _, why := range []string{"Envoy has not said yet", "Envoy has a newer list", "the list of topics still holds " + dropped} {
					if l.said("no message is handed on: "+why) != 1 {
						t.Errorf("the command does not say once that it waits since %q:\\n%s", why, strings.Join(l.lines, "\\n"))
					}
				}
				_, ids := saysOf(l.changes)
				answered := time.Now()
				l.host.Save(t.Context(), nativeclient.SessionNews{List: at(3, row.left...), Answered: ids}, func(error) {})
				synctest.Wait()
				if got := l.bodies(); len(got) != 2 || time.Since(answered) != 0 || l.said("so messages go on") != 1 {
					t.Errorf("right after the answer the program gets %q, want both messages, and the command says:\\n%s", got, strings.Join(l.lines, "\\n"))
				}
''',
    ),
    (
        '''func TestHost_AStartBringsTheGapAgainUntilAMessageOfTheListIsHandled(t *testing.T) {
''',
        '''func TestHost_ACopyAloneHandsOnWithoutAWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const sent = 400
		l := newLibrary(t, pushes)
		l.host.Tell(nativeclient.Word{Kind: nativeclient.WordLastHandled, LogID: "log", LogSeq: 8})
		l.host.Save(t.Context(), nativeclient.SessionNews{List: at(7, pushes)}, func(error) {})
		l.says(false, false)
		began := time.Now()
		for n := range sent {
			l.gives(fmt.Sprint(n), under(7, "notifications.github.acme.app.push", fmt.Sprint("e-", n)))
		}
		synctest.Wait()
		if got := len(l.bodies()); got != sent || time.Since(began) != 0 {
			t.Errorf("while Envoy does not say whether a newer copy runs, a copy alone hands on %d of %d messages in %v, want all at once", got, sent, time.Since(began))
		}
	})
}

func TestHost_AStartBringsTheGapAgainUntilAMessageOfTheListIsHandled(t *testing.T) {
''',
    ),
    (
        '''		start []func(*library)
		gaps  int
	}{
		"the last message is older than the list":          {[]func(*library){list, handled(6)}, 1},
		"the same, and the list comes later":               {[]func(*library){handled(6), list}, 1},
		"a message of the list has been handled":           {[]func(*library){list, handled(8)}, 0},
		"the same, and the list comes later than the word": {[]func(*library){handled(8), list}, 0},
		"no message has ever been handled":                 {[]func(*library){list, handled(0)}, 1},
		"the command's own sign-in writes the list anew":   {[]func(*library){list, signsIn, handled(8)}, 0},
		"Envoy brings a gap itself":                        {[]func(*library){list, handled(6), envoys}, 1},
		"a topic that comes onto the list brings one":      {[]func(*library){handled(5), shorter, list}, 1},
		"Envoy asks for the whole list, and owes its gap":  {[]func(*library){whole, list}, 0},
	} {
''',
        '''		start []func(*library)
		want  string
	}{
		"the last message is older than the list":          {[]func(*library){list, handled(6), one}, "gap one two"},
		"the same, and the list comes later":               {[]func(*library){handled(6), one, list}, "gap one two"},
		"a message of the list has been handled":           {[]func(*library){list, handled(8), one}, "one two"},
		"the same, and the list comes later than the word": {[]func(*library){handled(8), one, list}, "one two"},
		"no message has ever been handled":                 {[]func(*library){list, handled(0), one}, "gap one two"},
		"the command's own sign-in writes the list anew":   {[]func(*library){list, signsIn, handled(8), one}, "one two"},
		"Envoy brings a gap itself":                        {[]func(*library){handled(6), one, list, envoys}, "one gap two"},
		"a topic that comes onto the list brings one":      {[]func(*library){handled(5), shorter, one, list}, "gap one two"},
		"Envoy asks for the whole list, and owes its gap":  {[]func(*library){whole, list, one}, "one two"},
	} {
''',
    ),
    (
        '''				for _, step := range row.start {
					step(l)
				}
				l.gives("one", under(7, "notifications.github.acme.app.push", "e-1"))
				time.Sleep(time.Minute)
				synctest.Wait()
				got := l.bodies()
				if len(got) != row.gaps+1 || !strings.Contains(got[row.gaps], "e-1") || strings.Count(strings.Join(got, ""), `"kind":"gap"`) != row.gaps {
					t.Errorf("the program gets %q, want %d gaps and then the message", got, row.gaps)
				}
''',
        '''				for _, step := range row.start {
					step(l)
				}
				l.gives("two", under(7, "notifications.github.acme.app.push", "two"))
				time.Sleep(time.Minute)
				synctest.Wait()
				var got []string
				for _, body := range l.bodies() {
					var one messageBody
					if err := json.Unmarshal([]byte(body), &one); err != nil {
						t.Fatal(err)
					}
					if one.Kind == "gap" {
						one.EventID = "gap"
					}
					got = append(got, one.EventID)
				}
				if strings.Join(got, " ") != row.want {
					t.Errorf("the program gets %q, want %q", got, row.want)
				}
''',
    ),
    (
        '''func TestHost_AGapPassesAMessageThatWaitsForTheList(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := newLibrary(t, pushes)
		l.host.Save(t.Context(), nativeclient.SessionNews{List: listOf(pushes, dropped)}, func(error) {})
		l.gives("other", mailOn(dropped, "e-1"))
		synctest.Wait()
		stored := false
		l.host.Save(t.Context(), nativeclient.SessionNews{Missing: []nativeclient.MissingMail{{}, {Since: time.UnixMilli(1)}}}, func(err error) { stored = err == nil })
		time.Sleep(time.Minute)
		synctest.Wait()
		if got := l.bodies(); len(got) != 2 || !stored || strings.Contains(strings.Join(got, ""), "e-1") {
			t.Fatalf("while the list holds the message's topic the program gets %q, and the news are stored: %v", got, stored)
		}
		if got := l.bodies(); !strings.Contains(got[1], `"since":1`) {
			t.Errorf("the program gets the gaps as %q, want them in their order", got)
		}
		_, ids := saysOf(l.changes)
		l.host.Save(t.Context(), nativeclient.SessionNews{List: listOf(pushes), Answered: ids}, func(error) {})
		time.Sleep(time.Minute)
		synctest.Wait()
		l.wantsAnswers("other", "handled")
	})
}
''',
        '''func TestHost_AGapPassesAMessageThatWaitsForTheList(t *testing.T) {
	for name, tried := range map[string]int{"before its first try": 0, "after a try that the program refused": 1} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				l := newLibrary(t, pushes)
				l.hasItsList()
				l.answer = func(w http.ResponseWriter, _ *http.Request, n int) {
					if n <= tried {
						w.WriteHeader(http.StatusServiceUnavailable)
					}
				}
				waits := func() {
					l.gives("one", mailOn("notifications.github.acme.app.push", "e-1"))
					synctest.Wait()
				}
				if tried > 0 {
					waits()
				}
				l.host.Save(t.Context(), nativeclient.SessionNews{List: listOf(pushes, dropped)}, func(error) {})
				if tried == 0 {
					waits()
				}
				stored := false
				l.host.Save(t.Context(), nativeclient.SessionNews{Missing: []nativeclient.MissingMail{{}, {Since: time.UnixMilli(1)}}}, func(err error) { stored = err == nil })
				time.Sleep(time.Minute)
				synctest.Wait()
				got := l.bodies()
				if len(got) != tried+2 || !stored || strings.Contains(strings.Join(got[tried:], ""), "e-1") {
					t.Fatalf("while the list holds a topic of another copy the program gets %q after %d tries, and the news are stored: %v", got, tried, stored)
				}
				if !strings.Contains(got[tried+1], `"since":1`) {
					t.Errorf("the program gets the gaps as %q, want them in their order", got[tried:])
				}
				_, ids := saysOf(l.changes)
				l.host.Save(t.Context(), nativeclient.SessionNews{List: listOf(pushes), Answered: ids}, func(error) {})
				time.Sleep(time.Minute)
				synctest.Wait()
				l.wantsAnswers("one", "handled")
			})
		})
	}
}
''',
    ),
)
edit(
    "nativeclient/session_mail_cases_test.go",
    (
        '''		if heard := r.host.hears(nativeclient.WordLastHandled); len(heard) != 0 {
			t.Errorf("a session that has handled nothing hears %+v", heard)
		}
''',
        '''		if heard := r.host.hears(nativeclient.WordLastHandled); len(heard) != 1 || heard[0].MessageID != "" || heard[0].LogSeq != 0 {
			t.Errorf("a session that has handled nothing hears %+v, want that once", heard)
		}
''',
    ),
    (
        '''		if len(heard) != 1 || heard[0].MessageID != messageID(3) || heard[0].Role != (nativeclient.Role{}) {
			t.Fatalf("the host hears %+v, want the message three once", heard)
		}
		if first := r.host.nth(4); first.At.Before(heard[0].At) {
			t.Errorf("the host gets %q at %s, before the word at %s", first.Text, first.At, heard[0].At)
		}
''',
        '''		if len(heard) != 2 || heard[1].MessageID != messageID(3) || heard[1].Role != (nativeclient.Role{}) {
			t.Fatalf("the host hears %+v, want the message three once after the start", heard)
		}
		if first := r.host.nth(4); first.At.Before(heard[1].At) {
			t.Errorf("the host gets %q at %s, before the word at %s", first.Text, first.At, heard[1].At)
		}
''',
    ),
)
edit(
    "cmd/envoy-follow/follow_live_test.go",
    (
        '''		t.Logf("PROBE %s: %d gaps, want %d", when, len(p.taken("gap")), want)
''',
        '''		if got := len(p.taken("gap")); got != want {
			t.Errorf("for %s the program has %d gaps, want %d", when, got, want)
		}
''',
    ),
    (
        '''	refused := second.gaps()
	newer = e.startsFollowing(t, second, ownTopic, oneMore)
''',
        '''	refused := second.gaps()
	if slices.ContainsFunc(refused, func(p post) bool { return p.EventID != refused[0].EventID }) {
		t.Errorf("a program that refuses gets %v, want one gap again and again", refused)
	}
	newer = e.startsFollowing(t, second, ownTopic, oneMore)
''',
    ),
)
edit(
    F + "follow.go",
    (
        '''// The command keeps that gap nowhere. So a start brings it again where the program has handled no message since the list
// last changed, which Envoy's word on the last handled message shows. For that a handled message has to prove that the
// gap of its list was taken: a message waits until the command knows the list under which it came. It also waits while
''',
        '''// The command keeps that gap nowhere. So a start brings it again where the program has handled no message since the run
// before signed in or last changed the list, which Envoy's word on the last handled message shows. For that a handled
// message has to prove that the gap of its list was taken: a message waits until the command knows the list under which
// it came, and until that gap stands before it. It also waits while
''',
    ),
)
edit(
    "ARCHITECTURE.md",
    (
        '''a start brings it again where the program has handled no message since the list last changed.
''',
        '''a start brings it again where the program has handled no message since the run before signed in or last changed the list.
''',
    ),
)
edit(
    "../../docs/site/src/content/docs/dispatch/follow-from-a-program.md",
    (
        '''- again at a start, if the program has handled no message since its list last changed
''',
        '''- at a start, if the program has handled no message since the start before it or its last change of topics. Nothing has
  to be missing then
''',
    ),
    (
        '''| `the program has not taken …` |''',
        '''| `no message is handed on: …` | The line names the reason, such as a topic of another copy that is still on the list. The command goes on by itself once the list is right. If it does not, ask whoever runs your deployment |
| `the program has not taken …` |''',
    ),
)
