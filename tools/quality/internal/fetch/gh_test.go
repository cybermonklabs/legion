package fetch

//ci:reads packages/daemon/docker/worker.Dockerfile TestGhPinAndIntegrity reads the gh pin under ../../../..

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestGhPinAndIntegrity(t *testing.T) {
	dockerfile, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "packages", "daemon", "docker", "worker.Dockerfile"))
	if err != nil {
		t.Fatal(err)
	}
	version, digest, err := GhPin(dockerfile)
	if err != nil {
		t.Fatal(err)
	}
	if !exactVersion.MatchString(version) || !hexSHA256.MatchString(digest) {
		t.Fatalf("the worker image's gh pin is %q at %q", version, digest)
	}
	if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" {
		t.Skip("the pin is the digest of the linux_amd64 archive")
	}
	var archive bytes.Buffer
	gz := gzip.NewWriter(&archive)
	tw := tar.NewWriter(gz)
	script := []byte("#!/bin/sh\necho 'gh version 9.9.9 (2026-11-30)'\n")
	if err := tw.WriteHeader(&tar.Header{Name: "gh_9.9.9_linux_amd64/bin/gh", Mode: 0o755, Size: int64(len(script)), Typeflag: tar.TypeReg}); err != nil {
		t.Fatal(err)
	}
	tw.Write(script)
	tw.Close()
	gz.Close()
	sum := sha256.Sum256(archive.Bytes())
	srv := serveTLS(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/v9.9.9/gh_9.9.9_linux_amd64.tar.gz") {
			http.NotFound(w, r)
			return
		}
		w.Write(archive.Bytes())
	}))
	setVar(t, &ghReleaseBase, srv.URL+"/")
	tool, err := (Cache{Dir: t.TempDir()}).Gh(context.Background(), "9.9.9", hex.EncodeToString(sum[:]))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(tool.Bin, "gh")); err != nil || tool.Version != "9.9.9" {
		t.Fatalf("tool %+v: %v", tool, err)
	}
	if _, err := (Cache{Dir: t.TempDir()}).Gh(context.Background(), "9.9.9", strings.Repeat("0", 64)); err == nil || !strings.Contains(err.Error(), "sha256") {
		t.Fatalf("a gh archive of another digest = %v, want refused naming the digest", err)
	}
}
