//go:build unix

package privateprojects

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/natsgrant"
)

type answers = func(at time.Duration) (envoybus.PrivateProjectsCopies, error)

func silentIn(from, to time.Duration) answers {
	return func(at time.Duration) (envoybus.PrivateProjectsCopies, error) {
		if at >= from && at < to {
			return envoybus.PrivateProjectsCopies{}, errNoAnswer
		}
		return allCurrent, nil
	}
}

func ledFrom(change time.Duration, behindUntil time.Duration) answers {
	return func(at time.Duration) (envoybus.PrivateProjectsCopies, error) {
		if at < change {
			return allCurrent, nil
		}
		next := envoybus.PrivateProjectsCopies{Leader: "n2", LeaderSince: allCurrent.LeaderSince.Add(time.Hour)}
		if at < behindUntil {
			next.Behind = "n1 not current, lag 0"
		}
		return next, nil
	}
}

func TestACountGoesOnOnlyWhileNoMessageServerIsSeenToHang(t *testing.T) {
	t.Parallel()
	const twenty = 20 * time.Minute
	for _, row := range []struct {
		name    string
		answer  answers
		private time.Duration
		begins  int
	}{
		{"every answer is quiet", quietly, envoyWait, 1},
		{"one copy is not current in five answers", func(at time.Duration) (envoybus.PrivateProjectsCopies, error) {
			copies := allCurrent
			if at >= twenty && at < twenty+10*time.Second {
				copies.Behind = "n3 not current, lag 0"
			}
			return copies, nil
		}, twenty + 10*time.Second + envoyWait, 2},
		{"another server leads, and the former one is not current", ledFrom(twenty, twenty+10*time.Second), twenty + 10*time.Second + envoyWait, 2},
		{"another server leads, and names every copy as current", ledFrom(twenty, twenty), twenty + 2*time.Second + envoyWait, 2},
		{"the same server leads again after a break", func(at time.Duration) (envoybus.PrivateProjectsCopies, error) {
			copies := allCurrent
			if at >= twenty {
				copies.LeaderSince = copies.LeaderSince.Add(time.Hour)
			}
			return copies, nil
		}, twenty + 2*time.Second + envoyWait, 2},
		{"no answer for 11 seconds", silentIn(twenty, twenty+11*time.Second), twenty + 12*time.Second + envoyWait, 2},
		{"no answer for 8 seconds", silentIn(twenty, twenty+8*time.Second), envoyWait, 1},
		{"no answer from minute 29 to minute 31", silentIn(29*time.Minute, 31*time.Minute), 31*time.Minute + envoyWait, 2},
		{"a single server without copies", func(time.Duration) (envoybus.PrivateProjectsCopies, error) {
			return envoybus.PrivateProjectsCopies{Leader: "n1"}, nil
		}, envoyWait, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newCountRig(t)
			r.answer = row.answer
			r.begun(t)
			require.Equal(t, row.private, r.privateAt(t, 3*envoyWait))
			require.Len(t, r.beginnings(t), row.begins)
		})
	}
}

func TestAProcessThatStoodStillEndsNoCountWithAnOldAnswer(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		wake func(t *testing.T, r *countRig)
	}{
		{"its pass wakes before its question", func(t *testing.T, r *countRig) {
			r.clock.Advance(31*time.Minute - r.at())
			r.pass(t)
		}},
		{"its question was on its way", func(t *testing.T, r *countRig) {
			r.count.copies = func(context.Context) (envoybus.PrivateProjectsCopies, error) {
				r.clock.Advance(2*time.Minute - natsgrant.PrivateProjectsCopiesEvery)
				return allCurrent, nil
			}
			r.step(t, natsgrant.PrivateProjectsCopiesEvery)
			r.count.copies = func(context.Context) (envoybus.PrivateProjectsCopies, error) { return allCurrent, nil }
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newCountRig(t)
			r.begun(t)
			r.run(t, 29*time.Minute)
			row.wake(t, r)
			require.Equal(t, 31*time.Minute, r.at())
			r.requireGoingPrivate(t)
			require.Equal(t, 31*time.Minute+natsgrant.PrivateProjectsCopiesEvery+envoyWait, r.privateAt(t, 3*envoyWait))
		})
	}
}

func TestAHangWhileTheSwitchEndsKeepsItOpen(t *testing.T) {
	t.Parallel()
	const still = natsgrant.PrivateProjectsCopiesSilence + time.Second
	for _, row := range []struct {
		name string
		end  func(t *testing.T, r *countRig)
	}{
		{"the process stands still before its pass", func(t *testing.T, r *countRig) {
			r.own = missingOwnCheck
			r.step(t, natsgrant.PrivateProjectsCopiesEvery)
			require.Equal(t, []string{missingOwnCheck}, r.count.Missing("ONE", r.newestRevision(t, "ONE"), envoyWait), "control: the count is through")
			r.own = ""
			r.clock.Advance(still)
			r.pass(t)
		}},
		{"the process stands still while the pass asks the database", func(t *testing.T, r *countRig) {
			r.checking = func() { r.clock.Advance(still) }
			r.step(t, natsgrant.PrivateProjectsCopiesEvery)
			r.checking = func() {}
		}},
		{"the process stands still while the end waits for the project's lock", func(t *testing.T, r *countRig) {
			r.endWaitsForItsProject(t, func() { r.clock.Advance(still) })
		}},
		{"a copy is not current while the end waits for the project's lock", func(t *testing.T, r *countRig) {
			r.endWaitsForItsProject(t, func() {
				r.answer = func(time.Duration) (envoybus.PrivateProjectsCopies, error) {
					copies := allCurrent
					copies.Behind = "n3 not current, lag 0"
					return copies, nil
				}
				r.count.askServers(t.Context())
				r.answer = quietly
			})
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newCountRig(t)
			r.begun(t)
			r.run(t, envoyWait-natsgrant.PrivateProjectsCopiesEvery)
			row.end(t, r)
			r.requireGoingPrivate(t)
			require.Equal(t, r.at()+natsgrant.PrivateProjectsCopiesEvery+envoyWait, r.privateAt(t, 3*envoyWait))
		})
	}
}

func TestARefusedQuestionHoldsBackPrivateAndNamesEnvoy(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		from time.Duration
	}{
		{"from the click on", -beforeEntry},
		{"from minute 5 on", 5 * time.Minute},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newCountRig(t)
			r.answer = silentIn(row.from, 24*time.Hour)
			r.begun(t)
			r.run(t, envoyWait-beforeEntry-natsgrant.PrivateProjectsCopiesEvery)
			require.Empty(t, r.count.Missing("ONE", r.newestRevision(t, "ONE"), r.at()+beforeEntry), "the page names something before 30 minutes after the click")
			r.run(t, envoyWait-beforeEntry)
			require.Equal(t, []string{missingEnvoy}, r.count.Missing("ONE", r.newestRevision(t, "ONE"), r.at()+beforeEntry))
			require.Equal(t, never, r.privateAt(t, 4*envoyWait))
			require.Equal(t, []string{missingEnvoy}, r.count.Missing("ONE", r.newestRevision(t, "ONE"), r.at()+beforeEntry))
		})
	}
}

func TestTheMessageServersAreAskedOnlyWhileAProjectGoesPrivate(t *testing.T) {
	t.Parallel()
	r := newCountRig(t)
	asked := 0
	r.answer = func(time.Duration) (envoybus.PrivateProjectsCopies, error) {
		asked++
		return allCurrent, nil
	}
	require.Zero(t, r.count.askServers(t.Context()))
	require.Zero(t, asked)
	r.clicked(t)
	require.Equal(t, r.clock.Now().Add(natsgrant.PrivateProjectsCopiesEvery), r.count.askServers(t.Context()))
	require.Equal(t, 1, asked)
	r.click(t, "public")
	r.pass(t)
	require.Zero(t, r.count.askServers(t.Context()))
	require.Equal(t, 1, asked)
}
