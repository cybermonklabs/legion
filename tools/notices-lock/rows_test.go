package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bazelbuild/buildtools/build"
)

// parsedRow is an http_file of a rows file as Bazel reads it.
type parsedRow struct{ name, downloaded, sha256, url string }

// parseRows reads the http_file rows of a rows file, failing the test where one holds another
// number of addresses than one.
func parseRows(t *testing.T, text string) []parsedRow {
	t.Helper()
	file, err := build.ParseModule("notices.MODULE.bazel", []byte(text))
	if err != nil {
		t.Fatalf("the rows file does not parse as a MODULE.bazel file: %v\n%s", err, text)
	}
	var rows []parsedRow
	for _, stmt := range file.Stmt {
		call, ok := stmt.(*build.CallExpr)
		if !ok {
			continue
		}
		if callee, ok := call.X.(*build.Ident); !ok || callee.Name != "http_file" {
			continue
		}
		urls := stringsAttr(call, "urls")
		if len(urls) != 1 {
			t.Fatalf("the row %s holds the addresses %q, want one", stringAttr(call, "name"), urls)
		}
		rows = append(rows, parsedRow{stringAttr(call, "name"), stringAttr(call, "downloaded_file_path"), stringAttr(call, "sha256"), urls[0]})
	}
	return rows
}

// The writer runs on the requests of the capture's pins, against a local git repository for each
// repository they name and a local server of their files: every request must come out as one row,
// named by its repository and path, whose address is the file at the commit its tag names, the
// commit an annotated tag peels to among them, whose sha256 is that of the bytes the server served
// there, and whose downloaded_file_path is the tag and the file's name, BUILD.txt for Bazel's
// third_party/BUILD. --check passes the rows.
func TestTheRowsBindEachReadToTheCommitItsTagNamesAndTheBytesThere(t *testing.T) {
	reqs := requests(capturePins(t))
	s := newSources(t, reqs)
	path := writeEarlierRows(t)
	if err := s.rowsWriter().write(testContext(t), reqs, path); err != nil {
		t.Fatal(err)
	}
	text := rowsAlone(t, path)
	if !strings.HasPrefix(text, header) {
		t.Fatalf("the rows file is %q, want the header first", text)
	}
	rows := parseRows(t, text)
	if len(rows) != len(reqs) {
		t.Fatalf("the rows file holds %d rows, want %d, one for each request", len(rows), len(reqs))
	}
	served := s.servedBodies()
	for i, req := range reqs {
		row := rows[i]
		commit := s.commits[req.source]
		if want := rowName(req); row.name != want {
			t.Errorf("%s %s: the row is named %s, want %s", req.repo, req.path, row.name, want)
		}
		if want := githubRaw + req.repo + "/" + commit + "/" + req.path; row.url != want {
			t.Errorf("%s %s: the row reads %s, want %s, the file at the commit the tag names", req.repo, req.path, row.url, want)
		}
		want := req.tag + "/" + filepath.Base(req.path)
		if req.path == "third_party/BUILD" {
			want = req.tag + "/BUILD.txt"
		}
		if row.downloaded != want {
			t.Errorf("%s %s: downloaded_file_path %s, want %s", req.repo, req.path, row.downloaded, want)
		}
		data, ok := served[s.path(req)]
		if !ok {
			t.Errorf("%s %s: the server served no %s", req.repo, req.path, s.path(req))
			continue
		}
		if sum := sha256.Sum256(data); row.sha256 != hex.EncodeToString(sum[:]) {
			t.Errorf("%s %s: sha256 %s, want %x, the sha256 of the bytes served", req.repo, req.path, row.sha256, sum)
		}
	}
	if len(served) != len(reqs) {
		t.Errorf("the server served %d files, want %d, one for each row", len(served), len(reqs))
	}
	if err := check(reqs, path); err != nil {
		t.Errorf("--check refuses the rows the writer wrote: %v", err)
	}
}

// The fixture case of the check: a tool's home moved and its rows left as they were. Each row of
// that release is named, with the tag it reads, the tag its home gives and the home.
func TestTheCheckNamesEachRowAMovedHomeLeftStale(t *testing.T) {
	reqs := requests(capturePins(t))
	path := writeEarlierRows(t)
	if err := newSources(t, reqs).rowsWriter().write(testContext(t), reqs, path); err != nil {
		t.Fatal(err)
	}
	moved, err := readPins(captureHomes().edit(t, ciToolsPath, "version: 2.107.0", "version: 2.108.0").write(t))
	if err != nil {
		t.Fatal(err)
	}
	err = check(requests(moved), path)
	if err == nil {
		t.Fatal("the check passes rows a moved home left stale")
	}
	want := path + ":"
	says := "the row notices_cli_cli_license reads LICENSE of cli/cli at v2.107.0, and the gh row of .github/ci-tools.yaml gives v2.108.0: run notices-lock"
	if !strings.Contains(err.Error(), says) || !strings.HasPrefix(err.Error(), want) {
		t.Fatalf("the check says %q, want a line of %s that says %q", err, path, says)
	}
	if lines := strings.Count(err.Error(), "\n") + 1; lines != 1 {
		t.Errorf("the check names %d rows, want the one row of the gh release: %v", lines, err)
	}
}

// A row that downloads Bazel's third_party/BUILD as <tag>/BUILD, a file Bazel reads as a package
// boundary inside the row's file/, is not the row notices-lock writes: the check names it.
func TestTheCheckNamesARowThatDownloadsABuildFileAsBUILD(t *testing.T) {
	reqs := requests(capturePins(t))
	path := writeEarlierRows(t)
	if err := newSources(t, reqs).rowsWriter().write(testContext(t), reqs, path); err != nil {
		t.Fatal(err)
	}
	stale := strings.Replace(readFile(t, path), `downloaded_file_path = "8.9.0/BUILD.txt",`, `downloaded_file_path = "8.9.0/BUILD",`, 1)
	if !strings.Contains(stale, `downloaded_file_path = "8.9.0/BUILD",`) {
		t.Fatalf("the rows hold no row that downloads 8.9.0/BUILD:\n%s", stale)
	}
	if err := os.WriteFile(path, []byte(stale), 0o644); err != nil {
		t.Fatal(err)
	}
	err := check(reqs, path)
	if err == nil {
		t.Fatal("the check passes a row that downloads third_party/BUILD as 8.9.0/BUILD")
	}
	for _, says := range []string{
		`the row notices_bazelbuild_bazel_third_party_build reads ["` + githubRaw + `bazelbuild/bazel/`,
		`/third_party/BUILD"] at "8.9.0/BUILD", where a row reads one ` + githubRaw + `<repo>/<commit>/<path> at <tag>/BUILD.txt`,
		"holds no row notices_bazelbuild_bazel_third_party_build, the file third_party/BUILD of bazelbuild/bazel at 8.9.0, which .bazelversion gives: run notices-lock",
	} {
		if !strings.Contains(err.Error(), says) {
			t.Errorf("the check says %q, want %q", err, says)
		}
	}
}

func TestTheCheckNamesARowNoPinAsksForAndARequestNoRowHolds(t *testing.T) {
	reqs := requests(capturePins(t))
	path := writeEarlierRows(t)
	if err := newSources(t, reqs).rowsWriter().write(testContext(t), reqs, path); err != nil {
		t.Fatal(err)
	}
	text := readFile(t, path)
	renamed := strings.Replace(text, `name = "notices_jqlang_jq_copying"`, `name = "notices_jqlang_jq_license"`, 1)
	if renamed == text {
		t.Fatal("the rows hold no notices_jqlang_jq_copying")
	}
	if err := os.WriteFile(path, []byte(renamed), 0o644); err != nil {
		t.Fatal(err)
	}
	err := check(reqs, path)
	for _, says := range []string{
		"holds no row notices_jqlang_jq_copying, the file COPYING of jqlang/jq at jq-1.7.1, which the jq row of .github/ci-tools.yaml gives",
		"the row notices_jqlang_jq_license reads COPYING of jqlang/jq, which no pin asks for",
	} {
		if err == nil || !strings.Contains(err.Error(), says) {
			t.Errorf("the check says %v, want %q", err, says)
		}
	}
}

func TestTheDigestIsOfTheFilesBytesAsServed(t *testing.T) {
	// A byte order mark, CRLF and CR line ends, a NUL, bytes that are no UTF-8, and no final newline.
	data := []byte("\xef\xbb\xbfone\r\ntwo\rthree\x00\xff\xfe\x80four")
	commit := strings.Repeat("0123456789", 4)
	asked := make(chan string, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case asked <- r.URL.Path:
		default:
		}
		_, _ = w.Write(data)
	}))
	t.Cleanup(server.Close)
	w := &writer{rawBase: server.URL + "/", client: server.Client(), log: testLog{t}}
	got, err := w.digest(testContext(t), request{source{"owner/name", "v1.0.0", "a pin"}, "dir/LICENSE"}, commit)
	if err != nil {
		t.Fatal(err)
	}
	if sum := sha256.Sum256(data); got != hex.EncodeToString(sum[:]) {
		t.Errorf("sha256 %s, want %x, the sha256 of the bytes served", got, sum)
	}
	if path, want := <-asked, "/owner/name/"+commit+"/dir/LICENSE"; path != want {
		t.Errorf("the read asked for %s, want %s, the file at its commit", path, want)
	}
}

// Each failure falls on the last source the writer reads, after it read the first source whole,
// and each must name that source and leave the earlier rows alone in their directory, as they were.
func TestAFailedReadLeavesTheEarlierRowsAsTheyWere(t *testing.T) {
	reqs := twoSources(requests(capturePins(t)))
	last := reqs[len(reqs)-1]
	for _, tc := range []struct {
		name string
		fail func(t *testing.T, s *sources)
		says []string
	}{
		{"a tag the repository does not hold", func(t *testing.T, s *sources) {
			fixtureGit(t, s.home, s.dir(last.repo), "tag", "--delete", last.tag)
		}, []string{last.repo, "listed no refs/tags/" + last.tag}},
		{"a repository git cannot read", func(t *testing.T, s *sources) {
			if err := os.RemoveAll(s.dir(last.repo)); err != nil {
				t.Fatal(err)
			}
		}, []string{last.repo, last.tag, "git ls-remote"}},
		{"a file the server refuses", func(t *testing.T, s *sources) {
			s.answerWith(func(w http.ResponseWriter, r *http.Request) bool {
				if r.URL.Path != s.path(last) {
					return false
				}
				http.Error(w, "refused", http.StatusInternalServerError)
				return true
			})
		}, []string{last.repo, last.path, "500 Internal Server Error"}},
		{"a body that breaks off", func(t *testing.T, s *sources) {
			s.answerWith(func(w http.ResponseWriter, r *http.Request) bool {
				if r.URL.Path != s.path(last) {
					return false
				}
				// Fewer bytes than the length it declares: the server closes the connection.
				w.Header().Set("Content-Length", "1000")
				_, _ = w.Write([]byte("the first bytes"))
				return true
			})
		}, []string{last.repo, last.path, "broke off"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newSources(t, reqs)
			tc.fail(t, s)
			path := writeEarlierRows(t)
			err := s.rowsWriter().write(testContext(t), reqs, path)
			if err == nil {
				t.Fatal("the write succeeded")
			}
			for _, said := range tc.says {
				if !strings.Contains(err.Error(), said) {
					t.Errorf("the error %q does not name %q", err, said)
				}
			}
			if got := rowsAlone(t, path); got != earlierRows {
				t.Errorf("the rows file is %q, want the earlier rows %q", got, earlierRows)
			}
		})
	}
}

func TestACancelledRunStopsItsReadAndLeavesTheEarlierRowsAsTheyWere(t *testing.T) {
	reqs := twoSources(requests(capturePins(t)))
	s := newSources(t, reqs)
	held := s.path(reqs[len(reqs)-1])
	arrived := make(chan struct{}, 1)
	s.answerWith(func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path != held {
			return false
		}
		select {
		case arrived <- struct{}{}:
		default:
		}
		<-r.Context().Done()
		return true
	})
	path := writeEarlierRows(t)
	ctx, cancel := context.WithCancel(testContext(t))
	defer cancel()
	finished := make(chan error, 1)
	go func() { finished <- s.rowsWriter().write(ctx, reqs, path) }()
	wait := testContext(t)
	select {
	case <-arrived:
	case <-wait.Done():
		cancel()
		t.Fatalf("the writer did not read %s; it ended with %v", held, <-finished)
	}
	cancel()
	select {
	case err := <-finished:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("the cancelled write = %v, want %v", err, context.Canceled)
		}
	case <-wait.Done():
		t.Fatal("the cancelled write did not return")
	}
	if got := rowsAlone(t, path); got != earlierRows {
		t.Errorf("the rows file is %q, want the earlier rows %q", got, earlierRows)
	}
}
