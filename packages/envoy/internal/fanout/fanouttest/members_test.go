package fanouttest

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
)

func TestAWatchGoesOnWhereTheContainerShowsNoCPU(t *testing.T) {
	const bound, took = "200000 100000\n", "usage_usec 7000000\nuser_usec 1\n"
	for _, c := range []struct {
		name            string
		files           map[string]string
		noTime, minutes bool
	}{
		{"both figures", map[string]string{"cpu.max": bound, "cpu.stat": took}, false, true},
		{"no bound", map[string]string{"cpu.stat": took}, false, false},
		{"no time", map[string]string{"cpu.max": bound}, true, false},
		{"neither", nil, true, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			for name, text := range c.files {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			use, err := newMachineUse(dir)
			if err != nil {
				t.Fatalf("the watch does not start: %v", err)
			}
			for range 2 {
				if err := use.take(0); err != nil {
					t.Fatalf("the watch ends: %v", err)
				}
			}
			from := use.Marks[0].At
			use.Marks[1].At = from.Add(time.Second)
			minutes := use.Minutes(from, from.Add(time.Second))
			if use.CPUMax != strings.TrimSpace(c.files["cpu.max"]) || use.NoTime != c.noTime || len(minutes) > 0 != c.minutes || use.NodeCores == 0 {
				t.Fatalf("the watch holds %+v and the minutes %+v; want no time %v and minutes %v", use, minutes, c.noTime, c.minutes)
			}
		})
	}
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "cpu.max"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := newMachineUse(dir); err == nil {
		t.Fatal("a bound that is there and cannot be read starts the watch")
	}
}

func TestAllowedCoresReadsTheProcessesCPUList(t *testing.T) {
	dir := t.TempDir()
	for name, text := range map[string]string{
		"status": "Name:\tnats-server\nCpus_allowed:\tff\nCpus_allowed_list:\t0-3,6\nMems_allowed_list:\t0\n",
		"empty":  "Name:\tnats-server\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	got, err := AllowedCores(filepath.Join(dir, "status"))
	if err != nil || got != "0-3,6" {
		t.Fatalf("AllowedCores: %q, %v; want 0-3,6", got, err)
	}
	if got, err := AllowedCores(filepath.Join(dir, "empty")); err != nil || got != "" {
		t.Fatalf("AllowedCores of a status without Cpus_allowed_list: %q, %v; want none", got, err)
	}
}

func TestMakeStoresMayGoToOtherMachinesAndReadsNothingElse(t *testing.T) {
	for name, want := range map[string]string{bus.AllowRemoteEnvVar: "1", bus.SOCKS5ProxyEnvVar: "", bus.StreamsOperatorMadeEnvVar: ""} {
		if got, set := storesEnvironment(name); got != want || set != (want != "") {
			t.Errorf("%s: %q, set %v; want %q", name, got, set, want)
		}
	}
}

func TestWhatAProcessReadIsCountedOverTheWindowAlone(t *testing.T) {
	began := time.Date(2026, 12, 23, 6, 12, 0, 0, time.UTC)
	var use ProcessUse
	for i, bytes := range []int64{100, 400, 1000, 5000} {
		use.Reads = append(use.Reads, ReadMark{At: began.Add(time.Duration(i) * time.Second), Bytes: bytes})
	}
	if read, whole := use.ReadOver(began.Add(500*time.Millisecond), began.Add(2*time.Second)); read != 600 || !whole {
		t.Errorf("from the second reading to the third: %d bytes, both ends read %v; want 600", read, whole)
	}
	if read, whole := use.ReadOver(began, began.Add(4*time.Second)); read != 0 || whole {
		t.Errorf("past the last reading: %d bytes, both ends read %v; want no figure", read, whole)
	}
}
