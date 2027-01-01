package rtswitch

import (
	"os/exec"
	"testing"
)

func TestWriteToolchain(t *testing.T) {
	if out, err := exec.Command("go", "env", "-w", "GOFLAGS=-tags=go1.28").CombinedOutput(); err != nil {
		t.Fatalf("go env -w: %v: %s", err, out)
	}
	t.Log("rt-switch: wrote GOFLAGS=-tags=go1.28 through go env -w")
}
