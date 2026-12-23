package main

import (
	"fmt"
	"path"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"github.com/sjawhar/legion/tools/bazelci/bep"
	"github.com/sjawhar/legion/tools/bazelci/execlog"
)

type facts struct {
	tests []*testGroup
}

type testGroup struct {
	label    string
	bazelRun int32
	shard    int32
	failed   bool
}

var shardOrRun = regexp.MustCompile(`^(shard|run)_([0-9]+)_of_[0-9]+$`)

func testDir(s *execlog.Spawn) string {
	for _, suffix := range []string{"/test.outputs", "/test.xml"} {
		for _, out := range s.Outputs {
			if strings.HasSuffix(out, suffix) && strings.Contains(out, "/testlogs/") {
				return path.Dir(out)
			}
		}
	}
	return ""
}

func coordinates(dir string) (run, shard int32) {
	run, shard = 1, 1
	for _, part := range strings.Split(dir, "/") {
		if m := shardOrRun.FindStringSubmatch(part); m != nil {
			n, _ := strconv.ParseInt(m[2], 10, 32)
			if m[1] == "shard" {
				shard = int32(n)
			} else {
				run = int32(n)
			}
		}
	}
	return run, shard
}

type resultKey struct {
	label               string
	run, shard, attempt int32
}

func analyze(a *bep.Artifact) *facts {
	f := &facts{}
	results := map[resultKey][]*bep.TestResult{}
	for i := range a.Stream.TestResults {
		r := &a.Stream.TestResults[i]
		k := resultKey{r.ID.Label, r.ID.Run, r.ID.Shard, r.ID.Attempt}
		results[k] = append(results[k], r)
	}
	attempts := map[string]int32{}
	groups := map[string]*testGroup{}
	for i := range a.Log.Spawns {
		s := &a.Log.Spawns[i]
		if s.CacheHit {
			continue
		}
		if s.Mnemonic != execlog.TestRunnerMnemonic || s.IsTestXMLGeneration() {
			continue
		}
		dir := testDir(s)
		where := s.TargetLabel + "\x00" + dir
		attempts[where]++
		attempt := attempts[where]
		digest := ""
		if s.Digest != nil {
			digest = s.Digest.Hash
		}
		g := groups[where+"\x00"+digest]
		if g == nil {
			g = &testGroup{label: s.TargetLabel}
			g.bazelRun, g.shard = coordinates(dir)
			groups[where+"\x00"+digest] = g
			f.tests = append(f.tests, g)
		}
		failed := s.ExitCode != 0 || s.Status != ""
		matched := results[resultKey{s.TargetLabel, g.bazelRun, g.shard, attempt}]
		if len(matched) != 1 {
			g.failed = g.failed || failed
			continue
		}
		r := matched[0]
		if r.Status != "PASSED" && !failed {
			failed = true
		}
		for j, ref := range r.Outputs {
			if ref.Name != playwrightReport {
				continue
			}
			if why := readPlaywright(a, *r, j); why != "" {
				failed = true
			}
		}
		g.failed = g.failed || failed
	}
	return f
}

func readPlaywright(a *bep.Artifact, r bep.TestResult, output int) string {
	data, err := a.ReadReport(r, output)
	if err != nil {
		return fmt.Sprintf("its Playwright report cannot be read: %v", err)
	}
	rows, err := retriedRows(data)
	if err != nil {
		return fmt.Sprintf("its Playwright report cannot be read: %v", err)
	}
	if len(rows) == 0 {
		return ""
	}
	return "its Playwright report names a row that failed on a try: " + strings.Join(rows, "; ")
}

func plain(s string) string {
	if !strings.ContainsFunc(s, control) {
		return s
	}
	var b strings.Builder
	for _, r := range s {
		if !control(r) {
			b.WriteRune(r)
			continue
		}
		q := strconv.QuoteRune(r)
		b.WriteString(q[1 : len(q)-1])
	}
	return b.String()
}

func control(r rune) bool { return unicode.IsControl(r) || r == '\u2028' || r == '\u2029' }
