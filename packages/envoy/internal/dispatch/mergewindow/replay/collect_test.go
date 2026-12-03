package replay

import (
	"bytes"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// stripAnswers returns a deep-enough copy of rec with its recorded conflict and forward-merge
// answers removed so Collect must discover every question from scratch.
func stripAnswers(t *testing.T, rec *Record) *Record {
	t.Helper()
	var buf bytes.Buffer
	if err := EncodeRecord(&buf, rec); err != nil {
		t.Fatalf("encode record: %v", err)
	}
	copyRec, err := DecodeRecord(&buf)
	if err != nil {
		t.Fatalf("decode record: %v", err)
	}
	copyRec.Commits = nil
	copyRec.Paths = nil
	copyRec.Answers = nil
	copyRec.AnswerSets = nil
	copyRec.ForwardMerges = nil
	if err := copyRec.Validate(); err != nil {
		t.Fatalf("stripped record is invalid: %v", err)
	}
	return copyRec
}

// TestCollectThenAnswerAnswersEveryQuestion verifies the whole collect, answer and fold pipeline
// on the shared fixture record with its answers stripped: Collect lists the needed questions
// across bases, Needed and Answers round-trip through JSON (.gz), Answer answers them over a clone
// of the fixture origin (sharded by base, without modifying the clone's config and without
// logging commits, paths, or questions), Fold folds them into delta form, a second Collect needs
// nothing, the final Run counts no unanswered question and posts the exact same check runs as the
// fixture record with its own answers, and Fold refuses a second different answer and another
// method.
func TestCollectThenAnswerAnswersEveryQuestion(t *testing.T) {
	requireDatabaseInCI(t)

	orig, cloneDir := buildFixtureWithClone(t)
	configPath := filepath.Join(cloneDir, ".git", "config")
	configBefore, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatalf("read clone git config before Answer: %v", err)
	}

	stripped := stripAnswers(t, orig)

	// 1. Collect on the stripped record.
	needed, collectRes, err := Collect(t.Context(), storetest.Open(t), stripped, Options{})
	if err != nil {
		t.Fatalf("first Collect: %v", err)
	}
	if needed.Empty() {
		t.Fatalf("first Collect returned empty Needed; expected questions across the fixture bases")
	}
	if collectRes.Unanswered == 0 {
		t.Fatalf("first Collect counted 0 unanswered worker questions")
	}
	if len(needed.Bases) < 2 {
		t.Fatalf("first Collect found %d bases, want at least 2", len(needed.Bases))
	}

	// Verify Needed JSON (.gz) round-trip.
	tmp := t.TempDir()
	neededPath := filepath.Join(tmp, "needed.json.gz")
	if err := WriteNeeded(neededPath, needed); err != nil {
		t.Fatalf("WriteNeeded: %v", err)
	}
	neededBack, err := ReadNeeded(neededPath)
	if err != nil {
		t.Fatalf("ReadNeeded: %v", err)
	}
	if neededBack.Repo != needed.Repo || len(neededBack.Bases) != len(needed.Bases) {
		t.Fatalf("ReadNeeded mismatch: got %d bases, want %d", len(neededBack.Bases), len(needed.Bases))
	}

	// 2. Answer over the fixture origin's clone, sharded across 2 shards, capturing logs.
	var logBuf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))

	shard0, err := ParseShard("0/2")
	if err != nil {
		t.Fatalf("ParseShard(0/2): %v", err)
	}
	shard1, err := ParseShard("1/2")
	if err != nil {
		t.Fatalf("ParseShard(1/2): %v", err)
	}

	commit0 := strings.Repeat("1", 40)
	commit1 := strings.Repeat("2", 40)
	commit2 := strings.Repeat("3", 40)
	ans0, err := AnswerNeeded(t.Context(), neededBack, AnswerOptions{Commit: commit0, GitDir: cloneDir, Parallel: 2, Requests: 2, Shard: shard0, Log: logger})
	if err != nil {
		t.Fatalf("AnswerNeeded shard 0/2: %v", err)
	}
	ans1, err := AnswerNeeded(t.Context(), neededBack, AnswerOptions{Commit: commit1, GitDir: cloneDir, Parallel: 2, Requests: 2, Shard: shard1, Log: logger})
	if err != nil {
		t.Fatalf("AnswerNeeded shard 1/2: %v", err)
	}
	if ans0.Commit != commit0 || ans0.Shard != "0/2" {
		t.Fatalf("ans0 Commit=%q Shard=%q, want %q and 0/2", ans0.Commit, ans0.Shard, commit0)
	}
	if ans1.Commit != commit1 || ans1.Shard != "1/2" {
		t.Fatalf("ans1 Commit=%q Shard=%q, want %q and 1/2", ans1.Commit, ans1.Shard, commit1)
	}
	if len(ans0.Bases)+len(ans1.Bases) != len(neededBack.Bases) {
		t.Fatalf("shards answered %d+%d bases, want %d", len(ans0.Bases), len(ans1.Bases), len(neededBack.Bases))
	}

	// Answer must never modify gitDir's config.
	configAfter, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatalf("read clone git config after Answer: %v", err)
	}
	if !bytes.Equal(configBefore, configAfter) {
		t.Fatalf("Answer modified clone's .git/config")
	}

	// Answer logs counts and times only: never a commit SHA or path.
	logs := logBuf.String()
	for _, b := range neededBack.Bases {
		if strings.Contains(logs, b.Base) || strings.Contains(logs, b.Base[:7]) {
			t.Errorf("Answer log leaked base commit %s:\n%s", b.Base[:7], logs)
		}
		for _, q := range b.Questions {
			if strings.Contains(logs, q.Head) || strings.Contains(logs, q.Protected) {
				t.Errorf("Answer log leaked question commit:\n%s", logs)
				break
			}
		}
	}
	for _, p := range []string{"a.txt", "b.txt", "c.txt", "d.txt", "e.txt", "f.txt"} {
		if strings.Contains(logs, p) {
			t.Errorf("Answer log leaked path %q:\n%s", p, logs)
		}
	}

	// Verify Answers JSON (.gz) round-trip.
	ans0Path := filepath.Join(tmp, "answers-0.json.gz")
	ans1Path := filepath.Join(tmp, "answers-1.json.gz")
	if err := WriteAnswers(ans0Path, ans0); err != nil {
		t.Fatalf("WriteAnswers(0): %v", err)
	}
	if err := WriteAnswers(ans1Path, ans1); err != nil {
		t.Fatalf("WriteAnswers(1): %v", err)
	}
	ans0Back, err := ReadAnswers(ans0Path)
	if err != nil {
		t.Fatalf("ReadAnswers(0): %v", err)
	}
	ans1Back, err := ReadAnswers(ans1Path)
	if err != nil {
		t.Fatalf("ReadAnswers(1): %v", err)
	}

	// 3. Fold both shards into the stripped record.
	if err := Fold(stripped, ans0Back, ans1Back); err != nil {
		t.Fatalf("Fold: %v", err)
	}
	if err := stripped.Validate(); err != nil {
		t.Fatalf("Validate after Fold: %v", err)
	}
	if len(stripped.AnswerSets) != 2 {
		t.Fatalf("AnswerSets after folding two shards = %d, want 2: %+v", len(stripped.AnswerSets), stripped.AnswerSets)
	}
	baseIndexesFor := func(a *Answers) []int {
		var idxs []int
		for _, b := range a.Bases {
			if len(b.Answers) == 0 && len(b.Pairs) == 0 {
				continue
			}
			idx := slices.Index(stripped.Commits, b.Base)
			if idx < 0 {
				t.Fatalf("base %s missing from rec.Commits", b.Base)
			}
			idxs = append(idxs, idx)
		}
		slices.Sort(idxs)
		return idxs
	}
	wantSets := []AnswerSet{
		{Commit: commit0, Method: conflicts.MethodVersion, Shard: "0/2", Bases: baseIndexesFor(ans0Back)},
		{Commit: commit1, Method: conflicts.MethodVersion, Shard: "1/2", Bases: baseIndexesFor(ans1Back)},
	}
	for i, want := range wantSets {
		got := stripped.AnswerSets[i]
		if got.Commit != want.Commit || got.Method != want.Method || got.Shard != want.Shard || !slices.Equal(got.Bases, want.Bases) {
			t.Errorf("AnswerSets[%d] = %+v, want %+v", i, got, want)
		}
	}
	// Folding the exact same answers again is idempotent in answers and appends another set.
	if err := Fold(stripped, ans0Back); err != nil {
		t.Fatalf("idempotent second Fold: %v", err)
	}
	if len(stripped.AnswerSets) != 3 {
		t.Fatalf("AnswerSets after second Fold = %d, want 3", len(stripped.AnswerSets))
	}
	// 4. A second Collect needs nothing.
	needed2, res2, err := Collect(t.Context(), storetest.Open(t), stripped, Options{})
	if err != nil {
		t.Fatalf("second Collect: %v", err)
	}
	if !needed2.Empty() {
		t.Fatalf("second Collect still needed answers: %+v", needed2.Bases)
	}
	if res2.Unanswered != 0 {
		t.Fatalf("second Collect counted %d unanswered questions, want 0", res2.Unanswered)
	}

	// 5. Final Run counts no unanswered question, passes Judge/Merges/Report, and matches orig's posts.
	finalRes := replayed(t, stripped)
	if finalRes.Unanswered != 0 {
		t.Fatalf("final Run counted %d unanswered questions, want 0", finalRes.Unanswered)
	}
	judgement := Judge(stripped, finalRes)
	merges := Merges(stripped, finalRes)
	report := NewReport(stripped, finalRes, judgement, merges)
	if !report.Ok() {
		t.Fatalf("final Run report is not Ok:\n%s", report)
	}
	reportText := report.String()
	for _, wantLine := range []string{
		fmt.Sprintf("answers: %s method %d shard 0/2 at ", commit0, conflicts.MethodVersion),
		fmt.Sprintf("answers: %s method %d shard 1/2 at ", commit1, conflicts.MethodVersion),
	} {
		if !strings.Contains(reportText, wantLine) {
			t.Errorf("report missing %q:\n%s", wantLine, reportText)
		}
	}
	origRes := replayed(t, orig)
	gotLines := postLines(finalRes)
	wantLines := postLines(origRes)
	if !slices.Equal(gotLines, wantLines) {
		t.Fatalf("final Run posts differ from fixture record with its own answers:\ngot (%d):\n%s\nwant (%d):\n%s",
			len(gotLines), strings.Join(gotLines, "\n"), len(wantLines), strings.Join(wantLines, "\n"))
	}

	// 6. Fold refuses another method's answer.
	wrongMethod := &Answers{Repo: stripped.Repo, Commit: commit0, Method: conflicts.MethodVersion + 1}
	if err := Fold(stripped, wrongMethod); err == nil || !strings.Contains(err.Error(), "method") {
		t.Fatalf("Fold with wrong method answered %v, want an error naming method", err)
	}

	// 7. Fold refuses a second, different answer to one question, naming the base, the question's
	// place, and both sets' commits, and leaves that question's answer in stripped as it was.
	firstBase := ans0Back.Bases[0]
	firstAns := firstBase.Answers[0]
	differentVerdict := conflicts.VerdictConflict
	if firstAns.Verdict == conflicts.VerdictConflict {
		differentVerdict = conflicts.VerdictClean
	}
	conflicting := &Answers{
		Repo:   stripped.Repo,
		Commit: commit2,
		Method: conflicts.MethodVersion,
		Bases: []AnsweredBase{{
			Base: firstBase.Base,
			Answers: []conflicts.Answer{{
				Question: firstAns.Question,
				Verdict:  differentVerdict,
				Method:   conflicts.MethodVersion,
			}},
		}},
	}
	err = Fold(stripped, conflicting)
	if err == nil {
		t.Fatalf("Fold accepted a second, different answer to %+v at %s", firstAns.Question, firstBase.Base)
	}
	for _, want := range []string{firstBase.Base, "Bases[0].Answers[0]", commit0, commit2} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("Fold refusal error %q should name %q", err.Error(), want)
		}
	}
	gotAfterRefusal, ok := stripped.AnswerAt(firstBase.Base, firstAns.Question)
	if !ok || gotAfterRefusal.Verdict != firstAns.Verdict {
		t.Errorf("refused Fold altered the record's answer: got %+v (%v), want verdict %s", gotAfterRefusal, ok, firstAns.Verdict)
	}
}

// TestCollectAnswerFoldForwardMergeAndR4Pairs verifies two cases beyond the shared fixture:
//   - a pull request approved on an earlier commit that forward-merges main requires a
//     ForwardMergePair (answered through Client.ForwardMerges), unlocking conflict questions on the
//     second Collect pass;
//   - a pull request that enters the merge queue before main advances and then merges onto the new
//     base breaking a higher-ranked ready pull request needs its R4 conflict pair at the base just
//     before merge even though the evaluator never asked that pair while the pull request was queued.
func TestCollectAnswerFoldForwardMergeAndR4Pairs(t *testing.T) {
	requireDatabaseInCI(t)

	origin := mergewindowtest.NewOrigin(t)
	work := origin.Clone(t)
	commit := func(parent, message string, files map[string]string) string {
		return origin.Commit(t, work, parent, message, files)
	}

	base0 := commit(origin.SHA("main"), "base0", map[string]string{
		"a.txt": lines("a", nil),
		"b.txt": lines("b", nil),
		"m.txt": lines("m", nil),
	})
	// #1 edits a.txt line 3 (P1, rank a) — will be approved at oneA, then forward-merge base1.
	oneA := commit(base0, "#1 edits a3", map[string]string{"a.txt": lines("a", map[int]string{3: "a3 #1"})})
	// base1 advances main on an unrelated file m.txt.
	base1 := commit(base0, "main moves", map[string]string{"m.txt": lines("m", map[int]string{5: "m5 main"})})
	// oneB merges base1 into oneA cleanly (pure forward merge).
	origin.Git(t, work, "checkout", "--quiet", "--detach", oneA)
	origin.Git(t, work, "merge", "--quiet", "--no-ff", "-m", "merge main into #1", base1)
	oneB := origin.Git(t, work, "rev-parse", "HEAD")
	origin.Push(t, work, oneB)
	// #2 edits a.txt line 3 (P2, rank b) — enters queue at 10m (while base is base0), main moves to
	// base1 at 15m, then #2 merges at 20m breaking #1 at base1!
	two := commit(base0, "#2 edits a3", map[string]string{"a.txt": lines("a", map[int]string{3: "a3 #2"})})
	twoLanded := commit(base1, "#2 lands", map[string]string{"a.txt": lines("a", map[int]string{3: "a3 #2"})})

	p1, p2 := 1, 2
	rec := &Record{
		Version: RecordVersion, Repo: mergewindowtest.Repo, From: at(0), To: at(30 * time.Minute), ReadAt: at(time.Hour),
		DefaultBranch: "main", RequiredChecks: []string{"ci"},
		Main:     []MainAt{{At: at(-time.Hour), SHA: base0}, {At: at(15 * time.Minute), SHA: base1}, {At: at(20 * time.Minute), SHA: twoLanded}},
		Projects: []Project{{Key: "RPL"}},
		Issues: []Issue{
			{Key: "RPL-1", Project: "RPL", Number: 1, States: []IssueAt{{At: at(-2 * time.Hour), Priority: &p1, Rank: "a", Status: "in_progress"}}},
			{Key: "RPL-2", Project: "RPL", Number: 2, States: []IssueAt{{At: at(-2 * time.Hour), Priority: &p2, Rank: "b", Status: "in_progress"}}},
		},
		Pulls: []Pull{
			fixturePull(1, "one", "feat: one", at(-30*time.Minute), oneA, "RPL-1", Pull{
				Heads:   []HeadAt{{At: at(-30 * time.Minute), SHA: oneA}, {At: at(16 * time.Minute), SHA: oneB}},
				Reviews: []Review{{ID: 201, Author: "alice", State: "APPROVED", Commit: oneA, SubmittedAt: at(2 * time.Minute), WriteAccess: true}},
				Checks: []CheckRun{
					{Head: oneA, Name: "ci", ID: 2001, Status: "completed", Conclusion: "success", StartedAt: at(30 * time.Second), CompletedAt: atPtr(time.Minute)},
					{Head: oneB, Name: "ci", ID: 2002, Status: "completed", Conclusion: "success", StartedAt: at(16*time.Minute + 10*time.Second), CompletedAt: atPtr(17 * time.Minute)},
				},
			}),
			fixturePull(2, "two", "feat: two", at(-30*time.Minute), two, "RPL-2", Pull{
				States:      []StateAt{{At: at(-30 * time.Minute), State: "open"}, {At: at(20 * time.Minute), State: "merged"}},
				Reviews:     []Review{{ID: 202, Author: "alice", State: "APPROVED", Commit: two, SubmittedAt: at(3 * time.Minute), WriteAccess: true}},
				Queue:       []QueueStay{{Entered: at(10 * time.Minute), Left: atPtr(20 * time.Minute), Reason: "merged"}},
				Checks:      []CheckRun{{Head: two, Name: "ci", ID: 2003, Status: "completed", Conclusion: "success", StartedAt: at(30 * time.Second), CompletedAt: atPtr(time.Minute)}},
				MergeCommit: twoLanded,
			}),
		},
	}
	if err := rec.Validate(); err != nil {
		t.Fatalf("record validate: %v", err)
	}

	// Repeat { Collect; Answer; Fold } until Collect needs nothing (at most 3 rounds).
	sawPair := false
	sawR4Question := false
	r4Question := conflicts.Question{Head: two, Protected: oneB}
	for round := 1; round <= 3; round++ {
		needed, _, err := Collect(t.Context(), storetest.Open(t), rec, Options{})
		if err != nil {
			t.Fatalf("round %d Collect: %v", round, err)
		}
		if needed.Empty() {
			break
		}
		for _, b := range needed.Bases {
			if b.Base == base1 {
				if slices.Contains(b.Pairs, conflicts.ForwardMergePair{From: oneA, To: oneB}) {
					sawPair = true
				}
				if slices.Contains(b.Questions, r4Question) {
					sawR4Question = true
				}
			}
		}
		testCommit := strings.Repeat("a", 40)
		ans, err := AnswerNeeded(t.Context(), needed, AnswerOptions{Commit: testCommit, GitDir: work, Parallel: 2, Requests: 2})
		if err != nil {
			t.Fatalf("round %d AnswerNeeded: %v", round, err)
		}
		if err := Fold(rec, ans); err != nil {
			t.Fatalf("round %d Fold: %v", round, err)
		}
	}
	if !sawPair {
		t.Fatalf("expected Collect to request ForwardMergePair (%s -> %s) at base1", oneA[:7], oneB[:7])
	}
	if !sawR4Question {
		t.Fatalf("expected Collect to request R4 merge question (%s against %s) at base1", two[:7], oneB[:7])
	}

	// Final Collect must need nothing, and final Run + Judge + Merges must be Ok and list #2 breaking #1.
	neededFinal, resFinal, err := Collect(t.Context(), storetest.Open(t), rec, Options{})
	if err != nil {
		t.Fatalf("final Collect: %v", err)
	}
	if !neededFinal.Empty() || resFinal.Unanswered != 0 {
		t.Fatalf("final Collect still needed answers (%v) or unanswered=%d", neededFinal.Bases, resFinal.Unanswered)
	}
	runRes := replayed(t, rec)
	j := Judge(rec, runRes)
	merges := Merges(rec, runRes)
	report := NewReport(rec, runRes, j, merges)
	if !report.Ok() {
		t.Fatalf("final report is not Ok:\n%s", report)
	}
	if len(merges) != 1 || merges[0].Merged != 2 || merges[0].Broken != 1 || merges[0].Unchecked != "" {
		t.Fatalf("Merges returned %+v, want #2 breaking #1 with Unchecked empty", merges)
	}

	// Fold must refuse a second, different forward-merge answer too, naming both sets' commits.
	badCommit := strings.Repeat("b", 40)
	badFM := &Answers{
		Repo:   rec.Repo,
		Commit: badCommit,
		Method: conflicts.MethodVersion,
		Bases: []AnsweredBase{{
			Base:  base1,
			Pairs: []conflicts.ForwardMergeAnswer{{Pair: conflicts.ForwardMergePair{From: oneA, To: oneB}, ForwardMergeOnly: false}},
		}},
	}
	if err := Fold(rec, badFM); err == nil {
		t.Fatalf("Fold with conflicting forward-merge answer succeeded, want error")
	} else {
		for _, want := range []string{base1, "Bases[0].Pairs[0]", strings.Repeat("a", 40), badCommit} {
			if !strings.Contains(err.Error(), want) {
				t.Fatalf("Fold with conflicting forward-merge answer returned %q, want %q", err.Error(), want)
			}
		}
	}
}

// TestFoldDeltaEncodingAndErrors checks Fold's delta encoding when adding to an existing base,
// adding a new base with overlapping/removed questions, and rejecting mismatched repos and
// per-answer method versions.
func TestFoldDeltaEncodingAndErrors(t *testing.T) {
	base0, base1 := recSHA('a'), recSHA('b')
	h1, h2, h3 := recSHA('1'), recSHA('2'), recSHA('3')
	q12 := conflicts.Question{Head: h1, Protected: h2}
	q21 := conflicts.Question{Head: h2, Protected: h1}
	q13 := conflicts.Question{Head: h1, Protected: h3}

	commitA, commitB, commitC := recSHA('c'), recSHA('d'), recSHA('e')
	rec := smallRecord()
	rec.Commits = nil
	rec.Paths = nil
	rec.Answers = nil
	rec.AnswerSets = nil
	rec.ForwardMerges = nil

	// First fold: base0 has {q12: conflict(a.txt), q21: clean}, base1 has {q12: clean, q13: conflict(b.txt)}.
	a1 := &Answers{
		Repo:   rec.Repo,
		Commit: commitA,
		Method: conflicts.MethodVersion,
		Shard:  "0/2",
		Bases: []AnsweredBase{
			{
				Base: base0,
				Answers: []conflicts.Answer{
					{Question: q12, Verdict: conflicts.VerdictConflict, Files: []string{"a.txt"}, FileCount: 1, Method: conflicts.MethodVersion},
					{Question: q21, Verdict: conflicts.VerdictClean, Method: conflicts.MethodVersion},
				},
			},
			{
				Base: base1,
				Answers: []conflicts.Answer{
					{Question: q12, Verdict: conflicts.VerdictClean, Method: conflicts.MethodVersion},
					{Question: q13, Verdict: conflicts.VerdictConflict, Files: []string{"b.txt"}, FileCount: 1, Method: conflicts.MethodVersion},
				},
			},
		},
	}
	if err := Fold(rec, a1); err != nil {
		t.Fatalf("first Fold: %v", err)
	}
	if len(rec.Answers) != 2 {
		t.Fatalf("expected 2 BaseAnswers, got %d", len(rec.Answers))
	}
	// Delta check: base1 added q13 and removed q21 (q12 carried over without being repeated in Added).
	if len(rec.Answers[1].Added) != 1 || len(rec.Answers[1].Removed) != 1 {
		t.Fatalf("expected delta of +1/-1 at base1, got Added=%v Removed=%v", rec.Answers[1].Added, rec.Answers[1].Removed)
	}

	// Second fold from another commit: adds q13 (error) to base0 and repeats equal q12 at base0.
	// Both sets stand in AnswerSets and base1 keeps its exact set.
	a2 := &Answers{
		Repo:   rec.Repo,
		Commit: commitB,
		Method: conflicts.MethodVersion,
		Bases: []AnsweredBase{{
			Base: base0,
			Answers: []conflicts.Answer{
				{Question: q12, Verdict: conflicts.VerdictConflict, Files: []string{"a.txt"}, FileCount: 1, Method: conflicts.MethodVersion},
				{Question: q13, Verdict: conflicts.VerdictError, Error: "stack not up to date", Method: conflicts.MethodVersion},
			},
		}},
	}
	if err := Fold(rec, a2); err != nil {
		t.Fatalf("second Fold into existing base0: %v", err)
	}
	if len(rec.AnswerSets) != 2 {
		t.Fatalf("AnswerSets len = %d, want 2", len(rec.AnswerSets))
	}
	base0Idx := slices.Index(rec.Commits, base0)
	base1Idx := slices.Index(rec.Commits, base1)
	if rec.AnswerSets[0].Commit != commitA || rec.AnswerSets[0].Shard != "0/2" || !slices.Equal(rec.AnswerSets[0].Bases, []int{base0Idx, base1Idx}) {
		t.Errorf("AnswerSets[0] = %+v", rec.AnswerSets[0])
	}
	if rec.AnswerSets[1].Commit != commitB || rec.AnswerSets[1].Shard != "" || !slices.Equal(rec.AnswerSets[1].Bases, []int{base0Idx}) {
		t.Errorf("AnswerSets[1] = %+v", rec.AnswerSets[1])
	}
	// Report header names both AnswerSets (shard 0/2 and shard all).
	rep := NewReport(rec, &Result{}, Judgement{}, nil).String()
	for _, want := range []string{
		fmt.Sprintf("answers: %s method %d shard 0/2 at 2 bases\n", commitA, conflicts.MethodVersion),
		fmt.Sprintf("answers: %s method %d shard all at 1 bases\n", commitB, conflicts.MethodVersion),
	} {
		if !strings.Contains(rep, want) {
			t.Errorf("report missing %q:\n%s", want, rep)
		}
	}
	if got, ok := rec.AnswerAt(base0, q13); !ok || got.Verdict != conflicts.VerdictError || got.Error != "stack not up to date" {
		t.Fatalf("base0 q13 = %+v (%v), want error answer", got, ok)
	}
	if got, ok := rec.AnswerAt(base1, q13); !ok || got.Verdict != conflicts.VerdictConflict || !slices.Equal(got.Files, []string{"b.txt"}) {
		t.Fatalf("base1 q13 = %+v (%v), want conflict in b.txt", got, ok)
	}
	if _, ok := rec.AnswerAt(base1, q21); ok {
		t.Fatalf("base1 should not have q21")
	}

	// Folding a set with only forward-merge pairs at a new base adds that base to Commits and AnswerSets.
	base2 := recSHA('9')
	aFMOnly := &Answers{
		Repo:   rec.Repo,
		Commit: commitC,
		Method: conflicts.MethodVersion,
		Bases: []AnsweredBase{{
			Base:  base2,
			Pairs: []conflicts.ForwardMergeAnswer{{Pair: conflicts.ForwardMergePair{From: h1, To: h2}, ForwardMergeOnly: true}},
		}},
	}
	if err := Fold(rec, aFMOnly); err != nil {
		t.Fatalf("Fold forward-merge-only base: %v", err)
	}
	base2Idx := slices.Index(rec.Commits, base2)
	if base2Idx < 0 || !slices.Equal(rec.AnswerSets[2].Bases, []int{base2Idx}) {
		t.Errorf("forward-merge-only AnswerSet = %+v (base2Idx=%d)", rec.AnswerSets[2], base2Idx)
	}

	// Per-answer wrong method must be refused.
	badAnsMethod := &Answers{
		Repo:   rec.Repo,
		Commit: commitA,
		Method: conflicts.MethodVersion,
		Bases: []AnsweredBase{{
			Base: base1,
			Answers: []conflicts.Answer{
				{Question: q21, Verdict: conflicts.VerdictClean, Method: conflicts.MethodVersion + 5},
			},
		}},
	}
	if err := Fold(rec, badAnsMethod); err == nil || !strings.Contains(err.Error(), "method") {
		t.Fatalf("Fold with wrong per-answer method returned %v", err)
	}

	// Wrong repo must be refused.
	badRepo := &Answers{Repo: "other/repo", Commit: commitA, Method: conflicts.MethodVersion}
	if err := Fold(rec, badRepo); err == nil || !strings.Contains(err.Error(), "Repo") {
		t.Fatalf("Fold with wrong repo returned %v", err)
	}

	// Empty or malformed Commit must be refused by Fold, DecodeAnswers, and ReadAnswers.
	tmp := t.TempDir()
	for _, badCommit := range []string{"", "abc123", strings.Repeat("A", 40)} {
		bad := &Answers{Repo: rec.Repo, Commit: badCommit, Method: conflicts.MethodVersion}
		if err := Fold(rec, bad); err == nil || !strings.Contains(err.Error(), "Commit") {
			t.Errorf("Fold with Commit=%q returned %v, want error naming Commit", badCommit, err)
		}
		var buf bytes.Buffer
		if err := EncodeAnswers(&buf, bad); err != nil {
			t.Fatalf("EncodeAnswers: %v", err)
		}
		if _, err := DecodeAnswers(&buf); err == nil || !strings.Contains(err.Error(), "Commit") {
			t.Errorf("DecodeAnswers with Commit=%q returned %v, want error naming Commit", badCommit, err)
		}
		badPath := filepath.Join(tmp, "bad.json.gz")
		if err := WriteAnswers(badPath, bad); err != nil {
			t.Fatalf("WriteAnswers: %v", err)
		}
		if _, err := ReadAnswers(badPath); err == nil || !strings.Contains(err.Error(), "Commit") {
			t.Errorf("ReadAnswers with Commit=%q returned %v, want error naming Commit", badCommit, err)
		}
	}
}

// TestAnswerNeededSourcesAndMissingCommit verifies:
//   - AnswerOptions requires exactly one of GitDir or Origin (and refuses invalid schemes);
//   - AnswerNeeded works over a bare clone whose config lacks uploadpack.allowFilter without
//     modifying its config, keeping the worker's error answer for a commit the clone lacks;
//   - AnswerNeeded also works over a plain Origin URL (as production's worker fetches) with no
//     local clone path.
func TestAnswerNeededSourcesAndMissingCommit(t *testing.T) {
	origin := mergewindowtest.NewOrigin(t)
	work := origin.Clone(t)
	base := origin.Commit(t, work, origin.SHA("main"), "base", map[string]string{"a.txt": lines("a", nil)})
	headA := origin.Commit(t, work, base, "A", map[string]string{"a.txt": lines("a", map[int]string{3: "a3 A"})})
	headB := origin.Commit(t, work, base, "B", map[string]string{"a.txt": lines("a", map[int]string{3: "a3 B"})})
	missing := strings.Repeat("0", 40)

	// Make a bare clone of origin without uploadpack.allowFilter or uploadpack.allowAnySHA1InWant.
	bareDir := filepath.Join(t.TempDir(), "bare.git")
	origin.Git(t, filepath.Dir(bareDir), "clone", "--quiet", "--bare", origin.URL()+"/o/r.git", bareDir)
	origin.Git(t, bareDir, "fetch", "--quiet", "origin", "+refs/fixture/*:refs/fixture/*")
	bareCfgPath := filepath.Join(bareDir, "config")
	bareCfgBefore, err := os.ReadFile(bareCfgPath)
	if err != nil {
		t.Fatalf("read bare clone config: %v", err)
	}
	if strings.Contains(string(bareCfgBefore), "allowFilter") {
		t.Fatalf("bare clone unexpectedly already has allowFilter in config")
	}

	needed := &Needed{
		Repo: mergewindowtest.Repo,
		Bases: []NeededBase{{
			Base: base,
			Questions: []conflicts.Question{
				{Head: headA, Protected: headB},
				{Head: missing, Protected: headB},
			},
		}},
	}

	testCommit := strings.Repeat("d", 40)
	// Option validation: empty/malformed Commit, neither/both GitDir/Origin, and unsupported scheme must be refused.
	if _, err := AnswerNeeded(t.Context(), needed, AnswerOptions{GitDir: bareDir}); err == nil || !strings.Contains(err.Error(), "Commit") {
		t.Fatalf("AnswerNeeded with empty Commit returned %v, want error naming Commit", err)
	}
	if _, err := AnswerNeeded(t.Context(), needed, AnswerOptions{Commit: "short", GitDir: bareDir}); err == nil || !strings.Contains(err.Error(), "Commit") {
		t.Fatalf("AnswerNeeded with malformed Commit returned %v, want error naming Commit", err)
	}
	if _, err := AnswerNeeded(t.Context(), needed, AnswerOptions{Commit: testCommit}); err == nil {
		t.Fatalf("AnswerNeeded with neither GitDir nor Origin succeeded, want error")
	}
	if _, err := AnswerNeeded(t.Context(), needed, AnswerOptions{Commit: testCommit, GitDir: bareDir, Origin: origin.URL()}); err == nil {
		t.Fatalf("AnswerNeeded with both GitDir and Origin succeeded, want error")
	}
	if _, err := AnswerNeeded(t.Context(), needed, AnswerOptions{Commit: testCommit, Origin: "http://example.com"}); err == nil {
		t.Fatalf("AnswerNeeded with http:// Origin succeeded, want error")
	}

	// 1. Bare clone without allowFilter: real conflict answered, missing commit kept as error,
	// bare clone config untouched.
	ansBare, err := AnswerNeeded(t.Context(), needed, AnswerOptions{Commit: testCommit, GitDir: bareDir, Parallel: 2})
	if err != nil {
		t.Fatalf("AnswerNeeded(GitDir=bare): %v", err)
	}
	if ansBare.Commit != testCommit || ansBare.Shard != "" {
		t.Errorf("ansBare Commit=%q Shard=%q, want %q and empty", ansBare.Commit, ansBare.Shard, testCommit)
	}
	bareCfgAfter, err := os.ReadFile(bareCfgPath)
	if err != nil {
		t.Fatalf("read bare clone config after: %v", err)
	}
	if !bytes.Equal(bareCfgBefore, bareCfgAfter) {
		t.Fatalf("AnswerNeeded modified bare clone's config")
	}
	if len(ansBare.Bases) != 1 || len(ansBare.Bases[0].Answers) != 2 {
		t.Fatalf("unexpected bare answers shape: %+v", ansBare.Bases)
	}
	if got := ansBare.Bases[0].Answers[0]; got.Verdict != conflicts.VerdictConflict || !slices.Equal(got.Files, []string{"a.txt"}) {
		t.Errorf("bare answer[0] = %+v, want conflict in a.txt", got)
	}
	if got := ansBare.Bases[0].Answers[1]; got.Verdict != conflicts.VerdictError || got.Error == "" {
		t.Errorf("bare answer[1] for missing commit = %+v, want VerdictError with error text", got)
	}

	// 2. Plain Origin URL (trailing slash trimmed): produces the same conflict verdict and error.
	ansOrigin, err := AnswerNeeded(t.Context(), needed, AnswerOptions{Commit: testCommit, Origin: origin.URL() + "/", Parallel: 2})
	if err != nil {
		t.Fatalf("AnswerNeeded(Origin): %v", err)
	}
	if len(ansOrigin.Bases) != 1 || len(ansOrigin.Bases[0].Answers) != 2 {
		t.Fatalf("unexpected origin answers shape: %+v", ansOrigin.Bases)
	}
	if got := ansOrigin.Bases[0].Answers[0]; got.Verdict != conflicts.VerdictConflict || !slices.Equal(got.Files, []string{"a.txt"}) {
		t.Errorf("origin answer[0] = %+v, want conflict in a.txt", got)
	}
	if got := ansOrigin.Bases[0].Answers[1]; got.Verdict != conflicts.VerdictError || got.Error == "" {
		t.Errorf("origin answer[1] for missing commit = %+v, want VerdictError with error text", got)
	}

	// Folding an Answers carrying a kept VerdictError succeeds and validates.
	rec := smallRecord()
	rec.Commits, rec.Paths, rec.Answers, rec.AnswerSets, rec.ForwardMerges = nil, nil, nil, nil, nil
	if err := Fold(rec, ansBare); err != nil {
		t.Fatalf("Fold with kept VerdictError: %v", err)
	}
	if got, ok := rec.AnswerAt(base, conflicts.Question{Head: missing, Protected: headB}); !ok || got.Verdict != conflicts.VerdictError || got.Error == "" {
		t.Errorf("folded missing-commit answer = %+v (%v), want VerdictError", got, ok)
	}
}
