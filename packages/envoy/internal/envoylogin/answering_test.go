package envoylogin

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nkeys"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/ends"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/natscallout"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

var (
	startsOnNative = map[string]string{"BROKER_NATS_SESSION_PROFILES": "legacy,native", "BROKER_NATS_NEW_SESSION_PATH": "native", "BROKER_NATS_NATIVE_INSTALL": "example 1.2.3"}
	untold         = &sessionpath.Told{Problem: sessionpath.TryAgain}
)

func failedLooks(t *testing.T, failed []error) []string {
	t.Helper()
	var names []string
	for _, err := range failed {
		var look *lookFailed
		require.ErrorAs(t, err, &look)
		names = append(names, look.name)
	}
	return names
}

func setting(name, value string) func(map[string]string) {
	return func(given map[string]string) { given[name] = value }
}

func TestACopyPassesOnlyWithItsLooksRight(t *testing.T) {
	t.Parallel()
	otherKey := newSeedFile(t, nkeys.PrefixByteAccount)
	for name, row := range map[string]struct {
		change func(map[string]string)
		broker func(*copyStand) http.HandlerFunc
		deps   func(*natscallout.Deps)
		failed []string
		says   string
	}{
		"all right":                       {},
		"another key for signing":         {change: setting("BROKER_NATS_ISSUER_SEED_FILE", otherKey.path), failed: []string{lookKeys}, says: errOtherKeys.Error()},
		"a database that is not the one":  {change: setting("ENVOY_LOGIN_DATABASE_ID", anotherDatabase), failed: []string{lookDatabase}, says: errOtherDatabase.Error()},
		"the broker has another database": {broker: func(s *copyStand) http.HandlerFunc { return s.naming(anotherDatabase) }, failed: []string{lookDatabase}, says: errBrokersOtherDatabase.Error()},
		"a database user who only reads":  {change: readingOnly, failed: []string{lookDatabase, lookSignIn}, says: "read-only transaction"},
		"the token of no session": {deps: func(deps *natscallout.Deps) {
			deps.Introspect = func(context.Context, string) (oauthwire.Introspection, error) { return oauthwire.Introspection{}, nil }
		}, failed: []string{lookSignIn}, says: "token not live"},
		"no check of a service's token": {deps: func(deps *natscallout.Deps) {
			deps.ServiceToken = func(context.Context, string) (identity.Caller, error) { return identity.Caller{}, errors.New("no key") }
		}, failed: []string{lookSignIn}, says: "service token not verified"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newCopyStand(t, nil)
			s.passedBefore(t)
			require.Empty(t, s.copy(t).looksOnce(t.Context()), "a right copy before it")
			if row.broker != nil {
				s.answer(row.broker(s))
			}
			c := s.copy(t, func(given map[string]string) {
				if row.change != nil {
					row.change(given)
				}
			})
			if row.deps != nil {
				row.deps(&c.deps)
				c.answers = newAnswers(c.settings.Login.NATS, c.login.Paths, c.deps, c.trade)
			}
			for range 2 {
				failed := c.looksOnce(t.Context())
				require.Equal(t, row.failed, failedLooks(t, failed))
				if row.says != "" {
					require.ErrorContains(t, failed[len(failed)-1], row.says)
				}
			}
		})
	}
}

func TestTheLookFindsThePathThatCipherCannot(t *testing.T) {
	t.Parallel()
	s := newCopyStand(t, startsOnNative)
	s.told.Store(untold)
	c := s.copy(t)
	require.Empty(t, c.looksOnce(t.Context()))
	c.tellPassed(t.Context())
	c.requireSeries(t, 1, 0, "no token of the broker's has named a path")
	known, err := c.contacts.known(t.Context())
	require.NoError(t, err)
	require.True(t, known, "the broker took part in every look")
	var path string
	require.NoError(t, s.pool.QueryRow(t.Context(), `select path from session_paths where session = $1`, lookSession).Scan(&path))
	require.Equal(t, "native", path)

	in, err := s.trade(t.Context())
	require.NoError(t, err)
	c.deps.Introspect = func(context.Context, string) (oauthwire.Introspection, error) {
		return s.introspection("ses_other"), nil
	}
	_, refused := natscallout.DecideWithin(t.Context(), c.deps, c.settings.Login.NATS.Services, in.request())
	require.NotNil(t, refused, "another session with such a token")

	require.Equal(t, []string{lookDatabase, lookSignIn}, failedLooks(t, s.copy(t, readingOnly).looksOnce(t.Context())), "a user who only reads")

	s.told.Store(&sessionpath.Told{Path: sessionpath.Native})
	require.Empty(t, c.looksOnce(t.Context()))
	c.requireSeries(t, 0, 0, "the token names a path")

	restored := newCopyStand(t, map[string]string{"BROKER_NATS_SESSION_PROFILES": "restore"})
	restored.told.Store(untold)
	copied := restored.copy(t)
	require.Empty(t, copied.looksOnce(t.Context()))
	copied.requireSeries(t, 0, 0, "in a restore the refusal is the right answer")
}

func TestTheLookAsksWhereItsPathGetsIn(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		newSessions, letIn string
	}{
		"native, at the new servers alone": {"native", "legacy"},
		"native, at both":                  {"native", "legacy,native"},
		"legacy, at today's servers alone": {"legacy", "legacy"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newCopyStand(t, map[string]string{
				"BROKER_NATS_SESSION_PROFILES": "legacy,native", "BROKER_NATS_NATIVE_INSTALL": "example 1.2.3", "BROKER_NATS_NEW_SESSION_PATH": row.newSessions,
				"BROKER_NATS_PATHS_LET_IN": row.letIn, "BROKER_NATIVE_NATS_URLS": "nats://new.example:4222",
			})
			s.told.Store(&sessionpath.Told{Path: sessionpath.Path(row.newSessions)})
			require.Empty(t, s.copy(t).looksOnce(t.Context()))
		})
	}
}

func TestAWrongAddressIsNoOutage(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		away, heard, passed, wrong bool
		failed                     []string
	}{
		"the broker answers":                                {},
		"it answers, and this is another database":          {wrong: true, failed: []string{lookDatabase}},
		"away for all, and the address passed before":       {away: true, passed: true},
		"away for all, and the address never passed":        {away: true, failed: []string{lookDatabase}},
		"away for this copy alone":                          {away: true, heard: true, passed: true, failed: []string{lookDatabase}},
		"away for this copy alone, which never passed":      {away: true, heard: true, failed: []string{lookDatabase}},
		"away for all, and this is another database":        {away: true, passed: true, wrong: true, failed: []string{lookDatabase}},
		"away for this copy alone, and it is another's one": {away: true, heard: true, passed: true, wrong: true, failed: []string{lookDatabase}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newCopyStand(t, nil)
			if row.away {
				s.given["ENVOY_LOGIN_CIPHER_URL"] = "http://" + testport.Refused(t)
			}
			if row.passed {
				s.passedBefore(t)
			}
			if row.heard {
				s.exec(t, `insert into login_contacts (broker_url, answered_at) values ('http://other.example', clock_timestamp())`)
			}
			if row.wrong {
				s.given["ENVOY_LOGIN_DATABASE_ID"] = anotherDatabase
			}
			require.Equal(t, row.failed, failedLooks(t, s.copy(t).looksOnce(t.Context())))
		})
	}
	for _, status := range []int{http.StatusNotFound, http.StatusServiceUnavailable} {
		t.Run(fmt.Sprintf("a second copy, whose address answers %d", status), func(t *testing.T) {
			t.Parallel()
			s := newCopyStand(t, nil)
			s.exec(t, `insert into login_contacts (broker_url, answered_at, passed_at) values ('http://other.example', now() - interval '1 day', now() - interval '1 day')`)
			s.answer(refusing(status))
			c := s.copy(t)
			require.Equal(t, []string{lookDatabase}, failedLooks(t, c.looksOnce(t.Context())))
			heard, err := c.contacts.answersAny(t.Context())
			require.NoError(t, err)
			require.False(t, heard, "such an answer counts as none for the other copies")
		})
	}
}

func TestASlowCipherKeepsNobodyOut(t *testing.T) {
	t.Parallel()
	const long, now = 11 * time.Second, time.Duration(0)
	slow := func(s *copyStand) http.HandlerFunc { return after(2*time.Second, s.naming(s.database)) }
	status := func(status int) func(*copyStand) http.HandlerFunc {
		return func(*copyStand) http.HandlerFunc { return refusing(status) }
	}
	unnamed := func(s *copyStand) http.HandlerFunc { return s.naming("") }
	unreadable := func(s *copyStand) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if r.PostFormValue("token") == lookToken {
				fmt.Fprint(w, "{")
				return
			}
			s.naming(s.database)(w, r)
		}
	}
	for name, row := range map[string]struct {
		broker         func(*copyStand) http.HandlerFunc
		trade          func(context.Context) (signIn, error)
		read           func(context.Context, string) (oauthwire.Introspection, error)
		inTime         *time.Duration
		unknown, wrong bool
		failed         []string
		signInPassed   bool
	}{
		"slow":                                       {broker: slow},
		"slow, and nobody got an answer in time":     {broker: slow, inTime: new(long)},
		"slow for this copy alone":                   {broker: slow, inTime: new(now), failed: []string{lookSignIn}},
		"slow, at a new address":                     {broker: slow, unknown: true, failed: []string{lookSignIn}},
		"slow, and this is another database":         {broker: slow, wrong: true, failed: []string{lookDatabase}},
		"503":                                        {broker: status(http.StatusServiceUnavailable), inTime: new(now)},
		"503, at a new address":                      {broker: status(http.StatusServiceUnavailable), unknown: true, failed: []string{lookDatabase}},
		"429":                                        {broker: status(http.StatusTooManyRequests), inTime: new(now)},
		"no database named":                          {broker: unnamed, inTime: new(now), signInPassed: true},
		"no database named, at a new address":        {broker: unnamed, unknown: true, failed: []string{lookDatabase}},
		"no database named, and this is another":     {broker: unnamed, wrong: true, failed: []string{lookDatabase}},
		"no answer to the trade for this copy alone": {trade: func(context.Context) (signIn, error) { return signIn{}, context.DeadlineExceeded }, inTime: new(now), failed: []string{lookSignIn}},
		"no time to ask about the token, for this copy alone": {read: func(context.Context, string) (oauthwire.Introspection, error) {
			return oauthwire.Introspection{}, ciphertoken.ErrNoAnswer
		}, inTime: new(now), failed: []string{lookSignIn}},
		"an answer that cannot be read":             {broker: unreadable, inTime: new(now), failed: []string{lookSignIn}},
		"an answer that cannot be read, for nobody": {broker: unreadable, inTime: new(long), failed: []string{lookSignIn}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newCopyStand(t, nil)
			if !row.unknown {
				s.passedBefore(t)
			}
			if row.inTime != nil {
				s.wrote(t, ends.NoteInTime, *row.inTime)
			}
			if row.wrong {
				s.given["ENVOY_LOGIN_DATABASE_ID"] = anotherDatabase
			}
			if row.broker != nil {
				s.answer(row.broker(s))
			}
			c := s.copy(t)
			if row.trade != nil {
				c.trade = row.trade
			}
			if row.read != nil {
				c.deps.Introspect = row.read
			}
			c.answers = newAnswers(c.settings.Login.NATS, c.login.Paths, c.deps, c.trade)
			failed := c.looksOnce(t.Context())
			require.Equal(t, row.failed, failedLooks(t, failed), "%v", failed)
			if row.failed == nil {
				c.tellPassed(t.Context())
				signIn := 1
				if row.signInPassed {
					signIn = 0
				}
				c.requireSeries(t, signIn, 1, "until the broker is well")
				require.Contains(t, c.logs.String(), "joins the hub's login without the broker")
			}
		})
	}
}

func TestACopyThatJoinedWithoutCipherSaysSo(t *testing.T) {
	t.Parallel()
	s := newCopyStand(t, nil)
	s.passedBefore(t)
	s.answer(refusing(http.StatusServiceUnavailable))
	c := s.copy(t)
	require.Empty(t, c.looksOnce(t.Context()))
	c.tellPassed(t.Context())
	c.requireSeries(t, 1, 1, "the broker is away")
	require.Error(t, c.askAgain(t.Context()))
	c.requireSeries(t, 1, 1, "the broker is still away")

	s.answer(s.naming(s.database))
	require.NoError(t, c.askAgain(t.Context()))
	c.requireSeries(t, 1, 0, "the broker names the right database")
	require.Equal(t, []string{ends.NoteInTime}, s.notes(t))

	s.answer(s.naming(anotherDatabase))
	require.ErrorIs(t, c.askAgain(t.Context()), errBrokersOtherDatabase)
	c.requireSeries(t, 1, 1, "the broker names another database")
}

func TestALookThatFailsOnceWakesNobody(t *testing.T) {
	t.Parallel()
	var fault error
	l := &look{name: lookSignIn, check: func(context.Context) error { return fault }}
	clock := clocktest.New(time.Now())
	late := errors.New("a read took too long")
	for i, step := range []struct {
		fault  error
		passed bool
	}{{late, false}, {nil, true}, {late, true}, {nil, true}, {late, true}, {late, false}, {late, false}, {nil, true}} {
		fault = step.fault
		require.Equal(t, step.fault, l.make(t.Context(), clock))
		require.Equal(t, step.passed, l.passed.Load(), "after look %d", i+1)
	}
}

func TestTheContactIsOnTheDatabasesClock(t *testing.T) {
	t.Parallel()
	for _, off := range []time.Duration{-2 * time.Minute, 2 * time.Minute} {
		t.Run(off.String(), func(t *testing.T) {
			t.Parallel()
			s := newCopyStand(t, nil)
			c := s.copyAt(t, clocktest.New(time.Now().Add(off)))
			_, inTime, err := c.ask(t.Context())
			require.NoError(t, err)
			require.True(t, inTime)
			heard, err := s.copy(t).contacts.answersAny(t.Context())
			require.NoError(t, err)
			require.True(t, heard)
			var near bool
			require.NoError(t, s.pool.QueryRow(t.Context(), `select abs(extract(epoch from clock_timestamp() - answered_at)) < 60 from login_contacts`).Scan(&near))
			require.True(t, near)
		})
	}
}

func TestThreeCopiesLookAtOnce(t *testing.T) {
	t.Parallel()
	s := newCopyStand(t, startsOnNative)
	s.told.Store(&sessionpath.Told{Path: sessionpath.Native})
	var looking sync.WaitGroup
	for number := range 3 {
		c := s.copy(t)
		looking.Go(func() {
			for round := range 5 {
				if failed := c.looksOnce(t.Context()); len(failed) > 0 {
					t.Errorf("copy %d, round %d: %v", number, round, errors.Join(failed...))
				}
			}
		})
	}
	looking.Wait()
}

func (s *copyStand) old(t *testing.T) {
	t.Helper()
	s.exec(t, `insert into session_paths (session, path, link, set_at, used_at) values ('ses_old', 'legacy', 'a-link', now() - interval '60 days', now() - interval '60 days')`)
	s.exec(t, `insert into session_lists (session, id, access, projects, identity, ends_at) values ('ses_old', 'a-list', '', '{}', '', now() - interval '1 day')`)
	s.exec(t, `insert into nats_cuts (kind, record, cause, finished_at) values ('token', 'a-token', 'a test', now() - interval '2 days')`)
}

func (s *copyStand) oldLeft(t *testing.T) (left int) {
	t.Helper()
	require.NoError(t, s.pool.QueryRow(t.Context(), `select (select count(*) from session_paths where session = 'ses_old') + (select count(*) from session_lists where session = 'ses_old')
		+ (select count(*) from nats_cuts where record = 'a-token')`).Scan(&left))
	return left
}

func TestOnlyACopyThatAnswersSweeps(t *testing.T) {
	t.Parallel()
	s := newCopyStand(t, nil)
	hub := testnats.StartWithCallout(t, s.keys)
	s.given["BROKER_NATS_URLS"] = hub
	s.old(t)

	judge := s.copy(t, setting("ENVOY_LOGIN_MODE", "judge"))
	ctx, stop := context.WithCancel(t.Context())
	judged := make(chan error, 1)
	go func() {
		judged <- judging(judge.settings, judge.login, judge.sets, newHealth(judge.sets, nil), judge.broker, metrics.New(), judge.clock, judge.log)(ctx, judge.deps, func(error) {})
	}()
	testwait.Eventually(t, "the judge to start at the hub", func() bool { return len(judge.sets.Running()) > 0 })
	testwait.Span(t, time.Second, "a judge that sweeps does it at once")
	require.Equal(t, 3, s.oldLeft(t), "rows that a judge leaves")
	stop()
	<-judged

	s.copy(t).start(t)
	testwait.Eventually(t, "the copy that answers to delete the old rows", func() bool { return s.oldLeft(t) == 0 })
}

func TestTheProgramsNotesSayWhatTheyMean(t *testing.T) {
	t.Parallel()
	both, program := []string{ends.NoteInTime, ends.NoteProgram, ends.NoteProgramAtHub, ends.NoteProgramAtNewHub}, []string{ends.NoteInTime, ends.NoteProgram}
	for name, row := range map[string]struct {
		todayAway, newAway, slow, fails bool
		want                            []string
	}{
		"both sets answer":             {want: both},
		"today's servers are away":     {todayAway: true, want: []string{ends.NoteInTime, ends.NoteProgram, ends.NoteProgramAtNewHub}},
		"the new servers are away":     {newAway: true, want: []string{ends.NoteInTime, ends.NoteProgram, ends.NoteProgramAtHub}},
		"the hub is away":              {todayAway: true, newAway: true, want: program},
		"the broker needs two seconds": {slow: true, want: both[1:]},
		"its looks do not let it in":   {fails: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newCopyStand(t, map[string]string{"BROKER_NATS_SESSION_PROFILES": "legacy,native", "BROKER_NATS_NATIVE_INSTALL": "example 1.2.3", "BROKER_NATS_PATHS_LET_IN": "legacy"})
			address := func(away bool) string {
				if away {
					return "nats://" + testport.Refused(t)
				}
				return testnats.StartWithCallout(t, s.keys)
			}
			s.given["BROKER_NATS_URLS"], s.given["BROKER_NATIVE_NATS_URLS"] = address(row.todayAway), address(row.newAway)
			if row.slow {
				s.passedBefore(t)
				s.answer(after(2*time.Second, s.naming(s.database)))
			}
			if row.fails {
				s.given["ENVOY_LOGIN_DATABASE_ID"] = anotherDatabase
			}
			s.copy(t).start(t)
			if row.want != nil {
				testwait.Until(t, fmt.Sprintf("the notes %v", row.want), func() ([]string, bool) {
					notes := s.notes(t)
					return notes, slices.Equal(notes, row.want)
				})
			}
			testwait.Span(t, 6*time.Second, "each note is written again every five seconds, and a wrong one would come by then")
			require.Equal(t, row.want, s.notes(t))
		})
	}
}

func TestTheHubsAbsenceTakesNoCopyAway(t *testing.T) {
	t.Parallel()
	ready := func(c *testCopy) error { return c.health.check(t.Context()) }
	t.Run("nothing listens there", func(t *testing.T) {
		t.Parallel()
		s := newCopyStand(t, nil)
		s.given["BROKER_NATS_URLS"] = "nats://" + testport.Refused(t)
		c := s.copy(t)
		started := time.Now()
		c.start(t)
		testwait.Eventually(t, "the looks to pass", func() bool { return errors.Is(ready(c), natscallout.ErrLoginPending) })
		testwait.Eventually(t, "the copy to get ready without the hub", func() bool { return ready(c) == nil })
		require.GreaterOrEqual(t, time.Since(started), 10*time.Second)
	})
	t.Run("nothing listens there, and another copy stands in the queue", func(t *testing.T) {
		t.Parallel()
		s := newCopyStand(t, nil)
		s.given["BROKER_NATS_URLS"] = "nats://" + testport.Refused(t)
		s.wrote(t, ends.NoteProgramAtHub, -time.Hour)
		c := s.copy(t)
		c.start(t)
		testwait.Eventually(t, "the time in which the hub could have answered to end", func() bool { return errors.Is(ready(c), errOnlyItOut) })
		testwait.Span(t, 2*time.Second, "the copy stays out for as long as the other stands in the queue")
		require.ErrorIs(t, ready(c), errOnlyItOut)
	})
	t.Run("the hub goes away later", func(t *testing.T) {
		t.Parallel()
		s := newCopyStand(t, nil)
		hub, address := testnats.StartWithCalloutServer(t, s.keys)
		s.given["BROKER_NATS_URLS"] = address
		c := s.copy(t)
		stop := c.start(t)
		testwait.Eventually(t, "the copy to get ready", func() bool { return ready(c) == nil })
		require.True(t, c.sets.Stood())
		s.wrote(t, ends.NoteProgramAtHub, -time.Hour)
		hub.Stop(t)
		testwait.Eventually(t, "the copy to lose the hub", func() bool { today, _ := c.sets.Stands(); return !today })
		require.NoError(t, ready(c))
		stop()
		require.ErrorIs(t, ready(c), errStopping)
	})
}
