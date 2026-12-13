//go:build unix

package wirerecord

import "slices"

// ExcludedOperation retains its original index so an exclusion can be checked against the complete
// transcript even when several identical operations occurred. RunCount is the run's number of empty
// expiry-notice reads on each operation of one of them.
type ExcludedOperation struct {
	Index     int       `json:"index"`
	Operation Operation `json:"operation"`
	Reason    string    `json:"reason"`
	RunCount  int       `json:"run_count,omitempty"`
}

func Excluded(capture Capture, steps []StepSelection) map[string][]ExcludedOperation {
	excluded := make(map[string][]ExcludedOperation, len(capture.Programs))
	for program, operations := range capture.Programs {
		owners := stepOwners(program, operations, steps)
		timers := housekeeping(program, operations)
		expiry := keptExpiryReads(program, operations)
		rows := []ExcludedOperation{}
		for i, operation := range operations {
			if owners[i] >= 0 {
				continue
			}
			reason := "unclassified: no fixture token or request/reply link"
			runCount := 0
			if timers[i] {
				reason = "timer/protocol: " + timerReason(operation)
			}
			if expiry.marks[i] {
				reason = "timer/protocol: identical empty outbox kept-expiry leader read or its reply subscription"
				runCount = expiry.reads
			}
			rows = append(rows, ExcludedOperation{Index: i, Operation: operation, Reason: reason, RunCount: runCount})
		}
		excluded[program] = rows
	}
	return excluded
}

func strictCapture(capture Capture, steps []StepSelection) Capture {
	programs := make(map[string][]Operation, len(capture.Programs))
	for program, operations := range capture.Programs {
		owners := stepOwners(program, operations, steps)
		timers := housekeeping(program, operations)
		kept := []Operation{}
		for i, operation := range operations {
			if owners[i] >= 0 {
				operation.Step = steps[owners[i]].Name
			} else if timers[i] {
				continue
			} else {
				operation.Step = "unclassified"
			}
			kept = append(kept, operation)
		}
		programs[program] = kept
	}
	return Capture{Programs: programs, FixedValues: slices.Clone(capture.FixedValues)}
}

func timerReason(operation Operation) string {
	if isHousekeepingRequest(operation) {
		return "keeper/KV-watch/intake-health probe, pull renewal, flow-control reply, or webhook-redelivery sweep: " + operation.Subject
	}
	if len(operation.Header) > 0 && (operation.Header[0] == "NATS/1.0 100 Idle Heartbeat" || operation.Header[0] == "NATS/1.0 408 Request Timeout") {
		return operation.Header[0]
	}
	return "response or per-request subscription of a classified timer request"
}
