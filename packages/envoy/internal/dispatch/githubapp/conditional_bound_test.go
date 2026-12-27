package githubapp

import (
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestTheConditionalCacheDropsTheLeastRecentlyUsedAtItsBound(t *testing.T) {
	t.Parallel()
	const padding = 4096
	path := func(number string) string { return "/repos/acme/widgets/pulls/" + number }

	measure := newConditionalReads(conditionalReadsBytes)
	client, github := newETagGitHub(t, WithConditionalReads(measure))
	github.mu.Lock()
	github.padding = padding
	github.mu.Unlock()
	read(t, client, 1, path("1"))
	one := measure.kept.Held()
	if one <= padding {
		t.Fatalf("one kept answer of more than %d bytes is charged %d bytes", padding, one)
	}

	bound := 2*one + one/2
	reads := newConditionalReads(bound)
	client, github = newETagGitHub(t, WithConditionalReads(reads))
	github.mu.Lock()
	github.padding = padding
	github.mu.Unlock()
	sent := func(number string) bool {
		t.Helper()
		read(t, client, 1, path(number))
		if held := reads.kept.Held(); held > bound {
			t.Fatalf("after a read of %s the cache holds %d bytes, past its bound of %d", path(number), held, bound)
		}
		seen := github.requests()
		last := seen[len(seen)-1]
		if last.ifNoneMatch != "" && last.status != http.StatusNotModified {
			t.Fatalf("the read of %s sent If-None-Match %q and was answered %d, want 304", path(number), last.ifNoneMatch, last.status)
		}
		return last.ifNoneMatch != ""
	}
	for _, number := range []string{"1", "2"} {
		if sent(number) {
			t.Fatalf("the first read of %s sent If-None-Match", path(number))
		}
	}
	if !sent("1") {
		t.Fatalf("the second read of %s sent no If-None-Match: its answer was not kept", path("1"))
	}
	if sent("3") {
		t.Fatalf("the first read of %s sent If-None-Match", path("3"))
	}
	if !sent("1") {
		t.Fatalf("a read of %s, the answer used most recently before %s, sent no If-None-Match: the cache dropped it", path("1"), path("3"))
	}
	if sent("2") {
		t.Fatalf("a read of %s, the answer used least recently, sent If-None-Match: the cache kept it past its bound", path("2"))
	}
}

func TestTheConditionalCacheKeepsAnAnswerOfAtMostOneMiB(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		size     int
		declared bool
		repeat   string
	}{
		{name: "1 MiB, its length declared", size: 1 << 20, declared: true, repeat: `"r1"`},
		{name: "1 MiB, its length not declared", size: 1 << 20, repeat: `"r1"`},
		{name: "1 MiB and a byte, its length declared", size: 1<<20 + 1, declared: true},
		{name: "1 MiB and a byte, its length not declared", size: 1<<20 + 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			body := strings.Repeat("0123456789", row.size/10+1)[:row.size]
			var mu sync.Mutex
			var sent []string
			client := branchServer(t, func(w http.ResponseWriter, r *http.Request) {
				validator := r.Header.Get("If-None-Match")
				mu.Lock()
				sent = append(sent, validator)
				mu.Unlock()
				w.Header().Set("ETag", `"r1"`)
				if validator == `"r1"` {
					w.WriteHeader(http.StatusNotModified)
					return
				}
				if row.declared {
					w.Header().Set("Content-Length", strconv.Itoa(len(body)))
				}
				_, _ = fmt.Fprint(w, body)
			})
			client.conditional = newConditionalReads(conditionalReadsBytes)
			const token = "ghs_conditional"
			client.RegisterInstallationToken(token, 1, time.Now().Add(time.Hour))
			for i := range 2 {
				got, status, _, err := client.ReadWithin(t.Context(), token, "/repos/acme/widgets/pulls/7/files", PollResponseLimit)
				if err != nil || status != http.StatusOK || string(got) != body {
					t.Fatalf("read %d: status %d, %d bytes, %v; want 200 and the whole answer of %d bytes", i+1, status, len(got), err, len(body))
				}
			}
			mu.Lock()
			defer mu.Unlock()
			if want := []string{"", row.repeat}; !slices.Equal(sent, want) {
				t.Fatalf("two reads of an answer of %d bytes sent If-None-Match %q, want %q", len(body), sent, want)
			}
		})
	}
}

func TestNotModifiedMetadataUsesTheConditionalCacheByteBound(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		padding   int
		wantKept  bool
		validator string
	}{
		{name: "larger metadata fits", padding: 2048, wantKept: true, validator: `"r1"`},
		{name: "larger metadata exceeds the bound", padding: 8192},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const bound = 4096
			const body = `{"version":1}`
			padding := strings.Repeat("x", row.padding)
			var mu sync.Mutex
			var sent []string
			client := branchServer(t, func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				sent = append(sent, r.Header.Get("If-None-Match"))
				number := len(sent)
				mu.Unlock()
				w.Header().Set("ETag", `"r1"`)
				switch number {
				case 1:
					w.Header().Set("X-Metadata", "initial")
					_, _ = fmt.Fprint(w, body)
				case 2:
					w.Header().Set("X-Metadata", padding)
					w.WriteHeader(http.StatusNotModified)
				case 3:
					if r.Header.Get("If-None-Match") != "" {
						w.WriteHeader(http.StatusNotModified)
						return
					}
					w.Header().Set("X-Metadata", "fresh")
					_, _ = fmt.Fprint(w, body)
				default:
					t.Errorf("unexpected request %d", number)
					w.WriteHeader(http.StatusInternalServerError)
				}
			})
			reads := newConditionalReads(bound)
			client.conditional = reads
			const token = "ghs_conditional"
			client.RegisterInstallationToken(token, 1, time.Now().Add(time.Hour))
			read := func(number int, wantMetadata string) {
				t.Helper()
				got, status, header, err := client.Read(t.Context(), token, "/repos/acme/widgets/pulls/7")
				if err != nil || status != http.StatusOK || string(got) != body {
					t.Fatalf("read %d: status %d, body %q, %v; want 200 and %s", number, status, got, err, body)
				}
				if got := header.Get("X-Metadata"); got != wantMetadata {
					t.Errorf("read %d returned X-Metadata %q, want %q", number, got, wantMetadata)
				}
				if held := reads.kept.Held(); held > bound {
					t.Fatalf("after read %d the cache holds %d bytes, past its bound of %d", number, held, bound)
				}
			}
			read(1, "initial")
			before := reads.kept.Held()
			if before == 0 {
				t.Fatal("the first response was not cached")
			}
			read(2, padding)
			after := reads.kept.Held()
			if row.wantKept {
				if after < before+int64(row.padding-len("initial")) {
					t.Errorf("the metadata grew by %d bytes but the cache charge changed from %d to %d", row.padding-len("initial"), before, after)
				}
				read(3, padding)
			} else {
				if after != 0 {
					t.Errorf("the merged metadata exceeds the bound but the cache still holds %d bytes", after)
				}
				read(3, "fresh")
			}
			mu.Lock()
			defer mu.Unlock()
			if want := []string{"", `"r1"`, row.validator}; !slices.Equal(sent, want) {
				t.Fatalf("the reads sent If-None-Match %q, want %q", sent, want)
			}
		})
	}
}
