package main

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

func runSpawns(t *testing.T, args ...string) result {
	t.Helper()
	var out bytes.Buffer
	status := execute(context.Background(), append([]string{"spawns"}, args...), &out, &out)
	t.Logf("bazel-cache spawns %s\n%s", strings.Join(args, " "), out.String())
	return result{status: status, out: out.String()}
}

// The captured remote hit's genrule spawn (bazel-capture's invocation directory: bep.json and
// execution-log.binpb.zst) was served by the remote cache: Bazel's own record of it, not a test
// result's, says so.
func TestSpawnsServed(t *testing.T) {
	r := runSpawns(t, "--mnemonic", "Genrule", testdata("bazel", "remote-hit"))
	r.require(t, 0)
	if r.out != "//:gen served runner=remote cache hit remote_cacheable=true\n" {
		t.Errorf("the remote hit's Genrule spawn reads\n%s", r.out)
	}
}

// The captured cold run executed its genrule spawn in the sandbox.
func TestSpawnsRan(t *testing.T) {
	r := runSpawns(t, "--mnemonic", "Genrule", testdata("bazel", "cold"))
	r.require(t, 0)
	if r.out != "//:gen ran runner=linux-sandbox remote_cacheable=true\n" {
		t.Errorf("the cold run's Genrule spawn reads\n%s", r.out)
	}
}

// A log that holds no spawn of the mnemonic says it cannot tell, and exits 1: no line is no
// evidence of a served action.
func TestSpawnsNoneIsUnknown(t *testing.T) {
	dir := testdata("bazel", "cold")
	r := runSpawns(t, "--mnemonic", "OciArchive", dir)
	r.require(t, 1, "UNKNOWN: no OciArchive spawn in "+dir+"\n")
	if strings.Contains(r.out, " served ") || strings.Contains(r.out, " ran ") {
		t.Errorf("a log with no OciArchive spawn printed a spawn:\n%s", r.out)
	}
	runSpawns(t, "--mnemonic", "Genrule", t.TempDir()).require(t, 1, "bep.json")
	runSpawns(t, testdata("bazel", "cold")).require(t, 2, "--mnemonic")
	runSpawns(t, "--mnemonic", "Genrule").require(t, 2)
}

// The captured failure's test spawn exited 1 (NON_ZERO_EXIT): failed, not ran. Bazel's second
// spawn of that test, which writes its test.xml, ran.
func TestSpawnsFailed(t *testing.T) {
	r := runSpawns(t, "--mnemonic", "TestRunner", testdata("bazel", "failure"))
	r.require(t, 0)
	want := "//:fail_test failed runner=linux-sandbox remote_cacheable=true\n" +
		"//:fail_test ran runner=linux-sandbox remote_cacheable=true\n"
	if r.out != want {
		t.Errorf("the failure's TestRunner spawns read\n%s\nwant\n%s", r.out, want)
	}
}
