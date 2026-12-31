//go:build unix

package testnats

func (h *HubProcess) ScratchKill() {
	h.mu.Lock()
	defer h.mu.Unlock()
	_ = h.process.cmd.Process.Kill()
}
