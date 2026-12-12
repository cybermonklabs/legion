package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
)

// The writer runs on the requests of the capture's pins, against a local git repository for each
// repository they name and a local server of their files: every request must come out as a row
// whose commit is the one its tag names, the commit an annotated tag peels to among them, and whose
// sha256 is that of the bytes the server served for the file at that commit.
func TestTheLockBindsEachReadToTheCommitItsTagNamesAndTheBytesThere(t *testing.T) {
	reqs := requests(capturePins(t))
	s := newSources(t, reqs)
	lock := writeEarlierLock(t)
	if err := s.lockWriter().write(testContext(t), reqs, lock); err != nil {
		t.Fatal(err)
	}
	text := lockAlone(t, lock)
	rows, ok := strings.CutPrefix(text, header)
	if !ok || !strings.HasSuffix(text, "\n") {
		t.Fatalf("the lock is %q, want the header line %q first and a newline last", text, header)
	}
	served := s.servedBodies()
	bound := map[string]bool{}
	var keys []string
	for line := range strings.Lines(rows) {
		columns := strings.Split(strings.TrimSuffix(line, "\n"), "\t")
		if len(columns) != 5 {
			t.Fatalf("the lock's line %q holds %d columns, want repo, tag, commit, path and sha256", line, len(columns))
		}
		repo, tag, commit, path, digest := columns[0], columns[1], columns[2], columns[3], columns[4]
		keys = append(keys, repo+"\t"+tag+"\t"+path)
		if want := s.commits[source{repo, tag}]; commit != want {
			t.Errorf("%s %s %s: commit %s, want %s, the commit the tag names", repo, tag, path, commit, want)
			continue
		}
		read := "/" + repo + "/" + commit + "/" + path
		data, ok := served[read]
		if !ok {
			t.Errorf("%s %s %s: the server served no %s", repo, tag, path, read)
			continue
		}
		if sum := sha256.Sum256(data); digest != hex.EncodeToString(sum[:]) {
			t.Errorf("%s %s %s: sha256 %s, want %x, the sha256 of the bytes served", repo, tag, path, digest, sum)
		}
		bound[read] = true
	}
	if !slices.IsSorted(keys) {
		t.Errorf("the rows are not sorted by repo, tag and path: %q", keys)
	}
	for _, req := range reqs {
		if !bound[s.path(req)] {
			t.Errorf("no row binds %s %s %s", req.repo, req.tag, req.path)
		}
	}
	for read := range served {
		if !bound[read] {
			t.Errorf("the server served %s, which no row binds", read)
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
	got, err := w.digest(testContext(t), request{source{"owner/name", "v1.0.0"}, "dir/LICENSE"}, commit)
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
// and each must name that source and leave the earlier lock alone in its directory, as it was.
func TestAFailedReadLeavesTheEarlierLockAsItWas(t *testing.T) {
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
			lock := writeEarlierLock(t)
			err := s.lockWriter().write(testContext(t), reqs, lock)
			if err == nil {
				t.Fatal("the write succeeded")
			}
			for _, said := range tc.says {
				if !strings.Contains(err.Error(), said) {
					t.Errorf("the error %q does not name %q", err, said)
				}
			}
			if got := lockAlone(t, lock); got != earlierLock {
				t.Errorf("the lock is %q, want the earlier lock %q", got, earlierLock)
			}
		})
	}
}

func TestACancelledRunStopsItsReadAndLeavesTheEarlierLockAsItWas(t *testing.T) {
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
	lock := writeEarlierLock(t)
	ctx, cancel := context.WithCancel(testContext(t))
	defer cancel()
	finished := make(chan error, 1)
	go func() { finished <- s.lockWriter().write(ctx, reqs, lock) }()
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
	if got := lockAlone(t, lock); got != earlierLock {
		t.Errorf("the lock is %q, want the earlier lock %q", got, earlierLock)
	}
}
