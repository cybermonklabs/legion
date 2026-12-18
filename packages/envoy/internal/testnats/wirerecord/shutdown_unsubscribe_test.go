//go:build unix

package wirerecord_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/testnats/wirerecord"
)

// The fixture is every client UNSUB envoy-catchup sent while the capture stopped the programs (raw
// step shutdown), the SUB that opened each of their subscriptions, and the pull request whose reply
// inbox makes connection 2's SID 6 a timer's, in the order the B1 capture of run
// 20261213T200839Z-fd36692fdec9-9022 recorded them. The base's micro-service stop and its
// connection drain each unsubscribed all 22 service subscriptions; the head's overlapped on 8.
func catchupShutdown(t *testing.T) (base, head []wirerecord.Operation) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "capture-20261213-fd36-b1", "catchup-shutdown.json"))
	if err != nil {
		t.Fatal(err)
	}
	var sides struct {
		Base []wirerecord.Operation `json:"base"`
		Head []wirerecord.Operation `json:"head"`
	}
	if err := json.Unmarshal(data, &sides); err != nil {
		t.Fatal(err)
	}
	return sides.Base, sides.Head
}

func programCapture(program string, operations []wirerecord.Operation) wirerecord.Capture {
	return wirerecord.Capture{Programs: map[string][]wirerecord.Operation{program: operations}}
}

// serviceLifetime is the index of the SUB that subscribes matches, and the indices of the shutdown
// UNSUBs on its connection and SID.
func serviceLifetime(t *testing.T, operations []wirerecord.Operation, subscribes func(wirerecord.Operation) bool) (int, []int) {
	t.Helper()
	sub := slices.IndexFunc(operations, func(operation wirerecord.Operation) bool {
		return operation.Verb == "SUB" && subscribes(operation)
	})
	if sub < 0 {
		t.Fatal("the shutdown fixture holds no such SUB")
	}
	var unsubs []int
	for i, operation := range operations {
		if operation.Verb == "UNSUB" && operation.Step == "shutdown" && operation.Connection == operations[sub].Connection && operation.SID == operations[sub].SID {
			unsubs = append(unsubs, i)
		}
	}
	return sub, unsubs
}

// servicePing is the micro-service's $SRV.PING subscription, which the base unsubscribed twice and
// the head once.
func servicePing(operation wirerecord.Operation) bool {
	return operation.Connection == 1 && operation.Subject == "$SRV.PING"
}

// requestInbox is the subscription to the reply inbox of envoy-catchup's requests, which is none
// of the micro-service's.
func requestInbox(operation wirerecord.Operation) bool {
	return operation.Connection == 2 && strings.HasPrefix(operation.Subject, "_INBOX.") && strings.HasSuffix(operation.Subject, ".*")
}

func TestCompareFoldsTheCatchupServiceStopsDuplicateUnsubscribes(t *testing.T) {
	t.Parallel()
	base, head := catchupShutdown(t)
	if _, unsubs := serviceLifetime(t, base, servicePing); len(unsubs) != 2 {
		t.Fatalf("the base fixture unsubscribes $SRV.PING %d times, want the recorded 2", len(unsubs))
	}
	if _, unsubs := serviceLifetime(t, head, servicePing); len(unsubs) != 1 {
		t.Fatalf("the head fixture unsubscribes $SRV.PING %d times, want the recorded 1", len(unsubs))
	}
	if differences := wirerecord.CompareSteps(programCapture("envoy-catchup", base), programCapture("envoy-catchup", head), nil, wirerecord.Deltas{}); len(differences) != 0 {
		t.Fatalf("the service stop's overlapping unsubscribes compared as %v", differences)
	}
}

// The report names each folded UNSUB and keeps the raw shutdown count apart from the strict
// unclassified count: the timer's request inbox (connection 2, SID 6) unsubscribed at shutdown is
// housekeeping, so 46 and 32 raw shutdown UNSUBs are 45 and 31 unclassified ones.
func TestShutdownUnsubReportNamesEachFoldAndBothPopulations(t *testing.T) {
	t.Parallel()
	base, head := catchupShutdown(t)
	every := make([]int, 22)
	for i := range every {
		every[i] = i + 1
	}
	for _, side := range []struct {
		name       string
		operations []wirerecord.Operation
		counts     wirerecord.UnsubscribeCounts
		sids       []int
	}{
		{"base", base, wirerecord.UnsubscribeCounts{RawShutdown: 46, RawShutdownHousekeeping: 1, StrictUnclassified: 45, Folded: 22, ComparedUnclassified: 23}, every},
		{"head", head, wirerecord.UnsubscribeCounts{RawShutdown: 32, RawShutdownHousekeeping: 1, StrictUnclassified: 31, Folded: 8, ComparedUnclassified: 23}, []int{1, 2, 3, 4, 5, 9, 17, 22}},
	} {
		report := wirerecord.ShutdownUnsubReport(programCapture("envoy-catchup", side.operations), nil)
		if got := report.Counts["envoy-catchup"]; got != side.counts {
			t.Errorf("%s counts %+v, want %+v", side.name, got, side.counts)
		}
		var sids []int
		for _, fold := range report.Folded {
			folded, kept, sub := side.operations[fold.Index], side.operations[fold.ComparedAs], side.operations[fold.Subscribe]
			if fold.Program != "envoy-catchup" || fold.Connection != 1 || folded.Verb != "UNSUB" || folded.Step != "shutdown" || folded.SID != fold.SID ||
				kept.Verb != "UNSUB" || kept.SID != fold.SID || fold.ComparedAs >= fold.Index ||
				sub.Verb != "SUB" || sub.SID != fold.SID || sub.Subject != fold.Subject || sub.Queue != fold.Queue || fold.Subscribe >= fold.ComparedAs {
				t.Errorf("%s fold %+v names folded %+v, kept %+v, subscription %+v", side.name, fold, folded, kept, sub)
			}
			sid, err := strconv.Atoi(fold.SID)
			if err != nil {
				t.Fatal(err)
			}
			sids = append(sids, sid)
		}
		slices.Sort(sids)
		if !slices.Equal(sids, side.sids) {
			t.Errorf("%s folded SIDs %v, want %v", side.name, sids, side.sids)
		}
	}
}

func TestCompareKeepsEveryOtherShutdownUnsubscribeStrict(t *testing.T) {
	t.Parallel()
	catchup := func(base, head []wirerecord.Operation) (wirerecord.Capture, wirerecord.Capture) {
		return programCapture("envoy-catchup", base), programCapture("envoy-catchup", head)
	}
	for _, row := range []struct {
		name, program string
		change        func(t *testing.T, base, head []wirerecord.Operation) (wirerecord.Capture, wirerecord.Capture)
	}{
		{"a unique unsubscribe dropped", "envoy-catchup", func(t *testing.T, base, head []wirerecord.Operation) (wirerecord.Capture, wirerecord.Capture) {
			_, unsubs := serviceLifetime(t, head, servicePing)
			return catchup(base, slices.Delete(head, unsubs[0], unsubs[0]+1))
		}},
		{"a repeat outside shutdown", "envoy-catchup", func(t *testing.T, base, head []wirerecord.Operation) (wirerecord.Capture, wirerecord.Capture) {
			_, unsubs := serviceLifetime(t, base, servicePing)
			base[unsubs[1]].Step = "step 20 catchup_endpoints"
			return catchup(base, head)
		}},
		{"a repeat carrying a maximum", "envoy-catchup", func(t *testing.T, base, head []wirerecord.Operation) (wirerecord.Capture, wirerecord.Capture) {
			_, unsubs := serviceLifetime(t, base, servicePing)
			base[unsubs[1]].Max = "1"
			return catchup(base, head)
		}},
		{"unsubscribes that each carry a maximum", "envoy-catchup", func(t *testing.T, base, head []wirerecord.Operation) (wirerecord.Capture, wirerecord.Capture) {
			for _, operations := range [][]wirerecord.Operation{base, head} {
				_, unsubs := serviceLifetime(t, operations, servicePing)
				for _, i := range unsubs {
					operations[i].Max = "1"
				}
			}
			return catchup(base, head)
		}},
		{"a SUB on the connection and SID between the two unsubscribes", "envoy-catchup", func(t *testing.T, base, head []wirerecord.Operation) (wirerecord.Capture, wirerecord.Capture) {
			// Both sides hold the second SUB, so only the base's two unsubscribes of two
			// lifetimes are left to differ.
			baseSub, baseUnsubs := serviceLifetime(t, base, servicePing)
			headSub, headUnsubs := serviceLifetime(t, head, servicePing)
			return catchup(slices.Insert(base, baseUnsubs[1], base[baseSub]), slices.Insert(head, headUnsubs[0]+1, head[headSub]))
		}},
		{"a third unsubscribe", "envoy-catchup", func(t *testing.T, base, head []wirerecord.Operation) (wirerecord.Capture, wirerecord.Capture) {
			_, unsubs := serviceLifetime(t, base, servicePing)
			return catchup(slices.Insert(base, unsubs[1]+1, base[unsubs[1]]), head)
		}},
		{"a repeat on the request inbox's subscription", "envoy-catchup", func(t *testing.T, base, head []wirerecord.Operation) (wirerecord.Capture, wirerecord.Capture) {
			_, unsubs := serviceLifetime(t, base, requestInbox)
			return catchup(slices.Insert(base, unsubs[0]+1, base[unsubs[0]]), head)
		}},
		{"repeats on a connection with no SUB", "envoy-catchup", func(t *testing.T, base, head []wirerecord.Operation) (wirerecord.Capture, wirerecord.Capture) {
			for _, operations := range [][]wirerecord.Operation{base, head} {
				_, unsubs := serviceLifetime(t, operations, servicePing)
				for _, i := range unsubs {
					operations[i].Connection = 3
				}
			}
			return catchup(base, head)
		}},
		{"the same repeats recorded by another program", "natstail", func(t *testing.T, base, head []wirerecord.Operation) (wirerecord.Capture, wirerecord.Capture) {
			return programCapture("natstail", base), programCapture("natstail", head)
		}},
		{"natstail's unsubscribe missing beside the fold", "natstail", func(t *testing.T, base, head []wirerecord.Operation) (wirerecord.Capture, wirerecord.Capture) {
			baseTail, headTail := streamBytesCaptures(t)
			tail := headTail.Programs["natstail"]
			unsub := slices.IndexFunc(tail, func(operation wirerecord.Operation) bool { return operation.Verb == "UNSUB" })
			if unsub < 0 {
				t.Fatal("the natstail fixture holds no UNSUB")
			}
			return wirerecord.Capture{Programs: map[string][]wirerecord.Operation{"envoy-catchup": base, "natstail": baseTail.Programs["natstail"]}},
				wirerecord.Capture{Programs: map[string][]wirerecord.Operation{"envoy-catchup": head, "natstail": slices.Delete(tail, unsub, unsub+1)}}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			baseOperations, headOperations := catchupShutdown(t)
			base, head := row.change(t, baseOperations, headOperations)
			differences := wirerecord.CompareSteps(base, head, nil, wirerecord.Deltas{})
			if !slices.ContainsFunc(differences, func(d wirerecord.Difference) bool {
				return strings.HasPrefix(d.Where, row.program+" ") && strings.Contains(d.What, "UNSUB")
			}) {
				t.Fatalf("compared as %v, want %s's unsubscribes to differ", differences, row.program)
			}
		})
	}
}
