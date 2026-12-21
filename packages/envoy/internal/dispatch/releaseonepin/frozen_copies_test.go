package releaseonepin

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/testcheckout"
)

// repositoryRoot is the repository's root from this package's directory: the source tree under go
// test, and under Bazel the test's runfiles, which hold each file the target names in its data.
const repositoryRoot = "../../../../.."

const (
	pinsFile         = "packages/envoy/scripts/dispatch-build-pins.txt"
	pinName          = "RELEASE_ONE_BASE_COMMIT"
	baseSchemaFile   = "packages/contracts/schemas/dispatch-frame.schema.json"
	frozenSchemaFile = "packages/contracts/fixtures/base-dispatch-frame-schema.json"
	baseReaderFile   = "packages/envoy/internal/contracts/dispatch_frame.go"
	baseSendersFile  = "packages/envoy/internal/dispatch/outbox/intents.go"
)

// frozenCopy is one file a release-1 check reads as the base build has it: the commit the copy
// names, the copy's bytes, the file it copies, and that file's bytes at the commit as the copy
// must hold them, with the one change the copy makes on purpose.
type frozenCopy struct {
	name   string
	commit string
	copied []byte
	base   string
	want   func(t *testing.T, base []byte) []byte
}

// frozenCopies is every frozen copy of a base reader: the frozen frame schema, which the
// TypeScript checks and TestEachReleaseOneFrameIsValidUnderTheBaseSchema read and whose $comment
// names its commit, the Go reader DispatchPayloadIsEvent with the schema it reads, and the base
// senders' predicates the api package's TestABaseSenderTakesNoReleaseOneAttempt copies
// (BaseSendersCommit), which hold no predicate while the pinned base carries no guard.
func frozenCopies(t *testing.T) []frozenCopy {
	t.Helper()
	schema := readRepositoryFile(t, frozenSchemaFile)
	reader, err := os.ReadFile("base_payload_reader.go")
	if err != nil {
		t.Fatalf("read the reader's copy: %v", err)
	}
	return []frozenCopy{
		{"the frozen frame schema", commentCommit(t, schema), schema, baseSchemaFile, withCommentOf(schema)},
		{"the schema the reader reads", PayloadReaderCommit, []byte(dispatchFrameSchemaJSON + "\n"), baseSchemaFile,
			withCommentOf([]byte(dispatchFrameSchemaJSON))},
		{"the reader", PayloadReaderCommit, reader, baseReaderFile, inPackage("contracts", "releaseonepin")},
		{"the base senders' predicates", BaseSendersCommit, nil, baseSendersFile, func(*testing.T, []byte) []byte { return nil }},
	}
}

// TestTheFrozenBaseCopiesNameThePin holds each frozen copy to the base build release 1 serves
// beside: the commit it names is RELEASE_ONE_BASE_COMMIT, and its bytes are that commit's file, by
// digest, read from the checkout's history. A copy refreshed from this tree, or a pin moved
// without copying the files again from the new commit, fails here.
func TestTheFrozenBaseCopiesNameThePin(t *testing.T) {
	t.Parallel()
	pin := pinnedCommit(t)
	checkout := testcheckout.Dir(t)
	for _, c := range frozenCopies(t) {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if c.commit != pin {
				t.Fatalf("%s names commit %s, but %s in %s is %s: copy %s again from the pin and name it",
					c.name, c.commit, pinName, pinsFile, pin, c.base)
			}
			want := c.want(t, gitBlob(t, checkout, pin, c.base))
			if got, wanted := sha256.Sum256(c.copied), sha256.Sum256(want); got != wanted {
				t.Fatalf("%s (sha256 %x) is not %s at %s (sha256 %x, as the copy holds it); %s",
					c.name, got, c.base, pin, wanted, firstDifference(c.copied, want))
			}
		})
	}
}

// pinnedCommit is the one value the pins file gives RELEASE_ONE_BASE_COMMIT, a full commit id.
func pinnedCommit(t *testing.T) string {
	t.Helper()
	var values []string
	lines := bufio.NewScanner(bytes.NewReader(readRepositoryFile(t, pinsFile)))
	for lines.Scan() {
		if value, found := strings.CutPrefix(lines.Text(), pinName+"="); found {
			values = append(values, value)
		}
	}
	if len(values) != 1 || !fullCommit.MatchString(values[0]) {
		t.Fatalf("%s gives %s %q, want one full commit id", pinsFile, pinName, values)
	}
	return values[0]
}

var fullCommit = regexp.MustCompile(`^[0-9a-f]{40}$`)

// commentCommit is the commit the $comment of schema, a frozen JSON Schema, names.
func commentCommit(t *testing.T, schema []byte) string {
	t.Helper()
	var document struct {
		Comment string `json:"$comment"`
	}
	if err := json.Unmarshal(schema, &document); err != nil {
		t.Fatalf("read the frozen schema: %v", err)
	}
	commit := regexp.MustCompile(`\b[0-9a-f]{40}\b`).FindString(document.Comment)
	if commit == "" {
		t.Fatalf("the frozen schema's $comment %q names no commit", document.Comment)
	}
	return commit
}

// withCommentOf is the base's JSON Schema with the $comment of copied, a frozen copy, in place of
// its own: the copy's comment names the commit where the base's names its generator.
func withCommentOf(copied []byte) func(t *testing.T, base []byte) []byte {
	return func(t *testing.T, base []byte) []byte {
		t.Helper()
		from, to := commentMember(t, base), commentMember(t, copied)
		if bytes.Count(base, from) != 1 {
			t.Fatalf("the base schema holds its $comment member %d times, want once", bytes.Count(base, from))
		}
		return bytes.Replace(base, from, to, 1)
	}
}

// commentMember is the $comment member of the JSON object document as its text writes it.
func commentMember(t *testing.T, document []byte) []byte {
	t.Helper()
	var members map[string]json.RawMessage
	if err := json.Unmarshal(document, &members); err != nil {
		t.Fatalf("read a frame schema: %v", err)
	}
	comment, ok := members["$comment"]
	if !ok {
		t.Fatal("a frame schema has no $comment")
	}
	return append([]byte(`"$comment": `), comment...)
}

// inPackage is a Go file of package from with its package clause naming package to, the one line
// a Go copy changes.
func inPackage(from, to string) func(t *testing.T, base []byte) []byte {
	return func(t *testing.T, base []byte) []byte {
		t.Helper()
		rest, found := bytes.CutPrefix(base, []byte("package "+from+"\n"))
		if !found {
			t.Fatalf("the base file does not open with the package clause of %s", from)
		}
		return append([]byte("package "+to+"\n"), rest...)
	}
}

// readRepositoryFile reads path, a file of the repository the target names in its data.
func readRepositoryFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(repositoryRoot, path))
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return data
}

// gitBlob is path at commit, read by git from the history of the checkout that holds dir. A pod
// hands every process GIT_* variables, which outrank the directory git runs in, so the child gets
// none of them.
func gitBlob(t *testing.T, dir, commit, path string) []byte {
	t.Helper()
	cmd := exec.Command("git", "cat-file", "blob", commit+":"+path)
	cmd.Dir = dir
	for _, entry := range os.Environ() {
		if !strings.HasPrefix(entry, "GIT_") {
			cmd.Env = append(cmd.Env, entry)
		}
	}
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git cannot read %s at %s in the checkout of %s (%v: %s); a clone that does not hold the pin cannot run this test",
			path, commit, dir, err, strings.TrimSpace(stderr.String()))
	}
	return out
}

// firstDifference names the first line at which got and want differ.
func firstDifference(got, want []byte) string {
	gotLines, wantLines := strings.Split(string(got), "\n"), strings.Split(string(want), "\n")
	for i := range max(len(gotLines), len(wantLines)) {
		var g, w string
		if i < len(gotLines) {
			g = gotLines[i]
		}
		if i < len(wantLines) {
			w = wantLines[i]
		}
		if g != w {
			return fmt.Sprintf("the first difference is at line %d: the copy holds %q where the base holds %q", i+1, g, w)
		}
	}
	return "the two differ in no line"
}
