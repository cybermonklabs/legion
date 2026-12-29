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
	baseSchemaFile   = "packages/envoy/internal/contracts/dispatch_frame_generated.go"
	frozenSchemaFile = "packages/contracts/fixtures/base-dispatch-frame-schema.json"
	baseReaderFile   = "packages/envoy/internal/contracts/dispatch_frame.go"
	basePackages     = "packages/envoy/internal/dispatch/"
	baseSendersFile  = basePackages + "model/posts_model.go"
)

type frozenCopy struct {
	name   string
	commit string
	copied []byte
	base   string
	want   func(t *testing.T, base []byte) []byte
}

func frozenCopies(t *testing.T) []frozenCopy {
	t.Helper()
	schema := readRepositoryFile(t, frozenSchemaFile)
	reader := readLocalFile(t, "base_payload_reader.go")
	readerSchema := readLocalFile(t, "base_payload_schema.go")
	return []frozenCopy{
		{"the frozen frame schema", commentCommit(t, schema), schema, baseSchemaFile, func(t *testing.T, base []byte) []byte {
			return append(withCommentOf(schema)(t, frameSchema(t, base)), '\n')
		}},
		{"the schema the reader reads", PayloadReaderCommit, readerSchema, baseSchemaFile, func(t *testing.T, base []byte) []byte {
			schema := frameSchema(t, base)
			return bytes.Replace(inPackage("contracts", "releaseonepin")(t, base), schema,
				withCommentOf([]byte(dispatchFrameSchemaJSON))(t, schema), 1)
		}},
		{"the reader", PayloadReaderCommit, reader, baseReaderFile, inPackage("contracts", "releaseonepin")},
		{"the base senders' predicates", BaseSendersCommit, readLocalFile(t, "base_senders.go"), baseSendersFile, senderPredicates},
	}
}

// senderPredicates is the two parts of the base's model file that base_senders.go copies: each runs
// from the first of its lines to the declaration that follows it.
func senderPredicates(t *testing.T, base []byte) []byte {
	t.Helper()
	copied := []byte("package releaseonepin\n")
	for _, part := range []struct{ first, after string }{
		{"// OwnerlessCommentSQL is ", "// MentionAbandonedSQL is "},
		{"// LaterReleasePostSQL is ", "// laterReleaseSendsAloneSQL is "},
	} {
		_, rest, begun := bytes.Cut(base, []byte("\n"+part.first))
		text, _, ended := bytes.Cut(rest, []byte("\n"+part.after))
		if !begun || !ended {
			t.Fatalf("the base's model file holds no part from %q to %q", part.first, part.after)
		}
		copied = append(append(copied, "\n"+part.first...), text...)
	}
	return copied
}

// If this test fails because it is brittle, delete it.
func TestTheBaseSkipsWhereGuardSkipsSays(t *testing.T) {
	t.Parallel()
	pin, checkout := pinnedCommit(t), testcheckout.Dir(t)
	files := map[string][]byte{}
	for _, skip := range GuardSkips {
		if files[skip.File] == nil {
			files[skip.File] = gitBlob(t, checkout, pin, basePackages+skip.File)
		}
		if held := bytes.Count(files[skip.File], []byte(skip.Source)); held != skip.Count {
			t.Errorf("%s: %s at %s holds %s %d times, want %d: read the base's senders again", skip.Site, skip.File, pin, skip.Source, held, skip.Count)
		}
	}
}

func TestTheFrozenBaseCopiesNameThePin(t *testing.T) {
	t.Parallel()
	pin := pinnedCommit(t)
	checkout := testcheckout.Dir(t)
	t.Run("the archived TypeScript readers", func(t *testing.T) {
		t.Parallel()
		requireArchivedBaseCopies(t, checkout, pin)
	})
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

func inPackage(from, to string) func(t *testing.T, base []byte) []byte {
	return func(t *testing.T, base []byte) []byte {
		t.Helper()
		fromClause, toClause := []byte("package "+from+"\n"), []byte("package "+to+"\n")
		if bytes.Count(base, fromClause) != 1 {
			t.Fatalf("the base file does not hold exactly one package clause of %s", from)
		}
		return bytes.Replace(base, fromClause, toClause, 1)
	}
}

func frameSchema(t *testing.T, base []byte) []byte {
	t.Helper()
	_, rest, found := bytes.Cut(base, []byte("const dispatchFrameSchemaJSON = `"))
	if !found {
		t.Fatal("the base's generated Go file holds no frame schema")
	}
	schema, after, found := bytes.Cut(rest, []byte("`"))
	if !found || len(bytes.TrimSpace(after)) != 0 {
		t.Fatal("the base's generated Go file holds no complete frame schema literal")
	}
	return schema
}

func readLocalFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return data
}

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
	cmd := gitCommand(dir, "cat-file", "blob", commit+":"+path)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git cannot read %s at %s in the checkout of %s (%v: %s); a clone that does not hold the pin cannot run this test",
			path, commit, dir, err, strings.TrimSpace(stderr.String()))
	}
	return out
}

func gitCommand(dir string, args ...string) *exec.Cmd {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	for _, entry := range os.Environ() {
		if !strings.HasPrefix(entry, "GIT_") {
			cmd.Env = append(cmd.Env, entry)
		}
	}
	return cmd
}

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
