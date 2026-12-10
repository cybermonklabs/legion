package api

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The text and filenames below match the captured Go atomic-coverage shapes. Directory tests
// exercise cardinality before conversion; their file payloads are not coverage data.
const judgmentAtomicProfile = `mode: atomic
example.org/coveragefixture/main.go:10.2,11.25 2 1
example.org/coveragefixture/main.go:12.3,13.1 1 7
example.org/coveragefixture/main.go:14.2,14.14 1 1
example.org/coveragefixture/main.go:18.2,18.23 1 0
example.org/coveragefixture/main.go:19.3,19.46 1 0
example.org/coveragefixture/main.go:21.2,21.49 1 0
example.org/coveragefixture/main.go:22.3,22.13 1 0
example.org/coveragefixture/main.go:24.2,25.58 2 1
example.org/coveragefixture/main.go:26.3,26.13 1 0
example.org/coveragefixture/main.go:28.2,28.62 1 1
example.org/coveragefixture/main.go:29.3,29.13 1 0
example.org/coveragefixture/main.go:31.2,31.35 1 0
`

func TestParseJudgmentCoverProfile(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, profile, wantError string
		total, busiest           uint64
	}{
		{name: "captured atomic", profile: judgmentAtomicProfile, total: 13, busiest: 7},
		{name: "set mode", profile: strings.Replace(judgmentAtomicProfile, "mode: atomic", "mode: set", 1), wantError: "mode: atomic"},
		{name: "count mode", profile: strings.Replace(judgmentAtomicProfile, "mode: atomic", "mode: count", 1), wantError: "mode: atomic"},
		{name: "missing header", profile: strings.TrimPrefix(judgmentAtomicProfile, "mode: atomic\n"), wantError: "mode: atomic"},
		{name: "empty", wantError: "missing"},
		{name: "header alone", profile: "mode: atomic\n", wantError: "zero statements"},
		{name: "zero counts", profile: "mode: atomic\nfixture.go:1.1,2.1 2 0\n", wantError: "zero statements"},
		{name: "malformed line", profile: "mode: atomic\nnot a block\n", wantError: "malformed"},
		{name: "malformed location", profile: "mode: atomic\nfixture.go:1,2 2 1\n", wantError: "malformed"},
		{name: "extra field", profile: "mode: atomic\nfixture.go:1.1,2.1 2 1 extra\n", wantError: "malformed"},
		{name: "blank line", profile: "mode: atomic\n\n", wantError: "malformed"},
		{name: "second header", profile: judgmentAtomicProfile + "mode: atomic\n", wantError: "malformed"},
		{name: "invalid statements", profile: "mode: atomic\nfixture.go:1.1,2.1 nope 1\n", wantError: "invalid statements or count"},
		{name: "invalid count", profile: "mode: atomic\nfixture.go:1.1,2.1 2 nope\n", wantError: "invalid statements or count"},
		{name: "negative count", profile: "mode: atomic\nfixture.go:1.1,2.1 2 -1\n", wantError: "invalid statements or count"},
		{name: "signed count", profile: "mode: atomic\nfixture.go:1.1,2.1 2 +1\n", wantError: "invalid statements or count"},
		{name: "below wrap guard", profile: "mode: atomic\nfixture.go:1.1,2.1 1 2147483647\n", total: countedJudgmentBlockLimit - 1, busiest: countedJudgmentBlockLimit - 1},
		{name: "captured boundary mutation", profile: strings.Replace(judgmentAtomicProfile, "12.3,13.1 1 7", "12.3,13.1 1 2147483648", 1), wantError: "wrap guard 2147483648"},
		{name: "above wrap guard", profile: "mode: atomic\nfixture.go:1.1,2.1 1 4294967295\n", wantError: "wrap guard"},
		{name: "total overflow", profile: "mode: atomic\nfixture.go:1.1,2.1 18446744073709551615 2\n", wantError: "overflows"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			total, busiest, err := parseJudgmentCoverProfile(strings.NewReader(test.profile))
			if test.wantError != "" {
				if err == nil || !strings.Contains(err.Error(), test.wantError) {
					t.Fatalf("parse profile: total=%d busiest=%d err=%v, want error containing %q", total, busiest, err, test.wantError)
				}
				return
			}
			if err != nil || total != test.total || busiest != test.busiest {
				t.Fatalf("parse profile: total=%d busiest=%d err=%v, want total=%d busiest=%d", total, busiest, err, test.total, test.busiest)
			}
		})
	}
}

func TestJudgmentWorkDifference(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name                string
		built, walked, want uint64
	}{
		{name: "positive", built: 13, walked: 20, want: 7},
		{name: "zero baseline", walked: 13},
		{name: "zero judgment", built: 13, walked: 13},
		{name: "shrink", built: 20, walked: 13},
		{name: "both zero"},
		{name: "zero walked", built: 13},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			work, err := judgmentWorkDifference(test.built, test.walked)
			if test.want == 0 {
				if err == nil || !strings.Contains(err.Error(), "want walked > built > 0") {
					t.Fatalf("difference(%d, %d) = %d, %v; want a zero/shrink refusal", test.built, test.walked, work, err)
				}
				return
			}
			if err != nil || work != test.want {
				t.Fatalf("difference(%d, %d) = %d, %v; want %d", test.built, test.walked, work, err, test.want)
			}
		})
	}
}

func TestCheckJudgmentCoverDir(t *testing.T) {
	t.Parallel()
	const meta = "covmeta.48d31808a4d2db04f9aaa57c9a5aab07"
	const first = "covcounters.48d31808a4d2db04f9aaa57c9a5aab07.3253.1796744192091679415"
	const second = "covcounters.48d31808a4d2db04f9aaa57c9a5aab07.3260.1796744192098870644"
	const otherMeta = "covmeta.58d31808a4d2db04f9aaa57c9a5aab07"
	for _, test := range []struct {
		name  string
		files []string
		valid bool
	}{
		{name: "captured one", files: []string{meta, first}, valid: true},
		{name: "captured two", files: []string{meta, second}, valid: true},
		{name: "unrelated file", files: []string{meta, first, "notes.txt"}, valid: true},
		{name: "captured multiple", files: []string{meta, first, second}},
		{name: "missing counter", files: []string{meta}},
		{name: "missing metadata", files: []string{first}},
		{name: "multiple metadata", files: []string{meta, otherMeta, first}},
		{name: "multiple both", files: []string{meta, otherMeta, first, second}},
		{name: "empty"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			for _, name := range test.files {
				if err := os.WriteFile(filepath.Join(dir, name), nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			err := checkJudgmentCoverDir(dir)
			if test.valid {
				if err != nil {
					t.Fatalf("one metadata/counter pair was refused: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), "exactly one covmeta.* and one covcounters.*") {
				t.Fatalf("check coverage directory: %v; want a cardinality refusal", err)
			}
			if _, _, err := readJudgmentCoverDir(dir); err == nil || !strings.Contains(err.Error(), "exactly one covmeta.* and one covcounters.*") {
				t.Fatalf("read coverage directory: %v; want a refusal before conversion", err)
			}
		})
	}
}

func TestCheckJudgmentCoverDirRefusesANonFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "covmeta.48d31808a4d2db04f9aaa57c9a5aab07"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, _, err := readJudgmentCoverDir(dir); err == nil || !strings.Contains(err.Error(), "not a regular file") {
		t.Fatalf("read coverage directory: %v; want a non-file refusal", err)
	}
}
