package testbridge

import (
	"fmt"
	"os"
	"runtime"
	"strings"
	"testing"
)

type fatalRecorder struct {
	testing.TB
	messages []string
}

func (r *fatalRecorder) Helper() {}

func (r *fatalRecorder) Fatalf(format string, args ...any) {
	r.messages = append(r.messages, fmt.Sprintf(format, args...))
	runtime.Goexit()
}

func requireReaperOffWith(t *testing.T, value string, set bool) (messages []string, passed bool) {
	t.Helper()
	t.Setenv(reaperOff, value)
	if !set {
		if err := os.Unsetenv(reaperOff); err != nil {
			t.Fatal(err)
		}
	}
	recorder := &fatalRecorder{TB: t}
	done := make(chan struct{})
	go func() {
		defer close(done)
		RequireReaperOff(recorder)
		passed = true
	}()
	<-done
	return recorder.messages, passed
}

func TestRequireReaperOffRefusesWhileTheReaperIsOn(t *testing.T) {
	for _, c := range []struct {
		name, value string
		set         bool
	}{
		{"unset", "", false},
		{"empty", "", true},
		{"false", "false", true},
		{"1, which testcontainers-go reads as on", "1", true},
		{"TRUE, which testcontainers-go reads as on", "TRUE", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			messages, passed := requireReaperOffWith(t, c.value, c.set)
			if passed || len(messages) != 1 || !strings.Contains(messages[0], reaperOff+"=true") {
				t.Errorf("RequireReaperOff with %s %q: went on %t, refusals %q; want one refusal that names %s=true, and nothing after it", reaperOff, c.value, passed, messages, reaperOff)
			}
		})
	}
}

func TestRequireReaperOffPassesTheSettingItsRefusalNames(t *testing.T) {
	messages, passed := requireReaperOffWith(t, "true", true)
	if !passed || len(messages) != 0 {
		t.Errorf("RequireReaperOff with %s=true: went on %t, refusals %q; want it to go on with none", reaperOff, passed, messages)
	}
}
