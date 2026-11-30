package fetch

import (
	"encoding/json"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// The go command the fetch runs reads no go env file: a value `go env -w` wrote there (an
// exemption of golang.org/toolchain from the checksum database, say) never reaches it, and an
// empty value in its environment means empty.
func TestGoFetchReadsNoGoEnvFile(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("no go on PATH")
	}
	file := filepath.Join(t.TempDir(), "env")
	if err := os.WriteFile(file, []byte("GONOSUMDB=golang.org/toolchain\nGOPRIVATE=golang.org\nGONOPROXY=golang.org\nGOINSECURE=golang.org\nGOFLAGS=-insecure\nGOPROXY=direct\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOENV", file)
	cmd := exec.Command("go", "env", "-json", "GONOSUMDB", "GOPRIVATE", "GONOPROXY", "GOINSECURE", "GOFLAGS", "GOENV")
	cmd.Env = goEnv()
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]string
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"GONOSUMDB": "", "GOPRIVATE": "", "GONOPROXY": "", "GOINSECURE": "", "GOFLAGS": "", "GOENV": ""}
	if !maps.Equal(got, want) {
		t.Fatalf("go env reads %v, want %v", got, want)
	}
}
