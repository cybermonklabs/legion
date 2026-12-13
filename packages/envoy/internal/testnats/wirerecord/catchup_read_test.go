//go:build unix

package wirerecord_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/testnats/wirerecord"
)

const catchupReadStep = "envoy-catchup (step 20 catchup_endpoints)"

// The fixtures are envoy-catchup's startup subscriptions on connection 1 and every step-20
// operation, as the B1 capture of run 20261213T074726Z-7c8dae165d8a-b974 recorded them. The
// server delivered the daemon read through SID 20 in the base and SID 21 in the head.
func catchupReadCaptures(t *testing.T) (base, head wirerecord.Capture) {
	t.Helper()
	read := func(side string) wirerecord.Capture {
		data, err := os.ReadFile(filepath.Join("testdata", "capture-20261213-b1", "catchup-read."+side+".raw.json"))
		if err != nil {
			t.Fatal(err)
		}
		var capture wirerecord.Capture
		if err := json.Unmarshal(data, &capture); err != nil {
			t.Fatal(err)
		}
		return capture
	}
	return read("base"), read("head")
}

func catchupOperation(t *testing.T, capture wirerecord.Capture, match func(wirerecord.Operation) bool) *wirerecord.Operation {
	t.Helper()
	operations := capture.Programs["envoy-catchup"]
	for i := range operations {
		if match(operations[i]) {
			return &operations[i]
		}
	}
	t.Fatal("the catch-up fixture holds no such operation")
	return nil
}

func daemonRead(operation wirerecord.Operation) bool {
	return operation.Direction == "server" && operation.Subject == "envoy.catchup.v1.read.daemon.wirecapture"
}

func TestCompareAllowsTheCatchupReadSubscriptionClass(t *testing.T) {
	t.Parallel()
	base, head := catchupReadCaptures(t)
	if baseSID, headSID := catchupOperation(t, base, daemonRead).SID, catchupOperation(t, head, daemonRead).SID; baseSID != "20" || headSID != "21" {
		t.Fatalf("the copied fixture lost its raw SIDs: base %s, head %s", baseSID, headSID)
	}
	if differences := wirerecord.Compare(base, head, wirerecord.Deltas{}); len(differences) != 0 {
		t.Fatalf("one handler's equivalent read subscriptions compared as %v", differences)
	}
}

func TestCompareKeepsTheCatchupReadClassStrict(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		change func(*testing.T, *wirerecord.Capture, *wirerecord.Capture)
	}{
		{"a pattern that does not match the delivered subject", func(t *testing.T, _, head *wirerecord.Capture) {
			catchupOperation(t, *head, daemonRead).SID = "19"
		}},
		{"another queue group", func(t *testing.T, base, head *wirerecord.Capture) {
			for _, capture := range []*wirerecord.Capture{base, head} {
				catchupOperation(t, *capture, func(operation wirerecord.Operation) bool {
					return operation.Verb == "SUB" && operation.Subject == "envoy.catchup.v1.read.>"
				}).Queue = "other"
			}
		}},
		{"a fourth subscription in the class's place", func(t *testing.T, base, head *wirerecord.Capture) {
			for _, capture := range []*wirerecord.Capture{base, head} {
				catchupOperation(t, *capture, func(operation wirerecord.Operation) bool {
					return operation.Verb == "SUB" && operation.Subject == "envoy.catchup.v1.read.>"
				}).Subject = "envoy.catchup.v1.read.*.*"
			}
		}},
		{"different answer bytes", func(t *testing.T, _, head *wirerecord.Capture) {
			answer := catchupOperation(t, *head, func(operation wirerecord.Operation) bool {
				return operation.Direction == "client" && strings.Contains(operation.Payload, `"0000000000000000000000000000000b"`)
			})
			answer.Payload = strings.Replace(answer.Payload, "bad_request", "unknown", 1)
		}},
		{"a changed delivered subject", func(t *testing.T, _, head *wirerecord.Capture) {
			catchupOperation(t, *head, daemonRead).Subject = "envoy.catchup.v1.read.daemon.other"
		}},
		{"an extra delivery", func(t *testing.T, _, head *wirerecord.Capture) {
			head.Programs["envoy-catchup"] = append(head.Programs["envoy-catchup"], *catchupOperation(t, *head, daemonRead))
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			base, head := catchupReadCaptures(t)
			row.change(t, &base, &head)
			if differences := wirerecord.Compare(base, head, wirerecord.Deltas{}); len(differences) == 0 {
				t.Fatalf("%s compared equal", row.name)
			}
		})
	}
}
