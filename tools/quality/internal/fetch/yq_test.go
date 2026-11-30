package fetch

//ci:reads packages/daemon/docker/worker.Dockerfile TestYqPinAndIntegrity reads the yq pin under ../../../..

import (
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

func TestYqPinAndIntegrity(t *testing.T) {
	dockerfile, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "packages", "daemon", "docker", "worker.Dockerfile"))
	if err != nil {
		t.Fatal(err)
	}
	version, digest, err := YqPin(dockerfile)
	if err != nil {
		t.Fatal(err)
	}
	if !exactVersion.MatchString(version) || !hexSHA256.MatchString(digest) {
		t.Fatalf("the worker image's yq pin is %q at %q", version, digest)
	}
	if _, _, err := YqPin([]byte("ARG YQ_VERSION=4\n")); err == nil {
		t.Fatal("a pin with no exact version and no digest is accepted")
	}
	if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" {
		t.Skip("the pin is the digest of yq_linux_amd64")
	}
	// A stand-in release: a yq that prints its version, served by its digest, and a wrong one.
	script := []byte("#!/bin/sh\necho 'yq (https://github.com/mikefarah/yq/) version v9.9.9'\n")
	sum := sha256.Sum256(script)
	srv := serveTLS(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/v9.9.9/yq_linux_amd64") {
			http.NotFound(w, r)
			return
		}
		w.Write(script)
	}))
	setVar(t, &yqReleaseBase, srv.URL+"/")
	c := Cache{Dir: t.TempDir()}
	tool, err := c.Yq(context.Background(), "9.9.9", hex.EncodeToString(sum[:]))
	if err != nil {
		t.Fatal(err)
	}
	if tool.Version != "9.9.9" {
		t.Fatalf("tool %+v", tool)
	}
	if _, err := os.Stat(filepath.Join(tool.Bin, "yq")); err != nil {
		t.Fatal(err)
	}
	if _, err := (Cache{Dir: t.TempDir()}).Yq(context.Background(), "9.9.9", strings.Repeat("0", 64)); err == nil || !strings.Contains(err.Error(), "sha256") {
		t.Fatalf("a yq of another digest = %v, want refused naming the digest", err)
	}
}
