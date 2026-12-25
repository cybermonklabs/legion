package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	crSealedVerify = crColdArrivalBase + 31
	crSealedRead   = crColdArrivalBase + 32
	crSealedGiveUp = 1_000_060
)

func crStandingColdFailures() *crEvidence {
	e := crSmallEvidence("fixed")
	k, w := e.run.Cold.SignalAt, e.run.WarmEnd
	e.answer(crSealedVerify, e.request(crSealedVerify, k.Add(3*time.Minute)), k.Add(14*time.Minute))
	e.sent(crSealedRead, crKindWithheld, k.Add(time.Minute), &e.coldArrivals)
	e.kv = append(e.kv, crKVEntry{Rev: e.next(), T: k.Add(12 * time.Minute), Op: "put", Kind: crKeyRead, Key: "read." + crFixtureKey(crSealedRead)})
	e.giveUp(crSealedGiveUp, e.request(crSealedGiveUp, w.Add(-3*time.Minute)), w.Add(7*time.Minute))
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
			}, func(*testing.T, string) {}, "holds its rows only up to its writer's failure", func(kind string) bool { return kind == crKeyRead && ofKind(kind) }},
			{"a failed write before the seal, carried by the exit sealer's seal", func(e *crEvidence) {
				k := e.run.Cold.SignalAt
				e.failed[src.file] = k.Add(20 * time.Minute)
				e.ticks = append(e.ticks, e.failed[src.file])
				e.endBefore(k.Add(25 * time.Minute))
				e.final = k.Add(26 * time.Minute)
			}, func(*testing.T, string) {}, "holds its rows only up to its writer's failure", func(kind string) bool { return kind == crKeyRead }},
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
			before := crReadSealed(dir, &o, nil)
			path := filepath.Join(dir, src.file)
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			crAppendLine(t, path, string(raw[:bytes.IndexByte(raw, '\n')]))
			if after := crReadSealed(dir, &o, nil); !reflect.DeepEqual(after, before) {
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
		e.record(crColdArrivalBase+35, tick.Add(-time.Second))
		e.ticks = append(e.ticks, tick)
		e.answerLate(n, request, tick.Add(-21*time.Second), tick, crLogFile("listener"))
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
	go func() { sealed <- out.sealed(crFileArrivals, time.Now().Add(time.Minute)) }()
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
		"summary.json", "summary.txt", "requests.json", "listener-events.json", "dispatch-events.json", "reproduction.json", "cold-census.json"}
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
		if _, err := sealer.seal(kind, at, nil, ""); err != nil {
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
	if _, err := again.seal(crSealKindCold, at, nil, ""); err != nil {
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
		if end, _ := crJudgeCold(crReadSealed(dir, &o, nil)); slices.ContainsFunc(end.Entries, func(en crCensusEntry) bool { return en.Head == crFixtureKey(n) }) {
			t.Fatal("the O seal's own census still holds the request, so the moved warm_end does not reach it")
		}
		j := crJudged(t, dir)
		crRequireVerdict(t, j, "FIXED_FAIL", "cold phase FAIL: the verify requests are judged from "+tickSeal.describe())
		if entry := crEntryOf(t, j.Cold, crKeyVerify, n); !entry.Stands || !entry.Final {
			t.Errorf("cold entry %+v; it stood at the tick, whose record matches, so it stays final", entry)
		}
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

func TestCIRequestedAWarmFailureStandsWhenLoadgenIsKilledDuringWsCatchUp(t *testing.T) {
	t.Parallel()
	const head = 1_000_066
	e := crSmallEvidence("fixed")
	w := e.run.WarmEnd
	e.request(head, w.Add(-15*time.Minute))
	e.record(head+1, w.Add(-time.Second))
	e.ticks = append(e.ticks, w.Add(-20*time.Minute))
	e.until, e.final = w.Add(-time.Second), w.Add(10*time.Second)
	e.run.Completed, e.run.ObservationEnd, e.run.Ended = false, time.Time{}, e.final
	j := e.judge(t)
	crRequireVerdict(t, j, "FIXED_FAIL", "no W seal", "cut at W")
	if entry := crEntryOf(t, j.Warm, crKeyVerify, head); !entry.Stands || !entry.Final {
		t.Errorf("warm entry %+v; it came to stand after the last tick and 5 minutes before W, which the exit's seal cut at W shows, so it stays final", entry)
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
	dir := t.TempDir()
	at := time.Date(2026, time.December, 6, 12, 0, 0, 0, time.UTC)
	row := crJSONLine(crKVEntry{Rev: 1, T: at, Op: "put", Kind: crKeyVerify, Key: "verify.x"})
	if err := os.WriteFile(filepath.Join(dir, crFileKV), []byte(row+"\nnot a row\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	sealer, err := newCrSealer(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	s, err := sealer.seal(crSealKindTick, at, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	if crSealHolds(dir, &s, crFileKV) {
		t.Error("a seal whose kv.jsonl prefix holds a line that does not decode holds it whole")
	}
}

func TestCIRequestedTheExitSealerStartsFromTheEarlierSeals(t *testing.T) {
	t.Parallel()
	e := crSmallEvidence("fixed")
	e.endBefore(e.run.Cold.SignalAt.Add(5 * time.Minute))
	dir := e.sealed(t)
	path := filepath.Join(dir, crFileKV)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw[:bytes.IndexByte(raw, '\n')+1], 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := crSealFinal(dir, e.until.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if got := s.source(crFileKV); got.Error == "" || !got.Failed.Equal(s.At) {
		t.Errorf("the exit's seal holds kv.jsonl, shortened below an earlier seal's prefix, as %+v; want it failed at the seal's moment, not whole", got)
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

type crStalledFile struct {
	w       io.Writer
	entered chan<- struct{}
	release <-chan struct{}
}

func (f crStalledFile) Write(p []byte) (int, error) {
	f.entered <- struct{}{}
	<-f.release
	return f.w.Write(p)
}

func TestCIRequestedAStalledWriterCannotHoldASealPastItsBound(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), crFileArrivals)
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	entered, release := make(chan struct{}, 1), make(chan struct{})
	t.Cleanup(func() { close(release) })
	w := newCrJSONL(path, f, crStalledFile{w: f, entered: entered, release: release})
	go w.write(func(time.Time) any { return crArrival{} })
	<-entered
	sealed := make(chan crSealedSource, 1)
	go func() { sealed <- w.sealed(crFileArrivals, time.Now().Add(50*time.Millisecond)) }()
	select {
	case s := <-sealed:
		if s.Error == "" || s.Bytes != 0 {
			t.Errorf("the seal of a writer stalled in its flush holds %+v; want its rows up to its last whole write and the stall as its failure", s)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("a seal waited on a writer stalled in its flush past the seal's bound")
	}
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
