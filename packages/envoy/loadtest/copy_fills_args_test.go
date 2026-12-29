package main

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadgenAcceptsTheClustersCopyFillArguments(t *testing.T) {
	source, err := os.ReadFile("cluster/cluster.sh")
	if err != nil {
		t.Fatal(err)
	}
	var composition []string
	for _, line := range strings.Split(string(source), "\n") {
		if strings.Contains(line, "script=$(copy_script copy-fills ") || strings.Contains(line, "script=${script/\\/work\\/loadgen copy /\\/work\\/loadgen copy-fills }") {
			composition = append(composition, strings.TrimSpace(line))
		}
	}
	if len(composition) != 2 {
		t.Fatalf("found %d lines composing the fill command, want two", len(composition))
	}
	for _, target := range []string{"cloudsql", "incluster"} {
		for _, migrated := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/image=%t", target, migrated), func(t *testing.T) {
				root := t.TempDir()
				dsnFile := filepath.Join(root, "dsn")
				if err := os.WriteFile(dsnFile, []byte("postgres://dispatch@192.0.2.11/dispatch"), 0o600); err != nil {
					t.Fatal(err)
				}
				state := fmt.Sprintf(`{"database":%q,"images":{"dispatch":"example/image"},"cloudsql":{"instance":"loadtest-contract","instance_prefix":"loadtest-","prod_address":"192.0.2.10","host":"192.0.2.11","port":"5432"}}`, target)
				if migrated {
					state = strings.TrimSuffix(state, "}") + `,"image_migrations":{"dispatch":{"image":"example/image","host":"192.0.2.11","port":"5432","job":{"completed_at":"2026-12-01T00:00:00Z"}}}}`
				}
				stateFile := filepath.Join(root, "state.json")
				if err := os.WriteFile(stateFile, []byte(state), 0o600); err != nil {
					t.Fatal(err)
				}
				cmd := exec.Command("bash", "-c", `source cluster/cluster.sh
STATE=$1 RUN=contract COPY_DIR=$2 NS=loadtest DSN_INSTANCE=loadtest-contract
kube() { printf '%s' contract; }
kube_lock_get() { printf '%s' '{"data":{"run":"contract"}}'; }
copy_load_state
COPY_DSN_ENV_PREFIX='f=$3'
/work/loadgen() { printf '%s\0' "$@"; }
`+strings.Join(composition, "\n")+`
eval "$script"`, "bash", stateFile, root, dsnFile)
				var stderr bytes.Buffer
				cmd.Stderr = &stderr
				output, err := cmd.Output()
				if err != nil {
					t.Fatalf("compose copy fill arguments: %v: %s", err, &stderr)
				}
				args := strings.Split(strings.TrimSuffix(string(output), "\x00"), "\x00")
				var stdout, diagnostics bytes.Buffer
				status, flags := runLoadgen(append(args, "-h"), &stdout, &diagnostics)
				if status != 0 || flags == nil || flags.Name() != "copy-fills" {
					t.Fatalf("loadgen %q: exit %d, flags=%v, stderr=%s", args, status, flags, &diagnostics)
				}
			})
		}
	}
}
