//go:build unix

package testnats

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Under Bazel a server keeps its directory, and with it its JetStream store, under the test's own
// TEST_TMPDIR, the directory Bazel gives each test action inside its sandbox and removes after it.
// Under a plain go test, which sets no TEST_TMPDIR, it keeps the default directory for temporary
// files (os.TempDir), as it did before.
func TestTheStoreIsUnderTheTestTmpdir(t *testing.T) {
	// Not parallel: it sets the environment.
	t.Run("TEST_TMPDIR set", func(t *testing.T) {
		tmpdir := t.TempDir()
		t.Setenv("TEST_TMPDIR", tmpdir)
		server, _ := Start(t)
		if !under(server.StoreDir(), tmpdir) {
			t.Fatalf("the server's store is %s, want it under TEST_TMPDIR %s", server.StoreDir(), tmpdir)
		}
	})
	t.Run("TEST_TMPDIR unset", func(t *testing.T) {
		t.Setenv("TEST_TMPDIR", "")
		if err := os.Unsetenv("TEST_TMPDIR"); err != nil {
			t.Fatal(err)
		}
		server, _ := Start(t)
		if !under(server.StoreDir(), os.TempDir()) {
			t.Fatalf("the server's store is %s, want it under the default directory for temporary files %s", server.StoreDir(), os.TempDir())
		}
	})
}

// under reports whether path is inside dir.
func under(path, dir string) bool {
	rel, err := filepath.Rel(dir, path)
	return err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// timingLine is one line of services-start.jsonl, the shape the Postgres launcher writes too
// (bazel/postgres/pg_server.sh).
type timingLine struct {
	Service string  `json:"service"`
	Part    string  `json:"part"`
	Seconds float64 `json:"seconds"`
	PID     int     `json:"pid"`
}

// A server's first start appends its timing lines to services-start.jsonl in the directory where
// Bazel keeps a test's undeclared outputs, one JSON object a line, for the pilot's reader: nats-start
// and nats-ready for every server, nats-jetstream for one with JetStream, and nats-accounts for each
// reload that declares more accounts on an account server (URL). pid is this process's, which the
// server runs in. A Stop and a Start of the same server write nothing more: the lines are the
// server's start, once for each server. A server with no JetStream writes no nats-jetstream line,
// the control of the row that has one.
func TestAStartWritesItsTimingLine(t *testing.T) {
	// Not parallel: it sets the environment.
	for _, row := range []struct {
		name  string
		start func(t *testing.T)
		want  map[string]int
	}{
		{
			name: "a server with JetStream, stopped and started again",
			start: func(t *testing.T) {
				server, _ := Start(t)
				server.Stop(t)
				server.Start(t)
			},
			want: map[string]int{"nats-start": 1, "nats-ready": 1, "nats-jetstream": 1},
		},
		{
			name: "a server with no JetStream",
			start: func(t *testing.T) {
				_, public := User(t)
				StartConfig(t, fmt.Sprintf("authorization {\n  users: [ { nkey: %q } ]\n}\n", public), nil, false)
			},
			want: map[string]int{"nats-start": 1, "nats-ready": 1},
		},
		{
			name: "an account server that declares more accounts",
			start: func(t *testing.T) {
				server := ownAccountServer(t, 1)
				server.url(namedTB{t, "first"})
				server.url(namedTB{t, "second"})
			},
			want: map[string]int{"nats-start": 1, "nats-ready": 1, "nats-jetstream": 1, "nats-accounts": 1},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			outputs := t.TempDir()
			t.Setenv("TEST_UNDECLARED_OUTPUTS_DIR", outputs)
			row.start(t)
			text, err := os.ReadFile(filepath.Join(outputs, "services-start.jsonl"))
			if err != nil {
				t.Fatalf("read the timing lines: %v", err)
			}
			got := map[string]int{}
			lines := bufio.NewScanner(bytes.NewReader(text))
			for lines.Scan() {
				var line timingLine
				decoder := json.NewDecoder(strings.NewReader(lines.Text()))
				decoder.DisallowUnknownFields()
				if err := decoder.Decode(&line); err != nil {
					t.Fatalf("the timing line %q is no {service, part, seconds, pid} object: %v", lines.Text(), err)
				}
				if line.Service != "nats" || line.PID != os.Getpid() || line.Seconds < 0 {
					t.Errorf("the timing line %q names service %q, pid %d and %v seconds, want nats, this process's %d and a span", lines.Text(), line.Service, line.PID, line.Seconds, os.Getpid())
				}
				got[line.Part]++
			}
			if len(got) != len(row.want) {
				t.Fatalf("the start wrote the parts %v, want %v:\n%s", got, row.want, text)
			}
			for part, n := range row.want {
				if got[part] != n {
					t.Fatalf("the start wrote the parts %v, want %v:\n%s", got, row.want, text)
				}
			}
		})
	}
}
