package fetch

import (
	"context"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
)

// endless serves bytes until the client stops reading.
func endless(w http.ResponseWriter, r *http.Request) {
	chunk := make([]byte, 64<<10)
	for r.Context().Err() == nil {
		if _, err := w.Write(chunk); err != nil {
			return
		}
	}
}

// A download reads no more than its tool's cap before the digest check: a server that sends more
// is refused, at once, and leaves no file.
func TestDownloadIsBounded(t *testing.T) {
	srv := serveTLS(t, http.HandlerFunc(endless))
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	dir := t.TempDir()
	_, _, err := download(ctx, srv.URL+"/tool", dir, 1<<20)
	if err == nil || !strings.Contains(err.Error(), "more than") {
		t.Fatalf("an endless download gives %v, want a refusal of more than its cap", err)
	}
	if left := entries(t, dir); len(left) != 0 {
		t.Fatalf("the refused download left %v", left)
	}
}

// A blob is read through its manifest's size: a registry that sends more is refused at that size.
func TestBlobIsBoundedByItsSize(t *testing.T) {
	srv := serveTLS(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/blobs/") {
			endless(w, r)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	u, _ := url.Parse(srv.URL)
	repo, err := name.NewRepository(u.Host + "/x/y")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	desc := v1.Descriptor{Size: 1 << 20, Digest: v1.Hash{Algorithm: "sha256", Hex: strings.Repeat("a", 64)}}
	dir := t.TempDir()
	if _, err := fetchBlob(ctx, repo, desc, dir); err == nil || ctx.Err() != nil {
		t.Fatalf("an endless blob gives %v (context %v), want a refusal before the context ends", err, ctx.Err())
	}
	if left := entries(t, dir); len(left) != 0 {
		t.Fatalf("the refused blob left %v", left)
	}
}

func entries(t *testing.T, dir string) []string {
	t.Helper()
	list, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range list {
		names = append(names, e.Name())
	}
	return names
}
