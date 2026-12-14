//go:build unix

package wirerecord

import (
	"slices"
	"strings"
)

// shutdownStep is the step the capture records while it stops the programs.
const shutdownStep = "shutdown"

// FoldedUnsubscribe is a client UNSUB the wire comparison reads as the UNSUB before it: Index and
// ComparedAs are their indices in Program's raw operations, and Subscribe that of the SUB that
// opened the subscription, to Subject in Queue, on Connection with SID.
type FoldedUnsubscribe struct {
	Program    string `json:"program"`
	Index      int    `json:"index"`
	ComparedAs int    `json:"compared_as"`
	Subscribe  int    `json:"subscribe"`
	Connection int    `json:"connection"`
	SID        string `json:"sid"`
	Subject    string `json:"subject"`
	Queue      string `json:"queue,omitempty"`
}

// UnsubscribeCounts are one program's client UNSUBs in two populations. RawShutdown counts those
// recorded in the raw shutdown step; of them, RawShutdownHousekeeping are timer traffic the strict
// comparison leaves out and RawShutdownInSteps are those a fixture step owns. StrictUnclassified
// counts those, from any raw step, the strict comparison holds as unclassified; Folded counts the
// folded ones, and ComparedUnclassified the unclassified ones left after the fold.
type UnsubscribeCounts struct {
	RawShutdown             int `json:"raw_shutdown"`
	RawShutdownHousekeeping int `json:"raw_shutdown_housekeeping"`
	RawShutdownInSteps      int `json:"raw_shutdown_in_steps"`
	StrictUnclassified      int `json:"strict_unclassified"`
	Folded                  int `json:"folded"`
	ComparedUnclassified    int `json:"compared_unclassified"`
}

// ShutdownUnsubscribes is one capture's account of its shutdown UNSUBs: every fold, and each
// program's counts by its name.
type ShutdownUnsubscribes struct {
	Folded []FoldedUnsubscribe          `json:"folded"`
	Counts map[string]UnsubscribeCounts `json:"counts"`
}

// ShutdownUnsubReport names each UNSUB of capture that CompareSteps folds, and counts each
// program's raw shutdown UNSUBs apart from its strict unclassified ones under steps.
func ShutdownUnsubReport(capture Capture, steps []StepSelection) ShutdownUnsubscribes {
	report := ShutdownUnsubscribes{Folded: []FoldedUnsubscribe{}, Counts: map[string]UnsubscribeCounts{}}
	for _, program := range programNames(capture.Programs) {
		operations := capture.Programs[program]
		folds := shutdownUnsubscribeFolds(program, operations)
		folded := map[int]bool{}
		for _, fold := range folds {
			folded[fold.Index] = true
		}
		owners, timers := stepOwners(program, operations, steps), housekeeping(program, operations)
		counts := UnsubscribeCounts{Folded: len(folds)}
		for i, operation := range operations {
			if operation.Direction != "client" || operation.Verb != "UNSUB" {
				continue
			}
			if operation.Step == shutdownStep {
				counts.RawShutdown++
				switch {
				case owners[i] >= 0:
					counts.RawShutdownInSteps++
				case timers[i]:
					counts.RawShutdownHousekeeping++
				}
			}
			if owners[i] < 0 && !timers[i] {
				counts.StrictUnclassified++
				if !folded[i] {
					counts.ComparedUnclassified++
				}
			}
		}
		report.Counts[program] = counts
		report.Folded = append(report.Folded, folds...)
	}
	return report
}

// foldShutdownUnsubscribes is capture without the UNSUBs shutdownUnsubscribeFolds names.
func foldShutdownUnsubscribes(capture Capture) Capture {
	programs := make(map[string][]Operation, len(capture.Programs))
	for program, operations := range capture.Programs {
		folds := shutdownUnsubscribeFolds(program, operations)
		if len(folds) == 0 {
			programs[program] = operations
			continue
		}
		kept := make([]Operation, 0, len(operations)-len(folds))
		for i, operation := range operations {
			if len(folds) > 0 && folds[0].Index == i {
				folds = folds[1:]
				continue
			}
			kept = append(kept, operation)
		}
		programs[program] = kept
	}
	capture.Programs = programs
	return capture
}

// shutdownUnsubscribeFolds are, in order, the UNSUBs of program's operations that the comparison
// reads as the UNSUB before them. envoy-catchup's micro-service stop unsubscribes each of the
// service's subscriptions while its connection's drain unsubscribes those it still holds, so one
// subscription can be unsubscribed twice. A subscription's lifetime runs from its recorded SUB to the
// next SUB on its connection and SID. It folds only a lifetime of a catch-up service subscription
// that holds exactly two client UNSUBs, both identical, in the raw shutdown step and with no
// maximum, and folds the second.
func shutdownUnsubscribeFolds(program string, operations []Operation) []FoldedUnsubscribe {
	if program != "envoy-catchup" {
		return nil
	}
	type lifetime struct {
		subscribe    int
		unsubscribes []int
	}
	var lifetimes []*lifetime
	open := map[string]*lifetime{}
	for i, operation := range operations {
		if operation.Direction != "client" {
			continue
		}
		key := operationKey(operation.Connection, operation.SID)
		switch operation.Verb {
		case "SUB":
			open[key] = &lifetime{subscribe: i}
			lifetimes = append(lifetimes, open[key])
		case "UNSUB":
			if current := open[key]; current != nil {
				current.unsubscribes = append(current.unsubscribes, i)
			}
		}
	}
	var folds []FoldedUnsubscribe
	for _, each := range lifetimes {
		subscription := operations[each.subscribe]
		if !catchupServiceSubscription(subscription) || len(each.unsubscribes) != 2 {
			continue
		}
		first, second := operations[each.unsubscribes[0]], operations[each.unsubscribes[1]]
		if first.Step != shutdownStep || second.Step != shutdownStep || first.Max != "" || rawForm(first) != rawForm(second) {
			continue
		}
		folds = append(folds, FoldedUnsubscribe{
			Program:    program,
			Index:      each.unsubscribes[1],
			ComparedAs: each.unsubscribes[0],
			Subscribe:  each.subscribe,
			Connection: subscription.Connection,
			SID:        subscription.SID,
			Subject:    subscription.Subject,
			Queue:      subscription.Queue,
		})
	}
	slices.SortFunc(folds, func(a, b FoldedUnsubscribe) int { return a.Index - b.Index })
	return folds
}

// catchupServiceVerbs are the NATS Services verbs nats.go's micro package answers for a service.
var catchupServiceVerbs = []string{"PING", "INFO", "STATS"}

// catchupServiceSubscription reports whether subscription is one of the catch-up micro-service's:
// an endpoint under envoy.catchup.v1. in its queue group, or a verb subscription $SRV.<verb>,
// $SRV.<verb>.envoy-catchup or $SRV.<verb>.envoy-catchup.<id>, which takes no queue.
func catchupServiceSubscription(subscription Operation) bool {
	if strings.HasPrefix(subscription.Subject, "envoy.catchup.v1.") {
		return subscription.Queue == "envoy-catchup"
	}
	tokens := strings.Split(subscription.Subject, ".")
	return subscription.Queue == "" && tokens[0] == "$SRV" && len(tokens) >= 2 && len(tokens) <= 4 &&
		slices.Contains(catchupServiceVerbs, tokens[1]) && (len(tokens) == 2 || tokens[2] == "envoy-catchup")
}
