package safedeletehooks

import (
	"testing"
	"time"
)

// Production holds no switches (a nil *Switches), and every check of the safe delete runs there
// with no store delay. A test's switches read the same until the test turns a check off, and read
// each setting it sends, which a setting that leaves a member out turns back on.
func TestANilSwitchesReadsEveryCheckOn(t *testing.T) {
	t.Parallel()
	read := func(switches *Switches) Settings {
		return Settings{
			CapabilityCheckOff:  !switches.CapabilityCheckOn(),
			DeleteCountFenceOff: !switches.DeleteCountFenceOn(),
			EarlierPageListsOff: !switches.EarlierPageListsOn(),
			EventOmissionOff:    !switches.EventOmissionOn(),
			StoreDelayMS:        switches.StoreDelay().Milliseconds(),
		}
	}
	var production *Switches
	if got := read(production); got != (Settings{}) {
		t.Fatalf("a nil *Switches reads %+v, want every check on and no store delay", got)
	}
	switches := &Switches{}
	if got := read(switches); got != (Settings{}) {
		t.Fatalf("new switches read %+v, want every check on and no store delay", got)
	}
	off := Settings{CapabilityCheckOff: true, DeleteCountFenceOff: true, EarlierPageListsOff: true, EventOmissionOff: true, StoreDelayMS: 3000}
	switches.Set(off)
	if got := read(switches); got != off {
		t.Fatalf("switches set to %+v read %+v", off, got)
	}
	if got := switches.StoreDelay(); got != 3*time.Second {
		t.Fatalf("a store delay of 3000 ms reads %s, want 3s", got)
	}
	switches.Set(Settings{EventOmissionOff: true})
	if got := read(switches); got != (Settings{EventOmissionOff: true}) {
		t.Fatalf("switches set again to the event omission alone read %+v", got)
	}
}
