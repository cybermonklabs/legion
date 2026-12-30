package main

import (
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

var turned uint64

// turns goes round so often without a call of a function, where only a signal can stop a thread.
func turns(n uint64) {
	for i := range n {
		turned ^= i
	}
}

// A collection waits for each thread to stop. Without the signals it can't end before a loop that calls nothing.
func TestAThreadOfThePlugInIsStoppedByNoSignal(t *testing.T) {
	if os.Getenv("SIGNALS") == "" {
		cmd := exec.Command(os.Args[0], "-test.v", "-test.run=^"+t.Name()+"$")
		cmd.Env = append(os.Environ(), "SIGNALS=1")
		out, err := cmd.CombinedOutput()
		if err != nil || !strings.Contains(string(out), "--- PASS: "+t.Name()) {
			t.Fatalf("%v\n%s", err, out)
		}
		return
	}
	if err := withoutSignals(); err != nil {
		t.Fatal(err)
	}
	n := uint64(1 << 20)
	for took := time.Duration(0); took < 500*time.Millisecond; {
		n *= 2
		began := time.Now()
		turns(n)
		took = time.Since(began)
	}
	var isOver atomic.Bool
	begins := make(chan struct{})
	go func() {
		close(begins)
		turns(n)
		isOver.Store(true)
	}()
	<-begins
	runtime.GC()
	if !isOver.Load() {
		t.Error("a signal stopped a thread in the middle of a loop")
	}
}

func TestATestGetsGODEBUGAsThePlugInWasGivenIt(t *testing.T) {
	for _, c := range []struct {
		name, want string
		env        []string
	}{
		{"given", `"panicnil=1" true`, []string{"GODEBUG=panicnil=1"}},
		{"given with nothing in it", `"" true`, []string{"GODEBUG="}},
		{"not given", `"" false`, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := only(t, map[string]string{"p_test.go": fmt.Sprintf(`package project

import (
	"fmt"
	"os"
	"strings"
	"testing"
)

func TestGiven(t *testing.T) {
	value, is := os.LookupEnv("GODEBUG")
	if got := fmt.Sprintf("%%q %%t", value, is); got != %q {
		t.Error(got)
	}
	for _, one := range os.Environ() {
		if strings.HasPrefix(one, %q) {
			t.Error(one)
		}
	}
}
`, c.want, godebugGiven)})
			h.env = append(h.env, c.env...)
			if ran := h.settle(); ran["TestGiven"] != "done" {
				t.Errorf("it ended so: %v", ran)
			}
			// The plug-in itself has the setting.
			data, err := os.ReadFile(fmt.Sprintf("/proc/%d/environ", h.start().cmd.Process.Pid))
			if err != nil {
				t.Fatal(err)
			}
			if !slices.ContainsFunc(strings.Split(string(data), "\x00"), func(one string) bool {
				return strings.HasPrefix(one, "GODEBUG=") && strings.HasSuffix(one, "asyncpreemptoff=1")
			}) {
				t.Error("the plug-in was started without the setting")
			}
		})
	}
}
