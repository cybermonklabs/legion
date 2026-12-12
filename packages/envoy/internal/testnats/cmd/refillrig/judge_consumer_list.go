package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"slices"
	"strings"

	natsserver "github.com/nats-io/nats-server/v2/server"
)

// The two lines the listener's session consumer sweep writes (cmd/listener sessionConsumerSweep.pass):
// one a pass, naming what it listed, found gone and deleted, and one a list it could not make,
// naming the error. A pass that listed nothing writes no line.
const (
	sweepPassText    = "session consumer sweep pass"
	sweepRefusedText = "session consumer sweep could not list the session consumers"
)

// probeOffset is the offset the grant probe asks the list at (bus.SessionConsumers.ProbeConsumerCalls,
// math.MaxInt32), past any list's end, so its page names no consumer.
const probeOffset = math.MaxInt32

// sweepLine is one of the sweep's lines in the listener's log.
type sweepLine struct {
	logLine
	err                         string
	listed, gone, deleted, left int
}

func (l sweepLine) String() string {
	if l.msg == sweepRefusedText {
		return fmt.Sprintf("%q error=%q", l.msg, l.err)
	}
	return fmt.Sprintf("%q listed=%d gone=%d deleted=%d left=%d", l.msg, l.listed, l.gone, l.deleted, l.left)
}

// readSweepLines reads the sweep's lines of the listener's log from offset on, each parsed as every
// log line is (parseLogLine) with the sweep's own attributes beside it.
func readSweepLines(path string, offset int64) ([]sweepLine, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	if _, err := file.Seek(offset, io.SeekStart); err != nil {
		return nil, err
	}
	var lines []sweepLine
	reader := bufio.NewReaderSize(file, 1<<20)
	position := offset
	for {
		raw, err := reader.ReadBytes('\n')
		if len(raw) > 0 && raw[len(raw)-1] == '\n' {
			position += int64(len(raw))
			record := bytes.TrimSpace(raw)
			if line, ok := parseLogLine(record); ok && (line.msg == sweepPassText || line.msg == sweepRefusedText) {
				line.offset = position
				var attrs struct {
					Error   string `json:"error"`
					Listed  int    `json:"listed"`
					Gone    int    `json:"gone"`
					Deleted int    `json:"deleted"`
					Left    int    `json:"left"`
				}
				_ = json.Unmarshal(record, &attrs)
				lines = append(lines, sweepLine{logLine: line, err: attrs.Error, listed: attrs.Listed, gone: attrs.Gone, deleted: attrs.Deleted, left: attrs.Left})
			}
		}
		if err == io.EOF {
			return lines, nil
		}
		if err != nil {
			return nil, err
		}
	}
}

// readProxyLog reads every entry of the list proxy's log (listEntry).
func readProxyLog(path string) ([]listEntry, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	var entries []listEntry
	decoder := json.NewDecoder(bufio.NewReaderSize(file, 1<<20))
	for {
		var entry listEntry
		err := decoder.Decode(&entry)
		if errors.Is(err, io.EOF) {
			return entries, nil
		}
		if err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		entries = append(entries, entry)
	}
}

// runListJudge judges one case of check-session-consumer-list.sh from the snapshots taken before
// and after the case's listener ran, the rules the proxy applied, the proxy's log and the
// listener's own log lines from the offset its start began at, and prints the case's verdict:
// PASS with what it saw, FAIL with every reason, or INVALID where the run missed what the case was
// to observe, which is never a pass.
func runListJudge(args []string) error {
	flags := flag.NewFlagSet("listjudge", flag.ContinueOnError)
	caseName := flags.String("case", "", "missing-only, boundary or refusal")
	rulesPath := flags.String("rules", "", "the case's rules (listrules)")
	beforePath := flags.String("before", "", "snapshot before the case's listener ran")
	afterPath := flags.String("after", "", "snapshot after the case's listener stopped")
	proxyLog := flags.String("proxy-log", "", "the list proxy's log")
	listenerLog := flags.String("listener-log", "", "the case's listener log")
	offset := flags.Int64("offset", 0, "byte offset of the listener log the case's start began at")
	if err := flags.Parse(args); err != nil {
		return err
	}
	data, err := os.ReadFile(*rulesPath)
	if err != nil {
		return err
	}
	var rules listRules
	if err := json.Unmarshal(data, &rules); err != nil {
		return fmt.Errorf("%s: %w", *rulesPath, err)
	}
	if rules.Case != *caseName {
		return fmt.Errorf("%s holds the rules of case %q, not %q", *rulesPath, rules.Case, *caseName)
	}
	before, err := readSnapshot(*beforePath)
	if err != nil {
		return err
	}
	after, err := readSnapshot(*afterPath)
	if err != nil {
		return err
	}
	entries, err := readProxyLog(*proxyLog)
	if err != nil {
		return err
	}
	var ofCase []listEntry
	for _, entry := range entries {
		if entry.Case == *caseName {
			ofCase = append(ofCase, entry)
		}
	}
	lines, err := readSweepLines(*listenerLog, *offset)
	if err != nil {
		return err
	}
	var v verdict
	switch *caseName {
	case "missing-only", "boundary":
		judgePagedSweep(&v, rules, before, after, ofCase, lines, *offset)
	case "refusal":
		judgeRefusedSweep(&v, before, after, ofCase, lines, *offset)
	default:
		return fmt.Errorf("-case %q: want missing-only, boundary or refusal", *caseName)
	}
	v.print()
	return nil
}

// judgePagedSweep judges a case whose proxy reported positions missing or as a stand-in:
//
//	(a) the list reads of the case, the grant probe's aside, are k ≥ 1 complete reads, each asking
//	    every expected offset once (the relays' read at the start and the sweep's pass may
//	    interleave);
//	(b) the first sweep line after the start is a pass;
//	(c) the target's consumer is gone, and its session's resume record holds the floor the
//	    consumer stood at before and the stream's identity;
//	(d) every consumer the rules reported missing or as a stand-in stands, with no resume record;
//	(e) every live session's consumer and the listener's durable stand;
//	(f) no other session consumer, nor the durable, vanished.
func judgePagedSweep(v *verdict, rules listRules, before, after consumerSnapshot, entries []listEntry, lines []sweepLine, offset int64) {
	// (a) The offsets the listener asked.
	asked := map[int]int{}
	rewritten := map[string]int{}
	for _, entry := range entries {
		if entry.Offset == probeOffset {
			continue
		}
		asked[entry.Offset]++
		rewritten[entry.Rewritten]++
	}
	seen := offsetCounts(asked)
	reads := asked[0]
	complete := reads >= 1 && len(asked) == len(rules.ExpectedOffsets)
	for _, expected := range rules.ExpectedOffsets {
		complete = complete && asked[expected] == reads
	}
	if !complete {
		v.fail("the listener asked the list at the offsets %s, want each of %v the same number of times, once a complete read", seen, rules.ExpectedOffsets)
	} else {
		v.notes = append(v.notes, fmt.Sprintf("%d complete reads asked %s", reads, seen))
	}
	if rewritten["missing"]+rewritten["standin"] == 0 {
		v.invalid = fmt.Sprintf("the proxy rewrote no page of case %s (pages %s): its rules were not in force", rules.Case, rewrittenCounts(rewritten))
	}

	// (b) The sweep's pass.
	first, found := firstSweep(lines)
	switch {
	case !found:
		v.invalid = fmt.Sprintf("the listener logged no sweep line after offset %d: the run missed the pass it was to observe", offset)
		return
	case first.msg != sweepPassText:
		v.fail("the first sweep after offset %d could not list the session consumers: %s", offset, first.err)
	default:
		v.notes = append(v.notes, "first sweep "+first.String())
	}

	sessions := before.setConsumers()
	// (c) The target.
	target, held := before.position(rules.Target)
	targetSession := sessions[rules.Target]
	if !held || targetSession == "" {
		v.invalid = fmt.Sprintf("the target %q is no session consumer the before snapshot lists", rules.Target)
		return
	}
	if _, stands := after.position(rules.Target); stands {
		v.fail("the target %s (position %d) still stands after the sweep", rules.Target, target.Position)
	}
	switch record, recorded := after.resume(targetSession); {
	case !recorded:
		v.fail("the target's session %s has no resume record", targetSession)
	case record.Floor != target.AckFloor || record.StreamID != after.StreamID:
		v.fail("the target's session %s has the resume record floor %d on stream %q, want its consumer's floor %d on the stream %q",
			targetSession, record.Floor, record.StreamID, target.AckFloor, after.StreamID)
	default:
		v.notes = append(v.notes, fmt.Sprintf("deleted the target %s (position %d) with its resume floor %d recorded", rules.Target, target.Position, record.Floor))
	}

	// (d) The consumers reported missing or as a stand-in.
	var untouched []string
	untouched = append(untouched, rules.Missing...)
	untouched = append(untouched, rules.Standin...)
	var gone, recorded []string
	for _, name := range untouched {
		if _, stands := after.position(name); !stands {
			gone = append(gone, name)
		}
		if _, has := after.resume(sessions[name]); has {
			recorded = append(recorded, name)
		}
	}
	if len(gone) > 0 {
		v.fail("%d consumers the proxy reported missing or as a stand-in were deleted: %s", len(gone), firstNames(gone))
	}
	if len(recorded) > 0 {
		v.fail("%d sessions the proxy reported missing or as a stand-in have a resume record: %s", len(recorded), firstNames(recorded))
	}
	if len(gone)+len(recorded) == 0 {
		v.notes = append(v.notes, fmt.Sprintf("the %d consumers reported missing or as a stand-in stand, with no resume record", len(untouched)))
	}

	// (e) and (f) What else stood before.
	live := before.setConsumers(liveSet)
	var liveGone, otherGone []string
	for _, listed := range before.Positions {
		if listed.Name == rules.Target {
			continue
		}
		if _, stands := after.position(listed.Name); stands {
			continue
		}
		switch {
		case listed.Name == before.ListenerDurable || live[listed.Name] != "":
			liveGone = append(liveGone, listed.Name)
		case sessions[listed.Name] != "":
			otherGone = append(otherGone, listed.Name)
		}
	}
	if len(liveGone) > 0 {
		v.fail("%d live session consumers or the listener's durable vanished: %s", len(liveGone), firstNames(liveGone))
	}
	if len(otherGone) > 0 {
		v.fail("%d other session consumers vanished: %s", len(otherGone), firstNames(otherGone))
	}
	if len(liveGone)+len(otherGone) == 0 {
		v.notes = append(v.notes, fmt.Sprintf("the %d live session consumers and the listener's durable stand, nothing else vanished", len(live)))
	}
	v.notes = append(v.notes, "pages "+rewrittenCounts(rewritten)+", "+injectedLabel)
}

// judgeRefusedSweep judges the case whose proxy refused the list's first page:
//
//	(a) the first sweep line after the start is the list the sweep could not make, naming the
//	    injected refusal, and no pass follows;
//	(b) the consumers and the resume records are as they were;
//	(c) the grant probe's page, past the list's end, was answered as the server answered it, with
//	    no error. A run that saw no probe missed it, and is INVALID.
func judgeRefusedSweep(v *verdict, before, after consumerSnapshot, entries []listEntry, lines []sweepLine, offset int64) {
	injected := natsserver.NewJSClusterNotAvailError()
	first, found := firstSweep(lines)
	switch {
	case !found:
		v.invalid = fmt.Sprintf("the listener logged no sweep line after offset %d: the run missed the pass it was to observe", offset)
	case first.msg != sweepRefusedText:
		v.fail("the first sweep after offset %d was %s, want %q naming the refusal", offset, first, sweepRefusedText)
	case !strings.Contains(first.err, injected.Description) || !strings.Contains(first.err, fmt.Sprintf("err_code=%d", injected.ErrCode)):
		v.fail("the first sweep after offset %d could not list, but its error %q does not name the refusal %q (err_code=%d)", offset, first.err, injected.Description, injected.ErrCode)
	default:
		v.notes = append(v.notes, fmt.Sprintf("the sweep reported %q", first.err))
	}
	passes := 0
	for _, line := range lines {
		if line.msg == sweepPassText {
			passes++
		}
	}
	if passes > 0 {
		v.fail("the listener logged %d sweep passes while the list was refused", passes)
	}

	// (b) Nothing changed.
	beforeNames, afterNames := positionNames(before), positionNames(after)
	if !slices.Equal(beforeNames, afterNames) {
		v.fail("the consumers changed while the list was refused: %d before, %d after (vanished %s; appeared %s)",
			len(beforeNames), len(afterNames), firstNames(difference(beforeNames, afterNames)), firstNames(difference(afterNames, beforeNames)))
	}
	if !slices.Equal(before.Resume, after.Resume) {
		v.fail("the resume records changed while the list was refused: %d before, %d after", len(before.Resume), len(after.Resume))
	}
	if slices.Equal(beforeNames, afterNames) && slices.Equal(before.Resume, after.Resume) {
		v.notes = append(v.notes, fmt.Sprintf("the %d consumers and %d resume records are as they were", len(afterNames), len(after.Resume)))
	}

	// (c) The grant probe.
	refused, probes := 0, 0
	var probe *listEntry
	for index, entry := range entries {
		if entry.Rewritten == "refused" {
			refused++
		}
		if entry.Offset != probeOffset {
			continue
		}
		probes++
		var page listPage
		if entry.Rewritten == "none" && !entry.Unanswered && entry.Server != "" && entry.Delivered == entry.Server &&
			json.Unmarshal([]byte(entry.Server), &page) == nil && page.Error == nil && probe == nil {
			probe = &entries[index]
		}
	}
	switch {
	case probe != nil:
		v.notes = append(v.notes, fmt.Sprintf("the grant probe at offset %d was answered unchanged (total %d)", probeOffset, probe.Total))
	case probes > 0:
		v.fail("the grant probe at offset %d was asked %d times and never answered as the server answered it", probeOffset, probes)
	default:
		if v.invalid == "" {
			v.invalid = fmt.Sprintf("no grant probe at offset %d came while the listener ran: the run missed it", probeOffset)
		}
	}
	v.notes = append(v.notes, fmt.Sprintf("%d pages refused, %s", refused, injectedLabel))
}

// firstSweep is the first of the sweep's lines.
func firstSweep(lines []sweepLine) (sweepLine, bool) {
	if len(lines) == 0 {
		return sweepLine{}, false
	}
	return lines[0], true
}

func positionNames(s consumerSnapshot) []string {
	names := make([]string, 0, len(s.Positions))
	for _, listed := range s.Positions {
		names = append(names, listed.Name)
	}
	return names
}

// difference is the names of a that b lacks.
func difference(a, b []string) []string {
	var out []string
	for _, name := range a {
		if !slices.Contains(b, name) {
			out = append(out, name)
		}
	}
	return out
}

// firstNames names up to five of names.
func firstNames(names []string) string {
	if len(names) == 0 {
		return "none"
	}
	if len(names) <= 5 {
		return strings.Join(names, ", ")
	}
	return strings.Join(names[:5], ", ") + fmt.Sprintf(" and %d more", len(names)-5)
}

// offsetCounts prints the offsets asked, in order, each with how many times: 0×2 256×2.
func offsetCounts(asked map[int]int) string {
	if len(asked) == 0 {
		return "none"
	}
	offsets := make([]int, 0, len(asked))
	for offset := range asked {
		offsets = append(offsets, offset)
	}
	slices.Sort(offsets)
	parts := make([]string, 0, len(offsets))
	for _, offset := range offsets {
		parts = append(parts, fmt.Sprintf("%d×%d", offset, asked[offset]))
	}
	return strings.Join(parts, " ")
}

func rewrittenCounts(rewritten map[string]int) string {
	parts := make([]string, 0, len(rewritten))
	for _, kind := range []string{"none", "missing", "standin", "refused"} {
		if rewritten[kind] > 0 {
			parts = append(parts, fmt.Sprintf("%s×%d", kind, rewritten[kind]))
		}
	}
	if len(parts) == 0 {
		return "none asked"
	}
	return strings.Join(parts, " ")
}
