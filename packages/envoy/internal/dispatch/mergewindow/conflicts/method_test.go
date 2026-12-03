package conflicts_test

import (
	"fmt"
	"net/http/httptest"
	"os"
	"os/exec"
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
	for _, head := range []string{o.SHA("m_new"), o.SHA("m_conflict"), o.SHA("m_moved"), headO5} {
		for _, prot := range []string{o.SHA("p11"), o.SHA("p12")} {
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
	root := t.TempDir()
	home := t.TempDir()
	gitRun := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "git", append([]string{"-c", "user.name=CI test", "-c", "user.email=ci-test@example.com"}, args...)...)
		cmd.Dir = dir
		cmd.Env = []string{
			"HOME=" + home,
			"GIT_CONFIG_NOSYSTEM=1",
			"GIT_CONFIG_GLOBAL=/dev/null",
			"GIT_TERMINAL_PROMPT=0",
			"GIT_AUTHOR_DATE=2000-01-01T00:00:00Z",
			"GIT_COMMITTER_DATE=2000-01-01T00:00:00Z",
			"GIT_CONFIG_COUNT=1",
			"GIT_CONFIG_KEY_0=protocol.file.allow",
			"GIT_CONFIG_VALUE_0=always",
		}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	originRepo := filepath.Join(root, "server", "o", "r.git")
	if err := os.MkdirAll(filepath.Dir(originRepo), 0o700); err != nil {
		t.Fatal(err)
	}
	gitRun(root, "init", "--bare", "--quiet", originRepo)
	gitRun(originRepo, "config", "uploadpack.allowFilter", "true")
	gitRun(originRepo, "config", "uploadpack.allowAnySHA1InWant", "true")

	work := filepath.Join(root, "work")
	gitRun(root, "init", "--quiet", "-b", "main", work)
	commit := func(parent, msg string, files map[string]string) string {
		t.Helper()
		if parent != "" {
			gitRun(work, "checkout", "--quiet", "--detach", parent)
		}
		for name, content := range files {
			if err := os.WriteFile(filepath.Join(work, name), []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		gitRun(work, "add", "-A")
		gitRun(work, "commit", "--quiet", "-m", msg)
		sha := gitRun(work, "rev-parse", "HEAD")
		gitRun(work, "push", "--quiet", originRepo, sha+":refs/fixture/"+sha)
		return sha
	}
	base := commit("", "base", map[string]string{"a.txt": "base\n", "b.txt": "base\n"})
	headA := commit(base, "headA", map[string]string{"a.txt": "headA\n"})
	headB := commit(base, "headB", map[string]string{"b.txt": "headB\n"})
	protA := commit(base, "protA", map[string]string{"a.txt": "protA\n"})
	protB := commit(base, "protB", map[string]string{"b.txt": "protB\n"})

	originURL := "file://" + filepath.Join(root, "server")
	changedHandler := conflicts.NewHandler(t.TempDir(), originURL, 2)
	unchangedHandler := conflicts.NewUnchangedHandler(t.TempDir(), originURL, 2)
	changedServer := httptest.NewServer(changedHandler)
	defer changedServer.Close()
	unchangedServer := httptest.NewServer(unchangedHandler)
	defer unchangedServer.Close()
	changedClient := conflicts.NewClient(changedServer.URL, changedServer.Client())
	unchangedClient := conflicts.NewClient(unchangedServer.URL, unchangedServer.Client())

	// First request lands headA and headB, then triggers maintenance (clearing kept landings
	// and deleting loose objects).
	req1 := conflicts.Request{Repo: "o/r", Base: base, Questions: []conflicts.Question{
		{Head: headA, Protected: protA},
		{Head: headB, Protected: protB},
	}}
	// Second request asks the same heads against different protected heads (missing the answer
	// cache, so it must re-land after maintenance rather than reusing deleted loose SHAs).
	req2 := conflicts.Request{Repo: "o/r", Base: base, Questions: []conflicts.Question{
		{Head: headA, Protected: protB},
		{Head: headB, Protected: protA},
	}}

	for _, req := range []conflicts.Request{req1, req2} {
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
	// Each request had 2 heads, and maintenance cleared kept landings between them, so at least 4
	// landings had to be computed.
	if misses := conflicts.LandingMisses(changedHandler); misses < 4 {
		t.Fatalf("LandingMisses = %d, want >= 4 after maintenance cleared kept landings", misses)
	}
}
