package conflicts_test

import (
	"bytes"
	"cmp"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestRollCountFollowsGitsGeometricSplit(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		weights []int64
		want    int
	}{
		{name: "no packs roll none", weights: nil, want: 0},
		{name: "a single pack rolls none", weights: []int64{7}, want: 0},
		{name: "equal packs roll all", weights: []int64{5, 5, 5, 5}, want: 4},
		{name: "small packs roll and the large one stays", weights: []int64{1, 1, 1, 1000}, want: 3},
		{name: "an exact progression rolls none", weights: []int64{10, 20, 40, 80}, want: 0},
		{name: "one light pack under a heavy one rolls none", weights: []int64{1, 100}, want: 0},
		{name: "3 and 4 roll and 100 stays", weights: []int64{3, 4, 100}, want: 2},
		{name: "the roll-up takes the next pack lighter than twice it", weights: []int64{1, 1, 3, 100}, want: 3},
		{name: "the heaviest pair out of progression rolls all", weights: []int64{10, 20, 30}, want: 3},
		{name: "a heavy pack exactly twice the roll-up stays", weights: []int64{2, 2, 8}, want: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := conflicts.RollCount(tc.weights); got != tc.want {
				t.Fatalf("RollCount(%v) = %d, want %d", tc.weights, got, tc.want)
			}
		})
	}
}

func TestTheStoreCheckHoldsTheStoreAtThePeakRate(t *testing.T) {
	t.Parallel()
	const unitsPerMinute, bytesPerMinute = 110, 270 << 20
	perUnit := int64(bytesPerMinute / unitsPerMinute)
	budget, every := conflicts.StoreBudget(), conflicts.StoreCheckEvery()
	if peak, limit := budget+every*perUnit, budget+budget/4; peak > limit {
		t.Fatalf("at %d units and %d bytes a minute, a check every %d units lets the store and trash reach %d bytes, over %d, a quarter above the budget %d", unitsPerMinute, bytesPerMinute, every, peak, limit, budget)
	}
}

//nolint:paralleltest // it sets the package variable maintainEvery.
func TestMaintenanceRollsTheSmallPacksAndKeepsTheLargeOne(t *testing.T) {
	conflicts.SetMaintainEvery(t, 1<<62)
	o := mergewindowtest.NewOrigin(t)
	work := o.Clone(t)
	main := o.SHA("main")
	commits, parent := make([]mergewindowtest.ImportedCommit, 0, 307), main
	for i := range 300 {
		commits = append(commits, mergewindowtest.ImportedCommit{Parent: parent, Message: fmt.Sprintf("deep %d", i)})
		parent = fmt.Sprintf("#%d", i)
	}
	for i := range 6 {
		commits = append(commits, mergewindowtest.ImportedCommit{Parent: parent, Message: fmt.Sprintf("later %d", i)})
	}
	commits = append(commits, mergewindowtest.ImportedCommit{Parent: parent, Message: "fetched after the pass"})
	shas := o.Import(t, work, commits...)
	deep := append([]string{main}, shas[:300]...)
	tip := deep[len(deep)-1]
	later, unfetched := shas[300:306:306], shas[306]
	o.Push(t, work, append(append(deep[1:], later...), unfetched)...)

	gitDir := t.TempDir()
	clone := filepath.Join(gitDir, "o", "r")
	packDir := filepath.Join(clone, "objects", "pack")
	promisorGit := func(args ...string) string {
		t.Helper()
		config := []string{"-c", "remote.origin.url=" + o.URL() + "/o/r.git", "-c", "remote.origin.promisor=true", "-c", "remote.origin.partialclonefilter=blob:none", "-c", "protocol.file.allow=always"}
		return o.Git(t, clone, append(config, args...)...)
	}
	h := conflicts.NewHandler(gitDir, o.URL(), 2)
	t.Cleanup(func() {
		testwait.Returns(t, "every maintenance pass of h, the handler on the clone, to end", func() { conflicts.WaitMaintenance(h) })
	})
	server := httptest.NewServer(h)
	t.Cleanup(server.Close)
	client := conflicts.NewClient(server.URL, server.Client())
	forward := func(sha string) {
		t.Helper()
		r, err := client.ForwardMerges(t.Context(), conflicts.ForwardMergeRequest{Repo: "o/r", Base: main, Pairs: []conflicts.ForwardMergePair{{From: sha, To: sha}}})
		if err != nil {
			t.Fatal(err)
		}
		if r.Answers[0].Error != "" {
			t.Fatalf("pair %s: %s", sha, r.Answers[0].Error)
		}
	}
	questions := []conflicts.Question{
		{Head: o.SHA("m_conflict"), Protected: o.SHA("p11")},
		{Head: o.SHA("m_moved"), Protected: o.SHA("p12")},
		{Head: o.SHA("m_samename"), Protected: o.SHA("p17")},
		{Head: o.SHA("m_apart"), Protected: o.SHA("p12")},
	}

	forward(tip)
	first := clonePacks(t, packDir)
	if len(first) != 1 {
		t.Fatalf("the first fetch left %d packs, want 1", len(first))
	}
	large := slices.Collect(maps.Keys(first))[0]
	for _, q := range questions {
		askAll(t, client, main, q)
	}
	for _, sha := range append(later, o.SHA("p14")) {
		forward(sha)
	}
	before := clonePacks(t, packDir)
	checkPromisors(t, packDir, before)
	small := make(map[string]bool)
	for stem := range before {
		if stem != large {
			small[stem] = true
		}
	}
	if len(small) < 2 {
		t.Fatalf("the later fetches left %d small packs, so this test cannot see a pass roll them", len(small))
	}
	if rolled := rolledPacks(before); !maps.Equal(rolled, small) {
		t.Fatalf("the pass's rule rolls %v of the packs, want the small ones %v", rolled, small)
	}

	if err := conflicts.MaintainAfter(h, "o/r", 1); err != nil {
		t.Fatal(err)
	}
	forward(main)
	testwait.Returns(t, "every maintenance pass of h, including the pass forward(main) started at MaintainAfter's threshold, to end before Stats reads them", func() { conflicts.WaitMaintenance(h) })
	st, ok := conflicts.Stats(h, "o/r")
	if !ok || len(st.Maintenance) != 1 || st.Maintenance[0].Error != "" {
		t.Fatalf("maintenance stats = %+v (ok=%v), want 1 pass with no error", st.Maintenance, ok)
	}
	if c := st.Git["pack-objects"]; c.Calls != 1 {
		t.Fatalf("git pack-objects stats %+v, want the pass's one roll-up", c)
	}

	after := clonePacks(t, packDir)
	promisorGit("fsck", "--connectivity-only")
	checkPromisors(t, packDir, after)
	if p, ok := after[large]; !ok || !os.SameFile(p.info, first[large].info) {
		t.Fatalf("the large pack %s after the pass: present %v, want the same file", large, ok)
	}
	checkRemoved(t, packDir, small)
	added := addedPacks(after, before)
	if len(added) != 1 {
		t.Fatalf("the pass added packs %v, want one", added)
	}
	checkRollUp(t, after[added[0]], before, small)

	lacked := o.Git(t, work, "rev-parse", main+":o.txt")
	for stem, p := range after {
		if p.objects[lacked] || p.objects[unfetched] {
			t.Fatalf("pack %s holds blob %s or commit %s, so this test cannot see git fetch them", stem, lacked, unfetched)
		}
	}
	if got := promisorGit("cat-file", "-t", lacked); got != "blob" {
		t.Fatalf("git cat-file -t of the blob the clone lacked: %q, want blob", got)
	}
	promisorGit("fetch", "--no-tags", "--no-write-fetch-head", "--filter=blob:none", "origin", unfetched)
	promisorGit("merge-tree", "--write-tree", o.SHA("m_moved"), o.SHA("m_apart"))

	unchangedServer := httptest.NewServer(conflicts.NewUnchangedHandler(t.TempDir(), o.URL(), 2))
	t.Cleanup(unchangedServer.Close)
	wantAnswers := askAll(t, conflicts.NewClient(unchangedServer.URL, unchangedServer.Client()), main, questions...)
	o.MoveAway(t)
	fresh := conflicts.NewHandler(gitDir, o.URL(), 2)
	t.Cleanup(func() {
		testwait.Returns(t, "every maintenance pass of fresh, the handler on the maintained clone alone, to end", func() { conflicts.WaitMaintenance(fresh) })
	})
	freshServer := httptest.NewServer(fresh)
	t.Cleanup(freshServer.Close)
	got := askAll(t, conflicts.NewClient(freshServer.URL, freshServer.Client()), main, questions...)
	if !answersEqual(got, wantAnswers) {
		t.Fatalf("answers from the maintained clone alone:\n  got:  %+v\n  want: %+v", got, wantAnswers)
	}
}

//nolint:paralleltest // it sets the package variable maintainEvery.
func TestMaintenancePassMovesPackRemnantsAside(t *testing.T) {
	conflicts.SetMaintainEvery(t, 1<<62)
	o := mergewindowtest.NewOrigin(t)
	main := o.SHA("main")
	gitDir := t.TempDir()
	packDir := filepath.Join(gitDir, "o", "r", "objects", "pack")
	h := conflicts.NewHandler(gitDir, o.URL(), 1)
	t.Cleanup(func() { conflicts.WaitMaintenance(h) })
	server := httptest.NewServer(h)
	t.Cleanup(server.Close)
	client := conflicts.NewClient(server.URL, server.Client())
	forward := func() {
		t.Helper()
		r, err := client.ForwardMerges(t.Context(), conflicts.ForwardMergeRequest{Repo: "o/r", Base: main, Pairs: []conflicts.ForwardMergePair{{From: main, To: main}}})
		if err != nil {
			t.Fatal(err)
		}
		if r.Answers[0].Error != "" {
			t.Fatalf("pair %s: %s", main, r.Answers[0].Error)
		}
	}
	forward()
	before := clonePacks(t, packDir)
	if len(before) != 1 {
		t.Fatalf("the first fetch left %d packs, want 1, which a pass does not roll", len(before))
	}
	remnant := filepath.Join(packDir, "pack-"+strings.Repeat("a", 40))
	writing := filepath.Join(packDir, "pack-"+strings.Repeat("b", 40))
	gone := []string{remnant + ".pack", remnant + ".rev", remnant + ".promisor"}
	for _, prefix := range []string{"tmp_pack_", "tmp_idx_", "tmp_rev_"} {
		gone = append(gone, filepath.Join(packDir, prefix+"abc123"))
	}
	kept := []string{writing + ".pack", writing + ".keep"}
	for _, path := range append(gone, kept...) {
		if err := os.WriteFile(path, []byte("remnant"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	if err := conflicts.MaintainAfter(h, "o/r", 1); err != nil {
		t.Fatal(err)
	}
	forward()
	conflicts.WaitMaintenance(h)
	st, ok := conflicts.Stats(h, "o/r")
	if !ok || len(st.Maintenance) != 1 || st.Maintenance[0].Error != "" {
		t.Fatalf("maintenance stats = %+v (ok=%v), want 1 pass with no error", st.Maintenance, ok)
	}
	for _, path := range gone {
		if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("remnant %s after the pass: %v, want it gone", filepath.Base(path), err)
		}
	}
	for _, path := range kept {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("file %s of a pack with a .keep after the pass: %v, want it kept", filepath.Base(path), err)
		}
	}
	after := clonePacks(t, packDir)
	checkPromisors(t, packDir, after)
	if !maps.EqualFunc(after, before, func(a, b clonePack) bool { return os.SameFile(a.info, b.info) && maps.Equal(a.objects, b.objects) }) {
		t.Fatalf("the clone's packs after the pass: %v, want the same files as before: %v", slices.Sorted(maps.Keys(after)), slices.Sorted(maps.Keys(before)))
	}
}

//nolint:paralleltest // it sets the package variables maintainEvery, storeBudget, storeCheckEvery and the pack limits.
func TestDiskAndPacksStayBounded(t *testing.T) {
	for _, tc := range []struct {
		name  string
		moves bool
		packs bool
	}{
		{name: "the base stays still"},
		{name: "the base moves each pass", moves: true},
		{name: "only the packs pile up", packs: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conflicts.SetMaintainEvery(t, 1<<62)
			conflicts.SetStoreCheckEvery(t, 1)
			conflicts.SetStoreBudget(t, 1<<40)
			conflicts.SetPackLimits(t, 1<<30, 1<<30)
			o := mergewindowtest.NewOrigin(t)
			work := o.Clone(t)
			base := o.SHA("main")
			gitDir := t.TempDir()
			clone := filepath.Join(gitDir, "o", "r")
			h := conflicts.NewHandler(gitDir, o.URL(), 2)
			t.Cleanup(func() { conflicts.WaitMaintenance(h) })
			server := httptest.NewServer(h)
			t.Cleanup(server.Close)
			client := conflicts.NewClient(server.URL, server.Client())
			unchanged := conflicts.NewUnchangedHandler(t.TempDir(), o.URL(), 2)
			t.Cleanup(func() { conflicts.WaitMaintenance(unchanged) })
			oracle := httptest.NewServer(unchanged)
			t.Cleanup(oracle.Close)
			oracleClient := conflicts.NewClient(oracle.URL, oracle.Client())

			measure := func() (derived int64, packs int) {
				t.Helper()
				conflicts.WaitMaintenance(h)
				loose, err := filepath.Glob(filepath.Join(clone, "objects", "[0-9a-f][0-9a-f]"))
				if err != nil {
					t.Fatal(err)
				}
				for _, dir := range append(loose, filepath.Join(clone, "comparison-objects"), filepath.Join(clone, "maintenance-trash")) {
					derived += diskUse(t, dir)
				}
				return derived, packFiles(t, clone)
			}
			pass := func(n int) {
				t.Helper()
				if tc.moves && n > 0 {
					base = o.Commit(t, work, base, fmt.Sprintf("main %d", n), map[string]string{fmt.Sprintf("main/%d.txt", n): "main\n"})
				}
				shared := fmt.Sprintf("shared/%d.txt", n)
				protected := o.Commit(t, work, base, fmt.Sprintf("protected %d", n), map[string]string{
					shared: "protected\n", fmt.Sprintf("pkg/p%d/protected/f.txt", n): "protected\n"})
				questions := make([]conflicts.Question, 4)
				for k := range questions {
					files := map[string]string{fmt.Sprintf("pkg/p%d/h%d/f.txt", n, k): fmt.Sprintf("head %d %d\n", n, k)}
					if k%2 == 0 {
						files[shared] = fmt.Sprintf("head %d\n", k)
					}
					questions[k] = conflicts.Question{Head: o.Commit(t, work, base, fmt.Sprintf("head %d %d", n, k), files), Protected: protected}
				}
				got := askAll(t, client, base, questions...)
				if want := askAll(t, oracleClient, base, questions...); !answersEqual(got, want) {
					t.Fatalf("answers of pass %d: %+v, want the unchanged worker's %+v", n, got, want)
				}
			}

			pass(0)
			firstDerived, firstPacks := measure()
			pass(1)
			secondDerived, secondPacks := measure()
			perPass, packsPerPass := secondDerived-firstDerived, secondPacks-firstPacks
			if perPass <= 0 || packsPerPass <= 0 {
				t.Fatalf("the comparisons derived %d bytes and the clone held %d packs after one pass, and %d bytes and %d packs after two, so this test cannot see them grow", firstDerived, firstPacks, secondDerived, secondPacks)
			}
			if tc.packs {
				conflicts.SetPackLimits(t, 2*packsPerPass, secondPacks)
			} else {
				conflicts.SetStoreBudget(t, 2*perPass)
			}
			derivedBound, packsBound := secondDerived+3*perPass, secondPacks+3*packsPerPass
			const passes = 12
			mostDerived, mostPacks := secondDerived, secondPacks
			for n := 2; n < passes; n++ {
				pass(n)
				derived, packs := measure()
				mostDerived, mostPacks = max(mostDerived, derived), max(mostPacks, packs)
			}
			if (!tc.packs && mostDerived > derivedBound) || mostPacks > packsBound {
				t.Fatalf("over %d passes the comparisons derived %d bytes and the clone held %d packs at most, one pass adding %d bytes and %d packs: want at most %d bytes and %d packs, those after two passes and three passes' worth", passes, mostDerived, mostPacks, perPass, packsPerPass, derivedBound, packsBound)
			}
			st, _ := conflicts.Stats(h, "o/r")
			if tc.packs {
				if !slices.ContainsFunc(st.Maintenance, func(p conflicts.MaintenancePass) bool { return p.Error == "" }) {
					t.Fatalf("maintenance passes %+v, want one with no error", st.Maintenance)
				}
				return
			}
			if !slices.ContainsFunc(st.Maintenance, func(p conflicts.MaintenancePass) bool { return p.DroppedStore && p.Error == "" }) {
				t.Fatalf("maintenance passes %+v, want one that dropped the comparison store with no error", st.Maintenance)
			}
		})
	}
}

func diskUse(t *testing.T, dir string) int64 {
	t.Helper()
	var used int64
	err := filepath.WalkDir(dir, func(_ string, entry fs.DirEntry, err error) error {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		stat, ok := info.Sys().(*syscall.Stat_t)
		if !ok {
			return fmt.Errorf("%s has no stat", info.Name())
		}
		used += stat.Blocks * 512
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return used
}

func packFiles(t *testing.T, dir string) int {
	t.Helper()
	n := 0
	err := filepath.WalkDir(dir, func(path string, _ fs.DirEntry, err error) error {
		if err == nil && strings.HasSuffix(path, ".pack") {
			n++
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return n
}
func askAll(t *testing.T, client *conflicts.Client, base string, qs ...conflicts.Question) []conflicts.Answer {
	t.Helper()
	r, err := client.Conflicts(t.Context(), conflicts.Request{Repo: "o/r", Base: base, Questions: qs})
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range r.Answers {
		if a.Verdict == conflicts.VerdictError {
			t.Fatalf("question failed: %+v", a)
		}
	}
	return r.Answers
}

type clonePack struct {
	info    os.FileInfo
	objects map[string]bool
}

func clonePacks(t *testing.T, packDir string) map[string]clonePack {
	t.Helper()
	idxs, err := fs.Glob(os.DirFS(packDir), "pack-*.idx")
	if err != nil {
		t.Fatal(err)
	}
	packs := make(map[string]clonePack, len(idxs))
	for _, idx := range idxs {
		stem := strings.TrimSuffix(filepath.Base(idx), ".idx")
		info, err := os.Stat(filepath.Join(packDir, stem+".pack"))
		if err != nil {
			t.Fatal(err)
		}
		packs[stem] = clonePack{info: info, objects: idxObjectNames(t, filepath.Join(packDir, idx))}
	}
	return packs
}

func idxObjectNames(t *testing.T, idx string) map[string]bool {
	t.Helper()
	data, err := os.ReadFile(idx)
	if err != nil {
		t.Fatal(err)
	}
	const header = 8 + 256*4
	if len(data) < header || !bytes.Equal(data[:4], []byte{0xff, 't', 'O', 'c'}) || binary.BigEndian.Uint32(data[4:8]) != 2 {
		t.Fatalf("%s is no version-2 pack index", idx)
	}
	n := int(binary.BigEndian.Uint32(data[header-4 : header]))
	if len(data) < header+20*n {
		t.Fatalf("%s lists %d objects and holds fewer names", idx, n)
	}
	names := make(map[string]bool, n)
	for i := range n {
		names[hex.EncodeToString(data[header+20*i:header+20*(i+1)])] = true
	}
	return names
}

func checkPromisors(t *testing.T, packDir string, packs map[string]clonePack) {
	t.Helper()
	for stem := range packs {
		if _, err := os.Stat(filepath.Join(packDir, stem+".promisor")); err != nil {
			t.Fatalf("pack %s has no .promisor: %v", stem, err)
		}
	}
}

func checkRemoved(t *testing.T, packDir string, stems map[string]bool) {
	t.Helper()
	for stem := range stems {
		for _, ext := range []string{".pack", ".idx", ".rev", ".promisor", ".bitmap", ".mtimes"} {
			if _, err := os.Stat(filepath.Join(packDir, stem+ext)); !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("rolled pack file %s%s after the pass: %v, want it gone", stem, ext, err)
			}
		}
	}
}

func checkRollUp(t *testing.T, got clonePack, packs map[string]clonePack, rolled map[string]bool) {
	t.Helper()
	want := make(map[string]bool)
	for stem := range rolled {
		maps.Copy(want, packs[stem].objects)
	}
	for stem, p := range packs {
		if !rolled[stem] {
			maps.DeleteFunc(want, func(oid string, _ bool) bool { return p.objects[oid] })
		}
	}
	if !maps.Equal(got.objects, want) {
		t.Fatalf("the new pack holds %d objects, want the %d of the rolled packs that no other pack holds", len(got.objects), len(want))
	}
}

func addedPacks(after, before map[string]clonePack) []string {
	var added []string
	for stem := range after {
		if _, ok := before[stem]; !ok {
			added = append(added, stem)
		}
	}
	slices.Sort(added)
	return added
}

func rolledPacks(packs map[string]clonePack) map[string]bool {
	stems := slices.Sorted(maps.Keys(packs))
	slices.SortStableFunc(stems, func(a, b string) int { return cmp.Compare(len(packs[a].objects), len(packs[b].objects)) })
	weights := make([]int64, len(stems))
	for i, stem := range stems {
		weights[i] = int64(len(packs[stem].objects))
	}
	rolled := make(map[string]bool)
	for _, stem := range stems[:conflicts.RollCount(weights)] {
		rolled[stem] = true
	}
	return rolled
}

// TestEndMaintenanceEndsAPassWhoseGitWaits: EndMaintenance ends a maintenance pass whose git command
// waits, here for the lock of the repository's packed refs, so a tool that stops waits for no pass.
//
//nolint:paralleltest // it sets the package variable maintainEvery.
func TestEndMaintenanceEndsAPassWhoseGitWaits(t *testing.T) {
	if _, err := os.Stat("/proc/self/cmdline"); err != nil {
		t.Skipf("this test requires Linux process information in /proc: %v", err)
	}
	conflicts.SetMaintainEvery(t, 1<<62)
	o := mergewindowtest.NewOrigin(t)
	main := o.SHA("main")
	gitDir := t.TempDir()
	h := conflicts.NewHandler(gitDir, o.URL(), 1)
	t.Cleanup(func() { conflicts.WaitMaintenance(h) })
	server := httptest.NewServer(h)
	t.Cleanup(server.Close)
	client := conflicts.NewClient(server.URL, server.Client())
	forward := func() {
		t.Helper()
		r, err := client.ForwardMerges(t.Context(), conflicts.ForwardMergeRequest{Repo: "o/r", Base: main, Pairs: []conflicts.ForwardMergePair{{From: main, To: main}}})
		if err != nil {
			t.Fatal(err)
		}
		if r.Answers[0].Error != "" {
			t.Fatalf("pair %s: %s", main, r.Answers[0].Error)
		}
	}
	forward()
	repository := filepath.Join(gitDir, "o", "r")
	o.Git(t, repository, "config", "--file", filepath.Join(repository, "config"), "core.packedRefsTimeout", "-1")
	lock := filepath.Join(repository, "packed-refs.lock")
	if err := os.WriteFile(lock, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(lock) })
	if err := conflicts.MaintainAfter(h, "o/r", 1); err != nil {
		t.Fatal(err)
	}
	forward()
	testwait.Until(t, "the pass's git pack-refs, which waits for the lock", func() ([]string, bool) {
		waiting, _ := processesNaming("pack-refs")
		return waiting, len(waiting) > 0
	})
	conflicts.EndMaintenance(h)
	ended := make(chan struct{})
	go func() {
		conflicts.WaitMaintenance(h)
		close(ended)
	}()
	if _, done := testwait.Within(ended, 30*time.Second); !done {
		t.Fatal("the maintenance pass, whose git waits for the lock of the packed refs, had not ended 30s after EndMaintenance")
	}
	if st, ok := conflicts.Stats(h, "o/r"); !ok || len(st.Maintenance) != 1 || st.Maintenance[0].Error == "" {
		t.Fatalf("maintenance stats = %+v (ok=%v), want 1 pass that EndMaintenance ended", st.Maintenance, ok)
	}
}

// TestNoMaintenancePassStartsAfterEndMaintenance: once EndMaintenance has returned, a request whose
// work makes a pass due starts none, so a wait for the passes that follows it while requests still
// run has no pass added to it.
func TestNoMaintenancePassStartsAfterEndMaintenance(t *testing.T) {
	t.Parallel()
	o := mergewindowtest.NewOrigin(t)
	main := o.SHA("main")
	h := conflicts.NewHandler(t.TempDir(), o.URL(), 1)
	t.Cleanup(func() { conflicts.WaitMaintenance(h) })
	server := httptest.NewServer(h)
	t.Cleanup(server.Close)
	client := conflicts.NewClient(server.URL, server.Client())
	forward := func() {
		t.Helper()
		r, err := client.ForwardMerges(t.Context(), conflicts.ForwardMergeRequest{Repo: "o/r", Base: main, Pairs: []conflicts.ForwardMergePair{{From: main, To: main}}})
		if err != nil {
			t.Fatal(err)
		}
		if r.Answers[0].Error != "" {
			t.Fatalf("pair %s: %s", main, r.Answers[0].Error)
		}
	}
	forward()
	conflicts.EndMaintenance(h)
	if err := conflicts.MaintainAfter(h, "o/r", 1); err != nil {
		t.Fatal(err)
	}
	forward()
	conflicts.WaitMaintenance(h)
	if st, ok := conflicts.Stats(h, "o/r"); !ok || len(st.Maintenance) != 0 {
		t.Fatalf("maintenance stats = %+v (ok=%v), want no pass after EndMaintenance", st.Maintenance, ok)
	}
}
