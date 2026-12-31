//go:build unix

package testnats

import (
	"os"
	"path/filepath"
	"testing"
)

// TesterKill ends the server's process with SIGKILL and waits until it is gone.
func (h *HubProcess) TesterKill(t testing.TB) {
	t.Helper()
	h.mu.Lock()
	p := h.process
	h.mu.Unlock()
	p.shutdownOnce.Do(func() {
		_ = p.cmd.Process.Kill()
		<-p.reaped
		_ = p.stdin.Close()
		<-p.outputDone
		_ = p.outputR.Close()
	})
}

// TesterStartAgain starts the killed server again with the configuration that it had.
func (h *HubProcess) TesterStartAgain(t testing.TB) {
	t.Helper()
	config, err := os.ReadFile(filepath.Join(h.dir, "nats.conf"))
	if err != nil {
		t.Fatal(err)
	}
	h.launch(t, string(config))
}
