package main

import (
	"path/filepath"
	"strings"
	"testing"
)

// shellWords splits a captured command line into its words as sh does, for the two forms the
// captures use: bare words and single-quoted ones.
func shellWords(t *testing.T, line string) []string {
	t.Helper()
	var words []string
	var word strings.Builder
	inWord, quoted := false, false
	for _, c := range line {
		switch {
		case quoted && c == '\'':
			quoted = false
		case quoted:
			word.WriteRune(c)
		case c == '\'':
			quoted, inWord = true, true
		case c == ' ':
			if inWord {
				words = append(words, word.String())
				word.Reset()
				inWord = false
			}
		default:
			word.WriteRune(c)
			inWord = true
		}
	}
	if quoted {
		t.Fatalf("the command line %q ends inside a quote", line)
	}
	if inWord {
		words = append(words, word.String())
	}
	return words
}

// Each file of testdata/ls-remote is the git ls-remote of one pinned release, captured from GitHub:
// its first line is `# command: ` and the command as it was run, and the rest is what that command
// printed. Each command must be the one the capture's pins make for a source, and what it printed
// must resolve to the commit the tag names.
func TestEachCapturedListingIsOfTheCommandAPinMakesAndNamesItsCommit(t *testing.T) {
	commands := map[string]source{}
	for _, req := range requests(capturePins(t)) {
		argv := append([]string{"git"}, lsRemoteArgs(githubGit, req.source)...)
		commands[strings.Join(argv, "\x00")] = req.source
	}
	for _, tc := range []struct{ file, commit string }{
		// Lightweight tags: the tag's ref names the commit.
		{"agent-browser.txt", "f0a98351ec920bd826b22c98dacf8414f04b9832"},
		{"bazel.txt", "b8ba1a3e027f566d2b22b9a51d2f946cadc9830d"},
		{"bazelisk.txt", "43cabd11b48d031f12a56648f19ca486289b0ed2"},
		{"bun.txt", "38afee6c84fcf48c0edb2466aa4b27d287a59c30"},
		{"codegraph.txt", "461a5d87a873a4932997cd9a49042ab30e45a675"},
		{"gh-stack.txt", "2a49e6751238633db504655d8a8eba3e433e827d"},
		{"gh.txt", "402901daf95f1035868ff9b3ca73ed4e5a9c9e5c"},
		{"go.txt", "2aae1000ea1d4b28923b96db28acf4e3b99d6aff"},
		{"gopls.txt", "014f87ff5c01915bc90f4f11a6bb8aea3e0edbd7"},
		{"jj.txt", "c3e850bd1a43e06b73f9117ab4041de5d3b81b46"},
		{"jq.txt", "71c2ab509a8628dbbad4bc7b3f98a64aa90d3297"},
		{"omp.txt", "9ae88b95e9db0d1397f246a775e50448b29d4e40"},
		{"uv.txt", "46776a95d6686ac0160c10611327ce491e6b202f"},
		// Annotated tags: the tag's ref names the tag object, and the ref with ^{} the commit it
		// peels to.
		{"aws-cli.txt", "8ec9935315e00e3ce674a865cd08f519eee1baaf"},
		{"kubectl.txt", "329000efd0b26bd78155e51e4df449130f0fca00"},
		{"mise.txt", "8f5a3038658698c574b067da9d27ee57dea7a93f"},
		{"yq.txt", "c445872bc57a912fb752f753abb620fd249f8f09"},
	} {
		t.Run(tc.file, func(t *testing.T) {
			first, out, _ := strings.Cut(readFile(t, filepath.Join("testdata", "ls-remote", tc.file)), "\n")
			command, ok := strings.CutPrefix(first, "# command: ")
			if !ok {
				t.Fatalf("the capture's first line is %q, want `# command: ` and the command", first)
			}
			src, ok := commands[strings.Join(shellWords(t, command), "\x00")]
			if !ok {
				t.Fatalf("no pin makes the captured command %s", command)
			}
			if got, err := peel([]byte(out), src.tag); err != nil || got != tc.commit {
				t.Fatalf("the captured listing of %s %s resolves to %q, %v; want %s", src.repo, src.tag, got, err, tc.commit)
			}
		})
	}
}

func TestPeelTakesTheTagsOwnRefAndRefusesTwoAnswersOrNone(t *testing.T) {
	object, commit, other := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40)
	tag := "refs/tags/v1.0.0"
	for _, tc := range []struct{ name, out, commit, says string }{
		{"a lightweight tag", commit + "\t" + tag + "\n", commit, ""},
		{"an annotated tag", object + "\t" + tag + "\n" + commit + "\t" + tag + "^{}\n", commit, ""},
		{"an annotated tag, its peeled ref first", commit + "\t" + tag + "^{}\n" + object + "\t" + tag + "\n", commit, ""},
		{"one answer twice", commit + "\t" + tag + "\n" + commit + "\t" + tag + "\n", commit, ""},
		{"another ref that ends with the tag's", other + "\trefs/heads/" + tag + "\n" + commit + "\t" + tag + "\n", commit, ""},
		{"no ref", "", "", "listed no " + tag},
		{"only another ref that ends with the tag's", other + "\trefs/heads/" + tag + "\n", "", "listed no " + tag},
		{"the tag as two objects", commit + "\t" + tag + "\n" + other + "\t" + tag + "\n", "", "listed " + tag + " as two objects"},
		{"the peeled tag as two commits", object + "\t" + tag + "\n" + commit + "\t" + tag + "^{}\n" + other + "\t" + tag + "^{}\n", "", "listed " + tag + "^{} as two objects"},
		{"the peeled ref alone", commit + "\t" + tag + "^{}\n", "", "without " + tag},
		{"a short object id", commit[1:] + "\t" + tag + "\n", "", "no line of a 40-hex object id"},
		{"an object id in capitals", strings.ToUpper(commit) + "\t" + tag + "\n", "", "no line of a 40-hex object id"},
		{"a space for the tab", commit + " " + tag + "\n", "", "no line of a 40-hex object id"},
		{"a carriage return before the newline", commit + "\t" + tag + "\r\n", "", "no line of a 40-hex object id"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := peel([]byte(tc.out), "v1.0.0")
			if tc.says == "" {
				if err != nil || got != tc.commit {
					t.Fatalf("peel = %q, %v; want %s", got, err, tc.commit)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.says) {
				t.Fatalf("peel = %q, %v; want an error that says %q", got, err, tc.says)
			}
		})
	}
}

// The command the writer runs lists the tag of a real repository and the commit an annotated tag
// peels to, through git's own ls-remote of the repository's URL.
func TestGitLsRemoteResolvesARealRepositorysLightweightAndAnnotatedTags(t *testing.T) {
	annotated, lightweight := source{"owner/annotated", "v2.0.0", "a pin"}, source{"owner/lightweight", "v1.0.0", "a pin"}
	s := newSources(t, []request{{annotated, "LICENSE"}, {lightweight, "LICENSE"}})
	w := s.rowsWriter()
	for _, src := range []source{annotated, lightweight} {
		if got, err := w.resolve(testContext(t), src); err != nil || got != s.commits[src] {
			t.Errorf("resolve(%s %s) = %q, %v; want %s", src.repo, src.tag, got, err, s.commits[src])
		}
	}
}
