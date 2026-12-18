package cireconcile

import (
	"context"
	"errors"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
)

// stampedLine is the INFO line a pass writes for each head it stamps from what its read of GitHub
// answered (takeUpHead, stampAnswered), as an operator reads it.
const stampedLine = "ci reconcile stamped a head from its read"

// listsPulls is item, a check run or a check suite object, listing the pull requests of these
// numbers as GitHub's listings list them: each as GitHub's minimal pull request, its number and its
// base repository's name and API URL, the repository base names as owner/name. It answers item.
func listsPulls(item object, base string, numbers ...int64) object {
	_, name, _ := strings.Cut(base, "/")
	pulls := make([]any, 0, len(numbers))
	for _, number := range numbers {
		pulls = append(pulls, object{
			"number": number,
			"base":   object{"repo": object{"name": name, "url": "https://api.github.com/repos/" + base}},
		})
	}
	item["pull_requests"] = pulls
	return item
}

// wantStampLines fails the test unless the passes logged exactly one stamp line (stampedLine) for
// each pull request of the harness's repository that want names, with the answer want gives it,
// and none for any other pull request. Each line is at INFO and names the head's repository, its
// commit as its row holds it, and the deadline its row now holds, in RFC 3339 or `infinity`.
func wantStampLines(t *testing.T, h *harness, want map[int64]string) {
	t.Helper()
	lines := h.lines(stampedLine)
	got := map[int64]string{}
	for _, line := range lines {
		pr, _ := line["pr"].(float64)
		number := int64(pr)
		answer, _ := line["answer"].(string)
		got[number] = answer
		var sha string
		if err := h.pool.QueryRow(h.ctx, `select head_sha from pull_request_heads where repo = $1 and number = $2`,
			gitHubRepository, number).Scan(&sha); err != nil {
			t.Errorf("read the head of #%d the stamp line %v names: %v", number, line, err)
			continue
		}
		row := h.ciRow(gitHubRepository, number)
		expires := row.expires.Time.UTC().Format(time.RFC3339)
		if row.expires.InfinityModifier == pgtype.Infinity {
			expires = "infinity"
		}
		if line["level"] != "INFO" || line["repository"] != gitHubRepository || line["sha"] != sha || line["expires"] != expires {
			t.Errorf("the stamp line %v, want it at INFO naming repository %s, sha %s and expires %s", line, gitHubRepository, sha, expires)
		}
	}
	if len(lines) != len(want) || !maps.Equal(got, want) {
		t.Errorf("the stamp lines are %v, want exactly one for each pull request of %v, with that answer", lines, want)
	}
}

// answerWriter is the writer the pass binds (Reconciler.Open) with the faults and the pauses the
// tests of a stamp from a read's answer need around the real one: the bucket's MaxAge answered as
// maxAge says (the bucket's own where nil), a hook that runs once before the next HasRecord, a
// HasRecord that fails, a pause after each HasRecord answers, a failure of the first ReadHead
// after a RecordRuns, the read of the record after the read's writes (takeUpHead), and a hook
// that runs once after the first CarriesHead that follows a RecordRuns, the look after the read's
// writes, before that read of the record. With lagging, ReadHead answers as a copy of the bucket
// one write behind its leader would: after the first RecordRuns, the record as the first ReadHead
// before it found it (takeUpHead's read before its writes). created keeps the put time each
// HasRecord answered, by pull request number, and clears counts the verify-stop clears asked. The
// pass runs on the test's own goroutine, so nothing here is shared.
type answerWriter struct {
	Writer
	maxAge             func() (time.Duration, error)
	beforeHasRecord    func()
	hasRecordErr       error
	pause              time.Duration
	created            map[string]time.Time
	failReadAfterWrite bool
	failNextRead       bool
	afterLook          func()
	lookArmed          bool
	clears             int
	lagging            bool
	beforeWrites       *cistore.HeadRecord
	written            bool
}

// bindAnswerWriter makes the pass bind an answerWriter around the writer it binds.
func (h *harness) bindAnswerWriter() *answerWriter {
	h.t.Helper()
	interposed := &answerWriter{created: map[string]time.Time{}}
	bind := h.reconciler.Open
	h.reconciler.Open = func() (Writer, error) {
		bound, err := bind()
		if err != nil {
			return nil, err
		}
		interposed.Writer = bound
		return interposed, nil
	}
	return interposed
}

func (w *answerWriter) MaxAge() (time.Duration, error) {
	if w.maxAge != nil {
		return w.maxAge()
	}
	return w.Writer.MaxAge()
}

func (w *answerWriter) HasRecord(ctx context.Context, owner, repo, number, sha string) (bool, time.Time, error) {
	if hook := w.beforeHasRecord; hook != nil {
		w.beforeHasRecord = nil
		hook()
	}
	if w.hasRecordErr != nil {
		return false, time.Time{}, w.hasRecordErr
	}
	exists, created, err := w.Writer.HasRecord(ctx, owner, repo, number, sha)
	if exists {
		w.created[number] = created
	}
	time.Sleep(w.pause)
	return exists, created, err
}

func (w *answerWriter) RecordRuns(ctx context.Context, observations []contracts.CIObservation) (bool, error) {
	changed, err := w.Writer.RecordRuns(ctx, observations)
	if w.failReadAfterWrite {
		w.failReadAfterWrite, w.failNextRead = false, true
	}
	if w.afterLook != nil {
		w.lookArmed = true
	}
	w.written = true
	return changed, err
}

func (w *answerWriter) CarriesHead(owner, repo, number, sha string) (cistore.Carriage, error) {
	carriage, err := w.Writer.CarriesHead(owner, repo, number, sha)
	if hook := w.afterLook; hook != nil && w.lookArmed {
		w.afterLook, w.lookArmed = nil, false
		hook()
	}
	return carriage, err
}

func (w *answerWriter) ClearVerifyStop(ctx context.Context, head contracts.CIHead, stop cistore.VerifyStop, stream int64) (bool, error) {
	w.clears++
	return w.Writer.ClearVerifyStop(ctx, head, stop, stream)
}

func (w *answerWriter) ReadHead(owner, repo, number, sha string) (cistore.HeadRecord, error) {
	if w.failNextRead {
		w.failNextRead = false
		return cistore.HeadRecord{}, errors.New("the test fails the read of the record after the writes")
	}
	if w.lagging && w.written && w.beforeWrites != nil {
		return *w.beforeWrites, nil
	}
	record, err := w.Writer.ReadHead(owner, repo, number, sha)
	if w.lagging && !w.written && err == nil {
		w.beforeWrites = &record
	}
	return record, err
}

// ReadHeadFromLeader is the record read that decides a stamp from the answer (takeUpHead), so the
// fault armed after a RecordRuns fails it as it fails ReadHead; a lagging copy does not reach it.
func (w *answerWriter) ReadHeadFromLeader(owner, repo, number, sha string) (cistore.HeadRecord, error) {
	if w.failNextRead {
		w.failNextRead = false
		return cistore.HeadRecord{}, errors.New("the test fails the read of the record after the writes")
	}
	return w.Writer.ReadHeadFromLeader(owner, repo, number, sha)
}

// markAnotherHead has the listener's webhook route write a marked record of a head no row holds
// (head 990), so a pass runs beside a listener that marks records (readMarks, besideMarks) while
// the test's own head keeps a record no webhook marked. No pass takes the marking head up.
func (h *harness) markAnotherHead() {
	h.t.Helper()
	marking := head(990)
	run := atHead(gitHubRepository, marking.sha, checkRun(990, "ci-ok", "completed", "success", otherApp, "2026-11-22T00:05:00Z"))
	h.post("check_run", webhookFor("check_run", run, marking.number), "marking-another-head")
}
