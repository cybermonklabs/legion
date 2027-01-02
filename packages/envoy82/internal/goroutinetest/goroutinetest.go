package goroutinetest

import (
	"fmt"
	"runtime"
	"slices"
	"strconv"
	"strings"
)

func Traces() []string {
	dump := make([]byte, 1<<20)
	for {
		n := runtime.Stack(dump, true)
		if n < len(dump) {
			return strings.Split(string(dump[:n]), "\n\n")
		}
		dump = make([]byte, 2*len(dump))
	}
}

func Labelled(key, value, frame string) []string {
	label := key + ": " + value
	return slices.DeleteFunc(Traces(), func(trace string) bool {
		header, frames, _ := strings.Cut(trace, "\n")
		header = strings.ReplaceAll(header, "\"", "")
		labelled := strings.Contains(header, label+"}") || strings.Contains(header, label+",")
		return !labelled || !strings.Contains(frames, frame)
	})
}

func ParkedIn(state string, frames ...string) []string {
	return slices.DeleteFunc(Traces(), func(trace string) bool {
		header, calls, _ := strings.Cut(trace, "\n")
		return !strings.Contains(header, "["+state) || slices.ContainsFunc(frames, func(frame string) bool { return !strings.Contains(calls, frame) })
	})
}

func ParkedAt(trace, state, frame string) bool {
	header, calls, _ := strings.Cut(trace, "\n")
	innermost, _, _ := strings.Cut(calls, "\n")
	return strings.Contains(header, "["+state) && strings.Contains(innermost, frame)
}

func AllParkedAt(state, frame string) []string {
	return slices.DeleteFunc(Traces(), func(trace string) bool { return !ParkedAt(trace, state, frame) })
}

func ID() uint64 {
	buf := make([]byte, 64)
	header := string(buf[:runtime.Stack(buf, false)])
	return parseID(strings.Fields(header)[1], header)
}

func parseID(token, trace string) uint64 {
	id, err := strconv.ParseUint(token, 10, 64)
	if err != nil {
		panic(fmt.Sprintf("read the goroutine id from %q: %v", trace, err))
	}
	return id
}

func Live(id uint64) bool {
	_, live := Trace(id)
	return live
}

func Trace(id uint64) (string, bool) {
	header := fmt.Sprintf("goroutine %d ", id)
	traces := Traces()
	if index := slices.IndexFunc(traces, func(trace string) bool { return strings.HasPrefix(trace, header) }); index >= 0 {
		return traces[index], true
	}
	return header + "has returned", false
}

func WaitsIn(id uint64, reason, function string) (trace string, waits bool) {
	return waitsAt(id, reason, function+"(")
}

func waitsAt(id uint64, reason, call string) (trace string, waits bool) {
	trace, _ = Trace(id)
	header, frames, _ := strings.Cut(trace, "\n")
	return trace, strings.Contains(header, " ["+reason) && strings.Contains(frames, call)
}

func AnyWaitsAt(frame, reason, call string) (trace string, waits bool) {
	trace = "no goroutine runs " + frame
	for _, id := range Running(frame) {
		if trace, waits = waitsAt(id, reason, call); waits {
			return trace, true
		}
	}
	return trace, false
}

func Running(frame string) []uint64 {
	var ids []uint64
	for _, trace := range Traces() {
		if !strings.Contains(trace, frame) {
			continue
		}
		fields := strings.Fields(trace)
		if len(fields) < 2 {
			continue
		}
		ids = append(ids, parseID(fields[1], trace))
	}
	return ids
}

func StartedBy(id uint64) []string { return startedBy(Traces(), id) }

func startedBy(traces []string, id uint64) []string {
	createdIn := fmt.Sprintf(" in goroutine %d\n", id)
	var started []string
	for _, trace := range traces {
		if strings.Contains(trace+"\n", createdIn) {
			started = append(started, trace)
		}
	}
	return started
}

func LockWaitUnder(id uint64, frames ...string) (string, bool) {
	return lockWaitUnder(Traces(), id, frames)
}

func lockWaitUnder(traces []string, id uint64, frames []string) (string, bool) {
	for _, trace := range startedBy(traces, id) {
		header, _, _ := strings.Cut(trace, "\n")
		if strings.Contains(header, "[sync.") && !slices.ContainsFunc(frames, func(frame string) bool { return !strings.Contains(trace, frame) }) {
			return trace, true
		}
		if waiting, found := lockWaitUnder(traces, parseID(strings.Fields(header)[1], header), frames); found {
			return waiting, true
		}
	}
	return "", false
}
