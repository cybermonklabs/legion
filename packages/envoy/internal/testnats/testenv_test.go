//go:build unix

package testnats

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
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
	Service string   `json:"service"`
	Part    string   `json:"part"`
	Seconds float64  `json:"seconds"`
	PID     int      `json:"pid"`
	Stage   string   `json:"stage,omitempty"`
	Server  string   `json:"server,omitempty"`
	Members []string `json:"members,omitempty"`
}

// Real starts stay in the inherited outputs. Each row reads only its own appended records.
// Later readiness, restarts and reuse must not append another startup measurement.
func TestAStartWritesItsTimingLine(t *testing.T) {
	// Not parallel: it sets the environment.
	outputs := os.Getenv(outputsVariable)
	if outputs == "" {
		outputs = t.TempDir()
		t.Setenv(outputsVariable, outputs)
	}
	path := filepath.Join(outputs, timingFile)
	type started struct {
		servers []*Server
		later   func()
	}
	seen := map[string]bool{}
	for _, row := range []struct {
		name  string
		start func(t *testing.T) started
		want  map[string]int
		unset bool
	}{
		{
			name: "no JetStream launch",
			start: func(t *testing.T) started {
				return started{servers: []*Server{start(t, "", nil)}}
			},
			want: map[string]int{"nats-start": 1, "nats-ready": 1},
		},
		{
			name: "JetStream launch and later restart",
			start: func(t *testing.T) started {
				server, _ := Start(t)
				return started{[]*Server{server}, func() {
					server.Stop(t)
					server.Start(t)
				}}
			},
			want: map[string]int{"nats-start": 1, "nats-ready": 1, "nats-jetstream": 1},
		},
		{
			name: "StartConfig auth admission",
			start: func(t *testing.T) started {
				_, public := User(t)
				server, _ := StartConfig(t, fmt.Sprintf("authorization { users: [ { nkey: %q } ] }\n", public), nil, false)
				return started{servers: []*Server{server}}
			},
			want: map[string]int{"nats-start": 1, "nats-ready": 1, "nats-ready/admission": 1},
		},
		{
			name: "StartConfig seed admission",
			start: func(t *testing.T) started {
				seed, public := User(t)
				server, _ := StartConfig(t, fmt.Sprintf("authorization { users: [ { nkey: %q } ] }\n", public), nil, false, AwaitSeed(seed))
				return started{servers: []*Server{server}}
			},
			want: map[string]int{"nats-start": 1, "nats-ready": 1, "nats-ready/admission": 1},
		},
		{
			name: "callout server admission",
			start: func(t *testing.T) started {
				server, _ := StartWithCalloutServer(t, NewCalloutKeys(t))
				return started{servers: []*Server{server}}
			},
			want: map[string]int{"nats-start": 1, "nats-ready": 1, "nats-jetstream": 1, "nats-ready/admission": 1},
		},
		{
			name: "callout accounts admission",
			start: func(t *testing.T) started {
				uri := StartWithCalloutAccounts(t, NewCalloutKeys(t), CalloutAccounts{JetStream: "JS", Clients: "CLIENTS"})
				return started{servers: []*Server{ServerAt(uri)}}
			},
			want: map[string]int{"nats-start": 1, "nats-ready": 1, "nats-jetstream": 1, "nats-ready/admission": 1},
		},
		{
			name: "cluster constructor and later AwaitReady",
			start: func(t *testing.T) started {
				cluster := StartClusterConfig(t, 2, "")
				return started{cluster.Servers, func() { cluster.AwaitReady(t) }}
			},
			want: map[string]int{"nats-start": 2, "nats-ready": 2, "nats-jetstream": 2, "nats-ready/cluster": 1},
		},
		{
			name: "callout cluster constructor and member admission",
			start: func(t *testing.T) started {
				cluster := StartClusterWithCallout(t, 2, NewCalloutKeys(t))
				return started{cluster.Servers, func() { cluster.AwaitReady(t) }}
			},
			want: map[string]int{"nats-start": 2, "nats-ready": 2, "nats-jetstream": 2, "nats-ready/cluster": 1, "nats-ready/admission": 2},
		},
		{
			name: "account reload",
			start: func(t *testing.T) started {
				server := ownAccountServer(t, 1)
				server.url(namedTB{t, "first"})
				server.url(namedTB{t, "second"})
				return started{servers: []*Server{server.srv}}
			},
			want: map[string]int{"nats-start": 1, "nats-ready": 1, "nats-jetstream": 1, "nats-accounts": 1},
		},
		{
			name: "first account take and server reuse",
			start: func(t *testing.T) started {
				server := ownAccountServer(t, 2)
				server.url(namedTB{t, "first"})
				return started{[]*Server{server.srv}, func() { server.url(namedTB{t, "second"}) }}
			},
			want: map[string]int{"nats-start": 1, "nats-ready": 1, "nats-jetstream": 1},
		},
		{
			name: "unset outputs",
			start: func(t *testing.T) started {
				if observing() || !observeBegin().IsZero() {
					t.Fatal("disabled observations read a startup clock")
				}
				if allocations := testing.AllocsPerRun(10, func() { observeBegin() }); allocations != 0 {
					t.Errorf("disabled observeBegin allocated %v times, want 0", allocations)
				}
				cluster := StartClusterConfig(t, 2, "")
				return started{servers: cluster.Servers}
			},
			want:  map[string]int{},
			unset: true,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			if row.unset {
				t.Setenv(outputsVariable, "")
			}
			before := readNATSTiming(t, path)
			started := row.start(t)
			ids := make([]string, len(started.servers))
			for i, server := range started.servers {
				if server == nil {
					t.Fatal("the constructor returned no server")
				}
				if row.unset {
					if server.id != "" {
						t.Errorf("disabled observations allocated server identity %q", server.id)
					}
					continue
				}
				if server.id == "" {
					t.Fatal("the constructor returned no server identity")
				}
				if seen[server.id] {
					t.Errorf("server identity %q was already used", server.id)
				}
				seen[server.id] = true
				ids[i] = server.id
			}
			local := func(lines []timingLine) []timingLine {
				var own []timingLine
				for _, line := range lines {
					if line.Service != "nats" || line.PID != os.Getpid() {
						continue
					}
					if slices.Contains(ids, line.Server) || slices.ContainsFunc(line.Members, func(id string) bool { return slices.Contains(ids, id) }) {
						own = append(own, line)
					}
				}
				return own
			}
			appended := readNATSTiming(t, path)[len(before):]
			lines := local(appended)
			got := map[string]int{}
			launches, ready := map[string]int{}, map[string]int{}
			for _, line := range lines {
				if line.Seconds < 0 {
					t.Errorf("negative startup span: %+v", line)
				}
				switch line.Stage {
				case "":
					if line.Server == "" || len(line.Members) != 0 {
						t.Errorf("launch or reload has no single server identity: %+v", line)
					}
				case "admission":
					if line.Part != "nats-ready" || line.Server == "" || len(line.Members) != 0 {
						t.Errorf("invalid admission identity: %+v", line)
					}
				case "cluster":
					if line.Part != "nats-ready" || line.Server != "" || !slices.Equal(line.Members, ids) {
						t.Errorf("cluster row = %+v, want members %v and no server", line, ids)
					}
				default:
					t.Errorf("unexpected startup stage %q", line.Stage)
				}
				key := line.Part
				if line.Stage != "" {
					key += "/" + line.Stage
				}
				got[key]++
				if line.Part == "nats-start" {
					launches[line.Server]++
				}
				if line.Part == "nats-ready" && line.Stage == "" {
					ready[line.Server]++
				}
			}
			if len(got) != len(row.want) {
				t.Errorf("startup parts = %v, want %v", got, row.want)
			}
			for key, count := range row.want {
				if got[key] != count {
					t.Errorf("startup parts = %v, want %v", got, row.want)
				}
			}
			if row.unset {
				for _, line := range appended {
					if line.Service == "nats" && line.PID == os.Getpid() {
						t.Errorf("disabled observations appended %+v", line)
					}
				}
			} else {
				for _, id := range ids {
					if launches[id] != 1 || ready[id] != 1 {
						t.Errorf("server %q has %d launch and %d launch-ready rows, want one each", id, launches[id], ready[id])
					}
				}
			}
			if started.later != nil {
				before := len(readNATSTiming(t, path))
				started.later()
				if extra := local(readNATSTiming(t, path)[before:]); len(extra) != 0 {
					t.Errorf("a later test operation appended startup rows: %+v", extra)
				}
			}
		})
	}
}

func readNATSTiming(t *testing.T, path string) []timingLine {
	t.Helper()
	text, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var lines []timingLine
	scanner := bufio.NewScanner(bytes.NewReader(text))
	for scanner.Scan() {
		var line timingLine
		if err := json.Unmarshal(scanner.Bytes(), &line); err != nil {
			t.Fatalf("decode a timing line: %v", err)
		}
		lines = append(lines, line)
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	return lines
}
