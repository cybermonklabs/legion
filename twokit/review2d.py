import sys, pathlib
root = pathlib.Path(sys.argv[1]) / "packages/envoy"
def swap(path, pairs):
    p = root / path; s = p.read_text()
    for old, new in pairs:
        assert s.count(old) == 1, (path, s.count(old), old)
        s = s.replace(old, new)
    p.write_text(s)
swap("nativeclient/nats.go", [
('''// live. What NATS refuses on it goes to Events.Failed. Options of the Rights can change both.
''', '''// live. What NATS refuses on it goes to Events.Failed. Options of the Rights can change both. A sign-in lasts for a
// time, so its end is a loss like any other and no failure.
'''),
('''					nats.ErrorHandler(func(_ *nats.Conn, _ *nats.Subscription, err error) {
						if !errors''', '''					nats.ErrorHandler(func(_ *nats.Conn, _ *nats.Subscription, err error) {
						if errors.Is(err, nats.ErrAuthExpired) {
							return
						}
						if !errors'''),
])
swap("nativeclient/nats_live_test.go", [
('''func liveWantNoURL(''', '''type liveExpiry struct {
	net.Conn
	isOver *atomic.Bool
}

func (c liveExpiry) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if err == nil && c.isOver.Load() {
		return copy(p, "-ERR 'User Authentication Expired'\\r\\n"), nil
	}
	return n, err
}

func liveWantNoURL('''),
('''func TestNATSAForcedReconnectEndsTheConnection(''', '''func TestNATSTheEndOfASignInIsALossAndNoFailure(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t, "")
	cfg, under := r.config(t), rights("full")
	isOver, disconnected := new(atomic.Bool), make(chan error, 16)
	cfg.Dialer = liveDialer(func(conn net.Conn) net.Conn { return liveExpiry{conn, isOver} })
	under.NATS = []nats.Option{nats.DisconnectErrHandler(func(_ *nats.Conn, err error) { disconnected <- err })}
	end := liveDial(t, cfg, under)
	isOver.Store(true)
	role, _ := liveSubjects(t, under)
	liveSend(t, end, role, "the last request", liveID())
	if err := testwait.Receive(t, "the word that the connection is lost", end.lost); !errors.Is(err, nats.ErrAuthExpired) {
		t.Errorf("the loss is told as %v, want that the sign-in has ended", err)
	}
	_ = testwait.Receive(t, "the end of the connection, which nats.go tells after the error", disconnected)
	if len(end.failed) != 0 {
		t.Errorf("the end of a sign-in is told as a failure: %v", <-end.failed)
	}
}

func TestNATSAForcedReconnectEndsTheConnection('''),
])
swap("cmd/envoy-follow/follow/newer_test.go", [
('''func TestNewerCopy_AnOlderCopyLeavesTheListToTheNewerOne(''', '''func TestNewerCopy_AStopIsNoEndOfTheNewerOne(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var lines []string
		asked := 0
		n := newNewerCopy(clock.Real(), func(line string) { lines = append(lines, line) }, func(error) {}, func(ctx context.Context, _ time.Duration) (bool, bool) {
			if asked++; asked == 1 {
				return true, true
			}
			<-ctx.Done()
			return false, false
		})
		ctx, stop := context.WithCancel(t.Context())
		time.AfterFunc(time.Second, stop)
		n.watches(ctx)
		if asked != 2 || len(lines) != 1 || !strings.Contains(lines[0], "a newer copy of this program runs") {
			t.Errorf("after %d questions the older copy says %q at its stop, want that a newer one runs and no more", asked, lines)
		}
	})
}

func TestNewerCopy_AnOlderCopyWithoutMailHearsOfTheNewerOnesEndAtOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := newLibrary(t, pushes)
		synctest.Wait()
		l.says(true, true)
		time.Sleep(time.Minute)
		synctest.Wait()
		stillRuns := true
		l.mu.Lock()
		l.word = func(maxAge time.Duration) (bool, bool) {
			stillRuns = stillRuns && maxAge == beatsWithin
			return stillRuns, true
		}
		l.mu.Unlock()
		time.Sleep(askedEvery)
		synctest.Wait()
		if l.said("has ended, so this one goes on") != 1 {
			t.Errorf("the older copy says %q, and its last heartbeat is no fresh word", l.lines)
		}
	})
}

func TestNewerCopy_AnOlderCopyLeavesTheListToTheNewerOne('''),
('	"slices"\n	"testing"\n', '	"slices"\n	"strings"\n	"testing"\n'),
])
swap("cmd/envoy-follow/follow/host_test.go", [
('''func TestHost_AMessageForTheRecordAloneDoesNotReachTheProgram(''', '''func TestHost_AChangeOfTheListWaitsForNoTimer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := newLibrary(t, pushes, team)
		synctest.Wait()
		var ids []string
		l.host.WholeList(t.Context(), func(changes []nativeclient.TopicChange, _ bool, _ error) { _, ids = saysOf(changes) })
		synctest.Wait()
		if len(ids) != 2 {
			t.Errorf("the library gets %q for the whole list at once, want 2 changes", ids)
		}
		l.host.Save(t.Context(), nativeclient.SessionNews{List: listOf(pushes, team, dropped), Answered: ids}, func(error) {})
		synctest.Wait()
		wantsChanges(t, "at once", l.changes, "end "+dropped)
	})
}

func TestHost_AMessageForTheRecordAloneDoesNotReachTheProgram('''),
])
swap("cmd/envoy-follow/follow/topics_test.go", [
('''func TestTopicList_ATopicThatAnotherCopyChangedBeforeTheAnswerIsChangedAgain(''', '''func TestTopicList_AChangeBeforeTheWholeListIsWaitedForNoMore(t *testing.T) {
	t.Parallel()
	l := newTopicList([]string{pushes, team})
	l.whole()
	_, ids := saysOf(l.whole())
	l.takes(nativeclient.SessionNews{List: listOf(pushes, team), Answered: ids})
	if !l.isSettled() {
		t.Error("the list is not settled, though Envoy has answered each change of the newest whole list")
	}
}

func TestTopicList_ATopicThatAnotherCopyChangedBeforeTheAnswerIsChangedAgain('''),
])
