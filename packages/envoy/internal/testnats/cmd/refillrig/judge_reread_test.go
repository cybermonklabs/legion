package main

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// rereadInstall is the install line's time in every case, fixed so that no case reads a clock. Its
// second is not whole, so a bus text line timed to that second falls before it.
var rereadInstall = time.Date(2026, time.December, 20, 10, 0, 0, 500_000_000, time.Local).UnixNano()

// rereadAt is the time ms milliseconds after the install line.
func rereadAt(ms int64) int64 { return rereadInstall + ms*int64(time.Millisecond) }

// rereadLogLine is one JSON line of the listener's log.
func rereadLogLine(t *testing.T, at int64, msg string, attrs map[string]any) string {
	t.Helper()
	record := map[string]any{"time": time.Unix(0, at).Format(time.RFC3339Nano), "level": "INFO", "msg": msg, "bucket": "envoy_sessions"}
	for key, value := range attrs {
		record[key] = value
	}
	line, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	return string(line)
}

// rereadDisconnected is the bus's text line for a lost connection, timed to the second of the
// install line, which is before it.
func rereadDisconnected() string {
	return time.Unix(0, rereadInstall).Format("2006/01/02 15:04:05") + ` INFO envoy nats disconnected name="envoy-listener test" error="nats: stale connection"`
}

func rereadInstallLine(t *testing.T, at int64) string {
	return rereadLogLine(t, at, "session registry bucket was recreated; its cache is re-read from the new bucket and kept until the read completes", nil)
}

// rereadAnswer is a 200 of the session list that lists every record of a=2:1,b=2:1.
func rereadAnswer(start, end int64) observation {
	return observation{List: "sessions", Start: start, End: end, Status: http.StatusOK, Rows: 4, Sets: map[string]string{"a": encodeRuns([]byte("11")), "b": encodeRuns([]byte("11"))}}
}

// rereadPhase is one phase's inputs to judgeReread: the listener's log, the recreated list's
// answers, and the relay's log, whose earlier lines come before the phase's offset.
type rereadPhase struct {
	log     []string
	obs     []observation
	earlier []holdEntry
	holds   []holdEntry
}

// heldRereadPhase is a phase that passes: the read runs from the install line to the completed
// line 200 ms later; one answer falls inside it and ends at +30 ms, and one begins after the
// settle; the relay saw the read's watch made, held it at +5 ms with records still pending, and
// released it 4 ms after the answer inside ended. The relay's log begins with the interests
// phase's lines, before the offset.
func heldRereadPhase(t *testing.T) rereadPhase {
	const stream = "KV_envoy_sessions"
	return rereadPhase{
		log: []string{
			rereadLogLine(t, rereadAt(-20), "session registry bucket was recreated under its watcher; its cache stops following and is re-read from the new bucket, kept until the read completes", nil),
			rereadInstallLine(t, rereadAt(0)),
			rereadLogLine(t, rereadAt(200), "session registry cache warm-up", map[string]any{"elapsed_ms": 200, "entries": 4, "outcome": "completed"}),
		},
		obs: []observation{
			rereadAnswer(rereadAt(10), rereadAt(30)),
			rereadAnswer(rereadAt(1250), rereadAt(1260)),
		},
		earlier: []holdEntry{
			{Time: rereadAt(-3000), Event: holdArmed, Phase: "interests", Stream: "KV_envoy_interests"},
			{Time: rereadAt(-2990), Event: holdCreate, Phase: "interests", Stream: "KV_envoy_interests", Kind: createWatch, Conn: 1, Sid: "4", Consumer: "i1", DeliverSubject: "_INBOX.interests"},
			{Time: rereadAt(-2980), Event: holdHold, Phase: "interests", Stream: "KV_envoy_interests", Conn: 1, Sid: "4", Consumer: "i1", Seq: 3, Pending: 2, FirstPending: 4},
			{Time: rereadAt(-2950), Event: holdRelease, Phase: "interests", Stream: "KV_envoy_interests", Cause: releaseObserved, Frames: 2, Held: 30 * int64(time.Millisecond)},
		},
		holds: []holdEntry{
			{Time: rereadAt(-100), Event: holdArmed, Phase: "identical", Stream: stream},
			{Time: rereadAt(-5), Event: holdCreate, Phase: "identical", Stream: stream, Kind: createWatch, Conn: 1, Sid: "7", Consumer: "c1", DeliverSubject: "_INBOX.read"},
			{Time: rereadAt(5), Event: holdHold, Phase: "identical", Stream: stream, Conn: 1, Sid: "7", Consumer: "c1", Seq: 3, Pending: 2, FirstPending: 4},
			{Time: rereadAt(34), Event: holdRelease, Phase: "identical", Stream: stream, Cause: releaseObserved, Frames: 3, Held: 29 * int64(time.Millisecond)},
		},
	}
}

// entry is p's relay line of event, for a case to change.
func (p rereadPhase) entry(t *testing.T, event string) *holdEntry {
	t.Helper()
	for i := range p.holds {
		if p.holds[i].Event == event {
			return &p.holds[i]
		}
	}
	t.Fatalf("the phase has no %s line", event)
	return nil
}

// without is p with no relay line of event.
func (p rereadPhase) without(event string) rereadPhase {
	var kept []holdEntry
	for _, h := range p.holds {
		if h.Event != event {
			kept = append(kept, h)
		}
	}
	p.holds = kept
	return p
}

// judge writes p's files into a directory of t's and judges them, with the relay's three flags
// when holds is true.
func (p rereadPhase) judge(t *testing.T, holds bool) verdict {
	t.Helper()
	dir := t.TempDir()
	logPath, obsPath, holdsPath := filepath.Join(dir, "listener.log"), filepath.Join(dir, "obs.jsonl"), filepath.Join(dir, "readhold.jsonl")
	writeRereadFile(t, logPath, strings.Join(p.log, "\n")+"\n")
	writeRereadFile(t, obsPath, jsonLines(t, p.obs...))
	earlier, phase := jsonLines(t, p.earlier...), jsonLines(t, p.holds...)
	writeRereadFile(t, holdsPath, earlier+phase)
	args := []string{"-log", logPath, "-offset", "0", "-registry", "session registry", "-obs", obsPath, "-before", "a=2:1,b=2:1", "-after", "a=2:1,b=2:1"}
	if holds {
		args = append(args, "-holds", holdsPath, "-holds-offset", strconv.Itoa(len(earlier)), "-phase", "identical")
	}
	v, err := judgeReread(args)
	if err != nil {
		t.Fatalf("judge reread: %v", err)
	}
	return v
}

func writeRereadFile(t *testing.T, path, text string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

// wantReread fails t unless v found no problem and its invalid reason says invalid, or is empty
// when invalid is.
func wantReread(t *testing.T, v verdict, invalid string) {
	t.Helper()
	if len(v.problems) > 0 {
		t.Fatalf("judge reread found %q, want no problem", v.problems)
	}
	switch {
	case invalid == "" && v.invalid != "":
		t.Fatalf("judge reread: INVALID %s, want no invalid reason", v.invalid)
	case invalid != "" && !strings.Contains(v.invalid, invalid):
		t.Fatalf("judge reread: invalid reason %q, want one that says %q", v.invalid, invalid)
	}
}

// wantNote fails t unless one of v's notes says each of texts.
func wantNote(t *testing.T, v verdict, texts ...string) {
	t.Helper()
	for _, note := range v.notes {
		says := true
		for _, text := range texts {
			says = says && strings.Contains(note, text)
		}
		if says {
			return
		}
	}
	t.Fatalf("judge reread's notes %q: none says %q", v.notes, texts)
}

// The release comes 4 ms after the end of the one answer inside the read, which is later than the
// hold; where the hold comes later, the gap counts from the hold. The relay's lines before the
// phase's offset are not the phase's, whatever phase they name, and a line of another phase after
// it is not either.
func TestJudgeRereadPassesAHeldReadThatAPollObserved(t *testing.T) {
	t.Run("hold before the answer ended", func(t *testing.T) {
		v := heldRereadPhase(t).judge(t, true)
		wantReread(t, v, "")
		wantNote(t, v, "released it 4.0ms after", "29.0ms")
	})
	t.Run("hold after the answer ended", func(t *testing.T) {
		p := heldRereadPhase(t)
		p.entry(t, holdHold).Time = rereadAt(32)
		p.entry(t, holdRelease).Held = 2 * int64(time.Millisecond)
		v := p.judge(t, true)
		wantReread(t, v, "")
		wantNote(t, v, "released it 2.0ms after")
	})
	t.Run("lines of this phase's name before the offset", func(t *testing.T) {
		p := heldRereadPhase(t)
		for i := range p.earlier {
			p.earlier[i].Phase, p.earlier[i].Stream = "identical", "KV_envoy_sessions"
		}
		wantReread(t, p.judge(t, true), "")
	})
	t.Run("a line of the previous phase after the offset", func(t *testing.T) {
		p := heldRereadPhase(t)
		p.holds = append(p.holds, holdEntry{Time: rereadAt(50), Event: holdCreate, Phase: "interests", Stream: "KV_envoy_interests", Kind: createWatch, Conn: 1, Sid: "6", Consumer: "i2", DeliverSubject: "_INBOX.late"})
		wantReread(t, p.judge(t, true), "")
	})
}

// The relay holds a phase's read once and releases it once: no hold or two, and no release or two,
// are each INVALID.
func TestJudgeRereadIsInvalidWithoutOneHold(t *testing.T) {
	wantReread(t, heldRereadPhase(t).without(holdHold).judge(t, true), "the relay logged 0 holds of the read's watch")
	p := heldRereadPhase(t)
	second := *p.entry(t, holdHold)
	second.Time, second.Seq = rereadAt(6), 4
	p.holds = append(p.holds, second)
	wantReread(t, p.judge(t, true), "the relay logged 2 holds of the read's watch")
}

func TestJudgeRereadIsInvalidWithoutOneRelease(t *testing.T) {
	wantReread(t, heldRereadPhase(t).without(holdRelease).judge(t, true), "the relay logged 0 releases")
	p := heldRereadPhase(t)
	second := *p.entry(t, holdRelease)
	second.Time = rereadAt(40)
	p.holds = append(p.holds, second)
	wantReread(t, p.judge(t, true), "the relay logged 2 releases")
}

// The release must follow the end of the earliest-ending answer inside the read, and the gap counts
// from that end: not the end of a later answer, nor of the answer that began first.
func TestJudgeRereadTimesTheReleaseFromTheEarliestEndInsideTheRead(t *testing.T) {
	for _, c := range []struct {
		name   string
		inside []observation
	}{
		{"the earlier of two answers", []observation{rereadAnswer(rereadAt(10), rereadAt(30)), rereadAnswer(rereadAt(40), rereadAt(60))}},
		{"an answer that began later and ended earlier", []observation{rereadAnswer(rereadAt(10), rereadAt(50)), rereadAnswer(rereadAt(20), rereadAt(30))}},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := heldRereadPhase(t)
			p.obs = append(c.inside, p.obs[1:]...)
			v := p.judge(t, true)
			wantReread(t, v, "")
			wantNote(t, v, "released it 4.0ms after")
		})
	}
}

// A release that only the next phase's arming made is no release by an answer inside the read.
func TestJudgeRereadIsInvalidWhenTheHoldEndedAtTheNextArming(t *testing.T) {
	p := heldRereadPhase(t)
	p.entry(t, holdRelease).Cause = releaseArmed
	wantReread(t, p.judge(t, true), "ended only at the next phase's arming")
}

// A hold that reached its limit gives the limit's reason in place of any other: of a release
// before any answer inside the read ended, and of no answer inside the read at all.
func TestJudgeRereadIsInvalidWhenTheHoldReachedItsLimit(t *testing.T) {
	const limit = "reached its limit"
	t.Run("after the answer inside ended", func(t *testing.T) {
		p := heldRereadPhase(t)
		p.entry(t, holdRelease).Cause = releaseLimit
		wantReread(t, p.judge(t, true), limit)
	})
	t.Run("before any answer inside ended", func(t *testing.T) {
		p := heldRereadPhase(t)
		release := p.entry(t, holdRelease)
		release.Cause, release.Time, release.Held = releaseLimit, rereadAt(20), 15*int64(time.Millisecond)
		wantReread(t, p.judge(t, true), limit)
	})
	t.Run("no answer inside the read", func(t *testing.T) {
		p := heldRereadPhase(t)
		p.entry(t, holdRelease).Cause = releaseLimit
		p.obs = p.obs[1:]
		wantReread(t, p.judge(t, true), limit)
	})
}

func TestJudgeRereadIsInvalidWhenTheReleaseFollowsTheCompletedLine(t *testing.T) {
	p := heldRereadPhase(t)
	release := p.entry(t, holdRelease)
	release.Time, release.Held = rereadAt(201), 196*int64(time.Millisecond)
	wantReread(t, p.judge(t, true), "after the read completed")
}

func TestJudgeRereadIsInvalidWhenTheReleaseComesBeforeAnAnswerInsideEnded(t *testing.T) {
	p := heldRereadPhase(t)
	release := p.entry(t, holdRelease)
	release.Time, release.Held = rereadAt(29), 24*int64(time.Millisecond)
	wantReread(t, p.judge(t, true), "the relay released before any answer inside the read ended")
}

func TestJudgeRereadIsInvalidForAHoldOfAnotherWatch(t *testing.T) {
	t.Run("another sid", func(t *testing.T) {
		p := heldRereadPhase(t)
		p.entry(t, holdHold).Sid = "9"
		wantReread(t, p.judge(t, true), "not the read's watch")
	})
	t.Run("the watch's sid on another connection", func(t *testing.T) {
		p := heldRereadPhase(t)
		p.entry(t, holdHold).Conn = 2
		wantReread(t, p.judge(t, true), "not the read's watch")
	})
	t.Run("the watch's last message", func(t *testing.T) {
		p := heldRereadPhase(t)
		p.entry(t, holdHold).Pending = 0
		wantReread(t, p.judge(t, true), "the read's last message")
	})
}

// A create of another kind than watch is no watch of the read: a headers-only scan, or the old
// watch made again from a start sequence, which nats.go can do 5 s after the delete
// (kvwatch/stream.go).
func TestJudgeRereadIsInvalidForASecondWatch(t *testing.T) {
	t.Run("two watches", func(t *testing.T) {
		p := heldRereadPhase(t)
		p.holds = append(p.holds, holdEntry{Time: rereadAt(-3), Event: holdCreate, Phase: "identical", Stream: "KV_envoy_sessions", Kind: createWatch, Conn: 1, Sid: "8", Consumer: "c2", DeliverSubject: "_INBOX.second"})
		wantReread(t, p.judge(t, true), "the relay saw 2 watches")
	})
	t.Run("a headers-only scan beside the watch", func(t *testing.T) {
		p := heldRereadPhase(t)
		p.holds = append(p.holds, holdEntry{Time: rereadAt(-3), Event: holdCreate, Phase: "identical", Stream: "KV_envoy_sessions", Kind: createHeadersOnly, Conn: 1, Sid: "9", Consumer: "c3", DeliverSubject: "_INBOX.markers"})
		wantReread(t, p.judge(t, true), "")
	})
	t.Run("the old watch made again beside the watch", func(t *testing.T) {
		p := heldRereadPhase(t)
		p.holds = append(p.holds, holdEntry{Time: rereadAt(50), Event: holdCreate, Phase: "identical", Stream: "KV_envoy_sessions", Kind: createByStartSequence, Conn: 1, Sid: "5", Consumer: "c0", DeliverSubject: "_INBOX.old", OptStartSeq: 9})
		wantReread(t, p.judge(t, true), "")
	})
}

// A consumer of the read's watch made again before the completed line is a second read of the
// stream inside the one this scenario observes; one made after it is not.
func TestJudgeRereadIsInvalidWhenTheWatchWasMadeAgain(t *testing.T) {
	again := func(at int64) holdEntry {
		return holdEntry{Time: at, Event: holdCreate, Phase: "identical", Stream: "KV_envoy_sessions", Kind: createByStartSequence, Again: true, Conn: 1, Sid: "7", Consumer: "c4", DeliverSubject: "_INBOX.read", OptStartSeq: 3, LastPassed: 2}
	}
	t.Run("before the completed line", func(t *testing.T) {
		p := heldRereadPhase(t)
		p.holds = append(p.holds, again(rereadAt(50)))
		wantReread(t, p.judge(t, true), "made again")
	})
	t.Run("after the completed line", func(t *testing.T) {
		p := heldRereadPhase(t)
		p.holds = append(p.holds, again(rereadAt(250)))
		wantReread(t, p.judge(t, true), "")
	})
}

// The bus's text line is timed to the second, before the install line, so only its place in the
// log puts it inside the read.
func TestJudgeRereadIsInvalidForALostConnectionInsideTheRead(t *testing.T) {
	t.Run("between the install and completed lines", func(t *testing.T) {
		p := heldRereadPhase(t)
		p.log = []string{p.log[0], p.log[1], rereadDisconnected(), p.log[2]}
		wantReread(t, p.judge(t, true), "lost its NATS connection during the read")
	})
	t.Run("after the completed line", func(t *testing.T) {
		p := heldRereadPhase(t)
		p.log = append(p.log, rereadDisconnected())
		wantReread(t, p.judge(t, true), "")
	})
}

// A second install line of the registry between the install and completed lines is a second
// watch of the bucket inside the read. A timed-out warm-up line there is a scan that did not
// complete, also where its time is after the completed line's, as two goroutines' records can be.
func TestJudgeRereadIsInvalidForASecondInstallOrATimedOutScanInsideTheRead(t *testing.T) {
	t.Run("a second install line", func(t *testing.T) {
		p := heldRereadPhase(t)
		p.log = []string{p.log[0], p.log[1], rereadInstallLine(t, rereadAt(50)), p.log[2]}
		wantReread(t, p.judge(t, true), "installed a second watch of the bucket during the read")
	})
	t.Run("a timed-out warm-up line", func(t *testing.T) {
		p := heldRereadPhase(t)
		timedOut := rereadLogLine(t, rereadAt(201), "session registry cache warm-up", map[string]any{"elapsed_ms": 201, "entries": 2, "outcome": "timed out"})
		p.log = []string{p.log[0], p.log[1], timedOut, p.log[2]}
		wantReread(t, p.judge(t, true), "timed out during the read")
	})
}

// An answer inside the read that lacks a record of the old copy is a FAIL however the hold went.
func TestJudgeRereadFailsAnAnswerInsideTheReadThatLacksAnOldRecord(t *testing.T) {
	for _, cause := range []string{releaseObserved, releaseLimit} {
		t.Run(cause, func(t *testing.T) {
			p := heldRereadPhase(t)
			p.entry(t, holdRelease).Cause = cause
			p.obs[0].Sets["a"], p.obs[0].Rows = encodeRuns([]byte("1.")), 3
			v := p.judge(t, true)
			if len(v.problems) != 1 || !strings.Contains(v.problems[0], "missing a×1") {
				t.Fatalf("judge reread found %q, want the answer inside the read missing a×1", v.problems)
			}
		})
	}
}

func TestJudgeRereadStillNeedsAnAnswerInsideTheRead(t *testing.T) {
	p := heldRereadPhase(t)
	p.obs = p.obs[1:]
	wantReread(t, p.judge(t, true), "no poll fell inside the 200ms read")
}

func TestJudgeRereadWithoutHoldsJudgesAsBefore(t *testing.T) {
	wantReread(t, heldRereadPhase(t).judge(t, false), "")
}

// The script's judge wrapper turns the refusal into INVALID.
func TestJudgeRereadRefusesPartOfTheRelaysFlags(t *testing.T) {
	dir := t.TempDir()
	_, err := judgeReread([]string{"-log", filepath.Join(dir, "listener.log"), "-registry", "session registry", "-obs", filepath.Join(dir, "obs.jsonl"), "-before", "a=2:1", "-after", "a=2:1", "-holds", filepath.Join(dir, "readhold.jsonl"), "-phase", "identical"})
	if err == nil || !strings.Contains(err.Error(), "-holds, -holds-offset and -phase") {
		t.Fatalf("judge reread with -holds and -phase alone = %v, want a refusal naming the three flags", err)
	}
}
