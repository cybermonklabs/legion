package tests3

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// caseCollections is one-collection.sh's list in every case of
// TestOneCollectionFailsWhenTheRuleDoesNotHold: the server's own collection and one bucket,
// caseBucket, which prepare makes and a case that writes writes into.
const (
	caseBucket      = "cut-bucket"
	caseCollections = collection + "," + caseBucket
)

// storeCase is one case of TestOneCollectionFailsWhenTheRuleDoesNotHold: one-collection.sh with
// parts cut, and the failure it must end in.
type storeCase struct {
	name string
	// Each cut's first text is replaced by its second, and must occur in the script exactly once.
	cuts [][2]string
	// write says whether an object is written into caseBucket between prepare and check.
	write bool
	// shared says the case runs on the one server the shared cases start between them, and that it
	// makes that store write nothing: it writes no object, grows no collection and stores nothing in
	// the filer, not a bucket, not a directory. An entry stored in the filer makes the filer write a
	// file of its own log at its next minute, into its -filer.collection, tests3: where tests3 has no
	// volume, as on the shared server, the master grows tests3 for that file, and every later check
	// of that server fails by that growth. A shared case reads nothing of the server that another
	// case sets either. A case that does any of these runs in a server of its own.
	shared bool
	// deadline bounds each script step; zero uses scriptDeadline.
	deadline time.Duration
	// step is the step that must fail, and want the whole line its error prints; the failing
	// step's output must hold alsoWant too, when it is set.
	step, want, alsoWant string
}

// growElsewhere aims every grow at another collection, so no collection of the list has a volume
// before the first write. The grows still run, with the steps before them.
var growElsewhere = [2]string{"/vol/grow?collection=$1&count=1", "/vol/grow?collection=elsewhere&count=1"}

// noGrow cuts the grow of the server's own collection, for a shared case that fails after it.
var noGrow = [2]string{"\n  grow_filer\n", "\n"}

// noPrepare makes prepare do nothing, for a case that fails in check and needs no state.
var noPrepare = [2]string{"  prepare) prepare ;;", "  prepare) : ;;"}

// storeCases holds a case for each check and each wait of one-collection.sh, and for runScript's
// deadline: each wants the message that check or the end of that wait prints. A case of a wait
// cuts that wait's bound, the text the script reads, to a few seconds, so it shows that bound ends
// the wait without waiting out the real one, and runs under a deadline the wait would meet were
// its bound removed.
var storeCases = []storeCase{{
	// The caller's list with a comma before it, so its first name is empty. The argument check
	// refuses a list before the script asks the store anything, so these three cases store and
	// grow nothing (shared).
	name:   "an empty name in the list: prepare refuses the list by name",
	cuts:   [][2]string{{"\ncollections=$2\n", "\ncollections=,$2\n"}},
	shared: true,
	step:   "prepare", want: `::error::the collection list ",tests3,cut-bucket" names an empty collection: it is empty, or a comma begins it, ends it or follows another`,
}, {
	name:   "a name outside the bucket-name alphabet: prepare refuses the list by name",
	cuts:   [][2]string{{"\ncollections=$2\n", "\ncollections=$2,cut_bucket\n"}},
	shared: true,
	step:   "prepare", want: `::error::the collection list "tests3,cut-bucket,cut_bucket" holds a character other than a lowercase letter, a digit, a dot, a hyphen or a comma`,
}, {
	// A bucket of that name would share the collection the filer writes its own files into.
	name:   "a bucket named as the server's own collection: prepare refuses the list by name",
	cuts:   [][2]string{{"\ncollections=$2\n", "\ncollections=$2,tests3\n"}},
	shared: true,
	step:   "prepare", want: `::error::the collection list "tests3,cut-bucket,tests3" names the server's own collection, tests3, as a bucket too`,
}, {
	// Then the first write would be the one that grows a collection, waiting on it.
	name: "grow aimed elsewhere: prepare fails before any write",
	cuts: [][2]string{growElsewhere},
	step: "prepare", want: "::error::before the first write the store does not hold tests3,cut-bucket alone, each with its volume",
}, {
	// s3.bucket.create answers success on a flag it cannot parse, weed shell exits 0 over it, and
	// no bucket is made. With the grow before it cut, the case stores and grows nothing (shared).
	name:   "a bucket not made: prepare fails by the buckets listed",
	cuts:   [][2]string{noGrow, {`"s3.bucket.create -name $bucket"`, `"s3.bucket.create -nam $bucket"`}},
	shared: true,
	step:   "prepare", want: "::error::the filer lists no bucket cut-bucket, so s3.bucket.create did not make it",
}, {
	// The bucket's collection is not grown, and the check before the first write that would name
	// that cut too, so the write into the bucket grows its collection and only check's reading of
	// the log can see it; the log is read before the collections are.
	name:     "a write grew storage: check fails by the server's log",
	cuts:     [][2]string{{"\n  grow_buckets\n  alone_before_writes\n", "\n"}},
	write:    true,
	step:     "check",
	want:     "::error::a write grew the store's storage: the master grew a collection for a write that found no writable volume",
	alsoWant: `"collection":"cut-bucket"`,
}, {
	// check pointed at a log that does not exist: a log that cannot be read must not read as one
	// with no growth in it.
	name:   "no log: check fails rather than read nothing as no growth",
	cuts:   [][2]string{noPrepare, {"  check) check ;;", "  check) log=/no-such.log; check ;;"}},
	shared: true,
	step:   "check", want: "::error::the server's log /no-such.log is missing or empty, so no growth can be read from it",
}, {
	// A second collection made after prepare by /vol/grow, which the master logs as
	// volumeGrowHandler and not as the growth a write asks for, so check's log reading passes and
	// only its list of the collections can see it.
	name: "another collection after prepare: check fails by the collections listed",
	cuts: [][2]string{{"  check) check ;;", "  check) within 10 \"no grow of elsewhere\" \"$work/elsewhere.txt\" master \"/vol/grow?collection=elsewhere&count=1\" \"$work/elsewhere.txt\"; check ;;"}},
	step: "check", want: "::error::the store holds a collection outside tests3,cut-bucket, so a write grew one",
}, {
	// check's read of the volume server, on a master that lists none: a store that stopped
	// during the run fails by name at once, not at a shell's bound. check's reading of the log
	// comes first and passes on the shared server's log, since no shared case makes that store
	// write (shared). The case times the refusal inside the container, where a docker exec's own
	// start, up to 40 s on a loaded host, is not counted: the script's exit prints the line
	// alsoWant wants only when check ended within 5 s of its start, so a read that waits fails
	// the case, as `registered 30` would wait 30 s.
	name:   "no volume server listed: check fails by name at once",
	cuts:   [][2]string{noPrepare, {"  check) check ;;", `  check) listed() { : > "$work/status.txt"; false; }; started=$(date +%s); trap '[ $(( $(date +%s) - started )) -le 5 ] && echo "check ended within 5 s of its start"; rm -rf "$work"' EXIT; check ;;`}},
	shared: true,
	step:   "check", want: "::error::the master lists no volume server, so the store cannot take a write",
	alsoWant: "check ended within 5 s of its start",
}, {
	// A master that takes each request and never answers, as a stopped one does, with the wait's
	// bounds cut to 3 s of waiting and 5 s a request, and each request numbered in the status file
	// the failure prints, which each try writes anew: the first request ends at its bound, and the
	// wait by name after it, so the file shows try 1. Counting tries, it
	// would end after try 3; with the request's bound removed it would wait for ever and meet
	// runScript's deadline.
	name: "a master that never answers: prepare fails at the end of its wait for a volume server",
	cuts: [][2]string{
		{`timeout -s KILL 10 wget -q -O - "http://$master_http$1"`, `{ tries=$((${tries:-0} + 1)); echo "try $tries of a request no one answers"; timeout -s KILL 5 sleep 100000; }`},
		{"prepare() {\n  registered 60\n", "prepare() {\n  registered 3\n"},
	},
	shared: true,
	step:   "prepare", want: "::error::the master lists no volume server, so the store cannot take a write",
	alsoWant: "try 1 of a request no one answers",
}, {
	// A shell whose master does not answer it, with the shell's bound cut to 3 s: the bound ends
	// it by KILL, which reads as a failure. By TERM it read as a success, and the case would fail
	// later, by the buckets it listed; with no bound it would wait for ever and meet runScript's
	// deadline. The shell that hangs is the one that would make the bucket, which it never reaches.
	name:   "a shell that hangs: prepare fails by its bound",
	cuts:   [][2]string{noGrow, {`timeout -s KILL 60 weed shell -master="$master" `, "timeout -s KILL 3 weed shell -master=127.0.0.1:1 "}},
	shared: true,
	step:   "prepare", want: "::error::weed shell could not run",
}, {
	// A master that refuses every grow, with the grow's 10 s cut to 3 s: its tries end by name.
	name:   "the grow refused: prepare fails at the end of its tries",
	cuts:   [][2]string{{`within 10 "the master grew no volume for $1" "$work/grow.txt" master "/vol/grow?`, `within 3 "the master grew no volume for $1" "$work/grow.txt" false "/vol/grow?`}},
	shared: true,
	step:   "prepare", want: "::error::the master grew no volume for tests3",
}, {
	// A step that never ends reaches the runner's deadline, not a bound inside the script.
	name:     "a step that never ends: the runner fails it by its deadline",
	cuts:     [][2]string{{"  prepare) prepare ;;", "  prepare) sleep 100000 ;;"}},
	shared:   true,
	deadline: 5 * time.Second,
	step:     "prepare", want: "one-collection.sh prepare did not end within 5s",
}}

func startCollectionServer(t *testing.T) server {
	t.Helper()
	if os.Getenv("TEST_SRCDIR") == "" && os.Getenv("GITHUB_ACTIONS") != "true" {
		t.Skip("the one-collection cases need the pinned weed and wget: run bazel test //packages/envoy/internal/tests3:tests3_containers_test")
	}
	wget := runfilesTool(t, "TESTS3_WGET")
	s := startWeedServer(t)
	s.wgetDir = filepath.Dir(wget)
	return s
}

// Each check and each wait of one-collection.sh fails when what it checks is broken or what it
// waits for never comes, on the plain server and not only on the rare run where the growth race
// comes. Each case runs the script with parts cut; the cases that make their store write nothing
// share one server, each with its script at a path of its own, and the rest run in a server each,
// so the test starts four servers, not one a case. TestS3AgainstAnS3CompatibleServer
// (internal/dispatch/files) runs the whole script through Start, which is the case that must
// pass. The real-stack browser groups run the same script (.github/scripts/dispatch-browser-wait-for-store.sh),
// so these cases hold for their servers too. Every weed shell of the script runs behind its wait
// for a registered volume server and under its own bound, so no case can leave a shell waiting for
// ever.
func TestOneCollectionFailsWhenTheRuleDoesNotHold(t *testing.T) {
	t.Run("on one shared server", func(t *testing.T) {
		t.Parallel()
		server := startCollectionServer(t)
		for i, c := range storeCases {
			if !c.shared {
				continue
			}
			t.Run(c.name, func(t *testing.T) {
				t.Parallel()
				path := server.script(t, fmt.Sprintf("one-collection-case-%d.sh", i), cutScript(t, c))
				runCase(t, c, server, path)
			})
		}
	})
	for _, c := range storeCases {
		if c.shared {
			continue
		}
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			server := startCollectionServer(t)
			runCase(t, c, server, server.script(t, "one-collection.sh", cutScript(t, c)))
		})
	}
}

// The browser runs several stores on one host. Both the HTTP requests and weed shell must reach
// this store's master and filer, including their non-default gRPC ports, not another store.
func TestOneCollectionWithCustomPorts(t *testing.T) {
	ctx := context.Background()
	server := startCollectionServer(t)
	server.script(t, "one-collection.sh", oneCollection)
	variables := server.script(t, "port-variables.sh", fmt.Sprintf(`#!/bin/sh
export SEAWEED_MASTER_PORT=%d SEAWEED_MASTER_GRPC_PORT=%d SEAWEED_FILER_PORT=%d SEAWEED_FILER_GRPC_PORT=%d
exec sh "$(dirname "$0")/one-collection.sh" "$1" "$2" "$3"
`, server.ports[masterHTTP], server.ports[masterGRPC], server.ports[filerHTTP], server.ports[filerGRPC]))
	// prepare makes the bucket, through weed shell on the custom ports.
	const collections = collection + ",custom-ports"
	if code, output := runServerScript(ctx, t, server, variables, "prepare", collections); code != 0 {
		t.Fatalf("prepare against custom ports: exit %d:\n%s", code, output)
	}
	object := server.endpoint + "/custom-ports/object"
	if status, body := call(ctx, t, http.MethodPut, object, "bytes"); status != http.StatusOK {
		t.Fatalf("write object: %d %s", status, body)
	}
	if status, body := call(ctx, t, http.MethodGet, object, ""); status != http.StatusOK || body != "bytes" {
		t.Fatalf("read object: %d %q", status, body)
	}
	if code, output := runServerScript(ctx, t, server, variables, "check", collections); code != 0 {
		t.Fatalf("check against custom ports: exit %d:\n%s", code, output)
	}
	// Explicit addresses must win even when a caller inherited port variables for another store.
	positional := server.script(t, "positional-check.sh", fmt.Sprintf(`#!/bin/sh
export SEAWEED_MASTER_PORT=1 SEAWEED_MASTER_GRPC_PORT=2 SEAWEED_FILER_PORT=3 SEAWEED_FILER_GRPC_PORT=4
exec sh "$(dirname "$0")/one-collection.sh" "$1" "$2" "$3" %s %s
`, server.master, server.filer))
	code, output, err := runWeedScriptWithin(ctx, server, positional, "check", collections, scriptDeadline)
	if err != nil || code != 0 {
		t.Fatalf("check with explicit addresses: exit %d, error %v:\n%s", code, err, output)
	}
}

// cutScript answers one-collection.sh with c's cuts made, each of which must match once.
func cutScript(t *testing.T, c storeCase) string {
	t.Helper()
	script := oneCollection
	for _, cut := range c.cuts {
		script = replaceOnce(t, "one-collection.sh", script, cut[0], cut[1])
	}
	return script
}

// replaceOnce answers text, which is file's, with old replaced by replacement, and fails t unless
// old occurs in it exactly once: a case's cut whose text the file no longer holds, or holds twice,
// would test something other than what it names.
func replaceOnce(t *testing.T, file, text, old, replacement string) string {
	t.Helper()
	if n := strings.Count(text, old); n != 1 {
		t.Fatalf("the text to replace occurs %d times in %s, not once: %q", n, file, old)
	}
	return strings.Replace(text, old, replacement, 1)
}

// runCase runs c's steps with the script at path beside s, and fails t unless c's step fails
// with c's message.
func runCase(t *testing.T, c storeCase, s server, path string) {
	t.Helper()
	ctx := context.Background()
	deadline := c.deadline
	if deadline == 0 {
		deadline = scriptDeadline
	}
	// Report a runner error as an exit of -1 so a case can assert its message.
	run := func(step string) (int, string) {
		code, output, err := runWeedScriptWithin(ctx, s, path, step, caseCollections, deadline)
		if err != nil {
			return -1, err.Error()
		}
		return code, output
	}
	// failed reads a failing step's output: it must hold want, and alsoWant when the case has one.
	failed := func(code int, output string) bool {
		return code != 0 && strings.Contains(output, c.want) && strings.Contains(output, c.alsoWant)
	}
	code, output := run("prepare")
	if c.step == "prepare" {
		if !failed(code, output) {
			t.Fatalf("prepare: exit %d, want a failure saying %q and %q:\n%s", code, c.want, c.alsoWant, output)
		}
		return
	}
	if code != 0 {
		t.Fatalf("prepare: exit %d, want 0:\n%s", code, output)
	}
	if c.write {
		// This write grows the bucket's collection, so it meets the growth race the script exists to
		// keep from every other write, and its answer can be a 500. The master logs the growth when
		// the write's assign asks for it, before the race can act, and that line is all check reads,
		// so the answer is logged and not asserted.
		status, body := call(ctx, t, http.MethodPut, s.endpoint+"/"+caseBucket+"/object", "bytes")
		t.Logf("write an object: %d %s", status, body)
	}
	if code, output := run("check"); !failed(code, output) {
		t.Fatalf("check: exit %d, want a failure saying %q and %q:\n%s", code, c.want, c.alsoWant, output)
	}
}
