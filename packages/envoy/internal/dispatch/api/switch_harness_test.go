//go:build switchharness

package api

import (
	"fmt"
	"os"
	ossignal "os/signal"
	"reflect"
	"syscall"
	"testing"
)

func TestSwitchHarnessServes(t *testing.T) {
	// Not parallel: this process owns the three configured listening ports and signal handlers.
	if _, bounded := t.Deadline(); bounded {
		t.Fatal("TestSwitchHarnessServes requires -test.timeout 0 and its own -test.run selection")
	}
	ports, err := readSwitchHarnessPorts(os.LookupEnv)
	if err != nil {
		t.Fatal(err)
	}
	rig := newSwitchHarnessRig(t, ports)
	signals := make(chan os.Signal, 1)
	ossignal.Notify(signals, syscall.SIGTERM, syscall.SIGINT)
	defer ossignal.Stop(signals)
	if err := rig.writeReadyFile(); err != nil {
		t.Fatalf("write harness ready addresses: %v", err)
	}
	fmt.Println("switchharness ready")
	select {
	case <-signals:
		rig.stop()
	case <-rig.stopped:
	}
}

func TestTheSwitchHarnessPortsDefault(t *testing.T) {
	// Not parallel: this test changes the process environment read by the harness.
	names := []string{"SWITCH_HARNESS_DISPATCH_PORT", "SWITCH_HARNESS_ISSUER_PORT", "SWITCH_HARNESS_MINTER_PORT"}
	for _, name := range names {
		value, set := os.LookupEnv(name)
		t.Cleanup(func() {
			if set {
				os.Setenv(name, value)
			} else {
				os.Unsetenv(name)
			}
		})
		os.Unsetenv(name)
	}
	ports, err := readSwitchHarnessPorts(os.LookupEnv)
	if err != nil || ports != (switchHarnessPorts{18180, 18181, 18182}) {
		t.Fatalf("default ports = %+v, %v", ports, err)
	}
	for i, name := range names {
		t.Setenv(name, fmt.Sprint(28180+i))
	}
	ports, err = readSwitchHarnessPorts(os.LookupEnv)
	if err != nil || !reflect.DeepEqual(ports, switchHarnessPorts{28180, 28181, 28182}) {
		t.Fatalf("overridden ports = %+v, %v", ports, err)
	}
	for _, bad := range []string{"", "-1", "65536", "not-a-port"} {
		t.Setenv(names[0], bad)
		if _, err := readSwitchHarnessPorts(os.LookupEnv); err == nil {
			t.Fatalf("accepted invalid port %q", bad)
		}
	}
}
