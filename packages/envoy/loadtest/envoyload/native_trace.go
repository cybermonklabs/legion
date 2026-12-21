package envoyload

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"time"
)

// The values of a native phase's decision_trace (README "Phases"), and the reading of a phase whose
// replicas' lines say no one of them.
const (
	decisionTraceOn      = "on"
	decisionTraceOff     = "off"
	decisionTraceUnknown = "unknown"
)

// fanoutDecisionTraceSetting is fanoutproto's setting of its decision trace at its start, and
// fanoutDecisionTraceLine the message of the line it logs the trace's state on, at its start and at
// each SIGUSR1 or SIGUSR2.
const (
	fanoutDecisionTraceSetting = "ENVOY_FANOUT_DECISION_TRACE"
	fanoutDecisionTraceLine    = "fan-out decision trace"
)

// onOff is a decision trace's state as a run file and the record write it.
func onOff(on bool) string {
	if on {
		return decisionTraceOn
	}
	return decisionTraceOff
}

// DecisionTraceRecord is a native step's decision_trace: the state its phase intended, and the one
// the replicas' own lines say (observedDecisionTrace).
type DecisionTraceRecord struct {
	Intended string `json:"intended"`
	Observed string `json:"observed"`
}

// decisionTraceSwitch is the driver's switch of the decision trace at a phase's start: the phase,
// the state it switched to, when it began to signal the replicas, zero for the first phase, whose
// replicas started with its state, and the replicas then running.
type decisionTraceSwitch struct {
	phase    string
	on       bool
	from     time.Time
	replicas []string
}

// switchDecisionTrace switches fan-out's decision trace to phase's, the run's phase index, as the
// phase starts: a replica started from here on starts with it (nativeFanoutEnv), and at each phase
// after the first each running replica's supervisor sends its program SIGUSR1 or SIGUSR2 (trace-on,
// trace-off), also where the state does not change, so that every replica logs its state in every
// phase. It keeps the switch for the phase's record (decisionTraceRecord).
func (w *loadWorkload) switchDecisionTrace(ctx context.Context, index int, phase EffectivePhase) error {
	running := w.nativeReplicas()
	sw := decisionTraceSwitch{phase: phase.Name, on: phase.DecisionTrace, replicas: make([]string, 0, len(running))}
	for _, replica := range running {
		sw.replicas = append(sw.replicas, replica.InstanceID)
	}
	w.native.mu.Lock()
	w.native.traceOn = sw.on
	w.native.mu.Unlock()
	if index > 0 {
		sw.from = time.Now().UTC()
		command := "trace-off"
		if sw.on {
			command = "trace-on"
		}
		for _, id := range sw.replicas {
			if _, err := w.replicaRequest(ctx, id, command); err != nil {
				return fmt.Errorf("load workload: fanoutproto %s: %s at phase %s: %w", id, command, phase.Name, err)
			}
		}
	}
	w.native.mu.Lock()
	w.native.traceSwitches = append(w.native.traceSwitches, sw)
	w.native.mu.Unlock()
	return nil
}

// decisionTraceRecord is phase's decision_trace: the state its switch intended, and the one the logs
// of the replicas then running say since it (observedDecisionTrace). It is nil on a run on the
// listener and for a phase with no switch.
func (w *loadWorkload) decisionTraceRecord(phase string) *DecisionTraceRecord {
	if w.native == nil {
		return nil
	}
	w.native.mu.Lock()
	i := slices.IndexFunc(w.native.traceSwitches, func(s decisionTraceSwitch) bool { return s.phase == phase })
	var sw decisionTraceSwitch
	if i >= 0 {
		sw = w.native.traceSwitches[i]
	}
	w.native.mu.Unlock()
	if i < 0 {
		return nil
	}
	logs := make([]io.Reader, 0, len(sw.replicas))
	for _, id := range sw.replicas {
		f, err := os.Open(w.replicaLog(id))
		if err != nil {
			return &DecisionTraceRecord{Intended: onOff(sw.on), Observed: decisionTraceUnknown}
		}
		defer f.Close()
		logs = append(logs, f)
	}
	return &DecisionTraceRecord{Intended: onOff(sw.on), Observed: observedDecisionTrace(sw.from, logs)}
}

// observedDecisionTrace is the decision trace logs say, one log of each replica that served: on or
// off where every "fan-out decision trace" line of every log at or after from says it, and unknown
// where a log holds no such line, its lines or two logs disagree, a log cannot be read, or there is
// none.
func observedDecisionTrace(from time.Time, logs []io.Reader) string {
	observed := ""
	for _, log := range logs {
		state, err := loggedDecisionTrace(from, log)
		if err != nil || state == "" || state == decisionTraceUnknown || (observed != "" && state != observed) {
			return decisionTraceUnknown
		}
		observed = state
	}
	return cmp.Or(observed, decisionTraceUnknown)
}

// decisionTraceLineMark is what every line fanoutproto logs its decision trace's state on holds,
// which a line must hold before it is decoded.
var decisionTraceLineMark = []byte(`"msg":"` + fanoutDecisionTraceLine + `"`)

// loggedDecisionTrace is the state every "fan-out decision trace" line of log at or after from says:
// on or off, "" where it holds none, and unknown where they disagree. It reads log a line at a time,
// and passes over a line longer than its buffer, as a decision line can be, unread: a trace line is
// short.
func loggedDecisionTrace(from time.Time, log io.Reader) (string, error) {
	r := bufio.NewReaderSize(log, 64<<10)
	state := ""
	for {
		line, err := r.ReadSlice('\n')
		for errors.Is(err, bufio.ErrBufferFull) {
			line = nil
			_, err = r.ReadSlice('\n')
		}
		if bytes.Contains(line, decisionTraceLineMark) {
			var trace struct {
				Time time.Time `json:"time"`
				Msg  string    `json:"msg"`
				On   *bool     `json:"on"`
			}
			if json.Unmarshal(line, &trace) == nil && trace.Msg == fanoutDecisionTraceLine && trace.On != nil && !trace.Time.Before(from) {
				switch logged := onOff(*trace.On); {
				case state == "":
					state = logged
				case state != logged:
					return decisionTraceUnknown, nil
				}
			}
		}
		switch {
		case errors.Is(err, io.EOF):
			return state, nil
		case err != nil:
			return "", err
		}
	}
}
