package testexec

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// PipeHolder is shell for a child that keeps its inherited output pipes open after its parent
// command exits. Run it as `sh -c <PipeHolder> sh DIR`, or inside single quotes in a script
// (`setsid sh -c '<PipeHolder>' sh DIR &`). Its text holds no single quote.
// Attach a PipeLifeline reader as fd 3. The child writes DIR/holding and waits for EOF on fd 3.
// docs/testing/the-fixtures-a-test-takes-rather-than-copies.md states the cleanup rule.
const PipeHolder = `{ :; } <&3 || exit 2; { :; } >"$1/holding" || exit 2; read -r hold <&3; exit 0`

// PipeHolderMark is the path in dir of the mark PipeHolder writes once its shell is running.
func PipeHolderMark(dir string) string {
	return filepath.Join(dir, "holding")
}

// PipeLifeline owns the pipe whose writer keeps PipeHolder alive in the test process.
type PipeLifeline struct {
	read, write *os.File
}

// NewPipeLifeline creates a pipe whose original descriptors are close-on-exec, and releases it
// when t ends. It fails t if the pipe cannot be made or that release fails.
func NewPipeLifeline(t testing.TB) *PipeLifeline {
	t.Helper()
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatalf("make the pipe lifeline: %v", err)
	}
	l := &PipeLifeline{read: read, write: write}
	t.Cleanup(func() {
		if err := l.Release(); err != nil {
			t.Errorf("release the pipe lifeline: %v", err)
		}
	})
	return l
}

// Attach passes only the read end to cmd as fd 3, the first ExtraFiles entry.
// Both parent descriptors remain open until Release.
func (l *PipeLifeline) Attach(cmd *exec.Cmd) error {
	if len(cmd.ExtraFiles) != 0 {
		return errors.New("pipe lifeline: fd 3 requires cmd.ExtraFiles to be empty")
	}
	cmd.ExtraFiles = []*os.File{l.read}
	return nil
}

// Release closes the writer to release PipeHolder, then closes the parent's reader.
// It ignores errors from descriptors that are already closed.
func (l *PipeLifeline) Release() error {
	writeErr := l.write.Close()
	if errors.Is(writeErr, os.ErrClosed) {
		writeErr = nil
	}
	readErr := l.read.Close()
	if errors.Is(readErr, os.ErrClosed) {
		readErr = nil
	}
	return errors.Join(writeErr, readErr)
}
