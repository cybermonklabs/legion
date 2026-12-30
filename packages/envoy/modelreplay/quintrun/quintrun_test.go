package quintrun

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const helperLine = "quintrun test helper: evaluating"

func TestMain(m *testing.M) {
	if os.Getenv("QUINTRUN_TEST_HELPER") == "hang" {
		fmt.Fprintln(os.Stderr, helperLine)
		time.Sleep(time.Minute)
		os.Exit(0)
	}
	os.Exit(m.Run())
}

type firstWrite struct {
	once sync.Once
	seen chan struct{}
	mu   sync.Mutex
	text strings.Builder
}

func (w *firstWrite) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.text.Write(p)
	if strings.Contains(w.text.String(), helperLine) {
		w.once.Do(func() { close(w.seen) })
	}
	return len(p), nil
}

func TestRunToWritesQuintOutputBeforeQuintExits(t *testing.T) {
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "model.qnt"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	w := &firstWrite{seen: make(chan struct{})}
	done := make(chan error, 1)
	go func() {
		_, err := RunTo(ctx, w, binary, append(os.Environ(), "QUINTRUN_TEST_HELPER=hang"), root,
			Options{Main: "model.qnt", Seed: "0x1", Traces: 1, Samples: 1, Steps: 1}, t.TempDir())
		done <- err
	}()
	select {
	case <-w.seen:
	case err := <-done:
		t.Fatalf("RunTo returned before it wrote the line the process printed: %v", err)
	case <-time.After(20 * time.Second):
		t.Fatalf("RunTo wrote nothing in 20 s while the process it runs had printed %q and was still running", helperLine)
	}
	cancel()
	if err := <-done; err == nil {
		t.Fatal("RunTo of a process killed by its context returned no error")
	}
}
