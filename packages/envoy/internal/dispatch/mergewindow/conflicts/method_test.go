package conflicts_test

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/testwait"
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

// askBoth asks the changed and the unchanged handler's clients the same questions at base,
// requires identical answers and a ShortCircuitHits rise of wantHits on changed, and returns
// the changed handler's answers.
func askBoth(t *testing.T, changed http.Handler, changedClient, unchangedClient *conflicts.Client, name, base string, qs []conflicts.Question, wantHits int64) []conflicts.Answer {
	t.Helper()
	hitsBefore := conflicts.ShortCircuitHits(changed)
	req := conflicts.Request{Repo: "o/r", Base: base, Questions: qs}
	gotResp, err := changedClient.Conflicts(t.Context(), req)
	if err != nil {
		t.Fatalf("%s: changed handler error: %v", name, err)
	}
	wantResp, err := unchangedClient.Conflicts(t.Context(), req)
	if err != nil {
		t.Fatalf("%s: unchanged handler error: %v", name, err)
	}
	if !answersEqual(gotResp.Answers, wantResp.Answers) {
		t.Fatalf("%s: mismatch vs unchanged:\n  changed:   %+v\n  unchanged: %+v", name, gotResp.Answers, wantResp.Answers)
	}
	if delta := conflicts.ShortCircuitHits(changed) - hitsBefore; delta != wantHits {
		t.Fatalf("%s: ShortCircuitHits delta = %d, want %d", name, delta, wantHits)
	}
	return gotResp.Answers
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
		{o.SHA("x_one"), o.SHA("p50")}, // clean stack
		{o.SHA("x_one"), o.SHA("p40")}, // upper conflicts with base1
		{o.SHA("x_one"), upperOnly},    // clean even when lower conflicts with protectedX2
		{o.SHA("x_one"), upperS5},      // upper conflicts with p11
		{o.SHA("p40"), aboveP40},       // lower conflicts with base1
		{staleBelow, o.SHA("m_new")},   // out-of-date stack
		{o.SHA("p40"), o.SHA("m_new")}, // out-of-date stack whose lower ALSO conflicts with base1
		{belowA, headAB},               // same (base1, headAB), lower A -> conflict with p11
		{belowB, headAB},               // same (base1, headAB), lower B -> clean with p11
		{belowBaseDiff, headBaseDiff},  // same (below, head) clean on base1, conflicts on base2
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

	changedDir := t.TempDir()
	changedHandler := conflicts.NewHandler(changedDir, o.URL(), 4)
	unchangedHandler := conflicts.NewUnchangedHandler(t.TempDir(), o.URL(), 4)
	// oneBatchHandler judges each request in one sub-batch, so its step-1 and step-3 merges and
	// step-3 comparisons each run in one git process for the whole request, and writes each
	// batch's merge results into a throwaway object directory.
	oneBatchDir := t.TempDir()
	oneBatchHandler := conflicts.NewHandler(oneBatchDir, o.URL(), 4, conflicts.SubBatches(1), conflicts.BatchObjects(true))
	changedServer := httptest.NewServer(changedHandler)
	defer changedServer.Close()
	unchangedServer := httptest.NewServer(unchangedHandler)
	defer unchangedServer.Close()
	oneBatchServer := httptest.NewServer(oneBatchHandler)
	defer oneBatchServer.Close()

	changedClient := conflicts.NewClient(changedServer.URL, changedServer.Client())
	unchangedClient := conflicts.NewClient(unchangedServer.URL, unchangedServer.Client())
	oneBatchClient := conflicts.NewClient(oneBatchServer.URL, oneBatchServer.Client())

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
			oneBatchResp, err := oneBatchClient.Conflicts(t.Context(), req)
			if err != nil {
				t.Fatalf("one-sub-batch handler error on base %s: %v", bc.base, err)
			}
			if len(gotResp.Answers) != len(wantResp.Answers) || len(gotResp.Answers) != len(chunk) || len(oneBatchResp.Answers) != len(chunk) {
				t.Fatalf("answer count mismatch: got %d, one sub-batch %d, want %d (sent %d)", len(gotResp.Answers), len(oneBatchResp.Answers), len(wantResp.Answers), len(chunk))
			}
			for i, got := range gotResp.Answers {
				want := wantResp.Answers[i]
				for name, a := range map[string]conflicts.Answer{"changed": got, "one sub-batch": oneBatchResp.Answers[i]} {
					if a.Question != want.Question ||
						a.Verdict != want.Verdict ||
						!slices.Equal(a.Files, want.Files) ||
						a.FileCount != want.FileCount ||
						a.Error != want.Error ||
						a.Method != want.Method {
						t.Fatalf("base %s q=%+v:\n  %s: %+v\n  unchanged: %+v", bc.base, chunk[i], name, a, want)
					}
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

	// The one-sub-batch handler removed each batch's object directory, and its clone holds fewer
	// loose objects than changedHandler's, which writes every merge result into its clone.
	batchDirs, err := os.ReadDir(filepath.Join(oneBatchDir, "o", "r", "batch-objects"))
	if err != nil {
		t.Fatalf("the one-sub-batch handler made no batch object directory: %v", err)
	}
	if len(batchDirs) != 0 {
		t.Fatalf("%d batch object directories left after the requests answered", len(batchDirs))
	}
	looseObjects := func(gitDir string) int {
		n := 0
		dirs, _ := filepath.Glob(filepath.Join(gitDir, "o", "r", "objects", "[0-9a-f][0-9a-f]"))
		for _, d := range dirs {
			entries, err := os.ReadDir(d)
			if err != nil {
				t.Fatal(err)
			}
			n += len(entries)
		}
		return n
	}
	if kept, all := looseObjects(oneBatchDir), looseObjects(changedDir); kept >= all {
		t.Fatalf("the one-sub-batch handler's clone holds %d loose objects, changedHandler's %d: batch merge results reached the clone", kept, all)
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

	// 5. Verify the boundary cases (directory rename both directions, file vs
	// directory same name both directions, deletion vs disjoint addition both directions,
	// .gitattributes conflict-marker-size=10 on stale protected, mode/symlink changes,
	// criss-cross merge with 2 merge bases, and stale protected with moved-aside ~<sha>)
	// all match NewUnchangedHandler with NO short-circuit, while disjoint A/M-only changes
	// with no deletions on either side DO short-circuit and match NewUnchangedHandler.
	base3Parent := o.Commit(t, work, base1, "base3 parent", map[string]string{
		"dir_old/x.txt":    bodyLines("dx", nil),
		"dir_old/y.txt":    bodyLines("dy", nil),
		"del_a.txt":        "to be deleted\n",
		"disjoint_m.txt":   bodyLines("dm", nil),
		"stale_target.txt": bodyLines("st", nil),
		"cc1.txt":          bodyLines("cc1", nil),
		"cc2.txt":          bodyLines("cc2", nil),
	})
	base3 := o.Commit(t, work, base3Parent, "base3 advances stale_target and stale_fd", map[string]string{
		"stale_target.txt": bodyLines("st", map[int]string{5: "st5 base3"}),
		"stale_fd":         "base3 file\n",
	})
	// Stale protected on base3Parent with NO deletions (conflicts with base3 on stale_target.txt).
	protStale3 := o.Commit(t, work, base3Parent, "stale prot edits stale_target", map[string]string{
		"stale_target.txt": bodyLines("st", map[int]string{5: "st5 prot"}),
	})
	// Stale protected with file/dir conflict on base3 (stale_fd vs stale_fd/sub.txt -> ~<sha>).
	protStaleFD := o.Commit(t, work, base3Parent, "stale prot adds stale_fd/sub.txt", map[string]string{
		"stale_fd/sub.txt": "prot dir child\n",
	})

	// Directory rename commit on base3 (move dir_old/{x,y}.txt -> dir_new/{x,y}.txt).
	o.Git(t, work, "checkout", "--quiet", "--detach", base3)
	if err := os.MkdirAll(filepath.Join(work, "dir_new"), 0o700); err != nil {
		t.Fatal(err)
	}
	o.Git(t, work, "mv", "dir_old/x.txt", "dir_new/x.txt")
	o.Git(t, work, "mv", "dir_old/y.txt", "dir_new/y.txt")
	o.Git(t, work, "commit", "--quiet", "-m", "rename dir_old to dir_new")
	dirRenameCommit := o.Git(t, work, "rev-parse", "HEAD")
	o.Push(t, work, dirRenameCommit)
	addInOldDir := o.Commit(t, work, base3, "add file in dir_old", map[string]string{
		"dir_old/new.txt": "new file in old dir\n",
	})

	// File vs directory with same name on base3 (no deletions on either side).
	fileP := o.Commit(t, work, base3, "add file fd_p", map[string]string{
		"fd_p": "file at fd_p\n",
	})
	dirP := o.Commit(t, work, base3, "add dir fd_p/q.txt", map[string]string{
		"fd_p/q.txt": "file inside fd_p\n",
	})

	// Deletion vs disjoint addition on base3.
	o.Git(t, work, "checkout", "--quiet", "--detach", base3)
	o.Git(t, work, "rm", "--quiet", "del_a.txt")
	o.Git(t, work, "commit", "--quiet", "-m", "delete del_a.txt")
	delA := o.Git(t, work, "rev-parse", "HEAD")
	o.Push(t, work, delA)
	addB := o.Commit(t, work, base3, "add disjoint_b.txt", map[string]string{
		"disjoint_b.txt": "disjoint addition\n",
	})

	// .gitattributes conflict-marker-size=10 on base3.
	headGitAttr := o.Commit(t, work, base3, "add .gitattributes marker size 10", map[string]string{
		".gitattributes": "*.txt conflict-marker-size=10\n",
	})

	// Mode change (100644 -> 100755) and symlink (120000) on base3.
	o.Git(t, work, "checkout", "--quiet", "--detach", base3)
	if err := os.Chmod(filepath.Join(work, "disjoint_m.txt"), 0o755); err != nil {
		t.Fatal(err)
	}
	o.Git(t, work, "add", "disjoint_m.txt")
	o.Git(t, work, "commit", "--quiet", "-m", "chmod disjoint_m.txt")
	headChmod3 := o.Git(t, work, "rev-parse", "HEAD")
	o.Push(t, work, headChmod3)

	o.Git(t, work, "checkout", "--quiet", "--detach", base3)
	if err := os.Symlink("disjoint_m.txt", filepath.Join(work, "sym_link.txt")); err != nil {
		t.Fatal(err)
	}
	o.Git(t, work, "add", "sym_link.txt")
	o.Git(t, work, "commit", "--quiet", "-m", "add symlink")
	headSym3 := o.Git(t, work, "rev-parse", "HEAD")
	o.Push(t, work, headSym3)

	// Disjoint A/M-only changes on base3 (eligible for short-circuit).
	headDisjointM := o.Commit(t, work, base3, "disjoint plain M edit", map[string]string{
		"disjoint_m.txt": bodyLines("dm", map[int]string{5: "dm5 edited"}),
	})
	headDisjointA := o.Commit(t, work, base3, "disjoint A edit in own dir", map[string]string{
		"own_dir/added.txt": "added cleanly\n",
	})

	// Criss-cross merge (2 merge bases) on base3Parent.
	ccLeft := o.Commit(t, work, base3Parent, "cc left", map[string]string{
		"cc1.txt": bodyLines("cc1", map[int]string{2: "cc1 left"}),
	})
	ccRight := o.Commit(t, work, base3Parent, "cc right", map[string]string{
		"cc2.txt": bodyLines("cc2", map[int]string{2: "cc2 right"}),
	})
	o.Git(t, work, "checkout", "--quiet", "--detach", ccLeft)
	o.Git(t, work, "merge", "--quiet", "--no-edit", ccRight)
	ccBase := o.Git(t, work, "rev-parse", "HEAD")
	o.Push(t, work, ccBase)

	o.Git(t, work, "checkout", "--quiet", "--detach", ccRight)
	o.Git(t, work, "merge", "--quiet", "--no-edit", ccLeft)
	ccProt := o.Commit(t, work, o.Git(t, work, "rev-parse", "HEAD"), "cc prot adds file", map[string]string{
		"cc_prot.txt": "prot\n",
	})
	ccHead := o.Commit(t, work, ccBase, "cc head adds disjoint file", map[string]string{
		"cc_head.txt": "head\n",
	})

	checkGroup := func(name, base string, qs []conflicts.Question, wantShortCircuitDelta int64) {
		t.Helper()
		askBoth(t, changedHandler, changedClient, unchangedClient, name, base, qs, wantShortCircuitDelta)
	}

	checkGroup("dir rename vs add in old dir (both directions)", base3, []conflicts.Question{
		{Head: addInOldDir, Protected: dirRenameCommit},
		{Head: dirRenameCommit, Protected: addInOldDir},
	}, 0)
	checkGroup("file vs directory same name (both directions)", base3, []conflicts.Question{
		{Head: fileP, Protected: dirP},
		{Head: dirP, Protected: fileP},
	}, 0)
	checkGroup("deletion vs disjoint addition (both directions)", base3, []conflicts.Question{
		{Head: delA, Protected: addB},
		{Head: addB, Protected: delA},
	}, 0)
	checkGroup("gitattributes marker-size=10 on stale protected", base3, []conflicts.Question{
		{Head: headGitAttr, Protected: protStale3},
		{Head: headGitAttr, Protected: addB},
	}, 0)
	checkGroup("mode and symlink changes", base3, []conflicts.Question{
		{Head: headChmod3, Protected: addB},
		{Head: headSym3, Protected: addB},
	}, 0)
	checkGroup("stale protected with file/dir ~<sha> moved-aside", base3, []conflicts.Question{
		{Head: delA, Protected: protStaleFD},
	}, 0)
	checkGroup("criss-cross 2 merge bases", ccBase, []conflicts.Question{
		{Head: ccHead, Protected: ccProt},
	}, 0)
	checkGroup("positive disjoint A/M-only short-circuit", base3, []conflicts.Question{
		{Head: headDisjointM, Protected: addB},
		{Head: headDisjointM, Protected: protStale3},
		{Head: headDisjointA, Protected: addB},
		{Head: headDisjointA, Protected: protStale3},
	}, 4)
}

// TestARequestLandsEachLandingOnce asks one request whose questions name several heads, unstacked
// and stacked, each against several protected heads, of a NewHandler with parallel 4 and of
// NewUnchangedHandler. The answers match, and the changed handler lands each distinct (base,
// below, head), and the (base, "", below) a stack lands below it, once: not once per sub-batch
// whose questions name it.
func TestARequestLandsEachLandingOnce(t *testing.T) {
	t.Parallel()
	o := mergewindowtest.NewOrigin(t)
	base := o.SHA("main")
	heads := []string{o.SHA("m_new"), o.SHA("m_conflict"), o.SHA("m_apart"), o.SHA("m_moved"), o.SHA("m_samename"), o.SHA("p40"), o.SHA("x_one")}
	stacks := [][2]string{{o.SHA("x_one"), o.SHA("p50")}, {o.SHA("x_one"), o.SHA("p40")}}
	// Each protected head asks every head, so every sub-batch of the request names every head.
	var questions []conflicts.Question
	for _, prot := range []string{o.SHA("p11"), o.SHA("p12"), o.SHA("p14"), o.SHA("p17")} {
		for _, head := range heads {
			questions = append(questions, conflicts.Question{Head: head, Protected: prot})
		}
		for _, stack := range stacks {
			questions = append(questions, conflicts.Question{Below: stack[0], Head: stack[1], Protected: prot})
		}
	}
	type landingKey struct{ below, head string }
	landings := make(map[landingKey]bool)
	for _, q := range questions {
		landings[landingKey{q.Below, q.Head}] = true
		if q.Below != "" {
			landings[landingKey{"", q.Below}] = true
		}
	}

	changedHandler := conflicts.NewHandler(t.TempDir(), o.URL(), 4)
	changedServer := httptest.NewServer(changedHandler)
	defer changedServer.Close()
	unchangedServer := httptest.NewServer(conflicts.NewUnchangedHandler(t.TempDir(), o.URL(), 4))
	defer unchangedServer.Close()
	req := conflicts.Request{Repo: "o/r", Base: base, Questions: questions}
	got, err := conflicts.NewClient(changedServer.URL, changedServer.Client()).Conflicts(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	want, err := conflicts.NewClient(unchangedServer.URL, unchangedServer.Client()).Conflicts(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Answers) != len(questions) || !answersEqual(got.Answers, want.Answers) {
		t.Fatalf("%d questions:\n  changed:   %+v\n  unchanged: %+v", len(questions), got.Answers, want.Answers)
	}
	if misses := conflicts.LandingMisses(changedHandler); misses != int64(len(landings)) {
		t.Fatalf("LandingMisses = %d for %d questions, want %d: one per distinct landing", misses, len(questions), len(landings))
	}
}

func TestParseMergeTreeFullStdin(t *testing.T) {
	t.Parallel()
	treeA := strings.Repeat("a", 40)
	treeB := strings.Repeat("b", 40)
	treeC := strings.Repeat("c", 40)
	treeD := strings.Repeat("d", 40)
	oid1 := strings.Repeat("1", 40)
	oid2 := strings.Repeat("2", 40)
	oid3 := strings.Repeat("3", 40)

	// Empty batch.
	if res, ok := conflicts.ParseMergeTreeFullStdin(nil, 0); !ok || res != nil {
		t.Fatalf("empty batch: res=%v ok=%v, want nil true", res, ok)
	}
	if _, ok := conflicts.ParseMergeTreeFullStdin([]byte{0}, 0); ok {
		t.Fatal("empty batch with trailing byte unexpectedly succeeded")
	}

	// 4 records: clean, content conflict, binary + modify/delete conflict, clean.
	valid := []byte(
		"1\x00" + treeA + "\x00\x00" +
			"0\x00" + treeB + "\x00" +
			"100644 " + oid3 + " 3\tf.txt\x00" +
			"100644 " + oid1 + " 1\tf.txt\x00" +
			"100644 " + oid2 + " 2\tf.txt\x00" +
			"\x00" +
			"1\x00f.txt\x00Auto-merging\x00Auto-merging f.txt\n\x00" +
			"1\x00f.txt\x00CONFLICT (contents)\x00CONFLICT (content): Merge conflict in f.txt\n\x00" +
			"\x00" +
			"0\x00" + treeC + "\x00" +
			"100644 " + oid2 + " 2\tbin.dat\x00" +
			"100644 " + oid3 + " 3\tbin.dat\x00" +
			"100644 " + oid1 + " 1\tmd.txt\x00" +
			"\x00" +
			"1\x00bin.dat\x00CONFLICT (contents)\x00CONFLICT (content): bin.dat\n\x00" +
			"1\x00bin.dat\x00CONFLICT (binary)\x00CONFLICT (binary): bin.dat\n\x00" +
			"1\x00md.txt\x00CONFLICT (modify/delete)\x00CONFLICT (modify/delete): md.txt\n\x00" +
			"\x00" +
			"1\x00" + treeD + "\x00\x00",
	)
	got, ok := conflicts.ParseMergeTreeFullStdin(valid, 4)
	if !ok || len(got) != 4 {
		t.Fatalf("valid output: len=%d ok=%v, want 4 true", len(got), ok)
	}
	if got[0].Conflicted || got[0].Tree != treeA {
		t.Fatalf("rec 0 = %+v, want clean %s", got[0], treeA)
	}
	if !got[1].Conflicted || got[1].Tree != treeB ||
		!maps.Equal(got[1].Paths, map[string]bool{"f.txt": true}) ||
		!maps.Equal(got[1].Marked, map[string]bool{"f.txt": true}) ||
		!slices.Equal(got[1].Stages["f.txt"], []string{
			"1 100644 " + oid1,
			"2 100644 " + oid2,
			"3 100644 " + oid3,
		}) {
		t.Fatalf("rec 1 = %+v, unexpected content conflict parse", got[1])
	}
	if !got[2].Conflicted || got[2].Tree != treeC ||
		!maps.Equal(got[2].Paths, map[string]bool{"bin.dat": true, "md.txt": true}) ||
		len(got[2].Marked) != 0 {
		t.Fatalf("rec 2 = %+v, want binary removed from Marked and md.txt unmarked", got[2])
	}
	if got[3].Conflicted || got[3].Tree != treeD {
		t.Fatalf("rec 3 = %+v, want clean %s", got[3], treeD)
	}

	// Malformed inputs: wrong count, missing terminator, bad status, bad tree SHA, extra fields,
	// malformed stage entry, bad message count, truncated message, empty output for n=1.
	for name, out := range map[string][]byte{
		"wrong count":           valid,
		"missing terminator":    []byte("1\x00" + treeA + "\x00"),
		"bad status":            []byte("2\x00" + treeA + "\x00\x00"),
		"bad tree sha":          []byte("1\x00not-a-sha\x00\x00"),
		"extra field on clean":  []byte("1\x00" + treeA + "\x00extra.txt\x00\x00"),
		"bad stage no tab":      []byte("0\x00" + treeB + "\x00100644 " + oid1 + " 1 f.txt\x00\x00\x00"),
		"bad stage field count": []byte("0\x00" + treeB + "\x00100644 " + oid1 + "\tf.txt\x00\x00\x00"),
		"bad message count":     []byte("0\x00" + treeB + "\x00\x00abc\x00f.txt\x00CONFLICT\x00msg\x00\x00"),
		"truncated message":     []byte("0\x00" + treeB + "\x00\x002\x00f.txt\x00CONFLICT\x00\x00"),
		"missing msg end sep":   []byte("0\x00" + treeB + "\x00100644 " + oid1 + " 1\tf.txt\x00\x00"),
		"empty":                 nil,
	} {
		n := 1
		if name == "wrong count" {
			n = 3
		}
		if _, ok := conflicts.ParseMergeTreeFullStdin(out, n); ok {
			t.Errorf("%s: ParseMergeTreeFullStdin unexpectedly accepted malformed output", name)
		}
	}
}

// TestAPassKeepsEachLandingOfItsBase: a maintenance pass inside a base keeps every kept result.
// Questions at one base about several heads, two of them stacked on x_one, against stale protected
// heads, then a pass, then questions about the same heads at the same base against the other
// protected heads land each distinct (below, head) once, merge no step-2 (parent, protected) the
// first questions merged again, and answer as NewUnchangedHandler does.
//
// Not parallel: it sets the package variable maintainEvery.
func TestAPassKeepsEachLandingOfItsBase(t *testing.T) {
	conflicts.SetMaintainEvery(t, 1<<62)
	o := mergewindowtest.NewOrigin(t)
	work := o.Clone(t)
	base := o.SHA("main")
	xOne := o.SHA("x_one")
	// Two layers on x_one that edit x.txt, which each stale protected head's diff from their
	// parent, the squash of x_one on base, names too, so both reach step 2 from that parent.
	upperA := o.Commit(t, work, xOne, "upper layer edits x5", map[string]string{
		"x.txt": bodyLines("x", map[int]string{2: "x2 one", 5: "x5 upper"}),
	})
	upperB := o.Commit(t, work, xOne, "upper layer edits x8", map[string]string{
		"x.txt": bodyLines("x", map[int]string{2: "x2 one", 8: "x8 upper"}),
	})
	p12, p17 := o.SHA("p12"), o.SHA("p17")
	first := []conflicts.Question{
		{Head: o.SHA("m_apart"), Protected: p12},
		{Head: o.SHA("m_moved"), Protected: p17},
		{Head: o.SHA("m_samename"), Protected: p12},
		{Below: xOne, Head: upperA, Protected: p12},
		{Below: xOne, Head: upperB, Protected: p17},
	}
	// Each question of again asks a head of first against the other stale protected head, which
	// first asks of another head with the same parent, so again's step-2 merges are all first's.
	other := map[string]string{p12: p17, p17: p12}
	again := make([]conflicts.Question, len(first))
	for i, q := range first {
		q.Protected = other[q.Protected]
		again[i] = q
	}
	type landingKey struct{ below, head string }
	landings := map[landingKey]bool{{"", xOne}: true}
	for _, q := range first {
		landings[landingKey{q.Below, q.Head}] = true
	}

	changed := conflicts.NewHandler(t.TempDir(), o.URL(), 2)
	t.Cleanup(func() { conflicts.WaitMaintenance(changed) })
	changedServer := httptest.NewServer(changed)
	t.Cleanup(changedServer.Close)
	unchangedServer := httptest.NewServer(conflicts.NewUnchangedHandler(t.TempDir(), o.URL(), 2))
	t.Cleanup(unchangedServer.Close)
	changedClient := conflicts.NewClient(changedServer.URL, changedServer.Client())
	unchangedClient := conflicts.NewClient(unchangedServer.URL, unchangedServer.Client())
	ask := func(qs []conflicts.Question) {
		t.Helper()
		if got, want := askAll(t, changedClient, base, qs...), askAll(t, unchangedClient, base, qs...); !answersEqual(got, want) {
			t.Fatalf("answers:\n  changed:   %+v\n  unchanged: %+v", got, want)
		}
	}

	ask(first)
	landed, merged := conflicts.LandingMisses(changed), conflicts.BeforeMisses(changed)
	if landed != int64(len(landings)) {
		t.Fatalf("LandingMisses = %d, want %d: one per distinct landing", landed, len(landings))
	}
	if merged == 0 {
		t.Fatal("the questions merged no step-2 base merge, so this test cannot see a pass keep them")
	}

	if err := conflicts.MaintainAfter(changed, "o/r", 1); err != nil {
		t.Fatal(err)
	}
	// A forward-merge answer counts as work and lands nothing.
	f, err := changedClient.ForwardMerges(t.Context(), conflicts.ForwardMergeRequest{Repo: "o/r", Base: base, Pairs: []conflicts.ForwardMergePair{{From: base, To: base}}})
	if err != nil {
		t.Fatal(err)
	}
	if f.Answers[0].Error != "" {
		t.Fatalf("the forward-merge answer that starts the pass: %+v", f.Answers[0])
	}
	conflicts.WaitMaintenance(changed)
	st, ok := conflicts.Stats(changed, "o/r")
	if !ok || len(st.Maintenance) != 1 || st.Maintenance[0].Error != "" {
		t.Fatalf("maintenance stats = %+v (ok=%v), want 1 pass with no error", st.Maintenance, ok)
	}
	if len(st.BaseMoves) != 1 {
		t.Fatalf("base moves %+v, want the first request's one", st.BaseMoves)
	}

	ask(again)
	if got := conflicts.LandingMisses(changed); got != landed {
		t.Fatalf("LandingMisses = %d -> %d across a pass at one base, want each head landed once", landed, got)
	}
	if got := conflicts.BeforeMisses(changed); got != merged {
		t.Fatalf("BeforeMisses = %d -> %d across a pass at one base, want each step-2 merge merged once", merged, got)
	}
}

// TestABaseMoveDropsTheOldBasesResults: questions at base1 and then at base2, a commit on base1,
// move the repository's base: the kept landings at base1 go, a loose object only a landing at
// base1 wrote leaves objects/, and the next maintenance pass deletes it and leaves no base-
// directory. Questions at base1 again, now an older base, land base1's heads again and keep
// base2's landings, so questions at base2 again land nothing. Every answer is
// NewUnchangedHandler's.
//
// Not parallel: it sets the package variable maintainEvery.
func TestABaseMoveDropsTheOldBasesResults(t *testing.T) {
	conflicts.SetMaintainEvery(t, 1<<62)
	// Each root below only reads the origin and its commits, so the roots share them.
	o := mergewindowtest.NewOrigin(t)
	work := o.Clone(t)
	base1 := o.SHA("main")
	base2 := o.Commit(t, work, base1, "base2 adds a file", map[string]string{"base2.txt": "base2\n"})
	apart := o.SHA("m_apart")
	heads := []conflicts.Question{{Head: apart}, {Head: o.SHA("m_moved")}, {Below: o.SHA("x_one"), Head: o.SHA("p50")}}
	// The distinct landings at a base: each head, and x_one below p50.
	const perBase = 4
	against := func(protected string) []conflicts.Question {
		qs := slices.Clone(heads)
		for i := range qs {
			qs[i].Protected = protected
		}
		return qs
	}
	for _, tc := range []struct{ name, root, sibling string }{
		{"unmatched bracket", "r[case", ""},
		{"backslash character", `r\case`, ""},
		{"bracket beside sibling", "r[x]", "rx"},
		{"backslash beside sibling", `r\case`, "rcase"},
		{"ordinary", "root", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			parent := t.TempDir()
			gitDir := filepath.Join(parent, tc.root)
			sibling := ""
			if tc.sibling != "" {
				sibling = filepath.Join(parent, tc.sibling, "o", "r", "objects", "ab", "sibling")
				if err := os.MkdirAll(filepath.Dir(sibling), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(sibling, []byte("sibling\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			clone := filepath.Join(gitDir, "o", "r")
			trashes := filepath.Join(clone, "maintenance-trash")
			changed := conflicts.NewHandler(gitDir, o.URL(), 2)
			t.Cleanup(func() { conflicts.WaitMaintenance(changed) })
			changedServer := httptest.NewServer(changed)
			t.Cleanup(changedServer.Close)
			unchangedServer := httptest.NewServer(conflicts.NewUnchangedHandler(t.TempDir(), o.URL(), 2))
			t.Cleanup(unchangedServer.Close)
			changedClient := conflicts.NewClient(changedServer.URL, changedServer.Client())
			unchangedClient := conflicts.NewClient(unchangedServer.URL, unchangedServer.Client())
			ask := func(base string, qs []conflicts.Question) {
				t.Helper()
				if got, want := askAll(t, changedClient, base, qs...), askAll(t, unchangedClient, base, qs...); !answersEqual(got, want) {
					t.Fatalf("answers at %s:\n  changed:   %+v\n  unchanged: %+v", base, got, want)
				}
			}
			moves := func() int {
				t.Helper()
				st, ok := conflicts.Stats(changed, "o/r")
				if !ok {
					t.Fatal("Stats has no o/r")
				}
				for _, m := range st.BaseMoves {
					if m.Error != "" || m.HeldSeconds < 0 {
						t.Fatalf("base move %+v, want one with no error", m)
					}
				}
				return len(st.BaseMoves)
			}
			landed := func(want int64) {
				t.Helper()
				if got := conflicts.LandingMisses(changed); got != want {
					t.Fatalf("LandingMisses = %d, want %d", got, want)
				}
			}

			ask(base1, against(o.SHA("p12")))
			if n := moves(); n != 1 {
				t.Fatalf("%d base moves after the first request, want 1: from none to base1", n)
			}
			landed(perBase)
			change, ok := conflicts.KeptLandingChange(t, changed, "o/r", base1, "", apart)
			if !ok {
				t.Fatal("no kept landing of m_apart at base1")
			}
			loose := filepath.Join(clone, "objects", change[:2], change[2:])
			if _, err := os.Stat(loose); err != nil {
				t.Fatalf("the change commit %s of m_apart's landing at base1 is no loose object: %v", change, err)
			}

			ask(base2, against(o.SHA("p12")))
			if n := moves(); n != 2 {
				t.Fatalf("%d base moves after a request at base2, want 2", n)
			}
			landed(2 * perBase)
			if _, ok := conflicts.KeptLandingChange(t, changed, "o/r", base1, "", apart); ok {
				t.Fatal("the landing of m_apart at base1 is still kept after the base moved to base2")
			}
			if _, err := os.Stat(loose); !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("the loose object of m_apart's landing at base1 after the base moved: %v, want it gone", err)
			}
			if n := count(t, trashes, filepath.Join("base-*", change[:2], change[2:])); n != 1 {
				t.Fatalf("the base move's trash holds %d copies of the loose object of m_apart's landing at base1, want 1", n)
			}

			if err := conflicts.MaintainAfter(changed, "o/r", 1); err != nil {
				t.Fatal(err)
			}
			// A forward-merge answer counts as work and lands nothing.
			f, err := changedClient.ForwardMerges(t.Context(), conflicts.ForwardMergeRequest{Repo: "o/r", Base: base2, Pairs: []conflicts.ForwardMergePair{{From: base2, To: base2}}})
			if err != nil {
				t.Fatal(err)
			}
			if f.Answers[0].Error != "" {
				t.Fatalf("the forward-merge answer that starts the pass: %+v", f.Answers[0])
			}
			conflicts.WaitMaintenance(changed)
			if st, ok := conflicts.Stats(changed, "o/r"); !ok || len(st.Maintenance) != 1 || st.Maintenance[0].Error != "" {
				t.Fatalf("maintenance stats = %+v (ok=%v), want 1 pass with no error", st.Maintenance, ok)
			}
			if n := count(t, trashes, "base-*"); n != 0 {
				t.Fatalf("%d base- directories after the pass, want none", n)
			}
			if n := count(t, trashes, "*"); n != 0 {
				t.Fatalf("%d entries in the trash after the pass, want none", n)
			}

			// base1 is older than base2: its heads land again, and base2's landings stay.
			ask(base1, against(o.SHA("p17")))
			landed(3 * perBase)
			ask(base2, against(o.SHA("p17")))
			landed(3 * perBase)
			if n := moves(); n != 2 {
				t.Fatalf("%d base moves after requests at base1 and base2 again, want still 2", n)
			}
			if sibling != "" {
				if body, err := os.ReadFile(sibling); err != nil || string(body) != "sibling\n" {
					t.Errorf("the sibling's loose object = %q (%v), want it unchanged", body, err)
				}
			}
		})
	}
}

// baseHeads are the heads the base tests ask about at each base: two heads, and p50 stacked on
// x_one. Each base lands baseLandings of them: each head, and x_one below p50.
func baseHeads(o *mergewindowtest.Origin, protected string) []conflicts.Question {
	return []conflicts.Question{
		{Head: o.SHA("m_apart"), Protected: protected},
		{Head: o.SHA("m_moved"), Protected: protected},
		{Below: o.SHA("x_one"), Head: o.SHA("p50"), Protected: protected},
	}
}

const baseLandings = 4

// TestAnUnreadAncestryKeepsTheNewerBase: after questions at base1 and then at base2, a commit on
// base1, readying the repository's base for a request at base1, now an older base, moves no base
// where the ancestry read ends without an answer: with a context already cancelled, or with a git
// that fails the read, the clone's packs being moved aside meanwhile. base2 stays recorded, and
// questions at base2 again land nothing. Every answer is NewUnchangedHandler's.
//
// Not parallel: it sets the package variable maintainEvery.
func TestAnUnreadAncestryKeepsTheNewerBase(t *testing.T) {
	conflicts.SetMaintainEvery(t, 1<<62)
	o := mergewindowtest.NewOrigin(t)
	work := o.Clone(t)
	base1 := o.SHA("main")
	base2 := o.Commit(t, work, base1, "base2 adds a file", map[string]string{"base2.txt": "base2\n"})
	unchangedServer := httptest.NewServer(conflicts.NewUnchangedHandler(t.TempDir(), o.URL(), 2))
	t.Cleanup(unchangedServer.Close)
	unchangedClient := conflicts.NewClient(unchangedServer.URL, unchangedServer.Client())

	for _, tc := range []struct {
		name string
		// enter readies the base of changed, whose clone is clone, for a request at base1 whose
		// ancestry read ends without an answer.
		enter func(t *testing.T, changed http.Handler, clone string)
	}{
		{"a cancelled context", func(t *testing.T, changed http.Handler, _ string) {
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			conflicts.EnterBase(ctx, t, changed, "o/r", base1)
		}},
		{"a git that fails", func(t *testing.T, changed http.Handler, clone string) {
			// The fetched commits are in packs: with objects/pack moved aside, git reads neither
			// base, and merge-base exits with neither 0 nor 1.
			packs := filepath.Join(clone, "objects", "pack")
			if err := os.Rename(packs, packs+".aside"); err != nil {
				t.Fatal(err)
			}
			conflicts.EnterBase(t.Context(), t, changed, "o/r", base1)
			if err := os.Rename(packs+".aside", packs); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gitDir := t.TempDir()
			changed := conflicts.NewHandler(gitDir, o.URL(), 2)
			t.Cleanup(func() { conflicts.WaitMaintenance(changed) })
			changedServer := httptest.NewServer(changed)
			t.Cleanup(changedServer.Close)
			changedClient := conflicts.NewClient(changedServer.URL, changedServer.Client())
			ask := func(base, protected string) {
				t.Helper()
				qs := baseHeads(o, protected)
				if got, want := askAll(t, changedClient, base, qs...), askAll(t, unchangedClient, base, qs...); !answersEqual(got, want) {
					t.Fatalf("answers at %s:\n  changed:   %+v\n  unchanged: %+v", base, got, want)
				}
			}

			ask(base1, o.SHA("p12"))
			ask(base2, o.SHA("p12"))
			landed := conflicts.LandingMisses(changed)
			if landed != 2*baseLandings {
				t.Fatalf("LandingMisses = %d after questions at base1 and base2, want %d", landed, 2*baseLandings)
			}

			tc.enter(t, changed, filepath.Join(gitDir, "o", "r"))
			if got := conflicts.RecordedBase(t, changed, "o/r"); got != base2 {
				t.Errorf("the recorded base after readying it for base1 %s is %s, want base2 %s", base1, got, base2)
			}
			ask(base2, o.SHA("p17"))
			if got := conflicts.LandingMisses(changed); got != landed {
				t.Errorf("LandingMisses = %d -> %d across questions at base2 again, want base2's landings kept", landed, got)
			}
		})
	}
}

// TestARequestThatLosesABaseMoveStillRecordsItsBase: with base1 recorded, a request at base3, a
// commit on base2, itself a commit on base1, reads base1 and stops just before it moves the base,
// while enterBase at base2 moves the base to base2. Let go, the request finds the base moved,
// reads base2, which base3 descends from, and moves the base to base3: base3 is recorded, and a
// second request at base3 about the same heads lands none of them again. Every answer is
// NewUnchangedHandler's.
//
// Not parallel: it sets the package variables maintainEvery and baseMovePause.
func TestARequestThatLosesABaseMoveStillRecordsItsBase(t *testing.T) {
	conflicts.SetMaintainEvery(t, 1<<62)
	o := mergewindowtest.NewOrigin(t)
	work := o.Clone(t)
	base1 := o.SHA("main")
	base2 := o.Commit(t, work, base1, "base2 adds a file", map[string]string{"base2.txt": "base2\n"})
	base3 := o.Commit(t, work, base2, "base3 adds a file", map[string]string{"base3.txt": "base3\n"})
	// Taken before the servers start, so its cleanup runs once they have closed.
	reached, release := conflicts.PauseBaseMove(t, base3)

	changed := conflicts.NewHandler(t.TempDir(), o.URL(), 2)
	t.Cleanup(func() { conflicts.WaitMaintenance(changed) })
	changedServer := httptest.NewServer(changed)
	t.Cleanup(changedServer.Close)
	unchangedServer := httptest.NewServer(conflicts.NewUnchangedHandler(t.TempDir(), o.URL(), 2))
	t.Cleanup(unchangedServer.Close)
	changedClient := conflicts.NewClient(changedServer.URL, changedServer.Client())
	unchangedClient := conflicts.NewClient(unchangedServer.URL, unchangedServer.Client())
	compare := func(base string, got []conflicts.Answer, qs []conflicts.Question) {
		t.Helper()
		if want := askAll(t, unchangedClient, base, qs...); !answersEqual(got, want) {
			t.Fatalf("answers at %s:\n  changed:   %+v\n  unchanged: %+v", base, got, want)
		}
	}
	recorded := func() string {
		t.Helper()
		return conflicts.RecordedBase(t, changed, "o/r")
	}

	first := baseHeads(o, o.SHA("p12"))
	compare(base1, askAll(t, changedClient, base1, first...), first)
	if got := recorded(); got != base1 {
		t.Fatalf("the recorded base after a request at base1 is %s, want base1 %s", got, base1)
	}

	type answered struct {
		res conflicts.Response
		err error
	}
	done := make(chan answered, 1)
	go func() {
		res, err := changedClient.Conflicts(t.Context(), conflicts.Request{Repo: "o/r", Base: base3, Questions: first})
		done <- answered{res, err}
	}()
	testwait.Receive(t, "the request at base3 stopping just before it moves the base from base1", reached)
	conflicts.EnterBase(t.Context(), t, changed, "o/r", base2)
	if got := recorded(); got != base2 {
		t.Fatalf("the recorded base after enterBase at base2 is %s, want base2 %s", got, base2)
	}
	release()
	got := testwait.Receive(t, "the request at base3 answering", done)
	if got.err != nil {
		t.Fatal(got.err)
	}
	compare(base3, got.res.Answers, first)
	if got := recorded(); got != base3 {
		t.Errorf("the recorded base after the request at base3 is %s, want base3 %s", got, base3)
	}

	again := baseHeads(o, o.SHA("p17"))
	compare(base3, askAll(t, changedClient, base3, again...), again)
	if got := conflicts.LandingMisses(changed); got != 2*baseLandings {
		t.Errorf("LandingMisses = %d after a request at base1 and two at base3, want %d: one per distinct landing", got, 2*baseLandings)
	}
}

// TestATrashCollectionWithNoTrashDirectoryDeletesTheTrash: a maintenance pass that could make no
// trash directory of its own, as on a full volume, still empties maintenanceTrash: its trash
// collection deletes in place the base- directory a base move left there, with the loose objects
// it moved aside, and what a stopped pass left, so the space they hold frees.
//
// Not parallel: it sets the package variable maintainEvery.
func TestATrashCollectionWithNoTrashDirectoryDeletesTheTrash(t *testing.T) {
	conflicts.SetMaintainEvery(t, 1<<62)
	o := mergewindowtest.NewOrigin(t)
	work := o.Clone(t)
	base1 := o.SHA("main")
	base2 := o.Commit(t, work, base1, "base2 adds a file", map[string]string{"base2.txt": "base2\n"})
	gitDir := t.TempDir()
	trashes := filepath.Join(gitDir, "o", "r", "maintenance-trash")
	h := conflicts.NewHandler(gitDir, o.URL(), 2)
	t.Cleanup(func() { conflicts.WaitMaintenance(h) })
	server := httptest.NewServer(h)
	t.Cleanup(server.Close)
	client := conflicts.NewClient(server.URL, server.Client())
	q := conflicts.Question{Head: o.SHA("m_apart"), Protected: o.SHA("p12")}

	askAll(t, client, base1, q)
	askAll(t, client, base2, q)
	if n := count(t, trashes, "base-*"); n != 1 {
		t.Fatalf("%d base- directories after the base moved from base1 to base2, want 1", n)
	}
	stopped := filepath.Join(trashes, "pass-stopped")
	if err := os.Mkdir(stopped, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stopped, "pack-stopped.pack"), []byte("pack"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := conflicts.CollectTrashInPlace(t, h, "o/r"); err != nil {
		t.Fatal(err)
	}
	if n := count(t, trashes, "*"); n != 0 {
		t.Fatalf("%d entries in maintenanceTrash after a trash collection with no trash directory, want none", n)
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

// TestDisjointShortCircuit checks the disjoint-path short-circuit against NewUnchangedHandler with
// exact ShortCircuitHits counts: a base rename that steals protected's edit does not short-circuit;
// a plain-M edit, an addition in a new directory and an identical-tree commit short-circuit against
// both a clean and a stale protected; and a deletion on a base with conflict-marker-size=10 is
// answered through the step-3 fallback.
func TestDisjointShortCircuit(t *testing.T) {
	t.Parallel()
	o := mergewindowtest.NewOrigin(t)
	work := o.Clone(t)

	root := o.Commit(t, work, o.SHA("main"), "short-circuit fixture root", map[string]string{
		"ren_src.txt": bodyLines("rs", nil),
		"del_me.txt":  "delete target\n",
		"plain_m.txt": bodyLines("pm", nil),
		"stale.txt":   bodyLines("stl", nil),
	})
	// Advance base: rename ren_src.txt -> ren_dst.txt and edit stale.txt line 5.
	o.Git(t, work, "checkout", "--quiet", "--detach", root)
	o.Git(t, work, "mv", "ren_src.txt", "ren_dst.txt")
	if err := os.WriteFile(filepath.Join(work, "stale.txt"), []byte(bodyLines("stl", map[int]string{5: "stl5 base"})), 0o600); err != nil {
		t.Fatal(err)
	}
	o.Git(t, work, "add", "-A")
	o.Git(t, work, "commit", "--quiet", "-m", "base with rename and stale conflict")
	baseRen := o.Git(t, work, "rev-parse", "HEAD")
	o.Push(t, work, baseRen)

	// Rename steal: M->baseRen renames ren_src->ren_dst; M->protRenSteal modifies ren_src;
	// baseRen->headRenSteal modifies ren_dst -> VerdictConflict on ren_dst.txt, NO short-circuit.
	protRenSteal := o.Commit(t, work, root, "prot modifies ren_src.txt", map[string]string{
		"ren_src.txt": bodyLines("rs", map[int]string{5: "rs5 prot"}),
	})
	headRenSteal := o.Commit(t, work, baseRen, "head modifies ren_dst.txt", map[string]string{
		"ren_dst.txt": bodyLines("rs", map[int]string{5: "rs5 head"}),
	})

	// Clean base without renames/deletions from root, so positive short-circuit cases have zero
	// deletions in M->baseClean.
	baseClean := o.Commit(t, work, root, "baseClean edits stale.txt only", map[string]string{
		"stale.txt": bodyLines("stl", map[int]string{5: "stl5 baseClean"}),
	})
	protClean := o.Commit(t, work, baseClean, "prot adds prot_only.txt", map[string]string{
		"prot_only.txt": "prot only\n",
	})
	protStale := o.Commit(t, work, root, "stale prot edits stale.txt line 5", map[string]string{
		"stale.txt": bodyLines("stl", map[int]string{5: "stl5 prot"}),
	})
	headPlainM := o.Commit(t, work, baseClean, "head edits plain_m.txt", map[string]string{
		"plain_m.txt": bodyLines("pm", map[int]string{5: "pm5 head"}),
	})
	headOwnDirA := o.Commit(t, work, baseClean, "head adds sub/added.txt", map[string]string{
		"sub/added.txt": "added\n",
	})
	// Identical-tree empty commit on baseClean.
	o.Git(t, work, "checkout", "--quiet", "--detach", baseClean)
	o.Git(t, work, "commit", "--quiet", "--allow-empty", "-m", "empty commit")
	headEmpty := o.Git(t, work, "rev-parse", "HEAD")
	o.Push(t, work, headEmpty)

	// Base with pre-existing .gitattributes conflict-marker-size=10 to also exercise Step C fallback.
	rootAttr10 := o.Commit(t, work, root, "root with conflict-marker-size=10", map[string]string{
		".gitattributes": "*.txt conflict-marker-size=10\n",
	})
	baseAttr10 := o.Commit(t, work, rootAttr10, "baseAttr10 edits stale.txt", map[string]string{
		"stale.txt": bodyLines("stl", map[int]string{5: "stl5 baseAttr10"}),
	})
	protStaleAttr10 := o.Commit(t, work, rootAttr10, "protStaleAttr10 edits stale.txt", map[string]string{
		"stale.txt": bodyLines("stl", map[int]string{5: "stl5 protAttr10"}),
	})
	o.Git(t, work, "checkout", "--quiet", "--detach", baseAttr10)
	o.Git(t, work, "rm", "--quiet", "del_me.txt")
	o.Git(t, work, "commit", "--quiet", "-m", "delete del_me.txt on baseAttr10")
	headDelAttr10 := o.Git(t, work, "rev-parse", "HEAD")
	o.Push(t, work, headDelAttr10)

	changedHandler := conflicts.NewHandler(t.TempDir(), o.URL(), 2)
	unchangedHandler := conflicts.NewUnchangedHandler(t.TempDir(), o.URL(), 2)
	changedServer := httptest.NewServer(changedHandler)
	defer changedServer.Close()
	unchangedServer := httptest.NewServer(unchangedHandler)
	defer unchangedServer.Close()
	changedClient := conflicts.NewClient(changedServer.URL, changedServer.Client())
	unchangedClient := conflicts.NewClient(unchangedServer.URL, unchangedServer.Client())

	run := func(name, base string, qs []conflicts.Question, wantHits int64, wantVerdict conflicts.Verdict) {
		t.Helper()
		for _, a := range askBoth(t, changedHandler, changedClient, unchangedClient, name, base, qs, wantHits) {
			if a.Verdict != wantVerdict {
				t.Fatalf("%s: verdict = %s, want %s (answer=%+v)", name, a.Verdict, wantVerdict, a)
			}
		}
	}

	run("rename steal must not short-circuit", baseRen, []conflicts.Question{
		{Head: headRenSteal, Protected: protRenSteal},
	}, 0, conflicts.VerdictConflict)
	run("disjoint plain M on clean and stale protected", baseClean, []conflicts.Question{
		{Head: headPlainM, Protected: protClean},
		{Head: headPlainM, Protected: protStale},
	}, 2, conflicts.VerdictClean)
	run("disjoint A in own dir on clean and stale protected", baseClean, []conflicts.Question{
		{Head: headOwnDirA, Protected: protClean},
		{Head: headOwnDirA, Protected: protStale},
	}, 2, conflicts.VerdictClean)
	run("identical-tree empty commit on clean and stale protected", baseClean, []conflicts.Question{
		{Head: headEmpty, Protected: protClean},
		{Head: headEmpty, Protected: protStale},
	}, 2, conflicts.VerdictClean)
	run("pre-existing conflict-marker-size=10 with deletion forces Step C fallback", baseAttr10, []conflicts.Question{
		{Head: headDelAttr10, Protected: protStaleAttr10},
	}, 0, conflicts.VerdictClean)
}
