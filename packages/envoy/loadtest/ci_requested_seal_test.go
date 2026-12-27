package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func crRequireVerifyReports(t *testing.T, cold *crJudgment, dir string, from crSeal) {
	t.Helper()
	want, _ := crJudgeCold(crReadSealed(dir, &from, nil, nil))
	verify := func(j *crJudgment) []crWindowVerify {
		var out []crWindowVerify
		for _, w := range j.Windows {
			out = append(out, w.crWindowVerify)
		}
		return out
	}
	if got := verify(cold); len(got) == 0 || !reflect.DeepEqual(got, verify(want)) || !reflect.DeepEqual(cold.ColdHeads, want.ColdHeads) {
		t.Errorf("cold verify windows %+v and cold heads %+v; want those of %s, %+v and %+v", got, cold.ColdHeads, from.describe(), verify(want), want.ColdHeads)
	}
}

const (
	crSealedVerify = crColdArrivalBase + 31
	crSealedRead   = crColdArrivalBase + 32
	crSealedGiveUp = 1_000_060
)

func crStandingColdFailures() *crEvidence {
	e := crSmallEvidence("fixed")
	k, w := e.run.Cold.SignalAt, e.run.WarmEnd
	e.giveUp(crSealedGiveUp, e.request(crSealedGiveUp, w.Add(-3*time.Minute)), w.Add(7*time.Minute))
	request := e.request(crSealedVerify, k.Add(3*time.Minute))
	e.sent(crSealedRead, crKindWithheld, k.Add(time.Minute), &e.coldArrivals)
	e.kv = append(e.kv, crKVEntry{Rev: e.next(), T: k.Add(12 * time.Minute), Op: "put", Kind: crKeyRead, Key: "read." + crFixtureKey(crSealedRead)})
	e.answer(crSealedVerify, request, k.Add(14*time.Minute))
	return e
}

func crRequireColdKinds(t *testing.T, j *crJudgment, excluded func(kind string) bool) {
	t.Helper()
	for kind, n := range map[string]int{crKeyVerify: crSealedVerify, crKeyRead: crSealedRead, crEntryGiveUp: crSealedGiveUp} {
		i := slices.IndexFunc(j.Cold.Entries, func(e crCensusEntry) bool { return e.Kind == kind && e.Head == crFixtureKey(n) })
		switch {
		case excluded(kind) && i >= 0 && (len(j.Cold.Entries[i].Excluded) == 0 || j.Cold.Entries[i].Final):
			t.Errorf("the %s entry %+v is judged; a source of its kind is not whole in the seal", kind, j.Cold.Entries[i])
		case !excluded(kind) && i < 0:
			t.Errorf("the cold census holds no %s entry of head %d", kind, n)
		case !excluded(kind) && (len(j.Cold.Entries[i].Excluded) != 0 || !j.Cold.Entries[i].Stands || !j.Cold.Entries[i].Final):
			t.Errorf("the %s entry %+v; no source of its kind is damaged within the seal, so its failure stands", kind, j.Cold.Entries[i])
		}
	}
}

func crFlipByte(t *testing.T, path string, at func(raw []byte) int) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	raw[at(raw)] ^= 0x20
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func crFirstByte([]byte) int { return 0 }

func crInLastLine(raw []byte) int { return len(raw) - 3 }

func crJSONLine(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(b)
}

func (e *crEvidence) lateRecord(n int, at, after time.Time) {
	row := crKVEntry{Rev: e.next(), T: at, Op: "put", Kind: crKeyRecord, Key: crFixtureKey(n), Rec: &crRecordSummary{Checks: 1, Suites: 1}}
	e.late = append(e.late, crLateLine{after: after, file: crFileKV, line: crJSONLine(row)})
}

func (e *crEvidence) answerLate(n int, request uint64, at, after time.Time, files ...string) {
	kv, listener, notes := len(e.kv), len(e.listener), len(e.notes)
	e.answer(n, request, at)
	if slices.Contains(files, crFileKV) {
		for _, row := range e.kv[kv:] {
			e.late = append(e.late, crLateLine{after: after, file: crFileKV, line: crJSONLine(row)})
		}
		e.kv = e.kv[:kv]
	}
	if slices.Contains(files, crLogFile("listener")) {
		for _, line := range e.listener[listener:] {
			e.late = append(e.late, crLateLine{after: after, file: crLogFile("listener"), line: line})
		}
		e.listener = e.listener[:listener]
	}
	if slices.Contains(files, crFileNotifications) {
		for _, row := range e.notes[notes:] {
			e.late = append(e.late, crLateLine{after: after, file: crFileNotifications, line: crJSONLine(row)})
		}
		e.notes = e.notes[:notes]
	}
}

func crPartialUpload(t *testing.T, dir string) string {
	t.Helper()
	to := t.TempDir()
	if err := os.CopyFS(filepath.Join(to, crSealDir), os.DirFS(filepath.Join(dir, crSealDir))); err != nil {
		t.Fatal(err)
	}
	seals, problems := crReadSeals(to)
	if len(problems) != 0 || len(seals) == 0 {
		t.Fatalf("the upload holds seals %+v (%q)", seals, problems)
	}
	for _, src := range seals[len(seals)-1].Sources {
		if src.Bytes == 0 {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dir, src.File))
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(to, src.File)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, raw[:src.Bytes], 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return to
}

func crJudged(t *testing.T, dir string) *crJudgment {
	t.Helper()
	j, err := crJudgeRun(dir)
	if err != nil {
		t.Fatal(err)
	}
	return j
}

func TestCIRequestedEachSourceDecidesNothingBeyondItsSeal(t *testing.T) {
	t.Parallel()
	never := func(string) bool { return false }
	for _, src := range crSources {
		ofKind := func(kind string) bool { return slices.Contains(src.kinds, kind) }
		cutShort := func(kind string) bool { return ofKind(kind) && (kind == crKeyRead || src.file == crFileCalls) }
		for _, mode := range []struct {
			name     string
			plant    func(e *crEvidence)
			damage   func(t *testing.T, path string)
			reason   string
			excluded func(kind string) bool
		}{
			{"a torn line after the seal", func(*crEvidence) {}, crAppendCutLine, "", never},
			{"a failed write before the seal", func(e *crEvidence) {
				e.failed[src.file] = e.run.Cold.SignalAt.Add(20 * time.Minute)
				e.ticks = append(e.ticks, e.failed[src.file])
			}, func(*testing.T, string) {}, "holds its rows only up to its writer's failure", cutShort},
			{"a failed write before the seal, carried by the exit sealer's seal", func(e *crEvidence) {
				k := e.run.Cold.SignalAt
				e.failed[src.file] = k.Add(20 * time.Minute)
				e.ticks = append(e.ticks, e.failed[src.file])
				e.endBefore(k.Add(25 * time.Minute))
				e.final = k.Add(26 * time.Minute)
			}, func(*testing.T, string) {}, "holds its rows only up to its writer's failure", cutShort},
			{"a missing file", func(*crEvidence) {}, func(t *testing.T, path string) {
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
			}, "is missing, and the seal holds", ofKind},
			{"a hash mismatch", func(*crEvidence) {}, func(t *testing.T, path string) { crFlipByte(t, path, crFirstByte) }, "changed after the seal", ofKind},
		} {
			t.Run(src.file+": "+mode.name, func(t *testing.T) {
				t.Parallel()
				e := crStandingColdFailures()
				mode.plant(e)
				dir := e.sealed(t)
				mode.damage(t, filepath.Join(dir, src.file))
				j := crJudged(t, dir)
				named := slices.ContainsFunc(j.Cold.Invalid, func(r string) bool { return strings.Contains(r, "source "+src.file+" ") })
				if mode.reason == "" && named || mode.reason != "" && !slices.ContainsFunc(j.Cold.Invalid, func(r string) bool { return strings.Contains(r, "source "+src.file+" "+mode.reason) }) {
					t.Errorf("cold reasons %q; want a reason naming %s only when the seal holds it damaged (%q)", j.Cold.Invalid, src.file, mode.reason)
				}
				crRequireColdKinds(t, j, mode.excluded)
			})
		}
		t.Run(src.file+": a row stamped before the seal but written after it", func(t *testing.T) {
			t.Parallel()
			dir := crStandingColdFailures().sealed(t)
			o, _ := crSealOf(t, dir, crSealKindCold)
			before := crReadSealed(dir, &o, nil, nil)
			path := filepath.Join(dir, src.file)
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			crAppendLine(t, path, string(raw[:bytes.IndexByte(raw, '\n')]))
			if after := crReadSealed(dir, &o, nil, nil); !reflect.DeepEqual(after, before) {
				t.Errorf("a copy of the first line of %s, stamped before the seal and written after it, changed what the seal shows", src.file)
			}
		})
	}
}

func TestCIRequestedASourceTheSealHoldsAtNoBytesIsNotMissing(t *testing.T) {
	t.Parallel()
	missing := filepath.Join(t.TempDir(), crFileColdArrivals)
	empty := crSealedSource{File: crFileColdArrivals, SHA256: hex.EncodeToString(sha256.New().Sum(nil))}
	if problem := crReadSealedSource(missing, empty, func([]byte) (bool, error) { return true, nil }, nil); problem != "" {
		t.Errorf("a source a seal holds at 0 bytes and that is absent: %q; it is not missing", problem)
	}
	empty.Bytes, empty.Lines = 1, 1
	if problem := crReadSealedSource(missing, empty, func([]byte) (bool, error) { return true, nil }, nil); problem == "" {
		t.Error("a source a seal holds bytes of and that is absent is missing")
	}
}

func TestCIRequestedARunWithNoOSealIsJudgedFromItsSeals(t *testing.T) {
	t.Parallel()
	const stood, later = crColdArrivalBase + 33, crColdArrivalBase + 34
	plant := func(e *crEvidence) time.Time {
		k := e.run.Cold.SignalAt
		last := k.Add(15 * time.Minute)
		e.request(stood, k.Add(3*time.Minute))
		e.answer(later, e.request(later, k.Add(10*time.Minute)), k.Add(16*time.Minute))
		e.record(crColdArrivalBase+35, last.Add(-time.Second))
		e.ticks = append(e.ticks, k.Add(5*time.Minute))
		e.endBefore(last)
		return last
	}
	t.Run("a cold failure that stood at the last tick stays final, and one that comes to stand after it is not judged", func(t *testing.T) {
		t.Parallel()
		e := crSmallEvidence("fixed")
		last := plant(e)
		dir := e.sealed(t)
		tick, _ := crSealOf(t, dir, crSealKindTick)
		if !tick.At.Equal(last) {
			t.Fatalf("the newest tick seal is at %s, want %s", tick.At, last)
		}
		j := crJudged(t, dir)
		crRequireVerdict(t, j, "FIXED_FAIL", "no O seal: the arm is judged from the seals up to "+tick.describe())
		if entry := crEntryOf(t, j.Cold, crKeyVerify, stood); !entry.Stands || !entry.Final {
			t.Errorf("cold entry %+v; unanswered through its ten minutes before the last tick, it stands", entry)
		}
		if entry := crEntryOf(t, j.Cold, crKeyVerify, later); entry.Outcome != "open_at_end" || entry.Stands || entry.Final {
			t.Errorf("cold entry %+v; five minutes old at the last tick and answered only after it, it is open at that tick and not final", entry)
		}
	})
	t.Run("seals are picked by number, never by file time", func(t *testing.T) {
		t.Parallel()
		e := crSmallEvidence("fixed")
		plant(e)
		dir := e.sealed(t)
		seals, _ := crReadSeals(dir)
		first := slices.IndexFunc(seals, func(s crSeal) bool { return s.Kind == crSealKindTick })
		future := time.Now().Add(24 * time.Hour)
		if err := os.Chtimes(filepath.Join(dir, crSealDir, crSealName(seals[first].Number, crSealKindTick)), future, future); err != nil {
			t.Fatal(err)
		}
		crRequireVerdict(t, crJudged(t, dir), "FIXED_FAIL", "no O seal: the arm is judged from the seals up to "+seals[len(seals)-1].describe())
	})
	t.Run("a newest seal that does not match for a kind judges that kind from the seal before it", func(t *testing.T) {
		t.Parallel()
		e := crSmallEvidence("fixed")
		last := plant(e)
		earlierAt := e.ticks[0]
		e.lateRecord(later, last.Add(-2*time.Second), earlierAt)
		dir := e.sealed(t)
		seals, _ := crReadSeals(dir)
		earlier := seals[slices.IndexFunc(seals, func(s crSeal) bool { return s.At.Equal(earlierAt) })]
		crFlipByte(t, filepath.Join(dir, crFileKV), crInLastLine)
		j := crJudged(t, dir)
		crRequireVerdict(t, j, "INVALID", "no O seal", "cold phase INVALID: the verify requests are judged from "+earlier.describe())
		if entry := crEntryOf(t, j.Cold, crKeyVerify, stood); entry.Outcome != "open_at_end" || entry.Final {
			t.Errorf("cold entry %+v; two minutes old at the earlier tick, it is open there and not final", entry)
		}
	})
	t.Run("a base arm with no O seal is no negative control", func(t *testing.T) {
		t.Parallel()
		e := crSmallEvidence("baseline")
		plant(e)
		j := e.judge(t)
		crRequireVerdict(t, j, "INVALID", "no O seal")
		if entry := crEntryOf(t, j.Cold, crKeyVerify, stood); !entry.Qualifies {
			t.Errorf("cold entry %+v; it would qualify in a valid base", entry)
		}
	})
	t.Run("a warm failure that stood at a tick before W stays final", func(t *testing.T) {
		t.Parallel()
		e := crSmallEvidence("fixed")
		late := e.run.T0.Add(30 * time.Minute)
		e.answer(1_000_061, e.request(1_000_061, late), late.Add(11*time.Minute))
		e.endBefore(e.run.T0.Add(100 * time.Minute))
		j := e.judge(t)
		crRequireVerdict(t, j, "FIXED_FAIL", "no O seal", "the warm phase is judged from the seals up to seal 1 (tick")
		crRequirePhase(t, j.Cold, "INVALID")
		if entry := crEntryOf(t, j.Warm, crKeyVerify, 1_000_061); !entry.Stands || !entry.Final {
			t.Errorf("warm entry %+v; answered late before the tick, it stands", entry)
		}
	})
	t.Run("a cold failure that comes to stand after the last tick stays final from the seal at loadgen's exit", func(t *testing.T) {
		t.Parallel()
		e := crSmallEvidence("fixed")
		k := e.run.Cold.SignalAt
		exit := k.Add(15 * time.Minute)
		e.request(stood, k.Add(4*time.Minute))
		e.record(crColdArrivalBase+35, exit.Add(-time.Second))
		e.endBefore(k.Add(5 * time.Minute))
		e.final = exit
		dir := e.sealed(t)
		final, _ := crSealOf(t, dir, crSealKindFinal)
		j := crJudged(t, dir)
		crRequireVerdict(t, j, "FIXED_FAIL", "no O seal: the arm is judged from the seals up to "+final.describe())
		if entry := crEntryOf(t, j.Cold, crKeyVerify, stood); !entry.Stands || !entry.Final {
			t.Errorf("cold entry %+v; its deadline is 60 s before loadgen's exit, so it stands in the exit's seal", entry)
		}
	})
	t.Run("and is not judged from that seal when its KV record does not hold the request's ten minutes whole", func(t *testing.T) {
		t.Parallel()
		e := crSmallEvidence("fixed")
		k := e.run.Cold.SignalAt
		e.request(stood, k.Add(4*time.Minute))
		e.endBefore(k.Add(5 * time.Minute))
		e.final = k.Add(15 * time.Minute)
		j := crJudged(t, e.sealed(t))
		if entry := crEntryOf(t, j.Cold, crKeyVerify, stood); entry.Final || len(entry.Excluded) == 0 {
			t.Errorf("cold entry %+v; the final seal reads no target, so its KV record is whole only to its last row, the request itself, or to the last tick that caught up, five minutes in, and the request's ten minutes are not judged", entry)
		}
	})
	t.Run("a cold failure that stood at a caught-up tick stays final from the wrapper's final seal right after it, with no KV row stored after its deadline", func(t *testing.T) {
		t.Parallel()
		e := crSmallEvidence("fixed")
		tick := e.run.Cold.SignalAt.Add(15 * time.Minute)
		deadline := tick.Add(-crCatchUpBound)
		e.request(stood, deadline.Add(-crAnswerBound))
		e.endBefore(tick)
		e.final = tick.Add(time.Second)
		dir := e.sealed(t)
		for _, row := range crRowsIn[crKVEntry](t, filepath.Join(dir, crFileKV)) {
			if row.T.After(deadline) {
				t.Fatalf("KV row %+v is stored after the failure's deadline %s", row, crTimeText(deadline))
			}
		}
		tickSeal, _ := crSealOf(t, dir, crSealKindTick)
		if kv, _ := crKVAt(crReadSealed(dir, &tickSeal, nil, nil).observers); !tickSeal.At.Equal(tick) || !kv.covers(tick) {
			t.Fatalf("the newest tick %s holds KV observer %+v; want it at %s, caught up", tickSeal.describe(), kv, crTimeText(tick))
		}
		final, _ := crSealOf(t, dir, crSealKindFinal)
		if ev := crReadSealed(dir, &final, nil, nil); len(ev.sources) != 0 {
			t.Fatalf("the final seal does not hold every source whole: %+v", ev.sources)
		}
		j := crJudged(t, dir)
		crRequireVerdict(t, j, "FIXED_FAIL", "no O seal: the arm is judged from the seals up to "+final.describe())
		if entry := crEntryOf(t, j.Cold, crKeyVerify, stood); !entry.Stands || !entry.Final || len(entry.Excluded) != 0 {
			t.Errorf("cold entry %+v; its deadline is 30 s before the tick, whose KV record is whole to its moment, and the final seal's KV prefix extends the tick's, so it stays final", entry)
		}
	})
}

func TestCIRequestedARequestIsJudgedFromTheLatestSealThatMatchesForIt(t *testing.T) {
	t.Parallel()
	const n = crColdArrivalBase + 36
	t.Run("a byte changed in a failure's source between tick n's and the O seal's lengths leaves the failure final", func(t *testing.T) {
		t.Parallel()
		e := crSmallEvidence("fixed")
		k := e.run.Cold.SignalAt
		tick := k.Add(15 * time.Minute)
		e.request(n, k.Add(3*time.Minute))
		e.record(crColdArrivalBase+35, tick.Add(-time.Second))
		e.ticks = append(e.ticks, tick)
		e.lateRecord(crColdArrivalBase+35, tick.Add(time.Minute), tick)
		dir := e.sealed(t)
		tickSeal, _ := crSealOf(t, dir, crSealKindTick)
		crFlipByte(t, filepath.Join(dir, crFileKV), crInLastLine)
		j := crJudged(t, dir)
		crRequireVerdict(t, j, "FIXED_FAIL", "cold phase FAIL: the verify requests are judged from "+tickSeal.describe())
		if entry := crEntryOf(t, j.Cold, crKeyVerify, n); !entry.Stands || !entry.Final || len(entry.Excluded) != 0 {
			t.Errorf("cold entry %+v; it stood at tick n, whose prefix matches, so it stays final", entry)
		}
	})
	t.Run("a harness-made GitHub error that a later seal records on the head excludes a request judged from an earlier seal", func(t *testing.T) {
		t.Parallel()
		e := crSmallEvidence("fixed")
		k := e.run.Cold.SignalAt
		tick := k.Add(15 * time.Minute)
		e.request(n, k.Add(3*time.Minute))
		e.record(crColdArrivalBase+35, tick.Add(-time.Second))
		e.calls = append(e.calls, crGitHubRequest{T: k.Add(20*time.Minute - time.Second), Done: k.Add(20 * time.Minute), Method: "GET",
			Route: crRouteCheckRuns, Status: 500, SHA: crHeadSHA(n), Number: n, Page: 1, PerPage: 100})
		e.ticks = append(e.ticks, tick)
		e.lateRecord(crColdArrivalBase+35, tick.Add(time.Minute), tick)
		dir := e.sealed(t)
		tickSeal, _ := crSealOf(t, dir, crSealKindTick)
		crFlipByte(t, filepath.Join(dir, crFileKV), crInLastLine)
		j := crJudged(t, dir)
		crRequireVerdict(t, j, "INVALID", "cold phase INVALID: the verify requests are judged from "+tickSeal.describe())
		entry := crEntryOf(t, j.Cold, crKeyVerify, n)
		if entry.Stands || entry.Final || !slices.ContainsFunc(entry.Excluded, func(why string) bool { return strings.Contains(why, "harness-made GitHub 500") }) {
			t.Errorf("cold entry %+v; the O seal, which matches for the GitHub requests, records a harness-made error on its head, so it is not judged", entry)
		}
	})
	t.Run("the same with no warm archive, between the last tick before W and the W seal", func(t *testing.T) {
		t.Parallel()
		const head = 1_000_062
		e := crSmallEvidence("fixed")
		w := e.run.WarmEnd
		tick := w.Add(-5 * time.Minute)
		late := e.run.T0.Add(30 * time.Minute)
		e.answer(head, e.request(head, late), late.Add(11*time.Minute))
		e.record(head+1, tick.Add(-time.Second))
		e.ticks = append(e.ticks, tick)
		e.lateRecord(head+1, w.Add(-time.Minute), tick)
		dir := e.sealed(t)
		tickSeal, _ := crSealOf(t, dir, crSealKindTick)
		if err := os.Remove(filepath.Join(dir, crWarmArchive)); err != nil {
			t.Fatal(err)
		}
		crFlipByte(t, filepath.Join(dir, crFileKV), crInLastLine)
		j := crJudged(t, dir)
		crRequireVerdict(t, j, "FIXED_FAIL", "warm phase FAIL: the verify requests are judged from "+tickSeal.describe())
		if entry := crEntryOf(t, j.Warm, crKeyVerify, head); !entry.Stands || !entry.Final || len(entry.Excluded) != 0 {
			t.Errorf("warm entry %+v; it stood at the last tick before W, whose prefix matches, so it stays final", entry)
		}
	})
	t.Run("a kind decided by two sources, answered in time after tick n, with a byte changed in the answer's source after the answer, gives no failure", func(t *testing.T) {
		t.Parallel()
		e := crSmallEvidence("fixed")
		k := e.run.Cold.SignalAt
		tick := k.Add(15 * time.Minute)
		e.ticks = append(e.ticks, tick)
		e.answerLate(n, e.request(n, k.Add(8*time.Minute)), k.Add(16*time.Minute), tick, crFileKV, crLogFile("listener"), crFileNotifications)
		e.lateRecord(crColdArrivalBase+35, k.Add(17*time.Minute), tick)
		dir := e.sealed(t)
		crFlipByte(t, filepath.Join(dir, crFileKV), crInLastLine)
		j := crJudged(t, dir)
		crRequirePhase(t, j.Cold, "INVALID")
		if entry := crEntryOf(t, j.Cold, crKeyVerify, n); entry.Outcome != "open_at_end" || entry.Stands || entry.Final {
			t.Errorf("cold entry %+v; at tick n it is open before its deadline, so it is no failure", entry)
		}
	})
	child := func(e *crEvidence) time.Time {
		k := e.run.Cold.SignalAt
		tick := k.Add(15 * time.Minute)
		request := e.request(n, tick.Add(-10*time.Minute-10*time.Second))
		e.ticks = append(e.ticks, tick)
		e.answerLate(n, request, tick.Add(-21*time.Second), tick, crLogFile("listener"))
		e.record(crColdArrivalBase+35, tick.Add(-time.Second))
		return tick
	}
	t.Run("a child-log answer stamped in the 30 s before tick n and flushed after it gives no failure when the next seal matches", func(t *testing.T) {
		t.Parallel()
		e := crSmallEvidence("fixed")
		child(e)
		j := e.judge(t)
		if entry := crEntryOf(t, j.Cold, crKeyVerify, n); entry.Outcome != "settled" || entry.Fails {
			t.Errorf("cold entry %+v; the O seal holds its answer, so it is settled", entry)
		}
	})
	t.Run("and no final failure when the next seal does not match", func(t *testing.T) {
		t.Parallel()
		e := crSmallEvidence("fixed")
		child(e)
		dir := e.sealed(t)
		crFlipByte(t, filepath.Join(dir, crLogFile("listener")), crInLastLine)
		j := crJudged(t, dir)
		crRequirePhase(t, j.Cold, "INVALID")
		if entry := crEntryOf(t, j.Cold, crKeyVerify, n); entry.Stands || entry.Final {
			t.Errorf("cold entry %+v; its deadline is 10 s before tick n, which has no catch-up, so tick n judges it no failure", entry)
		}
	})
	t.Run("and no final failure when the next seal was never uploaded", func(t *testing.T) {
		t.Parallel()
		e := crSmallEvidence("fixed")
		tick := child(e)
		e.until, e.run.Completed, e.run.ObservationEnd, e.run.Ended = tick, false, time.Time{}, tick
		j := e.judge(t)
		crRequireVerdict(t, j, "INVALID", "no O seal")
		if entry := crEntryOf(t, j.Cold, crKeyVerify, n); entry.Stands || entry.Final {
			t.Errorf("cold entry %+v; its deadline is 10 s before the newest seal, which has no catch-up, so it is no failure", entry)
		}
	})
}

func TestCIRequestedTheNewestPartialUploadOfALostPodIsTheRecord(t *testing.T) {
	t.Parallel()
	t.Run("a cold failure whose deadline is at least 30 s before the newest seal stays final", func(t *testing.T) {
		t.Parallel()
		const stood, open = crColdArrivalBase + 37, crColdArrivalBase + 38
		e := crSmallEvidence("fixed")
		k := e.run.Cold.SignalAt
		newest := k.Add(15 * time.Minute)
		e.request(stood, newest.Add(-10*time.Minute-crCatchUpBound))
		e.request(open, newest.Add(-10*time.Minute-20*time.Second))
		e.record(crColdArrivalBase+35, newest.Add(-time.Second))
		e.ticks = append(e.ticks, k.Add(5*time.Minute))
		e.endBefore(newest)
		upload := crPartialUpload(t, e.sealed(t))
		j := crJudged(t, upload)
		crRequireVerdict(t, j, "FIXED_FAIL", "no O seal")
		if entry := crEntryOf(t, j.Cold, crKeyVerify, stood); !entry.Stands || !entry.Final {
			t.Errorf("cold entry %+v; its deadline is 30 s before the newest seal of the upload, so it stays final", entry)
		}
		if entry := crEntryOf(t, j.Cold, crKeyVerify, open); entry.Stands || entry.Final {
			t.Errorf("cold entry %+v; its deadline is 20 s before the newest seal, which has no catch-up, so it is no failure", entry)
		}
	})
	t.Run("a cold failure stays final with no KV row in the 30 s before a newest tick whose observer caught up", func(t *testing.T) {
		t.Parallel()
		const stood = crColdArrivalBase + 52
		e := crSmallEvidence("fixed")
		k := e.run.Cold.SignalAt
		newest := k.Add(15 * time.Minute)
		e.request(stood, newest.Add(-10*time.Minute-crCatchUpBound))
		e.ticks = append(e.ticks, k.Add(5*time.Minute))
		e.until, e.run.Completed, e.run.ObservationEnd = newest.Add(-time.Second), false, time.Time{}
		kv := crBoundaryObserver{Stream: crKVStream, Filter: crKVSubjectPrefix + ">", CaughtUp: true}
		notes := e.coldObservers[1]
		upload := crPartialUpload(t, e.sealedWith(t, crSealKindTick, newest, []crBoundaryObserver{kv, notes}))
		j := crJudged(t, upload)
		crRequireVerdict(t, j, "FIXED_FAIL", "no O seal")
		if entry := crEntryOf(t, j.Cold, crKeyVerify, stood); !entry.Stands || !entry.Final {
			t.Errorf("cold entry %+v; the newest tick wrote its target, so its KV record is whole to its moment, and the deadline is 30 s before it", entry)
		}
	})
	t.Run("killed after the first upload that holds the W seal and before F, a warm failure that stood at W stays final", func(t *testing.T) {
		t.Parallel()
		const head = 1_000_063
		e := crSmallEvidence("fixed")
		late := e.run.T0.Add(30 * time.Minute)
		e.answer(head, e.request(head, late), late.Add(11*time.Minute))
		e.until = e.run.WarmEnd
		upload := crPartialUpload(t, e.sealed(t))
		j := crJudged(t, upload)
		crRequireVerdict(t, j, "FIXED_FAIL", "no O seal")
		if entry := crEntryOf(t, j.Warm, crKeyVerify, head); !entry.Stands || !entry.Final {
			t.Errorf("warm entry %+v; it stood at W, whose seal the upload holds, so it stays final", entry)
		}
	})
}

func TestCIRequestedAnInProcessWriterStampsEachRowUnderItsOutputLock(t *testing.T) {
	t.Parallel()
	out, err := crCreateJSONL(filepath.Join(t.TempDir(), crFileArrivals))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = out.close() })
	stamped, release := make(chan time.Time), make(chan struct{})
	go out.write(func(at time.Time) any {
		stamped <- at
		<-release
		return crArrival{Finished: at}
	})
	row := <-stamped
	at := time.Now().UTC()
	sealed := make(chan crSealedSource, 1)
	go func() { sealed <- out.sealed(at, time.Now().Add(time.Minute), time.Now).source(crFileArrivals) }()
	select {
	case s := <-sealed:
		t.Fatalf("a seal at %s holds %+v while the row stamped %s was still being written", at, s, row)
	case <-time.After(200 * time.Millisecond):
	}
	close(release)
	if s := <-sealed; s.Lines != 1 || row.After(at) {
		t.Errorf("the seal at %s holds %+v; want the row stamped %s inside it", at, s, row)
	}
}

func TestCIRequestedAChildLogIsSealedToItsLastCompleteLine(t *testing.T) {
	t.Parallel()
	file := crLogFile("listener")
	path := filepath.Join(t.TempDir(), "listener.log")
	if err := os.WriteFile(path, []byte("a\nb"), 0o600); err != nil {
		t.Fatal(err)
	}
	digest := func(s string) string {
		sum := sha256.Sum256([]byte(s))
		return hex.EncodeToString(sum[:])
	}
	h, at := newCrFileHash(), time.Date(2026, time.December, 6, 12, 0, 0, 0, time.UTC)
	if s := h.seal(path, file, at); s.Bytes != 2 || s.Lines != 1 || s.SHA256 != digest("a\n") || s.Error != "" {
		t.Fatalf("the seal of a log ending in a partial line holds %+v; want its first line alone", s)
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("c\nd\n"); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	want := crSealedSource{File: file, Bytes: 7, Lines: 3, SHA256: digest("a\nbc\nd\n")}
	if s := h.seal(path, file, at); s != want {
		t.Errorf("the next seal holds %+v; want %+v, hashed on from the last sealed offset", s, want)
	}
	if s := newCrFileHash().seal(path, file, at); s != want {
		t.Errorf("a seal of the whole file holds %+v; want %+v", s, want)
	}
	if err := os.Rename(path, path+".held"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if s := h.seal(path, file, at.Add(time.Minute)); s.Error == "" || !s.Failed.Equal(at.Add(time.Minute)) || s.Bytes != want.Bytes {
		t.Errorf("a seal whose read of the log fails holds %+v; want the failure stamped at that seal's moment %s, so the judge keeps it, and the prefix sealed before it", s, at.Add(time.Minute))
	}
}

func TestCIRequestedEveryEvidenceFileIsASourceOrANonSource(t *testing.T) {
	t.Parallel()
	listed := map[string]int{}
	for _, src := range crSources {
		listed[src.file]++
	}
	for _, name := range crNonSources {
		listed[name]++
	}
	written := []string{"run.json", "latency-input.json", crSealDir + "/", crWarmDir + "/", crWarmArchive, crWarmDigest, "runtime/",
		"summary.json", "summary.txt", "requests.json", "listener-events.json", "dispatch-events.json", "reproduction.json", "cold-census.json", crFileCallTimes}
	for _, child := range []string{"initdb", "postgres", "nats", "listener", crDispatchA, crDispatchB, crDispatchC} {
		written = append(written, crLogFile(child))
	}
	for _, src := range crSources {
		if !src.child {
			written = append(written, src.file)
		}
	}
	for _, name := range written {
		if listed[name] != 1 {
			t.Errorf("%s is in the source table and the non-source list %d times together, want once", name, listed[name])
		}
	}
	for name, n := range listed {
		if n != 1 {
			t.Errorf("%s is listed %d times", name, n)
		}
	}
}

func TestCIRequestedSealsAreNumberedInWriteOrderAndNeverRewritten(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	at := time.Date(2026, time.December, 6, 12, 0, 0, 0, time.UTC)
	sealer, err := newCrSealer(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{crSealKindTick, crSealKindWarm} {
		if _, err := crSealAt(sealer, kind, at, nil, ""); err != nil {
			t.Fatal(err)
		}
	}
	if err := crWriteSeal(dir, crSeal{Number: 2, Kind: crSealKindWarm}); err == nil {
		t.Error("a second write of seal 2 replaced it")
	}
	again, err := newCrSealer(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := crSealAt(again, crSealKindCold, at, nil, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := crSealFinal(dir, at); err != nil {
		t.Fatal(err)
	}
	seals, problems := crReadSeals(dir)
	var names []string
	for _, s := range seals {
		names = append(names, crSealName(s.Number, s.Kind))
	}
	if want := []string{"0001-tick.json", "0002-warm.json", "0003-cold.json", "0004-final.json"}; len(problems) != 0 || !slices.Equal(names, want) {
		t.Errorf("seals %q (%q), want %q", names, problems, want)
	}
}

func crMoveWarmEnd(t *testing.T, dir string, after crSealedSource, from, to time.Time) {
	t.Helper()
	path := filepath.Join(dir, crFileRecord)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	head, tail := raw[:after.Bytes], raw[after.Bytes:]
	old, moved := `"warm_end":"`+from.Format(time.RFC3339Nano)+`"`, `"warm_end":"`+to.Format(time.RFC3339Nano)+`"`
	if len(old) != len(moved) {
		t.Fatalf("%s and %s differ in length, so the move would also shift every later line", old, moved)
	}
	changed := bytes.ReplaceAll(tail, []byte(old), []byte(moved))
	if bytes.Equal(changed, tail) {
		t.Fatal("record.jsonl holds no warm_end after the seal's prefix")
	}
	if err := os.WriteFile(path, append(slices.Clone(head), changed...), 0o600); err != nil {
		t.Fatal(err)
	}
}

func crFlipAt(t *testing.T, path string, offset int64) {
	t.Helper()
	crFlipByte(t, path, func([]byte) int { return int(offset) })
}

func crExcludedBy(entry crCensusEntry, why string) bool {
	return slices.ContainsFunc(entry.Excluded, func(r string) bool { return strings.Contains(r, why) })
}

func TestCIRequestedAKindIsJudgedWhollyFromItsSelectedSeal(t *testing.T) {
	t.Parallel()
	const n = crColdArrivalBase + 40
	t.Run("a record.jsonl change after an intact tick that moves warm_end keeps the cold failure that stood at the tick", func(t *testing.T) {
		t.Parallel()
		e := crSmallEvidence("fixed")
		k := e.run.Cold.SignalAt
		tick := k.Add(15 * time.Minute)
		e.request(n, k.Add(3*time.Minute))
		e.record(crColdArrivalBase+35, tick.Add(-time.Second))
		e.ticks = append(e.ticks, tick)
		dir := e.sealed(t)
		tickSeal, _ := crSealOf(t, dir, crSealKindTick)
		crMoveWarmEnd(t, dir, tickSeal.source(crFileRecord), e.run.WarmEnd, k.Add(10*time.Minute).Truncate(time.Second))
		o, _ := crSealOf(t, dir, crSealKindCold)
		if end, _ := crJudgeCold(crReadSealed(dir, &o, nil, nil)); slices.ContainsFunc(end.Entries, func(en crCensusEntry) bool { return en.Head == crFixtureKey(n) }) {
			t.Fatal("the O seal's own census still holds the request, so the moved warm_end does not reach it")
		}
		j := crJudged(t, dir)
		crRequireVerdict(t, j, "FIXED_FAIL", "cold phase FAIL: the verify requests are judged from "+tickSeal.describe())
		if entry := crEntryOf(t, j.Cold, crKeyVerify, n); !entry.Stands || !entry.Final {
			t.Errorf("cold entry %+v; it stood at the tick, whose record matches, so it stays final", entry)
		}
		crRequireVerifyReports(t, j.Cold, dir, tickSeal)
	})
	t.Run("a record.jsonl change after an intact tick that makes W zero takes the verify windows from the tick", func(t *testing.T) {
		t.Parallel()
		e := crSmallEvidence("fixed")
		k := e.run.Cold.SignalAt
		tick := k.Add(15 * time.Minute)
		e.request(n, k.Add(3*time.Minute))
		e.record(crColdArrivalBase+35, tick.Add(-time.Second))
		e.ticks = append(e.ticks, tick)
		dir := e.sealed(t)
		tickSeal, _ := crSealOf(t, dir, crSealKindTick)
		crMoveWarmEnd(t, dir, tickSeal.source(crFileRecord), e.run.WarmEnd, time.Time{})
		crRequireVerifyReports(t, crJudged(t, dir).Cold, dir, tickSeal)
	})
	t.Run("a late answer inside the tick, with a mismatching O, is judged against the tick's own margin", func(t *testing.T) {
		t.Parallel()
		e := crSmallEvidence("fixed")
		k := e.run.Cold.SignalAt
		tick := k.Add(15 * time.Minute)
		e.answer(n, e.request(n, tick.Add(-10*time.Minute-10*time.Second)), tick.Add(-5*time.Second))
		e.ticks = append(e.ticks, tick)
		e.lateRecord(crColdArrivalBase+35, tick.Add(time.Minute), tick)
		dir := e.sealed(t)
		crFlipByte(t, filepath.Join(dir, crFileKV), crInLastLine)
		j := crJudged(t, dir)
		crRequirePhase(t, j.Cold, "INVALID")
		if entry := crEntryOf(t, j.Cold, crKeyVerify, n); entry.Outcome != "late_answer" || entry.Stands || entry.Final {
			t.Errorf("cold entry %+v; its deadline is 10 s before the tick, which has no catch-up, so the tick does not make it stand", entry)
		}
	})
	t.Run("a GitHub error after W on a failed warm head excludes nothing when no archive holds W and record.jsonl is damaged before the W seal", func(t *testing.T) {
		t.Parallel()
		const head = 1_000_064
		e := crSmallEvidence("fixed")
		tick := e.run.WarmEnd.Add(-5 * time.Minute)
		late := e.run.T0.Add(30 * time.Minute)
		e.answer(head, e.request(head, late), late.Add(11*time.Minute))
		e.record(head+1, tick.Add(-time.Second))
		e.ticks = append(e.ticks, tick)
		k := e.run.Cold.SignalAt
		e.calls = append(e.calls, crGitHubRequest{T: k.Add(time.Minute), Done: k.Add(time.Minute + time.Second), Method: "GET", Route: crRouteCheckRuns, Status: 500, SHA: crHeadSHA(head), Number: head, Page: 1, PerPage: 100})
		dir := e.sealed(t)
		tickSeal, _ := crSealOf(t, dir, crSealKindTick)
		if err := os.Remove(filepath.Join(dir, crWarmArchive)); err != nil {
			t.Fatal(err)
		}
		crFlipAt(t, filepath.Join(dir, crFileRecord), tickSeal.source(crFileRecord).Bytes+2)
		j := crJudged(t, dir)
		if entry := crEntryOf(t, j.Warm, crKeyVerify, head); !entry.Stands || !entry.Final || len(entry.Excluded) != 0 {
			t.Errorf("warm entry %+v; the warm phase ends at the W seal, so an error after W excludes nothing", entry)
		}
	})
	t.Run("damage during the W cut freezes the damaged kind from the last tick, and an archive cut from other bytes than W holds decides nothing", func(t *testing.T) {
		t.Parallel()
		const head = 1_000_065
		e := crSmallEvidence("fixed")
		tick := e.run.WarmEnd.Add(-5 * time.Minute)
		late := e.run.T0.Add(30 * time.Minute)
		e.answer(head, e.request(head, late), late.Add(11*time.Minute))
		e.record(head+1, tick.Add(-time.Second))
		e.ticks = append(e.ticks, tick)
		e.late = append(e.late, crLateLine{after: tick, file: crLogFile("listener"), line: crJSONLine(map[string]string{"time": tick.Add(time.Minute).Format(time.RFC3339Nano), "level": "INFO", "msg": "planted after the tick"})})
		e.duringCut = func(t *testing.T, dir string) { crFlipByte(t, filepath.Join(dir, crLogFile("listener")), crInLastLine) }
		dir := e.sealed(t)
		tickSeal, _ := crSealOf(t, dir, crSealKindTick)
		view, err := crJudgeRun(filepath.Join(dir, crWarmDir))
		if err != nil {
			t.Fatal(err)
		}
		if !slices.ContainsFunc(view.Warm.Reasons, func(r string) bool {
			return strings.Contains(r, "the verify requests are judged from "+tickSeal.describe())
		}) {
			t.Errorf("frozen warm reasons %q; the W read does not match for the listener, so the frozen census judges verify requests from the tick", view.Warm.Reasons)
		}
		if entry := crEntryOf(t, view.Warm, crKeyVerify, head); !entry.Stands || !entry.Final {
			t.Errorf("frozen warm entry %+v; it stood at the tick, so the frozen census keeps it final", entry)
		}
		j := crJudged(t, dir)
		crRequireVerdict(t, j, "FIXED_FAIL", "of "+crLogFile("listener")+" with sha256", "so it decides nothing")
		if entry := crEntryOf(t, j.Warm, crKeyVerify, head); !entry.Stands || !entry.Final {
			t.Errorf("warm entry %+v; judged from the seals, it stood at the tick and stays final", entry)
		}
	})
}

func TestCIRequestedTheMarginBoundsOnlyWhetherAFailureStands(t *testing.T) {
	t.Parallel()
	const n = crColdArrivalBase + 41
	e := crSmallEvidence("fixed")
	k := e.run.Cold.SignalAt
	newest := k.Add(15 * time.Minute)
	e.request(n, k.Add(3*time.Minute))
	e.record(crColdArrivalBase+35, newest.Add(-time.Second))
	e.calls = append(e.calls, crGitHubRequest{T: newest.Add(-11 * time.Second), Done: newest.Add(-10 * time.Second), Method: "GET", Route: crRouteCheckRuns, Status: 500, SHA: crHeadSHA(n), Number: n, Page: 1, PerPage: 100})
	e.endBefore(newest)
	j := e.judge(t)
	if entry := crEntryOf(t, j.Cold, crKeyVerify, n); entry.Final || !crExcludedBy(entry, "harness-made GitHub 500") {
		t.Errorf("cold entry %+v; its head received a harness-made error 10 s before the newest seal, so it is not judged", entry)
	}
}

func TestCIRequestedAFailureStandsWhenLoadgenIsKilledDuringABoundarysCatchUp(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		lost bool
	}{
		{"", false},
		{", its marker row lost before the seal", true},
	} {
		t.Run("W"+row.name, func(t *testing.T) {
			t.Parallel()
			const head, unflushed = 1_000_066, 1_000_067
			e := crSmallEvidence("fixed")
			w := e.run.WarmEnd
			e.request(head, w.Add(-15*time.Minute))
			e.request(unflushed, w.Add(-10*time.Minute-20*time.Second))
			e.record(head+2, w.Add(-time.Second))
			e.ticks = append(e.ticks, w.Add(-20*time.Minute))
			e.until, e.final, e.lostSave = w.Add(-time.Second), w.Add(10*time.Second), row.lost
			e.run.Completed, e.run.ObservationEnd, e.run.Ended = false, time.Time{}, e.final
			e.legacy = row.lost
			dir := e.sealed(t)
			if final, _ := crSealOf(t, dir, crSealKindFinal); row.lost && !crReadSealed(dir, &final, nil, nil).run.WarmEnd.IsZero() {
				t.Fatal("the final seal's record holds W; with W's marker row lost it must hold only the record before W")
			}
			j := crJudged(t, dir)
			crRequireVerdict(t, j, "FIXED_FAIL", "no W seal", "cut at")
			if entry := crEntryOf(t, j.Warm, crKeyVerify, head); !entry.Stands || !entry.Final {
				t.Errorf("warm entry %+v; it came to stand after the last tick and 5 minutes before W, which the exit's seal cut at W shows, so it stays final", entry)
			}
			if entry := crEntryOf(t, j.Warm, crKeyVerify, unflushed); entry.Stands || entry.Final {
				t.Errorf("warm entry %+v; its deadline is 20 s before W, and the seal cut at W has no catch-up, so it does not stand", entry)
			}
		})
		t.Run("O"+row.name, func(t *testing.T) {
			t.Parallel()
			const stood = crColdArrivalBase + 42
			e := crSmallEvidence("fixed")
			o := e.run.ObservationEnd
			e.request(stood, o.Add(-12*time.Minute))
			e.record(crColdArrivalBase+35, o.Add(-time.Second))
			e.calls = append(e.calls, crGitHubRequest{T: o.Add(4 * time.Second), Done: o.Add(5 * time.Second), Method: "GET", Route: crRouteCheckRuns, Status: 500, SHA: crHeadSHA(stood), Number: stood, Page: 1, PerPage: 100})
			e.ticks = append(e.ticks, o.Add(-20*time.Minute))
			e.until, e.final, e.lostSave = o.Add(-time.Second), o.Add(10*time.Second), row.lost
			e.run.Ended = e.final
			e.legacy = row.lost
			dir := e.sealed(t)
			if final, _ := crSealOf(t, dir, crSealKindFinal); row.lost && !crReadSealed(dir, &final, nil, nil).run.ObservationEnd.IsZero() {
				t.Fatal("the final seal's record holds O; with O's marker row lost it must hold only the record before O")
			}
			j := crJudged(t, dir)
			crRequireVerdict(t, j, "FIXED_FAIL", "no O seal")
			if entry := crEntryOf(t, j.Cold, crKeyVerify, stood); !entry.Stands || !entry.Final || len(entry.Excluded) != 0 {
				t.Errorf("cold entry %+v; its deadline passed 2 minutes before O, and a harness-made error 5 s after O is after the cold phase, so it stays final", entry)
			}
		})
	}
}

func TestCIRequestedADamagedRecordAfterKWithItsORowLostIsCutAtTheOThatKImplies(t *testing.T) {
	t.Parallel()
	const stood = crColdArrivalBase + 63
	e := crSmallEvidence("fixed")
	w, k, o := e.run.WarmEnd, e.run.Cold.SignalAt, e.run.ObservationEnd
	intact := k.Add(-time.Second)
	e.sent(crColdArrivalBase, crKindSettled, k, &e.coldArrivals)
	e.request(stood, w.Add(15*time.Second))
	e.calls = append(e.calls, crGitHubRequest{T: o.Add(4 * time.Second), Done: o.Add(5 * time.Second), Method: "GET", Route: crRouteCheckRuns, Status: 500, SHA: crHeadSHA(stood), Number: stood, Page: 1, PerPage: 100})
	e.ticks = append(e.ticks, intact, k.Add(15*time.Minute))
	e.until, e.final, e.lostSave = o.Add(-time.Second), o.Add(10*time.Second), true
	e.legacy = true
	e.run.Ended = e.final
	dir := e.sealed(t)
	seals, _ := crReadSeals(dir)
	i := slices.IndexFunc(seals, func(s crSeal) bool { return s.Kind == crSealKindTick && s.At.Equal(intact) })
	if i < 0 {
		t.Fatalf("no tick at %s among %+v", intact, seals)
	}
	crFlipAt(t, filepath.Join(dir, crFileRecord), seals[i].source(crFileRecord).Bytes+2)
	j := crJudged(t, dir)
	crRequireVerdict(t, j, "FIXED_FAIL", "no O seal", "the verify requests are judged from "+seals[i].describe())
	if entry := crEntryOf(t, j.Cold, crKeyVerify, stood); !entry.Stands || !entry.Final || len(entry.Excluded) != 0 {
		t.Errorf("cold entry %+v; it stood at the last tick whose record matches, and the 500 on its head came 5 s after the O that K, the cold traffic and the drain give, so it stays final", entry)
	}
}

func TestCIRequestedATickThatWonTheSealersLockBeforeALostBoundaryStampIsNotCutAway(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		n     int
		stamp func(run *crRunRecord) *time.Time
		phase func(j *crJudgment) *crJudgment
	}{
		{"W", 1_000_091, func(run *crRunRecord) *time.Time { return &run.WarmEnd }, func(j *crJudgment) *crJudgment { return j.Warm }},
		{"O", crColdArrivalBase + 64, func(run *crRunRecord) *time.Time { return &run.ObservationEnd }, func(j *crJudgment) *crJudgment { return j.Cold }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			e := crSmallEvidence("fixed")
			stamp := row.stamp(&e.run)
			implied := *stamp
			tick := implied.Add(4 * time.Millisecond)
			*stamp = implied.Add(7 * time.Millisecond)
			e.request(row.n, tick.Add(-crAnswerBound-30*time.Second-2*time.Millisecond))
			e.record(row.n+1, tick.Add(-time.Millisecond))
			e.ticks = append(e.ticks, tick)
			e.until, e.final, e.lostSave = tick, implied.Add(10*time.Second), true
			e.run.Ended = e.final
			dir := e.sealed(t)
			final, _ := crSealOf(t, dir, crSealKindFinal)
			if run := crReadSealed(dir, &final, nil, nil).run; !row.stamp(&run).IsZero() {
				t.Fatalf("the final seal's record holds %s; with its marker row lost it must hold only the record before it", row.name)
			}
			j := crJudged(t, dir)
			crRequireVerdict(t, j, "FIXED_FAIL", "no "+row.name+" seal")
			if entry := crEntryOf(t, row.phase(j), crKeyVerify, row.n); !entry.Stands || !entry.Final || len(entry.Excluded) != 0 {
				t.Errorf("entry %+v; its deadline is 30.002 s before a tick that won the sealer's lock 3 ms before the lost %s stamp, so it stands", entry, row.name)
			}
		})
	}
}

func TestCIRequestedATickAfterALostBoundaryMarkersFailedWriteDoesNotRaiseTheCut(t *testing.T) {
	t.Parallel()
	const head = 1_000_093
	e := crSmallEvidence("fixed")
	implied := e.run.WarmEnd
	early, late := implied.Add(4*time.Millisecond), implied.Add(9*time.Millisecond)
	e.request(head, late.Add(-crAnswerBound-crCatchUpBound-time.Millisecond))
	e.record(head+1, late.Add(-time.Millisecond))
	e.run.WarmEnd = time.Time{}
	e.failed[crFileRecord] = implied.Add(7 * time.Millisecond)
	e.ticks = append(e.ticks, early, late)
	e.until, e.final, e.lostSave = late, implied.Add(10*time.Second), true
	e.run.Ended = e.final
	e.beforeSeal = func(t *testing.T, sealer *crSealer, at time.Time) {
		if !at.Equal(late) {
			return
		}
		blocked := filepath.Join(sealer.dir, crSealDir, crSealName(sealer.next, crSealKindWarm))
		if err := os.Mkdir(blocked, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := sealer.writers[crFileRecord].f.Close(); err != nil {
			t.Fatal(err)
		}
		now := sealer.now
		sealer.now = func() time.Time { return implied.Add(7 * time.Millisecond) }
		record := e.run
		marked := make(chan struct{})
		_, err := sealer.boundary(crSealKindWarm, nil, func(at time.Time) {
			defer close(marked)
			record.WarmEnd = at
			sealer.writers[crFileRecord].writeAt(at, func(time.Time) any { return crRecordRow{T: at, Record: &record} })
		}, "")
		sealer.now = now
		testwait.Receive(t, "the W marker's failed record write", marked)
		if err == nil {
			t.Fatal("the failed W marker fixture unexpectedly wrote its blocked seal")
		}
		if err := os.Remove(blocked); err != nil {
			t.Fatal(err)
		}
	}
	dir := e.sealed(t)
	if tick, _ := crSealOf(t, dir, crSealKindTick); !tick.At.Equal(late) || tick.source(crFileRecord).Error == "" || !tick.source(crFileRecord).Failed.Equal(e.failed[crFileRecord]) {
		t.Fatalf("the newest tick %s holds record.jsonl %+v; want the tick at %s holding the W marker row's failed write at its stamp", tick.describe(), tick.source(crFileRecord), late)
	}
	j := crJudged(t, dir)
	crRequireVerdict(t, j, "INVALID", "no W seal")
	if entry := crEntryOf(t, j.Warm, crKeyVerify, head); entry.Stands || entry.Final {
		t.Errorf("warm entry %+v; the later tick carries the actual failed W attempt at U+7ms, where its deadline has only 29.999s of finality margin, although the late tick would give 30.001s", entry)
	}
}

func TestCIRequestedAnArmNeedsAWAndAnOSeal(t *testing.T) {
	t.Parallel()
	dir := crValidEvidence("fixed").sealed(t)
	_, path := crSealOf(t, dir, crSealKindWarm)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	crRequireVerdict(t, crJudged(t, dir), "INVALID", "no W seal")
}

func TestCIRequestedASealHoldsASourceOnlyWhenItsLinesDecode(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, time.December, 6, 12, 0, 0, 0, time.UTC)
	for _, row := range []struct{ file, lines string }{
		{crFileKV, crJSONLine(crKVEntry{Rev: 1, T: at, Op: "put", Kind: crKeyVerify, Key: "verify.x"}) + "\nnot a row\n"},
		{crLogFile("listener"), "{\"time\":\n" + crJSONLine(map[string]string{"time": at.Format(time.RFC3339Nano), "level": "INFO", "msg": "checks"}) + "\n"},
	} {
		t.Run(row.file, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			path := filepath.Join(dir, row.file)
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(row.lines), 0o600); err != nil {
				t.Fatal(err)
			}
			sealer, err := newCrSealer(dir, nil)
			if err != nil {
				t.Fatal(err)
			}
			s, err := crSealAt(sealer, crSealKindTick, at, nil, "")
			if err != nil {
				t.Fatal(err)
			}
			if crReadSealed(dir, &s, nil, nil).holds(crOfFiles(row.file)) {
				t.Errorf("a seal whose %s prefix holds a line that does not decode holds it whole", row.file)
			}
		})
	}
}

func TestCIRequestedTheExitSealerRecordsAMismatchWithAnEarlierSealAsAMismatch(t *testing.T) {
	t.Parallel()
	const n = crColdArrivalBase + 43
	for _, row := range []struct {
		name   string
		change func(t *testing.T, dir string, tickN crSeal, w, k time.Time)
	}{
		{"kv.jsonl cut back to tick n's length", func(t *testing.T, dir string, tickN crSeal, _, _ time.Time) {
			if err := os.Truncate(filepath.Join(dir, crFileKV), tickN.source(crFileKV).Bytes); err != nil {
				t.Fatal(err)
			}
		}},
		{"record.jsonl rewritten at the same length after tick n's prefix", func(t *testing.T, dir string, tickN crSeal, w, k time.Time) {
			crMoveWarmEnd(t, dir, tickN.source(crFileRecord), w, k.Add(10*time.Minute).Truncate(time.Second))
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			e := crSmallEvidence("fixed")
			k := e.run.Cold.SignalAt
			tick := k.Add(15 * time.Minute)
			e.request(n, k.Add(3*time.Minute))
			e.record(crColdArrivalBase+35, tick.Add(-time.Second))
			e.lateRecord(crColdArrivalBase+36, tick.Add(time.Minute), tick)
			e.ticks = append(e.ticks, tick)
			e.endBefore(tick.Add(2 * time.Minute))
			e.final = tick.Add(3 * time.Minute)
			var tickN crSeal
			e.beforeFinal = func(t *testing.T, dir string) {
				seals, _ := crReadSeals(dir)
				tickN = seals[slices.IndexFunc(seals, func(s crSeal) bool { return s.At.Equal(tick) })]
				row.change(t, dir, tickN, e.run.WarmEnd, k)
			}
			j := crJudged(t, e.sealed(t))
			crRequireVerdict(t, j, "FIXED_FAIL", "the verify requests are judged from "+tickN.describe())
			if entry := crEntryOf(t, j.Cold, crKeyVerify, n); !entry.Stands || !entry.Final {
				t.Errorf("cold entry %+v; it stood at tick n, whose prefix is intact, so it stays final", entry)
			}
		})
	}
}

func TestCIRequestedAWriterReportsItsFailureWhenItIsDetected(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), crFileArrivals)
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	w := newCrJSONL(path, f, &crFailingFile{w: f, fail: func([]byte) bool { return true }})
	var got []crFault
	w.onFail = func(f crFault) { got = append(got, f) }
	w.write(func(time.Time) any { return crArrival{} })
	w.write(func(time.Time) any { return crArrival{} })
	if len(got) != 1 || got[0].Err == nil || got[0].At.IsZero() {
		t.Errorf("the writer reported %+v; want its failure once, with its time, when the write failed", got)
	}
}

type crStallOn struct {
	w       io.Writer
	row     []byte
	entered chan<- struct{}
	release <-chan struct{}
}

func (f crStallOn) Write(p []byte) (int, error) {
	if bytes.Contains(p, f.row) {
		f.entered <- struct{}{}
		<-f.release
	}
	return f.w.Write(p)
}

func crStalledWriter(t *testing.T, path, row string) (*crJSONL, <-chan struct{}, func()) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	entered, release := make(chan struct{}, 1), make(chan struct{})
	return newCrJSONL(path, f, crStallOn{w: f, row: []byte(row), entered: entered, release: release}), entered, sync.OnceFunc(func() { close(release) })
}

func crPendingStamp(w *crJSONL) time.Time {
	return w.reached(crWholeCut.At).stamp
}

func crBoundaryWithin(t *testing.T, s *crSealer, observers []*crStreamObserver, mark func(time.Time)) (crSeal, error) {
	t.Helper()
	type result struct {
		seal crSeal
		err  error
	}
	done := make(chan result, 1)
	go func() {
		seal, err := s.boundary(crSealKindWarm, observers, mark, "")
		done <- result{seal, err}
	}()
	select {
	case r := <-done:
		return r.seal, r.err
	case <-time.After(s.bound + 10*time.Second):
		t.Fatalf("the boundary seal was held past its %s bound", s.bound)
	}
	return crSeal{}, nil
}

func crDecodeNote(seq uint64, at time.Time, subject string, header nats.Header, b []byte) any {
	return crDecodeNotification(seq, at, subject, header, b)
}

func TestCIRequestedAStalledWriterCannotHoldABoundarySealPastItsBound(t *testing.T) {
	t.Parallel()
	t.Run("the mark's record write stalls", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		rows, _, release := crStalledWriter(t, filepath.Join(dir, crFileRecord), "stalled")
		t.Cleanup(release)
		var finished time.Time
		rows.write(func(at time.Time) any { finished = at; return crRecordRow{T: at} })
		s, err := newCrSealer(dir, map[string]*crJSONL{crFileRecord: rows})
		if err != nil {
			t.Fatal(err)
		}
		s.bound = 300 * time.Millisecond
		seal, err := crBoundaryWithin(t, s, nil, func(at time.Time) {
			rows.writeAt(at, func(at time.Time) any { return crRecordRow{T: at, Note: &crFaultRecord{At: at, Error: "stalled"}} })
		})
		if err == nil {
			t.Error("the boundary returned no error for a mark whose record write did not end by its bound")
		}
		if src := seal.source(crFileRecord); src.Error == "" || !src.Failed.Equal(seal.At) || !src.Failed.After(finished) || src.Lines != 1 {
			t.Errorf("record source %+v; want the stall timed at the stalled row's stamp %s, after the last finished write at %s, holding only the finished row", src, seal.At, finished)
		}
	})
	t.Run("an observer's output stalls", func(t *testing.T) {
		t.Parallel()
		js, ctx := crNotificationStream(t)
		dir := t.TempDir()
		out, entered, release := crStalledWriter(t, filepath.Join(dir, crFileNotifications), "pr2")
		o, err := startCrStreamObserver(ctx, js, crTestNotes, crTestNotes, "notes.fixture.*.checks", out, nil, crDecodeNote)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(o.stop)
		t.Cleanup(release)
		crWritten(t, o, crPublish(t, ctx, js, "notes.fixture.pr1.checks"))
		finished := time.Now().UTC()
		crPublish(t, ctx, js, "notes.fixture.pr2.checks")
		<-entered
		stalled := crPendingStamp(out)
		s, err := newCrSealer(dir, map[string]*crJSONL{crFileNotifications: out})
		if err != nil {
			t.Fatal(err)
		}
		s.bound = 300 * time.Millisecond
		seal, _ := crBoundaryWithin(t, s, []*crStreamObserver{o}, func(time.Time) {})
		if src := seal.source(crFileNotifications); src.Error == "" || !src.Failed.Equal(stalled) || !src.Failed.After(finished) || src.Lines != 1 {
			t.Errorf("notifications source %+v; want the stall timed at the stalled row's stamp %s, after the last finished write before %s, holding only the finished row", src, stalled, finished)
		}
		if seal.Observers[0].covers(seal.At) {
			t.Errorf("observer %+v; want it uncovered, since its output stalled before its target", seal.Observers[0])
		}
	})
	t.Run("an observer's record row stalls", func(t *testing.T) {
		t.Parallel()
		js, ctx := crNotificationStream(t)
		dir := t.TempDir()
		rows, entered, release := crStalledWriter(t, filepath.Join(dir, crFileRecord), "planted")
		out, err := crCreateJSONL(filepath.Join(dir, crFileNotifications))
		if err != nil {
			t.Fatal(err)
		}
		o, err := startCrStreamObserver(ctx, js, crTestNotes, crTestNotes, "notes.fixture.*.checks", out, rows, crDecodeNote)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(o.stop)
		t.Cleanup(release)
		crWritten(t, o, crPublish(t, ctx, js, "notes.fixture.pr1.checks"))
		go o.note("planted")
		<-entered
		seal, _ := crBoundaryWithin(t, crTestSealer(t, 300*time.Millisecond), []*crStreamObserver{o}, func(time.Time) {})
		if !seal.Observers[0].covers(seal.At) {
			t.Errorf("observer %+v; a stalled record row must not hold the observer's own state", seal.Observers[0])
		}
	})
}

func TestCIRequestedAnUndecodableRunJSONLeavesTheSealsJudged(t *testing.T) {
	t.Parallel()
	dir := crSmallEvidence("fixed").sealed(t)
	want := crJudged(t, dir)
	if err := os.WriteFile(filepath.Join(dir, "run.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := crJudged(t, dir); got.Verdict != want.Verdict || got.FinalFailures != want.FinalFailures {
		t.Errorf("with an undecodable run.json the judge gave %s with %d final failures; want the seals' %s with %d", got.Verdict, got.FinalFailures, want.Verdict, want.FinalFailures)
	}
}

func TestCIRequestedTicksRunWhileTheRunBlocks(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	var mu sync.Mutex
	ticks := 0
	done := crTicker(ctx, 10*time.Millisecond, func() error {
		mu.Lock()
		defer mu.Unlock()
		ticks++
		return nil
	}, func(err error) { t.Error(err) })
	testwait.Until(t, "five ticks while the caller reads nothing", func() (int, bool) {
		mu.Lock()
		defer mu.Unlock()
		return ticks, ticks >= 5
	})
	cancel()
	<-done
}

func TestCIRequestedAGapAfterARevisionStoredAfterTheSealDecidesNothing(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, time.December, 6, 12, 0, 0, 0, time.UTC)
	rows := crKVRevisions(at, -2*time.Minute, -time.Second, 0, time.Second, time.Second, 2*time.Second, 2*time.Second)
	rows = slices.DeleteFunc(rows, func(e crKVEntry) bool { return e.Rev == 3 || e.Rev == 6 })
	kv, _ := crKVAt(crKVSealed(t, at, rows, crBoundaryObserver{TargetSeq: 7, WrittenSeq: 7, CaughtUp: true}).observers)
	if inside := (crGap{From: 3, To: 3, After: rows[1].T}); !slices.Equal(kv.Gaps, []crGap{inside}) {
		t.Errorf("the seal's KV gaps %+v; want only %+v, since the other hole follows a revision stored after the seal", kv.Gaps, inside)
	}
}

func TestCIRequestedAKVGapRowOfTheRunRecordIsNoKVGap(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	at := time.Date(2026, time.December, 6, 12, 0, 0, 0, time.UTC)
	crWriteRows(t, filepath.Join(dir, crFileKV), crKVRevisions(at, -2*time.Minute, -time.Minute))
	row := crGap{From: 3, To: 3, At: at.Add(-time.Second), After: at.Add(-time.Minute)}
	crAppendRows(t, filepath.Join(dir, crFileRecord), []crRecordRow{{T: row.At, Stream: crKVStream, Gap: &row}})
	sealer, err := newCrSealer(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	s, err := crSealAt(sealer, crSealKindWarm, at, []crBoundaryObserver{{Stream: crKVStream, TargetSeq: 3, WrittenSeq: 3, CaughtUp: true}}, "")
	if err != nil {
		t.Fatal(err)
	}
	if kv, _ := crKVAt(crReadSealed(dir, &s, nil, nil).observers); len(kv.Gaps) != 0 {
		t.Errorf("the seal's KV gaps %+v; record.jsonl's KV gap row %+v is no hole between revisions of the seal's kv.jsonl, so it is no gap", kv.Gaps, row)
	}
}

func TestCIRequestedTheFrozenWarmCensusTakesItsModeFromTheSelectedRecord(t *testing.T) {
	t.Parallel()
	const head = 1_000_068
	e := crSmallEvidence("fixed")
	tick := e.run.WarmEnd.Add(-5 * time.Minute)
	late := e.run.T0.Add(30 * time.Minute)
	e.answer(head, e.request(head, late), late.Add(11*time.Minute))
	e.record(head+1, tick.Add(-time.Second))
	e.ticks = append(e.ticks, tick, tick.Add(3*time.Minute))
	e.duringCut = func(t *testing.T, dir string) {
		seals, _ := crReadSeals(dir)
		at := seals[slices.IndexFunc(seals, func(s crSeal) bool { return s.At.Equal(tick) })].source(crFileRecord).Bytes
		path := filepath.Join(dir, crFileRecord)
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		changed := bytes.ReplaceAll(raw[at:], []byte(`"mode":"fixed"`), []byte(`"mode":"baseline"`))
		if err := os.WriteFile(path, append(slices.Clone(raw[:at]), changed...), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	view, err := crJudgeRun(filepath.Join(e.sealed(t), crWarmDir))
	if err != nil {
		t.Fatal(err)
	}
	if entry := crEntryOf(t, view.Warm, crKeyVerify, head); !entry.Stands || !entry.Final {
		t.Errorf("frozen warm entry %+v; the W record does not match, so the mode is the tick's, and its failure stands", entry)
	}
}

func (e *crEvidence) sealedWith(t *testing.T, kind string, at time.Time, observers []crBoundaryObserver) string {
	t.Helper()
	e.final, e.run.Ended = at, at
	e.beforeFinal = func(t *testing.T, dir string) {
		sealer, err := newCrSealer(dir, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := crSealAt(sealer, kind, at, e.catchUp(dir, observers, at), ""); err != nil {
			t.Fatal(err)
		}
	}
	dir := e.sealed(t)
	if _, path := crSealOf(t, dir, crSealKindFinal); os.Remove(path) != nil {
		t.Fatalf("remove %s, which the wrapper never writes after loadgen's own seal at its end", path)
	}
	return dir
}

func TestCIRequestedAnExitSealCutAtOJudgesTheSameWhateverItsObserverDidAfterO(t *testing.T) {
	t.Parallel()
	const stood, after = crColdArrivalBase + 44, crColdArrivalBase + 45
	rows := []struct {
		name  string
		exit  time.Duration
		state string
	}{
		{"caught up, its exit seal 5 s after O", 5 * time.Second, "caught up"},
		{"caught up, its exit seal 40 s after O, after an O catch-up that ran to its bound and an O seal write that failed", 40 * time.Second, "caught up"},
		{"holding a revision stored after O unwritten, its exit seal 5 s after O", 5 * time.Second, "held"},
		{"holding a revision stored after O whose write then fails inside the exit seal's bound", 5 * time.Second, "failed"},
		{"holding a revision stored after O whose write failed before the exit seal's catch-up began", 5 * time.Second, "failed first"},
		{"holding a revision stored before O unwritten when it read, whose write completed past O + 30 s and before its exit seal's capture 40 s after O", 40 * time.Second, "completed"},
	}
	judged := make([]*crJudgment, len(rows))
	for i, row := range rows {
		e := crSmallEvidence("fixed")
		o := e.run.ObservationEnd
		exit, revised := o.Add(row.exit), o.Add(2*time.Second)
		e.request(stood, o.Add(-12*time.Minute))
		e.until = o.Add(-time.Second)
		revision := e.rev + 1
		kv := crBoundaryObserver{Stream: crKVStream, Filter: crKVSubjectPrefix + ">", TargetSeq: revision}
		switch row.state {
		case "caught up":
			e.record(after, revised)
			kv.WrittenSeq, kv.CaughtUp = revision, true
		case "held":
			kv.WrittenSeq, kv.Missed, kv.HeldSeq, kv.HeldStored = revision-1, true, revision, revised
		case "completed":
			e.record(after, o.Add(-3*time.Minute))
			fed, _ := e.sorted()
			out, entered, release := crStalledWriter(t, filepath.Join(t.TempDir(), crFileKV), crFixtureKey(after))
			t.Cleanup(func() { _ = out.close() })
			clock := &crTestClock{at: o.Add(20 * time.Second)}
			out.now = clock.now
			observer := crKVFed(t, revision, out, nil, fed)
			t.Cleanup(release)
			<-entered
			kv = observer.snapshot(exit, time.Now().Add(crCatchUpBound), false)
			if kv.WrittenSeq != revision-1 || kv.HeldSeq != revision {
				t.Fatalf("the exit seal's reading %+v; want revision %d held unwritten", kv, revision)
			}
			clock.set(o.Add(35 * time.Second))
			release()
			crWritten(t, observer, revision)
			kv.take(out.sealed(exit, exit.Add(crCatchUpBound), func() time.Time { return exit.Add(time.Second) }), exit)
		case "failed", "failed first":
			fed, _ := e.sorted()
			file, err := os.Create(filepath.Join(t.TempDir(), crFileKV))
			if err != nil {
				t.Fatal(err)
			}
			stall := make(chan struct{})
			fail := sync.OnceFunc(func() { close(stall) })
			out := newCrJSONL(file.Name(), file, crFailingRow{w: file, row: []byte(crFixtureKey(after)), release: stall})
			t.Cleanup(func() { _ = out.close() })
			observer := crKVFed(t, revision, out, nil, append(fed, crKVEntry{Rev: revision, T: revised, Op: "put", Kind: crKeyRecord, Key: crFixtureKey(after), Rec: &crRecordSummary{Checks: 1, Suites: 1}}))
			t.Cleanup(fail)
			crWritten(t, observer, revision-1)
			failed := func() {
				fail()
				testwait.Until(t, "the write of the revision stored after O to fail", func() (bool, bool) {
					observer.mu.Lock()
					defer observer.mu.Unlock()
					return observer.failure != nil, observer.failure != nil
				})
			}
			deadline := time.Now().Add(crCatchUpBound)
			if row.state == "failed first" {
				failed()
			}
			kv = observer.snapshot(exit, deadline, false)
			if row.state == "failed" {
				failed()
			}
			kv.take(out.sealed(exit, deadline, time.Now), exit)
		}
		notes := e.coldObservers[1]
		judged[i] = crJudged(t, e.sealedWith(t, crSealKindExit, exit, []crBoundaryObserver{kv, notes}))
	}
	for i, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			j, first := judged[i], judged[0]
			if j.Verdict != first.Verdict || j.FinalFailures != first.FinalFailures {
				t.Errorf("an exit seal cut at O gives %s with %d final failures when its KV observer is %s, and %s with %d when it is %s; the evidence by O is the same, so the verdict must be (reasons %q)",
					j.Verdict, j.FinalFailures, row.name, first.Verdict, first.FinalFailures, rows[0].name, j.Reasons)
			}
			crRequireVerdict(t, j, "FIXED_FAIL", "no O seal")
			if entry := crEntryOf(t, j.Cold, crKeyVerify, stood); !entry.Stands || !entry.Final || len(entry.Excluded) != 0 {
				t.Errorf("cold entry %+v; unanswered through its ten minutes, which end 2 minutes before O and which the observer wrote, it stands", entry)
			}
		})
	}
}

func TestCIRequestedTheExitSealerExtendsPastAStallThatClearedBeforeTheKill(t *testing.T) {
	t.Parallel()
	const stood, stalled = crColdArrivalBase + 46, crColdArrivalBase + 47
	e := crSmallEvidence("fixed")
	tick := e.run.Cold.SignalAt.Add(20 * time.Minute)
	final := tick.Add(50 * time.Second)
	e.request(stood, tick.Add(-10*time.Minute+10*time.Second))
	e.record(stalled, tick.Add(-time.Second))
	e.record(stalled+1, tick.Add(32*time.Second))
	e.record(stalled+2, tick.Add(35*time.Second))
	e.run.Completed, e.run.ObservationEnd, e.run.Ended = false, time.Time{}, final
	dir := e.write(t)
	kv, entered, release := crStalledWriter(t, filepath.Join(dir, crFileKV), crFixtureKey(stalled))
	kv.now = func() time.Time { return tick.Add(-time.Second) }
	rows, _ := e.sorted()
	at := slices.IndexFunc(rows, func(r crKVEntry) bool { return r.Key == crFixtureKey(stalled) })
	for _, row := range rows[:at] {
		kv.writeMessage(crMessage{seq: row.Rev, stored: row.T}, row)
	}
	written := make(chan struct{})
	go func() {
		kv.writeMessage(crMessage{seq: rows[at].Rev, stored: rows[at].T}, rows[at])
		close(written)
	}()
	<-entered
	record := func(r crRecordRow) { crAppendRows(t, filepath.Join(dir, crFileRecord), []crRecordRow{r}) }
	records := e.appendRecord(record, e.recordRows(), tick, tick)
	sealer, err := newCrSealer(dir, map[string]*crJSONL{crFileKV: kv})
	if err != nil {
		t.Fatal(err)
	}
	seal, err := crSealAt(sealer, crSealKindTick, tick, e.tick(dir, tick), "")
	if err != nil {
		t.Fatal(err)
	}
	if src := seal.source(crFileKV); src.Error == "" || !src.Failed.Equal(tick.Add(-time.Second)) {
		t.Fatalf("tick seal's kv.jsonl entry %+v; want the stall of the row stamped 1 s before it", src)
	}
	release()
	<-written
	for _, row := range rows[at+1:] {
		kv.writeMessage(crMessage{seq: row.Rev, stored: row.T}, row)
	}
	if err := kv.close(); err != nil {
		t.Fatal(err)
	}
	e.appendRecord(record, records, final, final)
	if _, err := crSealFinal(dir, final); err != nil {
		t.Fatal(err)
	}
	j := crJudged(t, dir)
	crRequireVerdict(t, j, "FIXED_FAIL")
	if entry := crEntryOf(t, j.Cold, crKeyVerify, stood); !entry.Stands || !entry.Final || len(entry.Excluded) != 0 {
		t.Errorf("cold entry %+v; its deadline is 10 s after the tick whose write stalled, and kv.jsonl holds every row to 35 s after it, whole within the final seal's margin, so it stands", entry)
	}
}

func TestCIRequestedTheExitSealerKeepsAStallThatNeverClearedTimed(t *testing.T) {
	t.Parallel()
	const failed, other = crColdArrivalBase + 48, crColdArrivalBase + 51
	e := crSmallEvidence("fixed")
	tick := e.run.Cold.SignalAt.Add(20 * time.Minute)
	final := tick.Add(50 * time.Second)
	e.request(failed, tick.Add(-10*time.Minute+10*time.Second))
	e.record(failed+1, tick.Add(32*time.Second))
	e.record(failed+2, tick.Add(35*time.Second))
	stalled := crGitHubRequest{T: tick.Add(-2 * time.Second), Done: tick.Add(-time.Second), Method: "GET", Route: crRouteCheckRuns, Status: 200, SHA: crHeadSHA(other), Number: other, Page: 1, PerPage: 100}
	written := slices.Clone(e.calls)
	e.calls = append(e.calls, stalled, crGitHubRequest{T: tick.Add(9 * time.Second), Done: tick.Add(10 * time.Second), Method: "GET", Route: crRouteCheckRuns, Status: 500, SHA: crHeadSHA(failed), Number: failed, Page: 1, PerPage: 100})
	e.run.Completed, e.run.ObservationEnd, e.run.Ended = false, time.Time{}, final
	dir := e.write(t)
	calls, entered, release := crStalledWriter(t, filepath.Join(dir, crFileCalls), crHeadSHA(other))
	t.Cleanup(func() { _ = calls.close() })
	t.Cleanup(release)
	calls.now = func() time.Time { return tick.Add(-time.Second) }
	for _, row := range written {
		calls.write(func(time.Time) any { return row })
	}
	go calls.write(func(time.Time) any { return stalled })
	<-entered
	record := func(r crRecordRow) { crAppendRows(t, filepath.Join(dir, crFileRecord), []crRecordRow{r}) }
	records := e.appendRecord(record, e.recordRows(), tick, tick)
	sealer, err := newCrSealer(dir, map[string]*crJSONL{crFileCalls: calls})
	if err != nil {
		t.Fatal(err)
	}
	seal, err := crSealAt(sealer, crSealKindTick, tick, e.tick(dir, tick), "")
	if err != nil {
		t.Fatal(err)
	}
	if src := seal.source(crFileCalls); !src.Stalled || !src.Failed.Equal(tick.Add(-time.Second)) {
		t.Fatalf("tick seal's github-requests.jsonl entry %+v; want the stall of the row stamped 1 s before it", src)
	}
	e.appendRecord(record, records, final, final)
	if _, err := crSealFinal(dir, final); err != nil {
		t.Fatal(err)
	}
	j := crJudged(t, dir)
	if entry := crEntryOf(t, j.Cold, crKeyVerify, failed); entry.Final || !crExcludedBy(entry, "source "+crFileCalls) {
		t.Errorf("cold entry %+v; the GitHub request log stalled 1 s before the tick and never wrote another row, so the harness-made error on this head 10 s after it is not in the log, and the request is not judged", entry)
	}
}

func TestCIRequestedALaterCallsStallExcludesARequestReadFromAnEarlierSeal(t *testing.T) {
	t.Parallel()
	const head = crColdArrivalBase + 67
	e := crSmallEvidence("fixed")
	k := e.run.Cold.SignalAt
	earlier, later := k.Add(15*time.Minute), k.Add(20*time.Minute)
	e.request(head, k.Add(3*time.Minute))
	e.record(head+1, earlier.Add(-time.Second))
	e.ticks = append(e.ticks, earlier)
	e.lateRecord(head+1, earlier.Add(time.Minute), earlier)
	e.endBefore(later)
	e.beforeSeal = func(t *testing.T, sealer *crSealer, at time.Time) {
		if !at.Equal(later) {
			return
		}
		calls := crRewritten(t, filepath.Join(sealer.dir, crFileCalls), func() time.Time { return later.Add(-time.Second) })
		calls.event()
		sealer.writers[crFileCalls] = calls
		sealer.now = func() time.Time { return later.Add(crCatchUpBound + time.Millisecond) }
	}
	dir := e.sealed(t)
	crFlipByte(t, filepath.Join(dir, crFileKV), crInLastLine)
	j := crJudged(t, dir)
	if entry := crEntryOf(t, j.Cold, crKeyVerify, head); entry.Final || entry.Stands || !crExcludedBy(entry, "source "+crFileCalls) {
		t.Errorf("cold entry %+v; the later verified calls source is stalled inside the cold phase and may omit an error for this earlier-capture request", entry)
	}
	crRequireVerdict(t, j, "INVALID", "the verify requests are judged from")
}

func crRewritten(t *testing.T, path string, now func() time.Time) *crJSONL {
	t.Helper()
	saved := crRowsIn[json.RawMessage](t, path)
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	out := newCrJSONL(path, f, f)
	t.Cleanup(func() { _ = out.close() })
	out.now = now
	for _, row := range saved {
		out.write(func(time.Time) any { return row })
	}
	return out
}

func TestCIRequestedTheExitSealerKeepsAStallWhenOnlyOneOfTwoPendingRowsWasWritten(t *testing.T) {
	t.Parallel()
	const other = crColdArrivalBase + 64
	for _, src := range []struct {
		file     string
		row      func(at time.Time) any
		written  []int
		excluded []string
	}{
		{crFileCalls, func(at time.Time) any {
			return crGitHubRequest{T: at.Add(-time.Millisecond), Done: at, Method: "GET", Route: crRouteCheckRuns, Status: 200, SHA: crHeadSHA(other), Number: other, Page: 1, PerPage: 100}
		}, []int{0}, []string{crKeyVerify, crKeyRead, crEntryGiveUp}},
		{crFileWebhooks, func(at time.Time) any {
			return crWebhookLine{T: at.Add(-time.Millisecond), Done: at, Delivery: "ci-requested-" + crHeadSHA(other) + "-0", SHA: crHeadSHA(other), Event: "check_run", Status: 200}
		}, []int{0, 1}, nil},
		{crFileHistory, func(at time.Time) any {
			return crHeadEvent{T: at, Event: "completed", Kind: string(crKindWithheld), Number: other, SHA: crHeadSHA(other)}
		}, []int{0, 1}, []string{crKeyRead}},
		{crFileRecord, func(at time.Time) any {
			return crRecordRow{T: at, Process: &crProcessRecord{Name: "helper", PID: 104, Binary: "/fixture/bin/helper", Started: at}}
		}, []int{0, 1}, []string{crKeyRead}},
	} {
		for _, n := range src.written {
			t.Run(fmt.Sprintf("%s: only pending row %d of 2", src.file, n+1), func(t *testing.T) {
				t.Parallel()
				e := crStandingColdFailures()
				k := e.run.Cold.SignalAt
				stalled, at := k.Add(20*time.Minute), k.Add(25*time.Minute)
				e.endBefore(k.Add(15 * time.Minute))
				e.final, e.lostSave = k.Add(26*time.Minute), true
				e.beforeFinal = func(t *testing.T, dir string) {
					clock := &crTestClock{at: k.Add(15 * time.Minute)}
					out := crRewritten(t, filepath.Join(dir, src.file), clock.now)
					var writes []func(func(time.Time) any)
					for i := range 2 {
						clock.set(stalled.Add(time.Duration(i) * time.Second))
						_, write := out.event()
						writes = append(writes, write)
					}
					sealer, err := newCrSealer(dir, map[string]*crJSONL{src.file: out})
					if err != nil {
						t.Fatal(err)
					}
					sealer.now = func() time.Time { return at.Add(crCatchUpBound + time.Millisecond) }
					tick, err := crSealAt(sealer, crSealKindTick, at, e.tick(dir, at), "")
					if err != nil {
						t.Fatal(err)
					}
					if got := tick.source(src.file); !got.Stalled || !got.Failed.Equal(stalled) {
						t.Fatalf("tick source %+v; want a stall at the earliest pending row's stamp %s", got, stalled)
					}
					writes[n](src.row)
				}
				dir := e.sealed(t)
				tick, _ := crSealOf(t, dir, crSealKindTick)
				final, _ := crSealOf(t, dir, crSealKindFinal)
				if got, want := final.source(src.file), tick.source(src.file); !reflect.DeepEqual(got, want) {
					t.Errorf("final source %+v, want the tick's stalled entry %+v; the pending row that was never written may record a harness fault", got, want)
				}
				j := crJudged(t, dir)
				if !slices.ContainsFunc(j.Cold.Invalid, func(r string) bool { return strings.Contains(r, "source "+src.file+" ") }) {
					t.Errorf("cold reasons %q; want one naming %s, which lacks a pending row", j.Cold.Invalid, src.file)
				}
				crRequireColdKinds(t, j, func(kind string) bool { return slices.Contains(src.excluded, kind) })
			})
		}
	}
}

func TestCIRequestedAGapWhoseRecordRowFailsStillReachesTheOSeal(t *testing.T) {
	t.Parallel()
	const missing, next, after = crColdArrivalBase + 49, crColdArrivalBase + 50, crColdArrivalBase + 53
	e := crValidEvidence("fixed")
	o := e.run.ObservationEnd
	e.record(missing, o.Add(-2*time.Minute))
	gap := e.rev
	e.record(next, o.Add(-time.Minute))
	e.record(after, o.Add(2*time.Second))
	e.kv = slices.DeleteFunc(e.kv, func(x crKVEntry) bool { return x.Rev == gap })
	fed, _ := e.sorted()
	e.kv = slices.DeleteFunc(e.kv, func(x crKVEntry) bool { return x.Rev == e.rev })
	out, entered, release := crStalledWriter(t, filepath.Join(t.TempDir(), crFileKV), crFixtureKey(after))
	t.Cleanup(func() { _ = out.close() })
	failing, err := os.Create(filepath.Join(t.TempDir(), crFileRecord))
	if err != nil {
		t.Fatal(err)
	}
	rows := newCrJSONL(failing.Name(), failing, &crFailingFile{w: failing, fail: func([]byte) bool { return true }})
	t.Cleanup(func() { _ = rows.close() })
	observer := crKVFed(t, e.rev, out, rows, fed)
	t.Cleanup(release)
	<-entered
	kv := observer.snapshot(o, time.Now().Add(500*time.Millisecond), true)
	if found := observer.record(observer.filter).Gaps; rows.failure() == nil || len(found) != 1 || len(kv.Gaps) != 0 {
		t.Fatalf("observer %+v found gaps %+v, record writer failure %v; want the gap of revision %d found while its record row failed to write, and none in the seal's KV entry, whose gaps are the holes of kv.jsonl", kv, found, rows.failure(), gap)
	}
	e.until = o.Add(-time.Second)
	j := crJudged(t, e.sealedWith(t, crSealKindCold, o, []crBoundaryObserver{kv, e.coldObservers[1]}))
	if j.OK {
		t.Errorf("verdict %s; the O seal's KV observer found a gap before O, so the arm does not pass", j.Verdict)
	}
	crRequireVerdict(t, j, j.Verdict, fmt.Sprintf("observer %s recorded gaps=1", crKVStream))
}

func TestCIRequestedALaggingObserverAtATickExcludesARequestWhoseAnswerItHasNotWritten(t *testing.T) {
	t.Parallel()
	const lagged = crColdArrivalBase + 54
	e := crSmallEvidence("fixed")
	tick := e.run.Cold.SignalAt.Add(15 * time.Minute)
	e.request(lagged, tick.Add(-10*time.Minute-35*time.Second))
	answered := tick.Add(-40 * time.Second)
	answer := e.next()
	e.until, e.run.Completed, e.run.ObservationEnd = tick.Add(-time.Second), false, time.Time{}
	kv := crBoundaryObserver{Stream: crKVStream, Filter: crKVSubjectPrefix + ">", TargetSeq: answer, WrittenSeq: answer - 1, Missed: true, HeldSeq: answer, HeldStored: answered}
	notes := e.coldObservers[1]
	j := crJudged(t, e.sealedWith(t, crSealKindTick, tick, []crBoundaryObserver{kv, notes}))
	if entry := crEntryOf(t, j.Cold, crKeyVerify, lagged); entry.Final || !crExcludedBy(entry, "not known whole") {
		t.Errorf("cold entry %+v; the tick's observer held its answer, stored 40 s before the tick, unwritten, so its KV record is whole only before that answer and the request is not judged", entry)
	}
}

func TestCIRequestedTheHorizonIsInclusiveWhenCaughtUpAndStrictAtAHeldMessage(t *testing.T) {
	t.Parallel()
	w := time.Date(2026, time.December, 6, 14, 31, 0, 0, time.UTC)
	caught := crBoundaryObserver{Stream: crKVStream, TargetSeq: 7, WrittenSeq: 7, CaughtUp: true}
	if !caught.covers(w) || len(caught.problems(w)) != 0 {
		t.Errorf("observer %+v caught up exactly at its seal's moment: covers %t, problems %q; want it covering that moment, not missed", caught, caught.covers(w), caught.problems(w))
	}
	held := crBoundaryObserver{Stream: crKVStream, TargetSeq: 8, WrittenSeq: 7, HeldSeq: 8, HeldStored: w}
	if held.covers(w) || len(held.problems(w)) == 0 {
		t.Errorf("observer %+v holds unwritten a message stored exactly at W: covers %t, problems %q; want W missed", held, held.covers(w), held.problems(w))
	}
	if tail := held.tailFrom(w); !tail.Equal(w) {
		t.Errorf("observer %+v holds unwritten a message stored at %s; its record's tail opens at %s, want at that message", held, w, tail)
	}
}

func crKVSealed(t *testing.T, at time.Time, rows []crKVEntry, kv crBoundaryObserver) *crEvidenceSet {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, crFileKV)
	crWriteRows(t, path, rows)
	if err := os.Mkdir(filepath.Join(dir, crSealDir), 0o700); err != nil {
		t.Fatal(err)
	}
	kv.Stream, kv.Filter = crKVStream, crKVSubjectPrefix+">"
	if err := crWriteSeal(dir, crSeal{Number: 1, Kind: crSealKindWarm, At: at, Sources: []crSealedSource{newCrFileHash().seal(path, crFileKV, at)}, Observers: []crBoundaryObserver{kv}}); err != nil {
		t.Fatal(err)
	}
	seals, problems := crReadSeals(dir)
	if len(seals) != 1 || len(problems) != 0 {
		t.Fatalf("read back %d seals, problems %q; want the one written", len(seals), problems)
	}
	return crReadSealed(dir, &seals[0], nil, nil)
}

func crKVRevisions(at time.Time, stored ...time.Duration) []crKVEntry {
	rows := make([]crKVEntry, len(stored))
	for i, d := range stored {
		rows[i] = crKVEntry{Rev: uint64(i + 1), T: at.Add(d), Op: "put", Kind: crKeyOther, Key: fmt.Sprintf("row%d", i+1)}
	}
	return rows
}

type crTestClock struct {
	mu sync.Mutex
	at time.Time
}

func (c *crTestClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.at
}

func (c *crTestClock) set(at time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.at = at
}

func TestCIRequestedAKVWriteIsCreditedOnlyWhenItCompletedByItsSealsDeadline(t *testing.T) {
	t.Parallel()
	const target = 3
	for _, row := range []struct {
		name      string
		completed time.Duration
		cut       uint64
	}{
		{"a target write completed exactly at the tick's bound is credited", 0, target},
		{"a target write completed 1 ns past the tick's bound is not", time.Nanosecond, target - 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			out, entered, release := crStalledWriter(t, filepath.Join(dir, crFileKV), "stalled")
			t.Cleanup(func() { _ = out.close() })
			at := time.Now().UTC()
			deadline := at.Add(crCatchUpBound)
			clock := &crTestClock{at: at.Add(time.Second)}
			out.now = clock.now
			rows := crKVRevisions(at, -3*time.Minute, -2*time.Minute, -time.Second)
			rows[target-1].Key = "stalled"
			kv := crKVFed(t, target, out, nil, rows)
			t.Cleanup(release)
			<-entered
			sealer, err := newCrSealer(dir, map[string]*crJSONL{crFileKV: out})
			if err != nil {
				t.Fatal(err)
			}
			now := at
			sealer.now = func() time.Time { return now }
			stamped, unhold := sealer.stamp()
			observed := kv.snapshot(stamped, deadline, false)
			clock.set(deadline.Add(row.completed))
			release()
			crWritten(t, kv, target)
			now = deadline.Add(2 * time.Second)
			_, err = crSealAt(sealer, crSealKindTick, stamped, []crBoundaryObserver{observed}, "")
			unhold()
			if err != nil {
				t.Fatal(err)
			}
			seals, _ := crReadSeals(dir)
			got, _ := crKVAt(crReadSealed(dir, &seals[0], nil, nil).observers)
			if covered := row.cut == target; got.cut() != row.cut || got.covers(at) != covered || (len(got.problems(at)) == 0) != covered {
				t.Errorf("observer %+v: cut %d, covers %t, problems %q; its target revision %d was written %s after the tick's bound and the capture ran past it, so the seal takes the last state reached by the bound: want cut %d, covered %t",
					got, got.cut(), got.covers(at), got.problems(at), target, row.completed, row.cut, covered)
			}
		})
	}
}

func TestCIRequestedSealNumbersFollowStampsAndPrefixesOnlyGrow(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	out, err := crCreateJSONL(filepath.Join(dir, crFileKV))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = out.close() })
	base := time.Now().UTC()
	clock := &crTestClock{at: base}
	out.now = clock.now
	rows := crKVRevisions(base, -time.Minute, 35*time.Second)
	out.writeMessage(crMessage{seq: rows[0].Rev, stored: rows[0].T}, rows[0])
	sealer, err := newCrSealer(dir, map[string]*crJSONL{crFileKV: out})
	if err != nil {
		t.Fatal(err)
	}
	result, finished := make(chan error, 1), make(chan struct{})
	var mu sync.Mutex
	calls := 0
	sealer.now = func() time.Time {
		mu.Lock()
		n := calls
		calls++
		mu.Unlock()
		if n == 0 {
			clock.set(base.Add(35 * time.Second))
			out.writeMessage(crMessage{seq: rows[1].Rev, stored: rows[1].T}, rows[1])
			go func() {
				_, err := sealer.boundary(crSealKindCold, nil, nil, "")
				result <- err
				close(finished)
			}()
			select {
			case <-finished:
			case <-time.After(300 * time.Millisecond):
			}
		}
		return base.Add(time.Duration(n) * 10 * time.Second)
	}
	if _, err := sealer.boundary(crSealKindTick, nil, nil, ""); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the O seal begun during the tick's stamp to be written", result); err != nil {
		t.Fatal(err)
	}
	seals, problems := crReadSeals(dir)
	if len(seals) != 2 || len(problems) != 0 {
		t.Fatalf("seals %+v (%q); want the tick's and the O seal", seals, problems)
	}
	if prev, next := seals[0], seals[1]; next.At.Before(prev.At) || next.source(crFileKV).Bytes < prev.source(crFileKV).Bytes {
		t.Errorf("%s holds kv.jsonl to %d bytes after %s held it to %d; a seal numbered later is never stamped earlier and never holds a shorter prefix",
			next.describe(), next.source(crFileKV).Bytes, prev.describe(), prev.source(crFileKV).Bytes)
	}
	upload := crPartialUpload(t, dir)
	for _, s := range seals {
		if problem := crReadSealedSource(filepath.Join(upload, crFileKV), s.source(crFileKV), func([]byte) (bool, error) { return true, nil }, nil); problem != "" {
			t.Errorf("in a partial upload cut to the newest seal's prefixes, %s's kv.jsonl %s", s.describe(), problem)
		}
	}
}

func TestCIRequestedAHeldKVMessageCountsOnlyOneRevisionPastTheCreditedPosition(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, time.December, 6, 14, 31, 0, 0, time.UTC)
	rows := crKVRevisions(at, -3*time.Minute, -2*time.Minute, -time.Minute)
	last := rows[2].T.Add(time.Nanosecond)
	for _, row := range []struct {
		name   string
		held   uint64
		stored time.Time
		tail   time.Time
	}{
		{"one revision past the captured prefix opens the tail at its stored time", 4, at.Add(-40 * time.Second), at.Add(-40 * time.Second)},
		{"a stale one, at or below the captured prefix, opens it after the last row", 2, rows[1].T, last},
		{"one further on, past revisions the prefix does not hold, opens it after the last row", 5, at.Add(-10 * time.Second), last},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ev := crKVSealed(t, at, rows, crBoundaryObserver{TargetSeq: 5, WrittenSeq: 3, HeldSeq: row.held, HeldStored: row.stored})
			if tail := ev.kvTail(at); !tail.Equal(row.tail) {
				t.Errorf("the KV tail opens at %s with revision %d held; want %s", crTimeText(tail), row.held, crTimeText(row.tail))
			}
		})
	}
}

func TestCIRequestedAKVPrefixAndWrittenPositionThatDisagreeAreJudgedTheSameByProblemsAndTheTail(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, time.December, 6, 14, 31, 0, 0, time.UTC)
	rows := crKVRevisions(at, -3*time.Minute, -2*time.Minute, -20*time.Second)
	for _, row := range []struct {
		name    string
		written uint64
		whole   bool
	}{
		{"a written position past a prefix that holds the target", 4, true},
		{"a written position short of that prefix, with the target held unwritten", 2, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ev := crKVSealed(t, at, rows, crBoundaryObserver{TargetSeq: 3, WrittenSeq: row.written, HeldSeq: 3, HeldStored: rows[2].T})
			kv, _ := crKVAt(ev.observers)
			problems, tail := kv.problems(at), ev.kvTail(at)
			if (len(problems) == 0) != row.whole || tail.After(at) != row.whole {
				t.Errorf("problems %q and a tail opening at %s; want both to judge the KV record whole through %s: %t", problems, crTimeText(tail), crTimeText(at), row.whole)
			}
		})
	}
}

func TestCIRequestedATickCreditsATargetWriteCompletedBetweenItsReadingAndItsCapture(t *testing.T) {
	t.Parallel()
	const target = 4
	dir := t.TempDir()
	out, entered, release := crStalledWriter(t, filepath.Join(dir, crFileKV), "stalled")
	t.Cleanup(func() { _ = out.close() })
	now := time.Now().UTC()
	rows := crKVRevisions(now, -3*time.Minute, -2*time.Minute, -time.Minute, -40*time.Second)
	rows[target-1].Key = "stalled"
	o := crKVFed(t, target, out, nil, rows)
	t.Cleanup(release)
	<-entered
	at := time.Now().UTC()
	kv := o.snapshot(at, at.Add(crCatchUpBound), false)
	if kv.WrittenSeq != target-1 || kv.HeldSeq != target {
		t.Fatalf("the tick's reading %+v; want revision %d held unwritten", kv, target)
	}
	release()
	crWritten(t, o, target)
	sealer, err := newCrSealer(dir, map[string]*crJSONL{crFileKV: out})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := crSealAt(sealer, crSealKindTick, at, []crBoundaryObserver{kv}, ""); err != nil {
		t.Fatal(err)
	}
	seals, _ := crReadSeals(dir)
	ev := crReadSealed(dir, &seals[0], nil, nil)
	got, _ := crKVAt(ev.observers)
	if got.cut() != target || !slices.ContainsFunc(ev.kv, func(e crKVEntry) bool { return e.Rev == target }) {
		t.Errorf("observer %+v cut at %d; its target revision %d was written before the seal captured kv.jsonl, inside the tick's bound, so the seal credits it", got, got.cut(), target)
	}
	if tail := ev.kvTail(at); !tail.After(at) {
		t.Errorf("the KV tail opens at %s; the tick's prefix holds its target, so its record is whole through the tick at %s", crTimeText(tail), crTimeText(at))
	}
}

func TestCIRequestedAFinalSealFindsAKVGapAmongTheRevisionsItCaptured(t *testing.T) {
	t.Parallel()
	const stood = crColdArrivalBase + 55
	e := crSmallEvidence("fixed")
	k := e.run.Cold.SignalAt
	kill := k.Add(15 * time.Minute)
	e.request(stood, k.Add(4*time.Minute))
	e.record(stood+1, k.Add(5*time.Minute))
	missed := e.next()
	e.record(stood+2, kill.Add(-time.Second))
	e.failed[crFileRecord] = kill.Add(-time.Second)
	e.endBefore(k.Add(5 * time.Minute))
	e.final = kill
	j := crJudged(t, e.sealed(t))
	gap := fmt.Sprintf("a KV observer gap of revisions %d to %d", missed, missed)
	if entry := crEntryOf(t, j.Cold, crKeyVerify, stood); entry.Final || entry.Stands || !crExcludedBy(entry, gap) {
		t.Errorf("cold entry %+v; revision %d is missing from the final seal's kv.jsonl inside its ten minutes, though its gap row was never written, so it is not judged", entry, missed)
	}
}

func TestCIRequestedATickCreditsAKVWriteCompletedInItsBoundAfterItsKVReading(t *testing.T) {
	t.Parallel()
	const target = 3
	dir := t.TempDir()
	out, entered, release := crStalledWriter(t, filepath.Join(dir, crFileKV), "stalled")
	t.Cleanup(func() { _ = out.close() })
	rows := crKVRevisions(time.Now().UTC(), -2*time.Minute, -time.Minute, -40*time.Second)
	rows[target-1].Key = "stalled"
	kv := crKVFed(t, target, out, nil, rows)
	t.Cleanup(release)
	<-entered
	_, uri := testnats.Start(t)
	hold := testnats.StartReplyHold(t, uri)
	js, ctx := crStreamsAt(t, hold.URL(), crTestNotes)
	notes := crStartNoteObserver(t, ctx, js, "notes.fixture.*.checks")
	t.Cleanup(notes.stop)
	crWritten(t, notes, crPublish(t, ctx, js, "notes.fixture.pr1.checks"))
	hold.Hold("$JS.API.STREAM.MSG.GET." + crTestNotes)
	sealer, err := newCrSealer(dir, map[string]*crJSONL{crFileKV: out})
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC().Add(time.Second - crCatchUpBound)
	deadline := at.Add(crCatchUpBound)
	observed := kv.snapshot(at, deadline, false)
	release()
	crWritten(t, kv, target)
	note := notes.snapshot(at, deadline, false)
	if !time.Now().After(deadline) {
		t.Fatalf("the notification target read ended inside the tick's bound %s; it was to use the bound up", crTimeText(deadline))
	}
	if _, err := crSealAt(sealer, crSealKindTick, at, []crBoundaryObserver{observed, note}, ""); err != nil {
		t.Fatal(err)
	}
	seals, _ := crReadSeals(dir)
	if src := seals[0].source(crFileKV); src.Reached.After(deadline) {
		t.Errorf("kv.jsonl entry %+v; the seal's capture, past the tick's bound %s, takes the last state reached by it", src, crTimeText(deadline))
	}
	got, _ := crKVAt(crReadSealed(dir, &seals[0], nil, nil).observers)
	if got.cut() != target || !got.covers(at) {
		t.Errorf("observer %+v: cut %d, covers %t; its target write completed inside the tick's bound, after its KV reading and before the capture, so the state the seal took holds it", got, got.cut(), got.covers(at))
	}
}

func TestCIRequestedAKVWrittenPositionShortOfItsPrefixIsWholeThroughItsOwnRow(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, time.December, 6, 14, 31, 0, 0, time.UTC)
	for _, row := range []struct {
		name    string
		stored  time.Duration
		covered bool
	}{
		{"its row stored after the seal's moment covers that moment", time.Second, true},
		{"its row stored before the seal's moment does not, though the prefix holds rows stored after it", -time.Minute, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rows := crKVRevisions(at, -3*time.Minute, row.stored, 10*time.Second, 20*time.Second)
			ev := crKVSealed(t, at, rows, crBoundaryObserver{TargetSeq: 5, WrittenSeq: 2})
			kv, _ := crKVAt(ev.observers)
			if tail, want := ev.kvTail(at), rows[1].T.Add(time.Nanosecond); kv.cut() != 2 || kv.covers(at) != row.covered || !tail.Equal(want) {
				t.Errorf("observer %+v: cut %d, covers %t, tail %s; its written position, revision 2, is short of the prefix, as a final seal's can be, so revision 2 is credited and its record is whole through that row: want cut 2, covered %t, tail %s",
					kv, kv.cut(), kv.covers(at), crTimeText(tail), row.covered, crTimeText(want))
			}
		})
	}
}

func TestCIRequestedAKVWrittenPositionAheadOfItsCapturedPrefixIsCreditedOnlyThePrefix(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, time.December, 6, 14, 31, 0, 0, time.UTC)
	rows := crKVRevisions(at, -time.Minute, time.Second)
	ev := crKVSealed(t, at, rows, crBoundaryObserver{TargetSeq: 3, WrittenSeq: 3, CaughtUp: true})
	kv, _ := crKVAt(ev.observers)
	if tail, want := ev.kvTail(at), rows[1].T.Add(time.Nanosecond); kv.cut() != 2 || !tail.Equal(want) {
		t.Errorf("observer %+v: cut %d, tail %s; its written position is revision 3, but the captured prefix holds only revision 2, so revision 2 is credited: want cut 2 and tail %s",
			kv, kv.cut(), crTimeText(tail), crTimeText(want))
	}
}

func TestCIRequestedAKVReadingWithNoPrefixIsWholeThroughItsLastWrittenRow(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, time.December, 6, 14, 31, 0, 0, time.UTC)
	for _, row := range []struct {
		name    string
		stored  time.Duration
		covered bool
	}{
		{"its last row stored after the reading's moment covers that moment", time.Second, true},
		{"its last row stored exactly at the reading's moment covers that moment", 0, true},
		{"its last row stored before the reading's moment does not", -time.Second, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			out, err := crCreateJSONL(filepath.Join(t.TempDir(), crFileKV))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = out.close() })
			rows := crKVRevisions(at, -time.Minute, row.stored)
			o := crKVFed(t, 3, out, nil, rows)
			crWritten(t, o, 2)
			got := o.snapshot(at, time.Now().Add(time.Second), false)
			if got.WrittenSeq != 2 || got.HeldSeq != 0 || !got.WrittenStored.Equal(rows[1].T) || got.covers(at) != row.covered || got.Missed == row.covered {
				t.Errorf("the KV reading %+v covers %s: %t; it has no prefix, its last written row is revision 2, stored at %s, and its target, revision 3, is not in flight: want %t",
					got, crTimeText(at), got.covers(at), crTimeText(rows[1].T), row.covered)
			}
		})
	}
}

func TestCIRequestedAKVPrefixThatDoesNotVerifyGivesItsWrittenRowNoStoredTime(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, time.December, 6, 14, 31, 0, 0, time.UTC)
	rows := crKVRevisions(at, -time.Minute, time.Second)
	dir := t.TempDir()
	path := filepath.Join(dir, crFileKV)
	crWriteRows(t, path, rows)
	if err := os.Mkdir(filepath.Join(dir, crSealDir), 0o700); err != nil {
		t.Fatal(err)
	}
	kv := crBoundaryObserver{Stream: crKVStream, Filter: crKVSubjectPrefix + ">", TargetSeq: 3, WrittenSeq: 2, WrittenStored: rows[1].T}
	if err := crWriteSeal(dir, crSeal{Number: 1, Kind: crSealKindWarm, At: at, Sources: []crSealedSource{newCrFileHash().seal(path, crFileKV, at)}, Observers: []crBoundaryObserver{kv}}); err != nil {
		t.Fatal(err)
	}
	crFlipByte(t, path, crInLastLine)
	seals, problems := crReadSeals(dir)
	if len(seals) != 1 || len(problems) != 0 {
		t.Fatalf("read back %d seals, problems %q; want the one written", len(seals), problems)
	}
	if got, _ := crKVAt(crReadSealed(dir, &seals[0], nil, nil).observers); got.covers(at) {
		t.Errorf("observer %+v covers %s; its kv.jsonl prefix does not verify, so the stored time its seal records for revision 2 is not credited", got, crTimeText(at))
	}
}

func TestCIRequestedAKVWriteCompletedInBoundDuringTheCapturesWaitIsCredited(t *testing.T) {
	t.Parallel()
	const target = 3
	dir := t.TempDir()
	out, entered, release := crStalledWriter(t, filepath.Join(dir, crFileKV), "stalled")
	t.Cleanup(func() { _ = out.close() })
	rows := crKVRevisions(time.Now().UTC(), -2*time.Minute, -time.Minute, -40*time.Second)
	rows[target-1].Key = "stalled"
	kv := crKVFed(t, target, out, nil, rows)
	t.Cleanup(release)
	<-entered
	at := time.Now().UTC()
	deadline := at.Add(crCatchUpBound)
	observed := kv.snapshot(at, deadline, false)
	sealer, err := newCrSealer(dir, map[string]*crJSONL{crFileKV: out})
	if err != nil {
		t.Fatal(err)
	}
	resumed := false
	waited := false
	sealer.now = func() time.Time {
		if !waited {
			waited = true
			return at
		}
		release()
		crWritten(t, kv, target)
		resumed = true
		return deadline.Add(time.Millisecond)
	}
	if _, err := crSealAt(sealer, crSealKindTick, at, []crBoundaryObserver{observed}, ""); err != nil {
		t.Fatal(err)
	}
	if !resumed {
		t.Fatal("the capture did not wait for the KV row in flight that was stamped before the tick")
	}
	seals, _ := crReadSeals(dir)
	if src := seals[0].source(crFileKV); src.Error != "" || src.Reached.After(deadline) {
		t.Errorf("kv.jsonl entry %+v; its stalled write ended inside the tick's bound %s while the capture waited, so the capture that read its clock past the bound takes the state that write reached, with no stall", src, crTimeText(deadline))
	}
	ev := crReadSealed(dir, &seals[0], nil, nil)
	got, _ := crKVAt(ev.observers)
	if got.cut() != target || !got.covers(at) {
		t.Errorf("observer %+v: cut %d, covers %t; its target write completed inside the tick's bound while the capture waited for it, so the state the seal took holds it", got, got.cut(), got.covers(at))
	}
	written := at.Add(-10*time.Minute - 35*time.Second)
	if why := crFaults(ev.kv, got.Gaps, ev.kvTail(at), nil, nil, at, nil).exclusions(crKeyVerify, crFixtureKey(1), written); len(why) != 0 {
		t.Errorf("a request written at %s, its ten minutes ending 35 s before the tick, is excluded %q; every revision stored by then was written inside the tick's bound", crTimeText(written), why)
	}
}

func TestCIRequestedAKVSealTakesItsHeldRevisionFromTheStateItCaptured(t *testing.T) {
	t.Parallel()
	const due, last, first, second = 1_000_076, 1_000_077, 1_000_078, 1_000_079
	e := crPreflightEvidence("fixed")
	w := e.run.WarmEnd
	e.kv = slices.DeleteFunc(e.kv, func(x crKVEntry) bool { return x.T.After(w) })
	e.rev = uint64(len(e.kv))
	if slices.ContainsFunc(e.kv, func(x crKVEntry) bool { return x.Rev > e.rev }) {
		t.Fatal("the revisions stored by W are not the stream's first ones, so the observer would see a gap")
	}
	e.request(due, w.Add(-10*time.Minute-35*time.Second))
	e.record(last, w.Add(-40*time.Second))
	e.record(first, w.Add(5*time.Second))
	e.record(second, w.Add(6*time.Second))
	dir := e.write(t)
	file, err := os.Create(filepath.Join(dir, crFileKV))
	if err != nil {
		t.Fatal(err)
	}
	enteredFirst, enteredSecond := make(chan struct{}, 1), make(chan struct{}, 1)
	holdFirst, holdSecond := make(chan struct{}), make(chan struct{})
	releaseFirst, releaseSecond := sync.OnceFunc(func() { close(holdFirst) }), sync.OnceFunc(func() { close(holdSecond) })
	out := newCrJSONL(file.Name(), file, crStallOn{w: crStallOn{w: file, row: []byte(crFixtureKey(second)), entered: enteredSecond, release: holdSecond},
		row: []byte(crFixtureKey(first)), entered: enteredFirst, release: holdFirst})
	t.Cleanup(func() { _ = out.close() })
	clock := &crTestClock{at: w.Add(10 * time.Second)}
	out.now = clock.now
	kv, _ := e.sorted()
	o := crKVFed(t, e.rev, out, nil, kv)
	t.Cleanup(releaseSecond)
	t.Cleanup(releaseFirst)
	<-enteredFirst
	e.appendRecord(func(r crRecordRow) { crAppendRows(t, filepath.Join(dir, crFileRecord), []crRecordRow{r}) }, e.recordRows(), w, w.Add(crCatchUpBound))
	sealer, err := newCrSealer(dir, map[string]*crJSONL{crFileKV: out})
	if err != nil {
		t.Fatal(err)
	}
	now := w
	sealer.now = func() time.Time { return now }
	at, unhold := sealer.stamp()
	observed := o.snapshot(at, time.Now().Add(500*time.Millisecond), true)
	clock.set(w.Add(crCatchUpBound + time.Second))
	releaseFirst()
	<-enteredSecond
	now = w.Add(crCatchUpBound + 2*time.Second)
	seal, err := crSealAt(sealer, crSealKindWarm, at, append([]crBoundaryObserver{observed}, e.catchUp(dir, e.warmObservers[1:], w)...), "")
	unhold()
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := crKVAt(seal.Observers); got.WrittenSeq != e.rev-2 || got.HeldSeq != e.rev-1 {
		t.Errorf("the W seal's KV observer %+v; want revision %d written and %d in flight, the state its capture took, whatever the writer did after W + 30 s", got, e.rev-2, e.rev-1)
	}
	if _, err := crSealWarm(dir, seal); err != nil {
		t.Fatal(err)
	}
	view, err := crJudgeRun(filepath.Join(dir, crWarmDir))
	if err != nil {
		t.Fatal(err)
	}
	if slices.ContainsFunc(view.Warm.Invalid, func(r string) bool { return strings.Contains(r, "observer "+crKVStream) }) {
		t.Errorf("frozen warm reasons %q; every revision stored by W was written by W + 30 s, and the next one was in flight then, so the KV observer covers W", view.Warm.Invalid)
	}
	if entry := crEntryOf(t, view.Warm, crKeyVerify, due); !entry.Stands || !entry.Final || len(entry.Excluded) != 0 {
		t.Errorf("frozen warm entry %+v; unanswered through its ten minutes, which end 35 s before W, inside a KV record whole through W, it stands", entry)
	}
}

func TestCIRequestedAHeartbeatThatEndsInsideTheBoundIsNoStallWhenTheCaptureEndsPastIt(t *testing.T) {
	t.Parallel()
	const open = 1_000_080
	e := crPreflightEvidence("fixed")
	w := e.run.WarmEnd
	e.request(open, w.Add(-3*time.Minute))
	dir := e.write(t)
	leases, entered, release := crStalledWriter(t, filepath.Join(dir, crFileLease), `"heartbeat":true`)
	t.Cleanup(func() { _ = leases.close() })
	t.Cleanup(release)
	clock := &crTestClock{at: w.Add(-time.Second)}
	leases.now = clock.now
	for _, sample := range e.leases {
		leases.write(func(time.Time) any { return sample })
	}
	heartbeat := e.leases[len(e.leases)-1]
	written := make(chan struct{})
	go func() {
		defer close(written)
		leases.write(func(at time.Time) any {
			heartbeat.T, heartbeat.Heartbeat = at, true
			return heartbeat
		})
	}()
	<-entered
	e.appendRecord(func(r crRecordRow) { crAppendRows(t, filepath.Join(dir, crFileRecord), []crRecordRow{r}) }, e.recordRows(), w, w.Add(crCatchUpBound))
	sealer, err := newCrSealer(dir, map[string]*crJSONL{crFileLease: leases})
	if err != nil {
		t.Fatal(err)
	}
	deadline := w.Add(crCatchUpBound)
	sealer.now = func() time.Time {
		clock.set(deadline.Add(-time.Second))
		release()
		testwait.Receive(t, "the heartbeat's write to end", written)
		return deadline.Add(time.Second)
	}
	seal, err := crSealAt(sealer, crSealKindWarm, w, e.catchUp(dir, e.warmObservers, w), "")
	if err != nil {
		t.Fatal(err)
	}
	if src := seal.source(crFileLease); src.Error != "" || src.Stalled || src.Lines != int64(len(e.leases)+1) {
		t.Errorf("lease.jsonl entry %+v; the heartbeat stamped 1 s before W ended 1 s before W + 30 s, so the capture that read its clock past W + 30 s holds it, with no stall", src)
	}
	if _, err := crSealWarm(dir, seal); err != nil {
		t.Fatal(err)
	}
	view, err := crJudgeRun(filepath.Join(dir, crWarmDir))
	if err != nil {
		t.Fatal(err)
	}
	if slices.ContainsFunc(view.Warm.Invalid, func(r string) bool { return strings.Contains(r, "source "+crFileLease) }) {
		t.Errorf("frozen warm reasons %q; lease.jsonl had no fault, so it makes nothing INVALID", view.Warm.Invalid)
	}
	crRequirePhase(t, view.Warm, "FAIL")
	if entry := crEntryOf(t, view.Warm, crKeyVerify, open); entry.Outcome != "open_at_end" || !entry.Final {
		t.Errorf("frozen warm entry %+v; open at W in a valid warm phase, its failure is final", entry)
	}
}

func crNotesFed(t *testing.T, target uint64, out *crJSONL, notes []crNotification) *crStreamObserver {
	t.Helper()
	_, uri := testnats.Start(t)
	js, ctx := crStreamsAt(t, uri)
	stream, err := js.CreateStream(ctx, jetstream.StreamConfig{Name: crTestNotes, Subjects: []string{"notes.>"}, FirstSeq: target, Storage: jetstream.FileStorage})
	if err != nil {
		t.Fatalf("stream: %v", err)
	}
	if last := crPublish(t, ctx, js, "notes.fixture.target.checks"); last != target {
		t.Fatalf("the stream's last sequence is %d, want %d", last, target)
	}
	o := newCrStreamObserver(crTestNotes, stream, false, out, nil, nil)
	o.conn, o.filter = js.Conn(), "notes.fixture.*.checks"
	t.Cleanup(func() {
		o.closeChannel()
		<-o.done
	})
	for _, n := range notes {
		o.send(crObserved{seq: n.Seq, stored: n.T, line: n})
	}
	return o
}

func TestCIRequestedANotificationWrittenInBoundAfterItsReadingIsCreditedFromTheStateItsSealCaptured(t *testing.T) {
	t.Parallel()
	const open = 1_000_081
	e := crPreflightEvidence("fixed")
	w := e.run.WarmEnd
	e.notes = slices.DeleteFunc(e.notes, func(n crNotification) bool { return n.T.After(w) })
	e.request(open, w.Add(-3*time.Minute))
	_, notes := e.sorted()
	if len(notes) == 0 {
		t.Fatal("the fixture holds no notification stored by W")
	}
	target := notes[len(notes)-1]
	dir := e.write(t)
	out, entered, release := crStalledWriter(t, filepath.Join(dir, crFileNotifications), target.DedupeKey)
	t.Cleanup(func() { _ = out.close() })
	clock := &crTestClock{at: w.Add(10 * time.Second)}
	out.now = clock.now
	o := crNotesFed(t, target.Seq, out, notes)
	t.Cleanup(release)
	<-entered
	e.appendRecord(func(r crRecordRow) { crAppendRows(t, filepath.Join(dir, crFileRecord), []crRecordRow{r}) }, e.recordRows(), w, w.Add(crCatchUpBound))
	sealer, err := newCrSealer(dir, map[string]*crJSONL{crFileNotifications: out})
	if err != nil {
		t.Fatal(err)
	}
	now := w
	sealer.now = func() time.Time { return now }
	at, unhold := sealer.stamp()
	observed := o.snapshot(at, time.Now().Add(300*time.Millisecond), true)
	o.mu.Lock()
	clock.set(w.Add(crCatchUpBound - time.Second))
	release()
	testwait.Until(t, fmt.Sprintf("the notification writer to complete sequence %d", target.Seq), func() (uint64, bool) {
		last := out.reached(time.Now().Add(time.Hour)).last.seq
		return last, last == target.Seq
	})
	now = w.Add(crCatchUpBound + time.Second)
	seal, err := crSealAt(sealer, crSealKindWarm, at, append(e.catchUp(dir, e.warmObservers[:1], w), observed), "")
	unhold()
	o.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if got := seal.Observers[1]; got.WrittenSeq != target.Seq || !got.covers(w) {
		t.Errorf("the W seal's notification observer %+v; its target, sequence %d, was written 1 s before W + 30 s, in the state the seal's capture took, whatever the observer's own bookkeeping had recorded", got, target.Seq)
	}
	if _, err := crSealWarm(dir, seal); err != nil {
		t.Fatal(err)
	}
	view, err := crJudgeRun(filepath.Join(dir, crWarmDir))
	if err != nil {
		t.Fatal(err)
	}
	if slices.ContainsFunc(view.Warm.Invalid, func(r string) bool { return strings.Contains(r, "observer "+crTestNotes) }) {
		t.Errorf("frozen warm reasons %q; the notification observer wrote its target inside the bound, so it covers W", view.Warm.Invalid)
	}
	crRequirePhase(t, view.Warm, "FAIL")
	if entry := crEntryOf(t, view.Warm, crKeyVerify, open); entry.Outcome != "open_at_end" || !entry.Final {
		t.Errorf("frozen warm entry %+v; open at W in a valid warm phase, its failure is final", entry)
	}
}

func TestCIRequestedTheLastWrittenNotificationCoversWOnlyWhenStoredStrictlyAfterIt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		stored  time.Duration
		covered bool
	}{
		{"stored after W and written before the target's write starts, it covers W", 5 * time.Second, true},
		{"stored exactly at W, it does not cover W, since a later filtered message can be stored at W too", 0, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const open, after, next = 1_000_082, 1_000_083, 1_000_084
			e := crPreflightEvidence("fixed")
			w := e.run.WarmEnd
			e.notes = slices.DeleteFunc(e.notes, func(n crNotification) bool { return n.T.After(w) })
			e.request(open, w.Add(-3*time.Minute))
			_, notes := e.sorted()
			if len(notes) == 0 {
				t.Fatal("the fixture holds no notification stored by W")
			}
			settled := func(n int, seq uint64, stored time.Time) crNotification {
				return crNotification{Seq: seq, T: stored, DedupeKey: fmt.Sprintf("github.checks.%s/%s.pr.%d.%s.g1", crOwner, crRepo, n, crHeadSHA(n))}
			}
			last := notes[len(notes)-1].Seq
			written, target := settled(after, last+1, w.Add(row.stored)), settled(next, last+2, w.Add(6*time.Second))
			dir := e.write(t)
			out, entered, release := crStalledWriter(t, filepath.Join(dir, crFileNotifications), written.DedupeKey)
			t.Cleanup(func() { _ = out.close() })
			clock := &crTestClock{at: w.Add(10 * time.Second)}
			out.now = clock.now
			o := crNotesFed(t, target.Seq, out, append(notes, written))
			t.Cleanup(release)
			testwait.Receive(t, fmt.Sprintf("the write of sequence %d to start", written.Seq), entered)
			e.appendRecord(func(r crRecordRow) { crAppendRows(t, filepath.Join(dir, crFileRecord), []crRecordRow{r}) }, e.recordRows(), w, w.Add(crCatchUpBound))
			sealer, err := newCrSealer(dir, map[string]*crJSONL{crFileNotifications: out})
			if err != nil {
				t.Fatal(err)
			}
			now := w
			sealer.now = func() time.Time { return now }
			at, unhold := sealer.stamp()
			observed := o.snapshot(at, time.Now().Add(300*time.Millisecond), true)
			if observed.HeldSeq != written.Seq || observed.Missed == row.covered {
				t.Fatalf("the catch-up's reading %+v; want sequence %d in flight, stored at %s, covering W: %t", observed, written.Seq, crTimeText(written.T), row.covered)
			}
			clock.set(w.Add(crCatchUpBound - time.Second))
			release()
			testwait.Until(t, fmt.Sprintf("the notification writer to complete sequence %d", written.Seq), func() (uint64, bool) {
				last := out.reached(w.Add(crCatchUpBound)).last.seq
				return last, last == written.Seq
			})
			now = w.Add(crCatchUpBound + time.Second)
			_, err = crSealAt(sealer, crSealKindWarm, at, append(e.catchUp(dir, e.warmObservers[:1], w), observed), "")
			unhold()
			if err != nil {
				t.Fatal(err)
			}
			seal, _ := crSealOf(t, dir, crSealKindWarm)
			if got := seal.Observers[1]; got.WrittenSeq != written.Seq || got.HeldSeq != 0 || !got.WrittenStored.Equal(written.T) || got.covers(w) != row.covered || got.Missed == row.covered {
				t.Errorf("the W seal's notification observer %+v, read back from its file, covers W: %t; its capture took sequence %d written, stored at %s, nothing in flight and its target, sequence %d, not started: want %t",
					got, got.covers(w), written.Seq, crTimeText(written.T), target.Seq, row.covered)
			}
			if _, err := crSealWarm(dir, seal); err != nil {
				t.Fatal(err)
			}
			view, err := crJudgeRun(filepath.Join(dir, crWarmDir))
			if err != nil {
				t.Fatal(err)
			}
			if missed := slices.ContainsFunc(view.Warm.Invalid, func(r string) bool { return strings.Contains(r, "observer "+crTestNotes) }); missed == row.covered {
				t.Errorf("frozen warm reasons %q; the notification observer's last written row, stored at %s, covers W: %t", view.Warm.Invalid, crTimeText(written.T), row.covered)
			}
			verdict := "INVALID"
			if row.covered {
				verdict = "FAIL"
			}
			crRequirePhase(t, view.Warm, verdict)
			if entry := crEntryOf(t, view.Warm, crKeyVerify, open); entry.Outcome != "open_at_end" || entry.Final != row.covered {
				t.Errorf("frozen warm entry %+v; open at W, its failure is final only in a warm phase whose observers cover W: %t", entry, row.covered)
			}
		})
	}
}

func crStallRecordSave(t *testing.T, dir string, at time.Time) (*crJSONL, func()) {
	t.Helper()
	path := filepath.Join(dir, crFileRecord)
	saved := crRowsIn[crRecordRow](t, path)
	rows, entered, release := crStalledWriter(t, path, "pending_save")
	clock := &crTestClock{at: at.Add(-time.Millisecond)}
	rows.now = clock.now
	for _, row := range saved {
		rows.write(func(time.Time) any { return row })
	}
	clock.set(at)
	done := make(chan struct{})
	go func() {
		defer close(done)
		rows.write(func(stamp time.Time) any {
			return crRecordRow{T: stamp, Record: &crRunRecord{Mode: "pending_save"}}
		})
	}()
	t.Cleanup(func() {
		release()
		testwait.Receive(t, "the stalled record save to finish", done)
		_ = rows.close()
	})
	testwait.Receive(t, "the record save to stall", entered)
	return rows, release
}

func TestCIRequestedActualKSurvivesALaterArrivalSuffixMismatch(t *testing.T) {
	t.Parallel()
	crActualKExitControl(t, false, false)
}

func TestCIRequestedActualKUsesAnyZeroOffsetColdCohort(t *testing.T) {
	t.Parallel()
	crActualKExitControl(t, true, false)
}

func TestCIRequestedActualKUsesAZeroOffsetArrivalCapturedAfterItsSealsStamp(t *testing.T) {
	t.Parallel()
	crActualKExitControl(t, false, true)
}

func crActualKExitControl(t *testing.T, second, catchup bool) {
	t.Helper()
	const head = 1_000_001
	e := crSmallEvidence("fixed")
	w := e.run.WarmEnd
	f, k := w.Add(time.Minute), w.Add(10*time.Minute)
	e.run.Retained, e.run.ColdPreparationStart = f, f
	e.run.WarmCensus.Retain.Started, e.run.WarmCensus.Retain.Ended = w.Add(30*time.Second), f
	e.run.Cold.Scheduled, e.run.Cold.SignalAt = k, k
	e.run.ColdTrafficEnd = k.Add(e.run.Timing.ColdTraffic)
	e.lateColdExit(t)
	e.coldArrivals = nil
	number, kind := crColdArrivalBase, crKindSettled
	if second {
		number, kind = crColdArrivalBase+1, crKindEmpty
	}
	e.sent(number, kind, k, &e.coldArrivals)
	e.rewrite(head, 2, w.Add(11*time.Second))
	e.record(crColdArrivalBase+90, k.Add(40*time.Second))
	e.endBefore(k.Add(-30 * time.Second))
	e.final, e.lostSave = k.Add(42*time.Second), true
	var earlier crSeal
	e.beforeFinal = func(t *testing.T, dir string) {
		sealer, err := newCrSealer(dir, nil)
		if err != nil {
			t.Fatal(err)
		}
		at := k.Add(time.Second)
		if catchup {
			at = k.Add(-time.Second)
		}
		earlier, err = crSealAt(sealer, crSealKindTick, at, e.tick(dir, at), "")
		if err != nil {
			t.Fatal(err)
		}
		if !second {
			crAppendLine(t, filepath.Join(dir, crFileColdArrivals), crJSONLine(crArrival{
				Number: crColdArrivalBase + 20, SHA: crHeadSHA(crColdArrivalBase + 20), Kind: string(crKindSettled),
				Scheduled: k.Add(5 * time.Second), Started: k.Add(5*time.Second + time.Millisecond), Finished: k.Add(5*time.Second + 30*time.Millisecond),
			}))
		}
		rows, _ := crStallRecordSave(t, dir, k.Add(12*time.Second+50*time.Millisecond))
		sealer, err = newCrSealer(dir, map[string]*crJSONL{crFileRecord: rows})
		if err != nil {
			t.Fatal(err)
		}
		if second {
			path := filepath.Join(dir, crFileColdArrivals)
			saved := crRowsIn[crArrival](t, path)
			arrivals, entered, release := crStalledWriter(t, path, crHeadSHA(crColdArrivalBase))
			arrivals.now = func() time.Time { return k.Add(2 * time.Second) }
			for _, row := range saved {
				arrivals.write(func(time.Time) any { return row })
			}
			done := make(chan struct{})
			go func() {
				defer close(done)
				arrivals.write(func(time.Time) any {
					return crArrival{Number: crColdArrivalBase, Kind: string(crKindSettled), SHA: crHeadSHA(crColdArrivalBase),
						Scheduled: k, Started: k.Add(time.Millisecond), Finished: k.Add(30 * time.Millisecond)}
				})
			}()
			t.Cleanup(func() {
				release()
				testwait.Receive(t, "the first zero-offset arrival to finish", done)
				_ = arrivals.close()
			})
			testwait.Receive(t, "the first zero-offset arrival to stall after the second cohort flushed", entered)
			sealer.writers[crFileColdArrivals] = arrivals
		}
		at = k.Add(41 * time.Second)
		sealer.now = func() time.Time { return at.Add(crCatchUpBound + time.Millisecond) }
		if _, err := crSealAt(sealer, crSealKindTick, at, e.tick(dir, at), ""); err != nil {
			t.Fatal(err)
		}
	}
	dir := e.sealed(t)
	if !second {
		crFlipAt(t, filepath.Join(dir, crFileColdArrivals), earlier.source(crFileColdArrivals).Bytes+2)
	}
	final, _ := crSealOf(t, dir, crSealKindFinal)
	ev := crReadSealed(dir, &final, nil, nil)
	if !ev.run.Cold.SignalAt.IsZero() || !final.source(crFileRecord).Stalled {
		t.Fatalf("the final record holds cold %+v and source %+v; want the pre-K record and a save stalled after the process rows", ev.run.Cold, final.source(crFileRecord))
	}
	if src := final.source(crFileColdArrivals); second && !src.Stalled {
		t.Fatalf("the final cold arrivals source %+v; want the stall of the only pending arrival, which was never written", src)
	}
	if !second && ev.holds(crOfFiles(crFileColdArrivals)) {
		t.Fatal("the later cold-arrival suffix still matches its seal")
	}
	if !crReadSealed(dir, &earlier, nil, nil).holds(crOfFiles(crFileColdArrivals)) {
		t.Fatal("the earlier cold-arrival prefix no longer matches its seal")
	}
	j := crJudged(t, dir)
	crRequireVerdict(t, j, "INVALID", "no O seal")
	if entry := crEntryOf(t, j.Cold, crKeyVerify, head); entry.Final || !crExcludedBy(entry, "the cold exit was confirmed 12s after its signal, past 10s") {
		t.Errorf("cold entry %+v; its deadline K+11s overlaps the missed exit bound [K+10s, K+12s], witnessed by the verified zero-offset arrival", entry)
	}
}

func crFailedAtomicWarmTick(t *testing.T, head, afterW int, margin, lastStored time.Duration) (string, time.Time, crSeal) {
	t.Helper()
	e := crSmallEvidence("fixed")
	implied := e.run.WarmEnd
	w := implied.Add(time.Millisecond)
	e.run.WarmEnd = w
	e.request(head, w.Add(-crAnswerBound-margin))
	if afterW != 0 {
		e.rewrite(afterW, 1, w.Add(time.Millisecond))
	}
	e.record(head+2, w.Add(lastStored))
	dir := e.write(t)
	crAppendRows(t, filepath.Join(dir, crFileRecord), e.recordRows())
	previous := w.Add(-time.Minute)
	snapshot := crRunAt(e.run, previous)
	crAppendRows(t, filepath.Join(dir, crFileRecord), []crRecordRow{{T: previous, Record: &snapshot}})
	sealer, err := newCrSealer(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := crSealAt(sealer, crSealKindTick, previous, e.tick(dir, previous), ""); err != nil {
		t.Fatal(err)
	}
	before := crRunAt(e.run, implied.Add(-2*time.Second))
	crAppendRows(t, filepath.Join(dir, crFileRecord), []crRecordRow{{T: implied.Add(-2 * time.Second), Record: &before}})
	rows, release := crStallRecordSave(t, dir, implied.Add(-time.Second))
	sealer, err = newCrSealer(dir, map[string]*crJSONL{crFileRecord: rows})
	if err != nil {
		t.Fatal(err)
	}
	seals := filepath.Join(dir, crSealDir)
	held := filepath.Join(dir, "held-seals")
	if err := os.Rename(seals, held); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/proc", seals); err != nil {
		t.Fatal(err)
	}
	calls := 0
	sealer.now = func() time.Time {
		calls++
		if calls == 1 {
			return w
		}
		return w.Add(crCatchUpBound + time.Millisecond)
	}
	marked := make(chan time.Time, 1)
	markDone := make(chan struct{})
	failed, err := sealer.boundary(crSealKindWarm, nil, func(at time.Time) {
		defer close(markDone)
		marked <- at
		rows.writeAt(at, func(time.Time) any {
			record := before
			record.WarmEnd = at
			return crRecordRow{T: at, Record: &record}
		})
	}, "")
	if err == nil {
		t.Fatal("the W seal was written through a read-only /proc directory")
	}
	if at := testwait.Receive(t, "the W marker to receive its stamp", marked); !at.Equal(w) {
		t.Fatalf("W marker at %s, want %s", at, w)
	}
	t.Cleanup(func() {
		release()
		testwait.Receive(t, "the W marker to finish after the record save", markDone)
	})
	if src := failed.source(crFileRecord); !src.Stalled || !src.Failed.Equal(implied.Add(-time.Second)) {
		t.Fatalf("failed W record source %+v; want the pre-W row's real stall", src)
	}
	if err := os.Remove(seals); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(held, seals); err != nil {
		t.Fatal(err)
	}
	tickAt := implied.Add(30*time.Second + 2*time.Millisecond)
	calls = 0
	sealer.now = func() time.Time {
		calls++
		if calls == 1 {
			return tickAt
		}
		return tickAt.Add(crCatchUpBound + time.Millisecond)
	}
	tick, err := crSealAt(sealer, crSealKindTick, tickAt, e.tick(dir, tickAt), "")
	if err != nil {
		t.Fatal(err)
	}
	return dir, w, tick
}

func TestCIRequestedAFailedAtomicWarmSealCannotGiveALaterTickItsFinalityMargin(t *testing.T) {
	t.Parallel()
	const head, afterW = 1_000_096, 1_000_097
	dir, w, tick := crFailedAtomicWarmTick(t, head, afterW, 20*time.Second, 29*time.Second)
	final, err := crSealFinal(dir, tick.At.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	var wire struct {
		Boundaries *struct {
			Warm time.Time `json:"warm"`
			Cold time.Time `json:"cold"`
		} `json:"boundaries"`
	}
	if err := json.Unmarshal(crMarshal(t, final), &wire); err != nil {
		t.Fatal(err)
	}
	if wire.Boundaries == nil || !wire.Boundaries.Warm.Equal(w) || !wire.Boundaries.Cold.IsZero() {
		t.Errorf("final boundary witness %+v; want attempted W at %s and O positively not attempted", wire.Boundaries, w)
	}
	j := crJudged(t, dir)
	crRequireVerdict(t, j, "INVALID", "no W seal")
	if !j.Warm.End.Equal(w) {
		t.Errorf("warm end %s, want actual W %s rather than the post-W tick", j.Warm.End, w)
	}
	if entry := crEntryOf(t, j.Warm, crKeyVerify, head); entry.Stands || entry.Final {
		t.Errorf("warm entry %+v; its deadline is only 20s before actual W, short of the unsealed phase's 30s finality margin", entry)
	}
	if slices.ContainsFunc(j.Warm.Entries, func(entry crCensusEntry) bool { return entry.Head == crFixtureKey(afterW) }) {
		t.Error("the warm census includes a request written after actual W")
	}
}

func TestCIRequestedAQueuedPostWTickKeepsItsStandingFailureWhenTheFinalSuffixIsDamaged(t *testing.T) {
	t.Parallel()
	const head, afterW = 1_000_102, 1_000_103
	dir, w, tick := crFailedAtomicWarmTick(t, head, afterW, 40*time.Second, 29*time.Second)
	tickOnly := crJudged(t, dir)
	crRequireVerdict(t, tickOnly, "FIXED_FAIL", "no W seal")
	want := crEntryOf(t, tickOnly.Warm, crKeyVerify, head)
	if !want.Stands || !want.Final || len(want.Excluded) != 0 || !tickOnly.Warm.End.Equal(w) {
		t.Fatalf("tick-only warm entry %+v at %s; want the queued tick cut at actual W %s to prove the failure", want, tickOnly.Warm.End, w)
	}
	listener := filepath.Join(dir, crLogFile("listener"))
	crAppendLine(t, listener, "time="+tick.At.Add(time.Millisecond).Format(time.RFC3339Nano)+" level=INFO msg=after-queued-tick")
	final, err := crSealFinal(dir, tick.At.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	crFlipAt(t, listener, tick.source(crLogFile("listener")).Bytes+2)
	if !crReadSealed(dir, &tick, nil, nil).holds(crOfKind(crKeyVerify)) || crReadSealed(dir, &final, nil, nil).holds(crOfKind(crKeyVerify)) {
		t.Fatal("the queued tick must still hold every verify source while the final seal's later listener suffix mismatches")
	}
	j := crJudged(t, dir)
	crRequireVerdict(t, j, "FIXED_FAIL", "no W seal", "the verify requests are judged from")
	if got := crEntryOf(t, j.Warm, crKeyVerify, head); !reflect.DeepEqual(got, want) {
		t.Errorf("warm entry after the damaged final suffix %+v; want the identical tick-only final failure %+v", got, want)
	}
	if !j.Warm.End.Equal(w) {
		t.Errorf("warm end %s, want actual W %s", j.Warm.End, w)
	}
	for _, phase := range []*crJudgment{tickOnly.Warm, j.Warm} {
		if slices.ContainsFunc(phase.Entries, func(entry crCensusEntry) bool { return entry.Head == crFixtureKey(afterW) }) {
			t.Error("the warm census includes a request written after actual W")
		}
	}
}

func TestCIRequestedAQueuedPostWTickKeepsItsCoverageWhenTheFinalHasNoTarget(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		damaged bool
	}{
		{name: "intact final suffix"},
		{name: "damaged final suffix", damaged: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const head = 1_000_104
			dir, w, tick := crFailedAtomicWarmTick(t, head, 0, 40*time.Second, -65*time.Second)
			seals, problems := crReadSeals(dir)
			if len(problems) != 0 || len(seals) != 2 {
				t.Fatalf("seals %+v, problems %q; want the prior tick and the queued tick after the failed W write", seals, problems)
			}
			if !seals[0].At.Equal(w.Add(-60*time.Second)) || !tick.At.After(w) {
				t.Fatalf("prior tick at %s and queued tick at %s; want W-60s and a stamp after W %s", seals[0].At, tick.At, w)
			}
			ev := crReadSealed(dir, &tick, seals, nil)
			kv, ok := crKVAt(ev.observers)
			if !ok || kv.TargetSeq == 0 || kv.TargetSeq != kv.WrittenSeq || kv.position().written != kv.TargetSeq ||
				!kv.position().wholeThrough.Equal(w.Add(-65*time.Second)) {
				t.Fatalf("queued tick KV %+v, position %+v; want target == written == R, with R stored at W-65s", kv, kv.position())
			}
			tickOnly := crJudged(t, dir)
			crRequireVerdict(t, tickOnly, "FIXED_FAIL", "no W seal")
			want := crEntryOf(t, tickOnly.Warm, crKeyVerify, head)
			if !want.Written.Add(crAnswerBound).Equal(w.Add(-40*time.Second)) || !want.Stands || !want.Final ||
				len(want.Excluded) != 0 || !tickOnly.Warm.End.Equal(w) {
				t.Fatalf("tick-only warm entry %+v at %s; want deadline W-40s and a standing final failure at actual W %s", want, tickOnly.Warm.End, w)
			}
			listener := filepath.Join(dir, crLogFile("listener"))
			crAppendLine(t, listener, "time="+tick.At.Add(time.Millisecond).Format(time.RFC3339Nano)+" level=INFO msg=after-queued-tick")
			final, err := crSealFinal(dir, tick.At.Add(time.Second))
			if err != nil {
				t.Fatal(err)
			}
			if a, b := final.source(crFileKV), tick.source(crFileKV); a.Bytes != b.Bytes || a.Lines != b.Lines || a.SHA256 != b.SHA256 || a.Error != "" {
				t.Fatalf("final KV prefix %+v differs from the queued tick's %+v", a, b)
			}
			finalKV, ok := crKVAt(final.Observers)
			if !ok || finalKV.TargetSeq != 0 || finalKV.Error != crNoTarget || finalKV.WrittenSeq != kv.WrittenSeq {
				t.Fatalf("final KV %+v; want the same written R with no live target", finalKV)
			}
			if row.damaged {
				crFlipAt(t, listener, tick.source(crLogFile("listener")).Bytes+2)
			}
			if !crReadSealed(dir, &tick, nil, nil).holds(crOfKind(crKeyVerify)) ||
				crReadSealed(dir, &final, nil, nil).holds(crOfKind(crKeyVerify)) == row.damaged {
				t.Fatalf("verify-source integrity does not match damaged final suffix %t", row.damaged)
			}
			j := crJudged(t, dir)
			crRequireVerdict(t, j, "FIXED_FAIL", "no W seal")
			if got := crEntryOf(t, j.Warm, crKeyVerify, head); !reflect.DeepEqual(got, want) {
				t.Errorf("warm entry after the final seal %+v; want the identical queued-tick failure %+v", got, want)
			}
			if !j.Warm.End.Equal(w) {
				t.Errorf("warm end %s, want actual W %s", j.Warm.End, w)
			}
		})
	}
}

func TestCIRequestedALegacyTickCannotExtendAnUnrecordedWarmBoundary(t *testing.T) {
	t.Parallel()
	const head = 1_000_098
	e := crSmallEvidence("fixed")
	implied := e.run.WarmEnd
	tick := implied.Add(4 * time.Millisecond)
	e.run.WarmEnd = implied.Add(7 * time.Millisecond)
	e.request(head, tick.Add(-crAnswerBound-crCatchUpBound-2*time.Millisecond))
	e.record(head+1, tick.Add(-time.Millisecond))
	e.ticks = append(e.ticks, tick)
	e.until, e.final, e.lostSave = tick, implied.Add(10*time.Second), true
	e.run.Ended = e.final
	dir := e.sealed(t)
	seals, problems := crReadSeals(dir)
	if len(problems) != 0 {
		t.Fatal(problems)
	}
	for _, seal := range seals {
		path := filepath.Join(dir, crSealDir, crSealName(seal.Number, seal.Kind))
		var legacy map[string]json.RawMessage
		if err := json.Unmarshal(crMarshal(t, seal), &legacy); err != nil {
			t.Fatal(err)
		}
		delete(legacy, "boundaries")
		if err := crWriteJSON(path, legacy); err != nil {
			t.Fatal(err)
		}
	}
	j := crJudged(t, dir)
	crRequireVerdict(t, j, "INVALID", "no W seal")
	if entry := crEntryOf(t, j.Warm, crKeyVerify, head); entry.Stands || entry.Final {
		t.Errorf("legacy warm entry %+v; no recorded or explicit boundary orders the tick before W, so its deadline 29.998s before implied U cannot acquire the tick's extra 4ms", entry)
	}
}

func TestCIRequestedANonzeroOffsetColdArrivalIsNotAWitnessForK(t *testing.T) {
	t.Parallel()
	const head = 1_000_001
	e := crSmallEvidence("fixed")
	w, k := e.run.WarmEnd, e.run.Cold.SignalAt
	e.lateColdExit(t)
	e.coldArrivals = nil
	e.sent(crColdArrivalBase+3, crKindSettled, k.Add(time.Second), &e.coldArrivals)
	e.rewrite(head, 2, k.Add(11*time.Second-crAnswerBound))
	e.record(crColdArrivalBase+91, k.Add(40*time.Second))
	e.endBefore(k.Add(-30 * time.Second))
	e.final, e.lostSave = k.Add(42*time.Second), true
	j := e.judge(t)
	if !j.Warm.End.Equal(w) {
		t.Errorf("warm phase ends at %s, want W %s", j.Warm.End, w)
	}
	if entry := crEntryOf(t, j.Cold, crKeyVerify, head); crExcludedBy(entry, "the cold exit was confirmed") {
		t.Errorf("cold entry %+v; the only arrival belongs to a later plan slot, so its schedule cannot supply actual K", entry)
	}
}

func TestCIRequestedEveryLoadgenSealCarriesItsBoundaryAttempts(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	sealer, err := newCrSealer(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	base := time.Now().UTC()
	var warm, cold time.Time
	check := func(seal crSeal) {
		t.Helper()
		var wire struct {
			Boundaries *struct {
				Warm time.Time `json:"warm"`
				Cold time.Time `json:"cold"`
			} `json:"boundaries"`
		}
		if err := json.Unmarshal(crMarshal(t, seal), &wire); err != nil {
			t.Fatal(err)
		}
		if wire.Boundaries == nil || !wire.Boundaries.Warm.Equal(warm) || !wire.Boundaries.Cold.Equal(cold) {
			t.Errorf("%s holds boundary attempts %+v; want warm %s cold %s", seal.describe(), wire.Boundaries, warm, cold)
		}
	}
	for i, kind := range []string{crSealKindTick, crSealKindWarm, crSealKindRetain, crSealKindCold, crSealKindExit} {
		at := base.Add(time.Duration(i) * time.Minute)
		sealer.now = func() time.Time { return at }
		switch kind {
		case crSealKindWarm:
			warm = at
		case crSealKindCold:
			cold = at
		}
		seal, err := sealer.boundary(kind, nil, nil, "")
		if err != nil {
			t.Fatal(err)
		}
		check(seal)
	}
	final, err := crSealFinal(dir, base.Add(5*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	check(final)
}

func TestCIRequestedTheWrapperDoesNotInventBoundaryStateForLegacySeals(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	sealer, err := newCrSealer(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, time.December, 6, 12, 0, 0, 0, time.UTC)
	seal, err := crSealAt(sealer, crSealKindTick, at, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	var legacy map[string]json.RawMessage
	if err := json.Unmarshal(crMarshal(t, seal), &legacy); err != nil {
		t.Fatal(err)
	}
	delete(legacy, "boundaries")
	if err := crWriteJSON(filepath.Join(dir, crSealDir, crSealName(seal.Number, seal.Kind)), legacy); err != nil {
		t.Fatal(err)
	}
	final, err := crSealFinal(dir, at.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	var wire map[string]json.RawMessage
	if err := json.Unmarshal(crMarshal(t, final), &wire); err != nil {
		t.Fatal(err)
	}
	if raw, exists := wire["boundaries"]; exists && !bytes.Equal(raw, []byte("null")) {
		t.Errorf("legacy-only final seal invents explicit boundary state %s", raw)
	}
}

func TestCIRequestedConflictingBoundaryWitnessesInvalidateWithoutWidening(t *testing.T) {
	t.Parallel()
	const earlier, late = 1_000_099, 1_000_100
	e := crSmallEvidence("fixed")
	implied := e.run.WarmEnd
	w := implied.Add(5 * time.Millisecond)
	e.run.WarmEnd = w
	e.request(earlier, implied.Add(-15*time.Minute))
	e.request(late, implied.Add(-crAnswerBound-crCatchUpBound+2*time.Millisecond))
	e.record(late+1, implied.Add(time.Second))
	e.ticks = append(e.ticks, implied.Add(4*time.Millisecond))
	e.until, e.final, e.lostSave = implied.Add(4*time.Millisecond), implied.Add(10*time.Second), true
	e.run.Ended = e.final
	e.beforeFinal = func(t *testing.T, dir string) {
		sealer, err := newCrSealer(dir, nil)
		if err != nil {
			t.Fatal(err)
		}
		blocked := filepath.Join(dir, crSealDir, crSealName(sealer.next, crSealKindWarm))
		if err := os.Mkdir(blocked, 0o700); err != nil {
			t.Fatal(err)
		}
		if _, err := crSealAt(sealer, crSealKindWarm, w, nil, ""); err == nil {
			t.Fatal("the conflict fixture unexpectedly wrote its blocked W seal")
		}
		if err := os.Remove(blocked); err != nil {
			t.Fatal(err)
		}
		at := implied.Add(6 * time.Millisecond)
		if _, err := crSealAt(sealer, crSealKindTick, at, e.tick(dir, at), ""); err != nil {
			t.Fatal(err)
		}
	}
	dir := e.sealed(t)
	seals, _ := crReadSeals(dir)
	tick := seals[slices.IndexFunc(seals, func(s crSeal) bool { return s.Kind == crSealKindTick })]
	tick.Boundaries = &crBoundaries{Warm: implied.Add(3 * time.Millisecond)}
	if err := crWriteJSON(filepath.Join(dir, crSealDir, crSealName(tick.Number, tick.Kind)), tick); err != nil {
		t.Fatal(err)
	}
	j := crJudged(t, dir)
	crRequireVerdict(t, j, "FIXED_FAIL", "conflicting boundary-attempt witnesses for W")
	if !j.Warm.End.Equal(implied) {
		t.Errorf("warm end %s; conflicting witnesses must stay at implied U %s rather than widen", j.Warm.End, implied)
	}
	if entry := crEntryOf(t, j.Warm, crKeyVerify, earlier); !entry.Stands || !entry.Final {
		t.Errorf("warm entry %+v; an earlier verified failure must stay final despite a boundary conflict", entry)
	}
	if entry := crEntryOf(t, j.Warm, crKeyVerify, late); entry.Stands || entry.Final {
		t.Errorf("warm entry %+v; conflicting boundary witnesses cannot extend U to give it 30s margin", entry)
	}
}

func TestCIRequestedLegacyAbsenceNeverQualifiesAPassOrNegativeControl(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"fixed", "baseline"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			e := crValidEvidence(mode)
			dir := e.sealed(t)
			seals, _ := crReadSeals(dir)
			for _, seal := range seals {
				var raw map[string]json.RawMessage
				if err := json.Unmarshal(crMarshal(t, seal), &raw); err != nil {
					t.Fatal(err)
				}
				delete(raw, "boundaries")
				if err := crWriteJSON(filepath.Join(dir, crSealDir, crSealName(seal.Number, seal.Kind)), raw); err != nil {
					t.Fatal(err)
				}
			}
			j := crJudged(t, dir)
			crRequireVerdict(t, j, "INVALID", "legacy absence is unknown")
		})
	}
}

func TestCIRequestedActualKDoesNotLeakIntoWarmExclusions(t *testing.T) {
	t.Parallel()
	const warmHead = 1_000_101
	e := crSmallEvidence("fixed")
	w := e.run.WarmEnd
	f, k := w.Add(time.Minute), w.Add(10*time.Minute)
	e.run.Retained, e.run.ColdPreparationStart = f, f
	e.run.WarmCensus.Retain.Started, e.run.WarmCensus.Retain.Ended = w.Add(30*time.Second), f
	e.run.Cold.Scheduled, e.run.Cold.SignalAt = k, k
	e.run.ColdTrafficEnd = k.Add(e.run.Timing.ColdTraffic)
	e.run.ObservationEnd = e.run.ColdTrafficEnd.Add(e.run.Timing.Drain)
	e.lateColdExit(t)
	e.request(warmHead, w.Add(-16*time.Minute))
	e.record(warmHead+1, w.Add(-time.Second))
	e.coldArrivals = nil
	e.sent(crColdArrivalBase, crKindSettled, k, &e.coldArrivals)
	e.record(crColdArrivalBase+92, e.run.ObservationEnd.Add(-time.Second))
	e.ticks = append(e.ticks, w.Add(-5*time.Minute), k.Add(15*time.Minute))
	e.lateRecord(warmHead+2, w.Add(-time.Minute), w.Add(-5*time.Minute))
	dir := e.sealed(t)
	if err := os.Remove(filepath.Join(dir, crWarmArchive)); err != nil {
		t.Fatal(err)
	}
	seals, _ := crReadSeals(dir)
	warmTick := seals[slices.IndexFunc(seals, func(s crSeal) bool { return s.At.Equal(w.Add(-5 * time.Minute)) })]
	crFlipAt(t, filepath.Join(dir, crFileKV), warmTick.source(crFileKV).Bytes+2)
	j := crJudged(t, dir)
	if entry := crEntryOf(t, j.Warm, crKeyVerify, warmHead); !entry.Stands || !entry.Final || len(entry.Excluded) != 0 {
		t.Errorf("warm entry %+v; post-W cold exit bounds must never enter warm exclusions", entry)
	}
}

func TestCIRequestedActualKIsSharedWithLaterExclusions(t *testing.T) {
	t.Parallel()
	const head = 1_000_001
	e := crSmallEvidence("fixed")
	w := e.run.WarmEnd
	f, k := w.Add(time.Minute), w.Add(10*time.Minute)
	e.run.Retained, e.run.ColdPreparationStart = f, f
	e.run.WarmCensus.Retain.Started, e.run.WarmCensus.Retain.Ended = w.Add(30*time.Second), f
	e.run.Cold.Scheduled, e.run.Cold.SignalAt = k, k
	e.lateColdExit(t)
	e.coldArrivals = nil
	e.sent(crColdArrivalBase, crKindSettled, k, &e.coldArrivals)
	e.rewrite(head, 2, w.Add(11*time.Second))
	e.record(crColdArrivalBase+93, k.Add(40*time.Second))
	e.ticks = append(e.ticks, k.Add(41*time.Second))
	e.endBefore(k.Add(-30 * time.Second))
	e.final, e.lostSave = k.Add(42*time.Second), true
	e.beforeFinal = func(t *testing.T, dir string) {
		rows, _ := crStallRecordSave(t, dir, k.Add(12*time.Second+50*time.Millisecond))
		sealer, err := newCrSealer(dir, map[string]*crJSONL{crFileRecord: rows})
		if err != nil {
			t.Fatal(err)
		}
		at := k.Add(41 * time.Second)
		sealer.now = func() time.Time { return at.Add(crCatchUpBound + time.Millisecond) }
		if _, err := crSealAt(sealer, crSealKindTick, at, e.tick(dir, at), ""); err != nil {
			t.Fatal(err)
		}
		crAppendLine(t, filepath.Join(dir, crLogFile("listener")), "time="+at.Add(time.Millisecond).Format(time.RFC3339Nano)+" level=INFO msg=after-prefix")
	}
	dir := e.sealed(t)
	crFlipByte(t, filepath.Join(dir, crLogFile("listener")), crInLastLine)
	j := crJudged(t, dir)
	crRequireVerdict(t, j, "INVALID", "the verify requests are judged from")
	if entry := crEntryOf(t, j.Cold, crKeyVerify, head); entry.Final || !crExcludedBy(entry, "the cold exit was confirmed 12s after its signal, past 10s") {
		t.Errorf("cold entry %+v; the common K witness must apply to missed-bound exclusions when a mismatching later source selects an earlier census", entry)
	}
}

func TestCIRequestedAColdArrivalWrittenOnlyAfterOCannotRecoverK(t *testing.T) {
	t.Parallel()
	e := crSmallEvidence("fixed")
	k := e.run.Cold.SignalAt
	o := e.run.ObservationEnd
	e.coldArrivals = nil
	e.endBefore(k.Add(-30 * time.Second))
	e.final, e.lostSave = o.Add(10*time.Second), true
	e.beforeFinal = func(t *testing.T, dir string) {
		crAppendLine(t, filepath.Join(dir, crFileColdArrivals), crJSONLine(crArrival{
			Number: crColdArrivalBase, Kind: string(crKindSettled), SHA: crHeadSHA(crColdArrivalBase),
			Scheduled: k, Started: o.Add(time.Second), Finished: o.Add(2 * time.Second),
		}))
	}
	dir := e.sealed(t)
	seals, _ := crReadSeals(dir)
	r := newCrSealReader(dir, seals)
	if got := r.actualK(seals, o); !got.IsZero() {
		t.Errorf("actual K %s; an arrival whose finished stamp is after O must not recover a phase-scoped K", got)
	}
}

func TestCIRequestedAFailedAtomicColdSealKeepsItsAttemptInLaterSeals(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	sealer, err := newCrSealer(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	base := time.Now().UTC()
	sealer.now = func() time.Time { return base }
	if _, err := sealer.boundary(crSealKindWarm, nil, nil, ""); err != nil {
		t.Fatal(err)
	}
	o := base.Add(time.Minute)
	blocked := filepath.Join(dir, crSealDir, crSealName(sealer.next, crSealKindCold))
	if err := os.Mkdir(blocked, 0o700); err != nil {
		t.Fatal(err)
	}
	sealer.now = func() time.Time { return o }
	marker := make(chan time.Time, 1)
	if _, err := sealer.boundary(crSealKindCold, nil, func(at time.Time) { marker <- at }, ""); err == nil {
		t.Fatal("the O seal was written through a directory at its target path")
	}
	if at := testwait.Receive(t, "the O marker to receive its stamp before the failed seal write", marker); !at.Equal(o) {
		t.Fatalf("O marker at %s, want %s", at, o)
	}
	if err := os.Remove(blocked); err != nil {
		t.Fatal(err)
	}
	sealer.now = func() time.Time { return o.Add(time.Second) }
	tick, err := sealer.boundary(crSealKindTick, nil, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	final, err := crSealFinal(dir, o.Add(2*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	for _, seal := range []crSeal{tick, final} {
		if seal.Boundaries == nil || !seal.Boundaries.Warm.Equal(base) || !seal.Boundaries.Cold.Equal(o) {
			t.Errorf("%s boundary attempts %+v; want W %s and failed O %s", seal.describe(), seal.Boundaries, base, o)
		}
	}
}

func TestCIRequestedAnUnknownOUsesOnlyPositivelyInPhaseFaultsToExcludeAStandingFailure(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		afterO   bool
		excluded bool
	}{
		{name: "a post-O 500 cannot erase the earlier failure", afterO: true},
		{name: "a 500 before the producer horizon still excludes", excluded: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const stood = crColdArrivalBase + 94
			e := crSmallEvidence("fixed")
			w, k, o := e.run.WarmEnd, e.run.Cold.SignalAt, e.run.ObservationEnd
			intact, horizon := k.Add(-time.Second), o.Add(-time.Second)
			e.sent(crColdArrivalBase, crKindSettled, k, &e.coldArrivals)
			e.request(stood, w.Add(15*time.Second))
			at := horizon.Add(-time.Second)
			if row.afterO {
				at = o.Add(5 * time.Second)
			}
			e.calls = append(e.calls, crGitHubRequest{T: at.Add(-time.Second), Done: at, Method: "GET", Route: crRouteCheckRuns, Status: 500, SHA: crHeadSHA(stood), Number: stood, Page: 1, PerPage: 100})
			e.ticks = append(e.ticks, intact, k.Add(15*time.Minute))
			e.endBefore(horizon)
			e.final, e.lostSave = o.Add(10*time.Second), true
			e.run.Ended = e.final
			dir := e.sealed(t)
			seals, problems := crReadSeals(dir)
			if len(problems) != 0 {
				t.Fatal(problems)
			}
			i := slices.IndexFunc(seals, func(s crSeal) bool { return s.Kind == crSealKindTick && s.At.Equal(intact) })
			if i < 0 {
				t.Fatalf("no pre-K tick at %s among %+v", intact, seals)
			}
			earlier := seals[i]
			producer, _ := crSealOf(t, dir, crSealKindTick)
			final, _ := crSealOf(t, dir, crSealKindFinal)
			if !producer.At.Equal(horizon) || producer.Boundaries == nil || !producer.Boundaries.Cold.IsZero() ||
				final.Boundaries == nil || !final.Boundaries.Cold.IsZero() {
				t.Fatalf("producer %+v and final %+v; want a producer before O and only its inherited zero in the final", producer, final)
			}
			crFlipAt(t, filepath.Join(dir, crFileRecord), earlier.source(crFileRecord).Bytes+2)
			if err := os.Remove(filepath.Join(dir, crFileColdArrivals)); err != nil {
				t.Fatal(err)
			}
			r := newCrSealReader(dir, seals)
			if got := r.actualK(seals, time.Time{}); !got.IsZero() {
				t.Fatalf("actual K %s; no signal record or cold-arrival source survives", got)
			}
			if !r.evidence(&earlier).holds(crOfKind(crKeyVerify)) || r.evidence(&final).holds(crOfKind(crKeyVerify)) {
				t.Fatal("only the earlier pre-K tick must retain a matching record for the verify census")
			}
			j := crJudged(t, dir)
			if row.excluded {
				crRequireVerdict(t, j, "INVALID", "no O seal", "missing cold signal")
			} else {
				crRequireVerdict(t, j, "FIXED_FAIL", "no O seal", "missing cold signal")
			}
			if !j.Cold.End.Equal(horizon) {
				t.Errorf("cold evidence horizon %s; want the latest producer's positive before-O stamp %s, not nominal O %s or wrapper final %s", j.Cold.End, horizon, o, final.At)
			}
			entry := crEntryOf(t, j.Cold, crKeyVerify, stood)
			if crExcludedBy(entry, "GitHub 500") != row.excluded || entry.Stands == row.excluded || entry.Final == row.excluded {
				t.Errorf("cold entry %+v; want harness-500 exclusion %t and independent final standing failure %t", entry, row.excluded, !row.excluded)
			}
			if !row.excluded && len(entry.Excluded) != 0 {
				t.Errorf("cold entry %+v; no positively in-phase fault excludes it", entry)
			}
		})
	}
}

func crLegacySeal8a64(t *testing.T, sealer *crSealer, kind string, at time.Time, observers []crBoundaryObserver, archive string) crSeal {
	t.Helper()
	seal := crSeal{Kind: kind, At: at, Archive: archive, Observers: observers}
	seal.Sources = sealer.sources(at, at.Add(sealer.bound), observers)
	seal, err := sealer.write(seal)
	if err != nil {
		t.Fatal(err)
	}
	return seal
}

func crLegacyWarm8a64(t *testing.T, dir string, warm crSeal, seals []crSeal) crWarmCensus {
	t.Helper()
	view := filepath.Join(dir, crWarmDir)
	if err := os.MkdirAll(filepath.Join(view, "logs"), 0o700); err != nil {
		t.Fatal(err)
	}
	ev := crReadSealed(dir, &warm, seals, nil)
	if !ev.holds(crOfKind(crKeyVerify)) || !ev.holds(crOfKind(crKeyRead)) || !ev.holds(crOfKind(crEntryGiveUp)) {
		t.Fatal("the legacy producer requires matching W sources")
	}
	ev.run = crWarmView(ev.run, warm.At)
	j, invalid := crJudgeWarmSeal(ev)
	j.Invalid = crSettle(j, invalid)
	crDecide(j, ev.run.Mode, len(j.Invalid) == 0)
	if len(j.Invalid) != 0 {
		t.Fatalf("the legacy W census must freeze valid evidence: %q", j.Invalid)
	}
	cut := crCutOf(warm.At, ev.observers)
	var manifest []crManifestFile
	for _, src := range crSources {
		if src.cold {
			continue
		}
		sealed := warm.source(src.file)
		raw, err := os.ReadFile(filepath.Join(dir, src.file))
		if err != nil {
			t.Fatal(err)
		}
		raw = raw[:sealed.Bytes]
		if int64(bytes.Count(raw, []byte("\n"))) != sealed.Lines || sha256Hex(raw) != sealed.SHA256 {
			t.Fatalf("the legacy producer's %s bytes no longer match W", src.file)
		}
		if err := os.WriteFile(filepath.Join(view, src.file), raw, 0o600); err != nil {
			t.Fatal(err)
		}
		m := crManifestFile{File: src.file, Cutoff: warm.At, Lines: int(sealed.Lines), Size: sealed.Bytes, SHA256: sealed.SHA256, Sealed: &sealed}
		switch src.file {
		case crFileKV:
			m.ObserverTarget = cut.KV
		case crFileNotifications:
			m.ObserverTarget = cut.Notes
		}
		manifest = append(manifest, m)
	}
	run, err := crWriteManifested(view, "run.json", warm.At, ev.run, true)
	if err != nil {
		t.Fatal(err)
	}
	phase, err := crSavePhase(view, j, warm.At)
	if err != nil {
		t.Fatal(err)
	}
	manifest = append(append(manifest, run), phase...)
	if err := crWriteJSON(filepath.Join(view, "manifest.json"), manifest); err != nil {
		t.Fatal(err)
	}
	archive, err := crPackWarm(view, warm.At)
	if err != nil {
		t.Fatal(err)
	}
	census := crWarmCensus{Dir: crWarmDir, Archive: crWarmArchive, SHA256: sha256Hex(archive)}
	if err := writeFileAtomic(filepath.Join(dir, crWarmArchive), archive, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := writeFileAtomic(filepath.Join(dir, crWarmDigest), []byte(census.SHA256+"  "+crWarmArchive+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return census
}

func TestCIRequestedAFrozenLegacyOpenAtEndFailureSurvivesALostLiveWMarker(t *testing.T) {
	t.Parallel()
	const head = 1_000_104
	e := crValidEvidence("fixed")
	implied := e.run.WarmEnd
	w, previous := implied.Add(7*time.Millisecond), implied.Add(-time.Minute)
	e.run.WarmEnd = w
	request := e.request(head, w.Add(-4*time.Minute))
	e.answer(head, request, w.Add(time.Minute))
	dir := e.write(t)
	writeRecord := func(row crRecordRow) { crAppendRows(t, filepath.Join(dir, crFileRecord), []crRecordRow{row}) }
	rows := e.appendRecord(writeRecord, e.recordRows(), previous, previous)
	sealer, err := newCrSealer(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	earlier := crLegacySeal8a64(t, sealer, crSealKindTick, previous, e.tick(dir, previous), "")
	rows = e.appendRecord(writeRecord, rows, w, w.Add(crCatchUpBound))
	warm := crLegacySeal8a64(t, sealer, crSealKindWarm, w, e.catchUp(dir, e.warmObservers, w), "")
	census := crLegacyWarm8a64(t, dir, warm, []crSeal{earlier, warm})
	census.Retain = e.run.WarmCensus.Retain
	e.run.WarmCensus = census
	retainAt := census.Retain.Started
	rows = e.appendRecord(writeRecord, rows, retainAt, retainAt)
	retain := crLegacySeal8a64(t, sealer, crSealKindRetain, retainAt, e.tick(dir, retainAt), census.SHA256)
	finalAt := w.Add(3 * time.Minute)
	e.appendRecord(writeRecord, rows, finalAt, finalAt)
	crLegacySeal8a64(t, sealer, crSealKindFinal, finalAt, e.tick(dir, finalAt), "")
	seals, problems := crReadSeals(dir)
	if len(problems) != 0 {
		t.Fatal(problems)
	}
	for _, seal := range seals {
		if seal.Boundaries != nil {
			t.Fatalf("the pinned legacy producer wrote boundary state in %s", seal.describe())
		}
	}
	frozen, _, problems := crFrozenWarm(dir, retain.Archive, &warm)
	if frozen == nil || len(problems) != 0 {
		t.Fatalf("the genuine legacy archive does not match its retained digest and W prefixes: %q", problems)
	}
	want := crEntryOf(t, frozen, crKeyVerify, head)
	if want.Outcome != "open_at_end" || !want.Final || want.Stands || want.PastBound || !want.AnsweredAt.IsZero() {
		t.Fatalf("frozen legacy entry %+v; want a valid final open-at-end failure that is too young to stand", want)
	}
	intact := crJudged(t, dir)
	crRequireVerdict(t, intact, "FIXED_FAIL", "legacy absence is unknown")
	if got := crEntryOf(t, intact.Warm, crKeyVerify, head); !reflect.DeepEqual(got, want) {
		t.Fatalf("intact legacy warm entry %+v, want frozen entry %+v", got, want)
	}
	if out := os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR"); out != "" {
		if err := os.CopyFS(filepath.Join(out, "legacy-warm", "intact"), os.DirFS(dir)); err != nil {
			t.Fatal(err)
		}
	}
	crFlipAt(t, filepath.Join(dir, crFileRecord), earlier.source(crFileRecord).Bytes+2)
	r := newCrSealReader(dir, seals)
	if !r.evidence(&earlier).holds(crOfFiles(crFileRecord)) || r.evidence(&warm).holds(crOfFiles(crFileRecord)) {
		t.Fatal("the earlier record prefix must stay intact while the live W marker's prefix mismatches")
	}
	if end, _ := r.phaseEnd(seals, false, e.run.MeasuredEnd, e.run.Timing.Drain); !end.Equal(implied) {
		t.Fatalf("live fallback W %s; the legacy record with its W marker lost must fall back to implied U %s", end, implied)
	}
	j := crJudged(t, dir)
	crRequireVerdict(t, j, "FIXED_FAIL", "legacy absence is unknown")
	if got := crEntryOf(t, j.Warm, crKeyVerify, head); !reflect.DeepEqual(got, want) {
		t.Errorf("warm entry after the live W marker was lost %+v; want the identical independent frozen failure %+v", got, want)
	}
	if !j.Warm.End.Equal(w) || j.OK {
		t.Errorf("warm end %s and arm OK %t; want frozen W %s and no pass despite the preserved failure", j.Warm.End, j.OK, w)
	}
	if out := os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR"); out != "" {
		if err := os.CopyFS(filepath.Join(out, "legacy-warm", "damaged-live"), os.DirFS(dir)); err != nil {
			t.Fatal(err)
		}
	}
}
