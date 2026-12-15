package cifold

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"reflect"
	"strconv"

	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
)

// The settlement a pull request's projection publishes, predicted from the model alone and never
// copied from what Go published: the frozen compatibility rule of a record's snapshot, the
// generation correspondence of a fresh rig, and the whole summary and envelope that settle it.

// goGeneration is the generation Go gives a pull request's record whose model generation is g: the
// model's first projection moves 0 to 1 where Go makes the record at 0, and every later change of
// either moves both by one (README, "Legacy writes and generations").
func goGeneration(g int64) uint64 { return uint64(g - 1) }

// frozenSnapshot is the snapshot (State.Hash) of the record projection o is: the byte stream the
// build before writes, one check entry of the name's run (testdata/main-build's records and
// TestTheSnapshotOfARecordTheBuildBeforeCanHoldIsItsSnapshot), then the entry of the concluded run
// the projection stores, where it stores one, followed, on a record this build derived, by one
// entry for the other App's newest run (State.snapshot's other entries). The model's records hold
// no suite and no commit status, so neither adds an entry.
func frozenSnapshot(o modelProjection) string {
	h := sha256.New()
	h.Write([]byte("check\x00" + checkName + "\x00" + strconv.FormatInt(o.ID, 10) + "\x00" + statusWords[o.Status] + "\x00" + o.Conclusion + "\x01"))
	if o.Concluded.ID > 0 {
		h.Write([]byte("concluded\x00" + checkName + "\x00" + strconv.FormatInt(o.Concluded.ID, 10) + "\x00" + o.Concluded.Conclusion + "\x01"))
	}
	if !o.Legacy && o.Other.ID > 0 {
		h.Write([]byte("other\x00" + checkName + "\x00" + strconv.FormatInt(o.Other.ID, 10) + "\x00" + statusWords[o.Other.Status] + "\x00" + o.Other.Conclusion + "\x01"))
	}
	return hex.EncodeToString(h.Sum(nil))
}

// dedupeKey is the identity of pull request p's settlement at Go generation g (settlementEnvelope).
func dedupeKey(p int64, g uint64) string {
	return fmt.Sprintf("github.checks.%s/%s.pr.%d.%s.g%d", replayHead.Owner, replayHead.Repo, p, replayHead.SHA, g)
}

// expectedSummary is the settlement of pull request p whose projection is o, published as e at the
// model's generation, superseding an earlier settlement of the record where superseded: the name's
// run of highest id with its own conclusion, the name in failed where its entry or the other App's
// newest run failed and in passed otherwise, linked to the run that put it there.
func expectedSummary(p int64, o modelProjection, e modelPublished, superseded bool) cistore.Summary {
	empty := cistore.StatusGroup{Count: 0, Checks: []string{}}
	one := cistore.StatusGroup{Count: 1, Checks: []string{checkName}}
	sum := cistore.Summary{
		Kind:          "checks",
		Repo:          replayHead.Owner + "/" + replayHead.Repo,
		Number:        strconv.FormatInt(p, 10),
		SHA:           replayHead.SHA,
		CheckRuns:     []cistore.CheckRunRef{{Name: checkName, ID: uint64(o.ID), Conclusion: o.Conclusion}},
		Generation:    goGeneration(e.Generation),
		Snapshot:      frozenSnapshot(o),
		Failed:        empty,
		Running:       empty,
		Passed:        empty,
		Queued:        empty,
		Cancelled:     empty,
		Skipped:       empty,
		FailingChecks: []cistore.FailingCheck{},
	}
	if e.Entry.Conclusion == conclusionFailure {
		sum.Failed = one
		link := runURL(o.ID)
		if o.Conclusion != conclusionFailure {
			link = runURL(o.Other.ID)
		}
		sum.FailingChecks = []cistore.FailingCheck{{Name: checkName, URL: link}}
	} else {
		sum.Passed = one
	}
	if superseded {
		sum.SupersededSettlement = "true"
	}
	return sum
}

// payloadSummary is the one line of a settlement of sum (settledPayloadSummary).
func payloadSummary(sum cistore.Summary) string {
	line := fmt.Sprintf("checks settled on %s#%s @ %s: %d passed, %d failed, %d cancelled, %d skipped",
		sum.Repo, sum.Number, sum.SHA[:7], sum.Passed.Count, sum.Failed.Count, sum.Cancelled.Count, sum.Skipped.Count)
	if sum.Failed.Count > 0 {
		line += "; failing: " + checkName
	}
	if sum.SupersededSettlement == "true" {
		line += " (re-settled)"
	}
	return contracts.OneLineSummary(line)
}

// settlementAgrees reports where got, a settlement envelope this build published, is not the one
// that settles pull request p's projection o as e: its topic, its dedupe identity, its one line, its
// payload byte for byte, an identity of its own for each id field and nothing else set.
func settlementAgrees(got publishedSettlement, p int64, o modelProjection, e modelPublished, superseded bool) error {
	env := got.envelope
	sum := expectedSummary(p, o, e, superseded)
	payload, err := json.Marshal(sum)
	if err != nil {
		return err
	}
	if env.EventID == "" || env.SourceEventID == "" || env.TraceID == "" || env.IssuedAt <= 0 {
		return fmt.Errorf("the envelope %+v lacks an identity or an issue time", env)
	}
	want := contracts.Envelope{
		EventID:        env.EventID,
		Source:         "github",
		SourceEventID:  env.SourceEventID,
		Topic:          contracts.GithubSubject(replayHead.Owner, replayHead.Repo, "pr."+strconv.FormatInt(p, 10)+".checks"),
		DedupeKey:      dedupeKey(p, sum.Generation),
		IssuedAt:       env.IssuedAt,
		PayloadSummary: payloadSummary(sum),
		Payload:        string(payload),
		TraceID:        env.TraceID,
	}
	if !reflect.DeepEqual(env, want) {
		return fmt.Errorf("pull request %d's settlement envelope is %+v, want %+v", p, env, want)
	}
	return nil
}
