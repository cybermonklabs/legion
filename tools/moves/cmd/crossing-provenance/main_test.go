package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/moves/internal/provenance"
	"github.com/sjawhar/legion/tools/moves/internal/testrepo"
)

func TestExecuteRequiresListPath(t *testing.T) {
	var stdout bytes.Buffer
	err := execute(context.Background(), []string{".", "HEAD"}, &stdout)
	if err == nil || !strings.Contains(err.Error(), "usage: crossing-provenance") || stdout.Len() != 0 {
		t.Fatalf("execute without a list path = %q, %v; want usage and no JSON", stdout.String(), err)
	}
}

func TestExecuteNoLazyFetchPreservesMissingPromisorBlob(t *testing.T) {
	t.Parallel()
	source := testrepo.Init(t, map[string]string{
		"go.mod":   "module example.com/m\n\ngo 1.27\n",
		"a/a.go":   "package a\n\nimport _ \"example.com/m/p\"\n",
		"p/p.go":   "package p\n",
		"list.txt": "a/a.go p rule remover\n",
	})
	testrepo.Git(t, source, "config", "uploadpack.allowFilter", "true")
	checkout := filepath.Join(t.TempDir(), "partial")
	remote := (&url.URL{Scheme: "file", Path: filepath.ToSlash(source)}).String()
	testrepo.Git(t, filepath.Dir(checkout), "clone", "-q", "--no-checkout", "--filter=blob:none", remote, checkout)
	base := testrepo.Git(t, checkout, "rev-parse", "HEAD")
	blob := testrepo.Git(t, checkout, "rev-parse", "HEAD:a/a.go")
	testrepo.Git(t, checkout, "show", "HEAD:list.txt")
	testrepo.Git(t, checkout, "show", "HEAD:go.mod")
	missing := func() bool {
		out := testrepo.Git(t, checkout, "rev-list", "--objects", "--missing=print", "HEAD")
		return strings.Contains("\n"+out+"\n", "\n?"+blob+"\n")
	}
	if !missing() {
		t.Fatal("the partial clone already holds the source blob; the refusal control needs it missing")
	}
	testrepo.Write(t, checkout, map[string]string{
		"tools/moves/registry/20261220000000-rename/manifest.json": `{"id":"20261220000000-rename","kind":"file_rename","sources":["a"],"destinations":["b"],"writes":["**"]}`,
	})
	ctx := testrepo.Context(context.Background())
	var stdout bytes.Buffer
	if err := execute(ctx, []string{"--no-lazy-fetch", checkout, base, "list.txt"}, &stdout); err == nil || stdout.Len() != 0 {
		t.Fatalf("missing source blob with fetching disabled = %q, %v; want refusal without JSON", stdout.String(), err)
	}
	if !missing() {
		t.Fatal("the no-lazy-fetch producer fetched the missing source blob")
	}
	if err := execute(ctx, []string{checkout, base, "list.txt"}, &stdout); err != nil {
		t.Fatalf("the producer could not recover through the configured local promisor: %v", err)
	}
	if missing() {
		t.Fatal("the allowed producer did not retrieve the source blob")
	}
	var document provenance.Document
	if err := json.Unmarshal(stdout.Bytes(), &document); err != nil {
		t.Fatal(err)
	}
	if len(document.Maps) != 1 || len(document.Maps[0].Imports) != 1 || len(document.Maps[0].Imports[0].To) != 1 || document.Maps[0].Imports[0].To[0].File != "b/a.go" {
		t.Fatalf("recovered origin document = %+v; want the source import moved to b/a.go", document)
	}
	if _, err := os.Stat(filepath.Join(checkout, "a", "a.go")); !os.IsNotExist(err) {
		t.Fatalf("the producer populated the no-checkout working tree: %v", err)
	}
}

func TestExecuteSelectsRegistryMode(t *testing.T) {
	t.Parallel()
	root := testrepo.Init(t, map[string]string{"list.txt": "opaque\n"})
	base := testrepo.Git(t, root, "rev-parse", "HEAD")
	for _, mode := range []string{"head", "merged-range"} {
		var stdout bytes.Buffer
		err := execute(testrepo.Context(context.Background()), []string{"--mode", mode, root, base, "list.txt"}, &stdout)
		if err != nil {
			t.Fatal(err)
		}
		var document provenance.Document
		if err := json.Unmarshal(stdout.Bytes(), &document); err != nil {
			t.Fatal(err)
		}
		if document.Mode != mode || mode == "merged-range" && document.Tail == nil || mode == "head" && document.Tail != nil {
			t.Fatalf("mode %s document = %+v", mode, document)
		}
	}
	for _, args := range [][]string{{"--mode", "other", root, base, "list.txt"}, {"--mode"}, {"--head", strings.Repeat("0", 40), root, base, "list.txt"}} {
		var stdout bytes.Buffer
		if err := execute(testrepo.Context(context.Background()), args, &stdout); err == nil || stdout.Len() != 0 {
			t.Fatalf("invalid selection %v = %q, %v; want refusal without JSON", args, stdout.String(), err)
		}
	}
}
