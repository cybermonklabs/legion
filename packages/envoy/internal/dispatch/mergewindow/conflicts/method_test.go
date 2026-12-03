package conflicts_test

import (
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
)

func bodyLines(prefix string, edits map[int]string) string {
	var b strings.Builder
	for i := 1; i <= 9; i++ {
		line, ok := edits[i]
		if !ok {
			line = fmt.Sprintf("%s%d", prefix, i)
		}
		b.WriteString(line)
		b.WriteByte('\n')
	}
	return b.String()
}

// TestTheChangedMethodGivesTheWorkersAnswer asks a broad suite of questions across two bases
// (clean, conflicting, stale-protected step 3 and rename retries, base conflicts, stacked layers,
// out-of-date stacks, same (base, head) with two different below layers, and same (below, head)
// at two different bases) of both NewHandler and NewUnchangedHandler, asserting identical answers
// on every question and verifying that landings are kept and reused.
func TestTheChangedMethodGivesTheWorkersAnswer(t *testing.T) {
	t.Parallel()
	o := mergewindowtest.NewOrigin(t)
	work := o.Clone(t)

	base1 := o.SHA("main")
	// base2 advances main on o.txt line 5 so heads editing o5 land cleanly on base1 but conflict
	// with base2.
	base2 := o.Commit(t, work, base1, "base2 edits o5", map[string]string{
		"o.txt": bodyLines("o", map[int]string{5: "o5 base2"}),
	})

	// Unstacked head that lands cleanly on base1 and conflicts with base2.
	headO5 := o.Commit(t, work, base1, "head edits o5", map[string]string{
		"o.txt": bodyLines("o", map[int]string{5: "o5 head"}),
	})

	// Stacked pair whose answer differs between base1 (clean) and base2 (change_conflicts_base).
	belowBaseDiff := o.Commit(t, work, base1, "lower layer for base diff", map[string]string{
		"stack_base_diff.txt": "lower\n",
	})
	headBaseDiff := o.Commit(t, work, belowBaseDiff, "upper layer edits o5", map[string]string{
		"o.txt": bodyLines("o", map[int]string{5: "o5 upper"}),
	})

	// Same (base1, headAB) with two different valid Below ancestors (belowA vs belowB) giving
	// different answers against p11 (which edits s5):
	//   - Below=belowA: headAB carries belowB's s5 edit -> conflict with p11 on s.txt.
	//   - Below=belowB: s5 is already in belowB's landing (parent), headAB only adds layer_c.txt -> clean.
	belowA := o.Commit(t, work, base1, "layer A", map[string]string{
		"layer_a.txt": "a\n",
	})
	belowB := o.Commit(t, work, belowA, "layer B edits s5", map[string]string{
		"s.txt": bodyLines("s", map[int]string{5: "s5 from B"}),
	})
	headAB := o.Commit(t, work, belowB, "layer C", map[string]string{
		"layer_c.txt": "c\n",
	})

	// Additional stacked fixtures on x_one and on conflicting lower layer p40.
	upperOnly := o.Commit(t, work, o.SHA("x_one"), "upper adds unrelated file", map[string]string{
		"upper_only.txt": "upper\n",
	})
	upperS5 := o.Commit(t, work, o.SHA("x_one"), "upper edits s5", map[string]string{
		"s.txt": bodyLines("s", map[int]string{5: "s5 upper"}),
	})
	protectedX2 := o.Commit(t, work, base1, "protected edits x2", map[string]string{
		"x.txt": bodyLines("x", map[int]string{2: "x2 protected"}),
	})
	aboveP40 := o.Commit(t, work, o.SHA("p40"), "upper on conflicting lower p40", map[string]string{
		"above_p40.txt": "above p40\n",
	})
	staleBelow := o.Commit(t, work, base1, "stale lower not in head", map[string]string{
		"stale_below.txt": "stale\n",
	})

	// Step-3 edge cases: empty 0-byte blob, missing trailing newline with marker-like content,
	// executable mode-only change (100644 -> 100755), symlink (120000), and stale protected
	// commit conflicting on a file without a trailing newline.
	headEmptyFile := o.Commit(t, work, base1, "head adds empty file", map[string]string{
		"empty.txt": "",
	})
	headNoTrailingNL := o.Commit(t, work, base1, "head adds file without trailing newline", map[string]string{
		"nonl.txt": "line1\n<<<<<<< literal label\nline3",
	})
	protNoNLConflict := o.Commit(t, work, base1, "protected edits o5 without trailing newline", map[string]string{
		"o.txt": strings.TrimSuffix(bodyLines("o", map[int]string{5: "o5 prot nonl"}), "\n"),
	})
	o.Git(t, work, "checkout", "--quiet", "--detach", base1)
	if err := os.Chmod(filepath.Join(work, "o.txt"), 0o755); err != nil {
		t.Fatal(err)
	}
	o.Git(t, work, "add", "o.txt")
	o.Git(t, work, "commit", "--quiet", "-m", "head chmods o.txt")
	headExecMode := o.Git(t, work, "rev-parse", "HEAD")
	o.Push(t, work, headExecMode)

	o.Git(t, work, "checkout", "--quiet", "--detach", base1)
	if err := os.Symlink("o.txt", filepath.Join(work, "link.txt")); err != nil {
		t.Fatal(err)
	}
	o.Git(t, work, "add", "link.txt")
	o.Git(t, work, "commit", "--quiet", "-m", "head adds symlink")
	headSymlink := o.Git(t, work, "rev-parse", "HEAD")
	o.Push(t, work, headSymlink)

	type baseCase struct {
		base      string
		questions []conflicts.Question
	}

	// Build questions with repeated (base, below, head) across multiple protected heads so kept
	// landings and kept step-2 merges are exercised heavily across every method branch.
	var base1Questions []conflicts.Question
	commonProtecteds := []string{o.SHA("p11"), o.SHA("p12"), o.SHA("p14"), o.SHA("p17")}
	unstackedHeads := []string{
		o.SHA("m_new"),       // clean
		o.SHA("m_conflict"),  // plain conflict with p11
		o.SHA("m_apart"),     // stale protected p12 -> step 3 clean
		o.SHA("m_moved"),     // stale protected p12 -> step 3 conflict
		o.SHA("m_samename"),  // rename conflict with stale protected p17
		o.SHA("m_shortsame"), // short rename needing step 3 1% retry with p60
		o.SHA("m_literal"),   // modify/delete + literal conflict marker with p18
		o.SHA("m_binedit"),   // binary conflict with p19
		o.SHA("m_file"),      // file/directory conflict with p15
		o.SHA("p40"),         // change_conflicts_base on y.txt
		headO5,               // clean on base1, change_conflicts_base on base2
		headAB,               // Below="" vs Below=belowA vs Below=belowB
		headEmptyFile,        // 0-byte blob in step 3
		headNoTrailingNL,     // missing trailing newline + marker-like line in step 3
		headExecMode,         // 100644 -> 100755 mode change in step 3
		headSymlink,          // 120000 symlink in step 3
	}
	for _, head := range unstackedHeads {
		for _, prot := range commonProtecteds {
			base1Questions = append(base1Questions, conflicts.Question{Head: head, Protected: prot})
		}
	}
	// Targeted step-3 / rename / binary / modify-delete / file-dir protected pairings.
	base1Questions = append(base1Questions,
		conflicts.Question{Head: o.SHA("m_shortsame"), Protected: o.SHA("p60")},
		conflicts.Question{Head: o.SHA("m_shortinside"), Protected: o.SHA("p60")},
		conflicts.Question{Head: o.SHA("m_shortinside"), Protected: o.SHA("p11")},
		conflicts.Question{Head: o.SHA("m_literal"), Protected: o.SHA("p18")},
		conflicts.Question{Head: o.SHA("m_binedit"), Protected: o.SHA("p19")},
		conflicts.Question{Head: o.SHA("m_binsame"), Protected: o.SHA("p41")},
		conflicts.Question{Head: o.SHA("m_binsame"), Protected: o.SHA("p11")},
		conflicts.Question{Head: o.SHA("m_file"), Protected: o.SHA("p15")},
	)
	// Stacked questions on base1.
	stackedPairs := [][2]string{
		{o.SHA("x_one"), o.SHA("p50")},  // clean stack
		{o.SHA("x_one"), o.SHA("p40")},  // upper conflicts with base1
		{o.SHA("x_one"), upperOnly},     // clean even when lower conflicts with protectedX2
		{o.SHA("x_one"), upperS5},       // upper conflicts with p11
		{o.SHA("p40"), aboveP40},        // lower conflicts with base1
		{staleBelow, o.SHA("m_new")},    // out-of-date stack
		{o.SHA("p40"), o.SHA("m_new")},  // out-of-date stack whose lower ALSO conflicts with base1
		{belowA, headAB},                // same (base1, headAB), lower A -> conflict with p11
		{belowB, headAB},                // same (base1, headAB), lower B -> clean with p11
		{belowBaseDiff, headBaseDiff},   // same (below, head) clean on base1, conflicts on base2
	}
	for _, pair := range stackedPairs {
		for _, prot := range []string{o.SHA("p11"), o.SHA("p12"), protectedX2} {
			base1Questions = append(base1Questions, conflicts.Question{Below: pair[0], Head: pair[1], Protected: prot})
		}
	}

	// Questions at base2 reusing the same heads and stacked pairs to prove Base is part of the key.
	var base2Questions []conflicts.Question
	for _, head := range []string{o.SHA("m_new"), o.SHA("m_conflict"), o.SHA("m_moved"), headO5, headEmptyFile, headNoTrailingNL, headExecMode, headSymlink} {
		for _, prot := range []string{o.SHA("p11"), o.SHA("p12"), headO5, protNoNLConflict} {
			base2Questions = append(base2Questions, conflicts.Question{Head: head, Protected: prot})
		}
	}
	for _, pair := range [][2]string{
		{belowBaseDiff, headBaseDiff},
		{belowA, headAB},
		{belowB, headAB},
		{o.SHA("p40"), o.SHA("m_new")},
	} {
		for _, prot := range []string{o.SHA("p11"), o.SHA("p12")} {
			base2Questions = append(base2Questions, conflicts.Question{Below: pair[0], Head: pair[1], Protected: prot})
		}
	}

	cases := []baseCase{
		{base: base1, questions: base1Questions},
		{base: base2, questions: base2Questions},
	}

	changedHandler := conflicts.NewHandler(t.TempDir(), o.URL(), 4)
	unchangedHandler := conflicts.NewUnchangedHandler(t.TempDir(), o.URL(), 4)
	changedServer := httptest.NewServer(changedHandler)
	defer changedServer.Close()
	unchangedServer := httptest.NewServer(unchangedHandler)
	defer unchangedServer.Close()

	changedClient := conflicts.NewClient(changedServer.URL, changedServer.Client())
	unchangedClient := conflicts.NewClient(unchangedServer.URL, unchangedServer.Client())

	type answerKey struct {
		base string
		q    conflicts.Question
	}
	gotByKey := make(map[answerKey]conflicts.Answer)

	type landingTriple struct{ base, below, head string }
	uniqueLandings := make(map[landingTriple]bool)
	totalQuestions := 0

	// Send questions in batches of 64 (the worker's max request size) to both handlers.
	for _, bc := range cases {
		for start := 0; start < len(bc.questions); start += 64 {
			chunk := bc.questions[start:min(start+64, len(bc.questions))]
			req := conflicts.Request{Repo: "o/r", Base: bc.base, Questions: chunk}
			gotResp, err := changedClient.Conflicts(t.Context(), req)
			if err != nil {
				t.Fatalf("changed handler error on base %s: %v", bc.base, err)
			}
			wantResp, err := unchangedClient.Conflicts(t.Context(), req)
			if err != nil {
				t.Fatalf("unchanged handler error on base %s: %v", bc.base, err)
			}
			if len(gotResp.Answers) != len(wantResp.Answers) || len(gotResp.Answers) != len(chunk) {
				t.Fatalf("answer count mismatch: got %d, want %d (sent %d)", len(gotResp.Answers), len(wantResp.Answers), len(chunk))
			}
			for i, got := range gotResp.Answers {
				want := wantResp.Answers[i]
				if got.Question != want.Question ||
					got.Verdict != want.Verdict ||
					!slices.Equal(got.Files, want.Files) ||
					got.FileCount != want.FileCount ||
					got.Error != want.Error ||
					got.Method != want.Method {
					t.Fatalf("base %s q=%+v:\n  changed:   %+v\n  unchanged: %+v", bc.base, chunk[i], got, want)
				}
				gotByKey[answerKey{base: bc.base, q: chunk[i]}] = got
				totalQuestions++
				uniqueLandings[landingTriple{bc.base, chunk[i].Below, chunk[i].Head}] = true
				if chunk[i].Below != "" {
					// Stacked landings also land (base, "", below) unless the stack is stale.
					uniqueLandings[landingTriple{bc.base, "", chunk[i].Below}] = true
				}
			}
		}
	}

	// Verify key-discrimination properties explicitly:
	// 1. Leaving Below out of the landing key would give the wrong answer on (base1, headAB, p11).
	ansBelowA := gotByKey[answerKey{base1, conflicts.Question{Below: belowA, Head: headAB, Protected: o.SHA("p11")}}]
	ansBelowB := gotByKey[answerKey{base1, conflicts.Question{Below: belowB, Head: headAB, Protected: o.SHA("p11")}}]
	if ansBelowA.Verdict != conflicts.VerdictConflict || !slices.Equal(ansBelowA.Files, []string{"s.txt"}) {
		t.Fatalf("(base1, belowA, headAB, p11) = %+v, want conflict [s.txt]", ansBelowA)
	}
	if ansBelowB.Verdict != conflicts.VerdictClean {
		t.Fatalf("(base1, belowB, headAB, p11) = %+v, want clean", ansBelowB)
	}

	// 2. Leaving Base out of the landing key would give the wrong answer on (belowBaseDiff, headBaseDiff, p11)
	// and on (headO5, p11) between base1 and base2.
	ansBase1Stacked := gotByKey[answerKey{base1, conflicts.Question{Below: belowBaseDiff, Head: headBaseDiff, Protected: o.SHA("p11")}}]
	ansBase2Stacked := gotByKey[answerKey{base2, conflicts.Question{Below: belowBaseDiff, Head: headBaseDiff, Protected: o.SHA("p11")}}]
	if ansBase1Stacked.Verdict != conflicts.VerdictClean {
		t.Fatalf("(base1, belowBaseDiff, headBaseDiff, p11) = %+v, want clean", ansBase1Stacked)
	}
	if ansBase2Stacked.Verdict != conflicts.VerdictChangeConflictsBase || !slices.Equal(ansBase2Stacked.Files, []string{"o.txt"}) {
		t.Fatalf("(base2, belowBaseDiff, headBaseDiff, p11) = %+v, want change_conflicts_base [o.txt]", ansBase2Stacked)
	}

	ansBase1O5 := gotByKey[answerKey{base1, conflicts.Question{Head: headO5, Protected: o.SHA("p11")}}]
	ansBase2O5 := gotByKey[answerKey{base2, conflicts.Question{Head: headO5, Protected: o.SHA("p11")}}]
	if ansBase1O5.Verdict != conflicts.VerdictClean || ansBase2O5.Verdict != conflicts.VerdictChangeConflictsBase {
		t.Fatalf("headO5 base1=%+v base2=%+v, want clean then change_conflicts_base", ansBase1O5, ansBase2O5)
	}

	// 3. Out-of-date stack whose Below conflicts with base1 must report errStackNotUpToDate,
	// not change_conflicts_base.
	ansStaleConflictingBelow := gotByKey[answerKey{base1, conflicts.Question{Below: o.SHA("p40"), Head: o.SHA("m_new"), Protected: o.SHA("p11")}}]
	if ansStaleConflictingBelow.Verdict != conflicts.VerdictError || !strings.HasPrefix(ansStaleConflictingBelow.Error, conflicts.StackNotUpToDatePrefix) {
		t.Fatalf("out-of-date stack with conflicting below = %+v, want stack-not-up-to-date error", ansStaleConflictingBelow)
	}

	// 4. Verify kept landings were actually reused rather than re-landed per question.
	misses := conflicts.LandingMisses(changedHandler)
	if misses == 0 {
		t.Fatal("expected LandingMisses > 0")
	}
	if misses > int64(len(uniqueLandings)) {
		t.Fatalf("LandingMisses = %d, want <= %d unique landings (total questions = %d)", misses, len(uniqueLandings), totalQuestions)
	}
	if misses >= int64(totalQuestions)/2 {
		t.Fatalf("LandingMisses = %d for %d questions; kept landings do not appear to be reused", misses, totalQuestions)
	}
}

func TestParseMergeTreeStdin(t *testing.T) {
	t.Parallel()
	treeA := strings.Repeat("a", 40)
	treeB := strings.Repeat("b", 40)
	treeC := strings.Repeat("c", 40)

	valid := []byte(
		"1\x00" + treeA + "\x00\x00" +
			"0\x00" + treeB + "\x00s.txt\x00t.txt\x00\x00" +
			"1\x00" + treeC + "\x00\x00",
	)
	clean, ok := conflicts.ParseMergeTreeStdin(valid, 3)
	if !ok || !slices.Equal(clean, []bool{true, false, true}) {
		t.Fatalf("valid output: clean=%v ok=%v, want [true false true] true", clean, ok)
	}

	// Wrong count, truncated terminator, bad status, bad tree SHA, extra fields on clean record.
	for name, out := range map[string][]byte{
		"wrong count":         valid,
		"missing terminator":  []byte("1\x00" + treeA + "\x00"),
		"bad status":          []byte("2\x00" + treeA + "\x00\x00"),
		"bad tree sha":        []byte("1\x00not-a-sha\x00\x00"),
		"extra field on clean": []byte("1\x00" + treeA + "\x00extra.txt\x00\x00"),
		"empty":               nil,
	} {
		n := 1
		if name == "wrong count" {
			n = 2
		}
		if _, ok := conflicts.ParseMergeTreeStdin(out, n); ok {
			t.Errorf("%s: ParseMergeTreeStdin unexpectedly accepted malformed output", name)
		}
	}
}

// TestMaintenanceClearsKeptLandings verifies that after maintenance deletes loose objects and
// clears kept landings and kept step-2 merges, subsequent questions on a new request still
// match NewUnchangedHandler (no dangling cached SHAs) and re-land cleanly.
//
// Not parallel: calls conflicts.SetMaintainEvery.
func TestMaintenanceClearsKeptLandings(t *testing.T) {
	conflicts.SetMaintainEvery(t, 1)
	o := mergewindowtest.NewOrigin(t)
	base := o.SHA("main")

	changedHandler := conflicts.NewHandler(t.TempDir(), o.URL(), 2)
	unchangedHandler := conflicts.NewUnchangedHandler(t.TempDir(), o.URL(), 2)
	changedServer := httptest.NewServer(changedHandler)
	defer changedServer.Close()
	unchangedServer := httptest.NewServer(unchangedHandler)
	defer unchangedServer.Close()
	changedClient := conflicts.NewClient(changedServer.URL, changedServer.Client())
	unchangedClient := conflicts.NewClient(unchangedServer.URL, unchangedServer.Client())

	// First request lands m_apart and m_moved, exercises Step 2 + Step 3 against stale
	// protected p12 (creating and caching its squash commit), and triggers maintenance
	// (clearing kept landings and kept step-2 merges and deleting loose objects).
	req1 := conflicts.Request{Repo: "o/r", Base: base, Questions: []conflicts.Question{
		{Head: o.SHA("m_apart"), Protected: o.SHA("p12")},
		{Head: o.SHA("m_moved"), Protected: o.SHA("p11")},
	}}
	// Second request asks the same heads and stale protected p12 in new pairings (missing the
	// answer cache, so it must re-land both heads and recompute Step 2 for p12 rather than
	// reusing deleted loose SHAs).
	req2 := conflicts.Request{Repo: "o/r", Base: base, Questions: []conflicts.Question{
		{Head: o.SHA("m_moved"), Protected: o.SHA("p12")},
		{Head: o.SHA("m_apart"), Protected: o.SHA("p11")},
	}}

	runAndCompare := func(req conflicts.Request) {
		t.Helper()
		got, err := changedClient.Conflicts(t.Context(), req)
		if err != nil {
			t.Fatal(err)
		}
		want, err := unchangedClient.Conflicts(t.Context(), req)
		if err != nil {
			t.Fatal(err)
		}
		if !answersEqual(got.Answers, want.Answers) {
			t.Fatalf("after maintenance mismatch:\n  got:  %+v\n  want: %+v", got.Answers, want.Answers)
		}
	}

	runAndCompare(req1)
	landingAfter1 := conflicts.LandingMisses(changedHandler)
	beforeAfter1 := conflicts.BeforeMisses(changedHandler)
	if landingAfter1 < 2 {
		t.Fatalf("LandingMisses after req1 = %d, want >= 2", landingAfter1)
	}
	if beforeAfter1 < 1 {
		t.Fatalf("BeforeMisses after req1 = %d, want >= 1", beforeAfter1)
	}

	runAndCompare(req2)
	landingAfter2 := conflicts.LandingMisses(changedHandler)
	beforeAfter2 := conflicts.BeforeMisses(changedHandler)
	if landingAfter2 < landingAfter1+2 {
		t.Fatalf("LandingMisses = %d -> %d, want increase of at least 2 after maintenance cleared kept landings", landingAfter1, landingAfter2)
	}
	if beforeAfter2 <= beforeAfter1 {
		t.Fatalf("BeforeMisses = %d -> %d, want increase after maintenance cleared kept step-2 merges", beforeAfter1, beforeAfter2)
	}
}

// TestCloneRecreationClearsHaveCommitsAndKnownCommitsDoNotRefetch verifies that known commits
// are not re-fetched once present, and that deleting the clone on disk clears in-memory commit and
// landing caches so missing commits fail cleanly while origin is unavailable and re-fetch cleanly
// once origin is back.
func TestCloneRecreationClearsHaveCommitsAndKnownCommitsDoNotRefetch(t *testing.T) {
	t.Parallel()
	o := mergewindowtest.NewOrigin(t)
	gitDir := t.TempDir()
	clone := filepath.Join(gitDir, "o", "r")
	handler := conflicts.NewHandler(gitDir, o.URL(), 2)
	server := httptest.NewServer(handler)
	defer server.Close()
	client := conflicts.NewClient(server.URL, server.Client())

	base := o.SHA("main")
	mConflict := o.SHA("m_conflict")
	mNew := o.SHA("m_new")
	p11 := o.SHA("p11")
	p12 := o.SHA("p12")

	// 1. Populate the clone and in-memory haveCommits/landings caches.
	r, err := client.Conflicts(t.Context(), conflicts.Request{
		Repo: "o/r",
		Base: base,
		Questions: []conflicts.Question{
			{Head: mConflict, Protected: p11},
			{Head: mNew, Protected: p12},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if r.Answers[0].Verdict != conflicts.VerdictConflict || r.Answers[1].Verdict != conflicts.VerdictClean {
		t.Fatalf("initial answers: %+v, want [conflict clean]", r.Answers)
	}
	packsBefore := count(t, clone, "objects/pack/*.pack")

	// 2. With origin unavailable, known commits require no fetch (ForwardMerges is not answer-cached).
	o.MoveAway(t)
	fm, err := client.ForwardMerges(t.Context(), conflicts.ForwardMergeRequest{
		Repo: "o/r",
		Base: base,
		Pairs: []conflicts.ForwardMergePair{
			{From: base, To: mConflict},
			{From: base, To: p11},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range fm.Answers {
		if a.Error != "" {
			t.Fatalf("known commits failed without origin: %+v", a)
		}
	}
	if packsAfter := count(t, clone, "objects/pack/*.pack"); packsAfter != packsBefore {
		t.Fatalf("known commits created new packs: %d -> %d", packsBefore, packsAfter)
	}

	// 3. Delete the clone on disk while origin is still unavailable: create() must clear
	// haveCommits/landings/befores so missing commits fail cleanly rather than trusting stale cache.
	if err := os.RemoveAll(clone); err != nil {
		t.Fatal(err)
	}
	fm, err = client.ForwardMerges(t.Context(), conflicts.ForwardMergeRequest{
		Repo:  "o/r",
		Base:  base,
		Pairs: []conflicts.ForwardMergePair{{From: base, To: mConflict}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if fm.Answers[0].Error == "" {
		t.Fatalf("expected fetch error after deleting clone with origin unavailable, got %+v", fm.Answers[0])
	}
	// Also verify an uncached Conflicts pairing of previously-known commits fails cleanly.
	r, err = client.Conflicts(t.Context(), conflicts.Request{
		Repo:      "o/r",
		Base:      base,
		Questions: []conflicts.Question{{Head: mConflict, Protected: p12}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if r.Answers[0].Verdict != conflicts.VerdictError || r.Answers[0].Error == "" {
		t.Fatalf("expected conflict error after deleting clone with origin unavailable, got %+v", r.Answers[0])
	}

	// 4. Restore origin: previously-known commits re-fetch cleanly and landings are recomputed.
	o.MoveBack(t)
	landingsBefore := conflicts.LandingMisses(handler)
	r, err = client.Conflicts(t.Context(), conflicts.Request{
		Repo:      "o/r",
		Base:      base,
		Questions: []conflicts.Question{{Head: mConflict, Protected: p12}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if r.Answers[0].Verdict != conflicts.VerdictClean {
		t.Fatalf("re-fetched question after clone recreation: %+v, want clean", r.Answers[0])
	}
	if conflicts.LandingMisses(handler) <= landingsBefore {
		t.Fatalf("LandingMisses did not increase after clone recreation (%d -> %d)", landingsBefore, conflicts.LandingMisses(handler))
	}

	// 5. Delete clone again with origin available: recreates, clears caches, and re-fetches in one go.
	if err := os.RemoveAll(clone); err != nil {
		t.Fatal(err)
	}
	landingsBefore = conflicts.LandingMisses(handler)
	r, err = client.Conflicts(t.Context(), conflicts.Request{
		Repo:      "o/r",
		Base:      base,
		Questions: []conflicts.Question{{Head: mNew, Protected: p11}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if r.Answers[0].Verdict != conflicts.VerdictClean {
		t.Fatalf("re-fetched question after second clone deletion: %+v, want clean", r.Answers[0])
	}
	if conflicts.LandingMisses(handler) <= landingsBefore {
		t.Fatalf("LandingMisses did not increase after second clone deletion (%d -> %d)", landingsBefore, conflicts.LandingMisses(handler))
	}
}
