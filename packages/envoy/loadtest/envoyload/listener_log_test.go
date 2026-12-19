package envoyload

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// headCapture is side B's head capture (testdata/captured/README.md, "Side B's head capture").
const headCapture = "head-cc8799f4"

// capturedFixture reads rel, a committed capture under testdata/captured: the file itself, or, for
// a file stored losslessly gzipped (testdata/captured/README.md, "Large files of side B's
// captures"), the bytes rel+".gz" holds.
func capturedFixture(t testing.TB, rel string) []byte {
	t.Helper()
	name := filepath.Join("testdata", "captured", filepath.FromSlash(rel))
	data, err := os.ReadFile(name)
	if err == nil {
		return data
	}
	if !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	packed, err := os.ReadFile(name + ".gz")
	if err != nil {
		t.Fatalf("the capture %s is neither committed whole nor gzipped: %v", rel, err)
	}
	reader, err := gzip.NewReader(bytes.NewReader(packed))
	if err != nil {
		t.Fatalf("the capture %s.gz: %v", rel, err)
	}
	if data, err = io.ReadAll(reader); err != nil {
		t.Fatalf("the capture %s.gz: %v", rel, err)
	}
	return data
}

// capturedOutput is a captured process's whole output, its stdout and then its stderr, from dir,
// the process's directory under testdata/captured.
func capturedOutput(t testing.TB, dir string) []byte {
	t.Helper()
	return append(capturedFixture(t, dir+"/stdout"), capturedFixture(t, dir+"/stderr")...)
}

// capturedListenerLog is the log of the captured listener process in dir, read.
func capturedListenerLog(t testing.TB, dir string) ListenerLog {
	t.Helper()
	log, err := ParseListenerLog(capturedOutput(t, dir))
	if err != nil {
		t.Fatalf("the log of %s: %v", dir, err)
	}
	return log
}

// headListener is one listener process of the head capture: its directory, whether it ran with
// the relay log setting, and its whole output.
type headListener struct {
	dir      string
	relayLog bool
	output   []byte
}

// headListeners is every listener process the head capture holds, each from its process.json.
func headListeners(t *testing.T) []headListener {
	t.Helper()
	root := filepath.Join("testdata", "captured", headCapture)
	var out []headListener
	err := filepath.WalkDir(root, func(name string, entry fs.DirEntry, err error) error {
		if err != nil || entry.Name() != "process.json" {
			return err
		}
		var process struct {
			Program string   `json:"program"`
			Env     []string `json:"env"`
		}
		data, err := os.ReadFile(name)
		if err != nil {
			return err
		}
		if err := json.Unmarshal(data, &process); err != nil {
			return err
		}
		if process.Program != programListener {
			return nil
		}
		rel, err := filepath.Rel(filepath.Join("testdata", "captured"), filepath.Dir(name))
		if err != nil {
			return err
		}
		dir := filepath.ToSlash(rel)
		out = append(out, headListener{dir: dir, relayLog: slices.Contains(process.Env, "ENVOY_RELAY_LOG=1"), output: capturedOutput(t, dir)})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(out) == 0 {
		t.Fatal("the head capture holds no listener process")
	}
	return out
}

// capturedLine is the one line of data that holds each of parts.
func capturedLine(t *testing.T, data []byte, parts ...string) string {
	t.Helper()
	var found []string
	for line := range strings.Lines(string(data)) {
		if !slices.ContainsFunc(parts, func(part string) bool { return !strings.Contains(line, part) }) {
			found = append(found, strings.TrimSuffix(line, "\n"))
		}
	}
	if len(found) != 1 {
		t.Fatalf("the capture has %d lines holding %q, want 1", len(found), parts)
	}
	return found[0]
}

// missingConsumerOf is the log's missing-consumer lines of session id.
func missingConsumerOf(log ListenerLog, id string) []MissingConsumerLine {
	var out []MissingConsumerLine
	for _, line := range log.MissingConsumer {
		if line.SessionID == id {
			out = append(out, line)
		}
	}
	return out
}

// The missing-consumer line of the head capture's consumer-deleted step (restart_lost's) gives its
// session and time; a line of another session gives nothing for this one, nor does another
// message; a missing-consumer line that does not read, or names no session, fails.
func TestTheListenerLogGivesEachMissingConsumerLine(t *testing.T) {
	t.Parallel()
	captured := capturedFixture(t, headCapture+"/listener-missing-consumer.log")
	missing := capturedLine(t, captured, missingConsumerMessage)
	t.Run("the captured line gives its session", func(t *testing.T) {
		t.Parallel()
		log, err := ParseListenerLog(captured)
		if err != nil {
			t.Fatal(err)
		}
		want := []MissingConsumerLine{{At: capturedTime(t, "2026-12-12T08:34:13.662775949Z"), SessionID: "cap-rel-a", Line: missing}}
		if got := missingConsumerOf(log, "cap-rel-a"); !slices.Equal(got, want) {
			t.Fatalf("the captured lines give %+v, want %+v", got, want)
		}
		whole := capturedListenerLog(t, headCapture+"/processes/m0a")
		var times []string
		for _, line := range missingConsumerOf(whole, "cap-rel-a") {
			times = append(times, line.At.Format("15:04:05.000000000"))
		}
		if !slices.Equal(times, []string{"08:34:13.662775949", "08:34:19.467555583"}) || len(whole.MissingConsumer) != 2 {
			t.Errorf("listener-0's whole log gives %+v; want cap-rel-a's two lines, one after each delete of its consumer", whole.MissingConsumer)
		}
	})
	t.Run("a line of another session gives nothing for this one", func(t *testing.T) {
		t.Parallel()
		log, err := ParseListenerLog([]byte(replaceOnce(t, missing, `"session_id":"cap-rel-a"`, `"session_id":"cap-other"`)))
		if err != nil {
			t.Fatal(err)
		}
		if got := missingConsumerOf(log, "cap-rel-a"); len(got) != 0 {
			t.Errorf("a line of cap-other gives cap-rel-a %+v", got)
		}
		if got := missingConsumerOf(log, "cap-other"); len(got) != 1 {
			t.Errorf("the line of cap-other gives %+v", got)
		}
	})
	t.Run("another message gives nothing", func(t *testing.T) {
		t.Parallel()
		others := strings.Replace(string(captured), missing+"\n", "", 1)
		log, err := ParseListenerLog([]byte(others))
		if err != nil {
			t.Fatal(err)
		}
		if len(log.MissingConsumer) != 0 || !strings.Contains(others, "session relay paused: the session answered no frame") {
			t.Errorf("the capture's other lines, a pause line of the same session among them, give %+v", log.MissingConsumer)
		}
	})
	t.Run("a malformed line fails", func(t *testing.T) {
		t.Parallel()
		for name, line := range map[string]string{
			"cut short":          missing[:strings.Index(missing, missingConsumerMessage)+len(missingConsumerMessage)+10],
			"with no session":    replaceOnce(t, missing, `,"session_id":"cap-rel-a"`, ""),
			"with no time":       replaceOnce(t, missing, `"time":"2026-12-12T08:34:13.662775949Z",`, ""),
			"a session not text": replaceOnce(t, missing, `"session_id":"cap-rel-a"`, `"session_id":7`),
		} {
			if _, err := ParseListenerLog([]byte("not a JSON line\n" + line + "\n")); err == nil || !strings.Contains(err.Error(), "line 2") {
				t.Errorf("a missing-consumer line %s reads, or its error names no line: %v", name, err)
			}
		}
	})
}

// relayValue names one value of one field of a kind of relay log record, as the inventory counts
// it.
func relayValue(kind, field, value string) string { return kind + " " + field + " " + value }

// unreachableRelayCauses are the causes no input of the listener writes: other is the cause
// cmd/listener/relay_log.go's listedCause names for a cause outside its event's list, and every
// cause a relay start, a run replacement or a relay end is given is on that event's list.
var unreachableRelayCauses = []string{
	relayValue(relayEventStart, "cause", "other"),
	relayValue(relayEventRunReplaced, "cause", "other"),
	relayValue(relayEventEnd, "cause", "other"),
}

const unreachableRelayCause = "no input reaches it: it is listedCause's cause for a cause outside the event's list (cmd/listener/relay_log.go), and every cause this event is given is on that list"

// uncapturedRelayCauses are the causes the listener writes that no capture step reached, apart
// from those above: forget's other, written by a run that returns for a reason of its own other
// than a pause (cmd/listener/session_relay.go), on paths that each need a fault the capture does
// not make. The comparison applies one rule to a forget of every cause.
var uncapturedRelayCauses = []string{relayValue(relayEventForget, "cause", "other")}

const uncapturedForgetCause = "no capture step reached it: a run that returns for a reason of its own other than a pause forgets its frames with cause other on three paths, " +
	"each needing a fault the capture does not make: the stream's identity unread (a stream info answer without its envoy_stream_id metadata), " +
	"a frame that could not be published (a publish to the session's deliver subject the connection or the server refuses), " +
	"and a message too large to relay whose acknowledgement failed (a stored message above the frame limit, its acknowledgement refused or lost with the connection); " +
	"the comparison applies one rule to a forget of every cause, and the parser reads a forget of cause other as it reads the captured causes"

// The inventory of the relay log records: each kind, each cause the list of its kind names, each
// branch and judging read's source of a bind and each move kind of a relay start has a record in
// the head capture's listener logs, apart from the causes unreachableRelayCauses and
// uncapturedRelayCauses name, each with its reason; an excluded cause the capture holds is no
// longer excluded.
func TestEveryRelayRecordCauseHasACapture(t *testing.T) {
	t.Parallel()
	seen := map[string]string{}
	for _, listener := range headListeners(t) {
		log, err := ParseListenerLog(listener.output)
		if err != nil {
			t.Fatalf("the log of %s: %v", listener.dir, err)
		}
		for _, r := range log.Records {
			values := []string{r.Event}
			switch r.Event {
			case relayEventBind:
				values = append(values, relayValue(r.Event, "branch", r.Branch), relayValue(r.Event, "read_at_source", r.ReadAtSource))
			case relayEventStart:
				values = append(values, relayValue(r.Event, "cause", r.Cause), relayValue(r.Event, "move_kind", r.MoveKind))
			case relayEventConsumerRecreated:
			default:
				values = append(values, relayValue(r.Event, "cause", r.Cause))
			}
			for _, value := range values {
				if _, ok := seen[value]; !ok {
					seen[value] = listener.dir
				}
			}
		}
	}
	var required []string
	for _, kind := range relayRecordKinds {
		required = append(required, kind)
		for _, cause := range relayRecordCauses[kind] {
			required = append(required, relayValue(kind, "cause", cause))
		}
	}
	for _, branch := range relayBindBranches {
		required = append(required, relayValue(relayEventBind, "branch", branch))
	}
	for _, source := range relayReadAtSources {
		required = append(required, relayValue(relayEventBind, "read_at_source", source))
	}
	for _, kind := range relayMoveKinds {
		required = append(required, relayValue(relayEventStart, "move_kind", kind))
	}
	excluded := map[string]string{}
	for _, value := range unreachableRelayCauses {
		excluded[value] = unreachableRelayCause
	}
	for _, value := range uncapturedRelayCauses {
		excluded[value] = uncapturedForgetCause
	}
	for value := range excluded {
		if !slices.Contains(required, value) {
			t.Errorf("the exclusion %s names no value of the records' lists", value)
		}
	}
	for _, value := range required {
		dir, captured := seen[value]
		reason, isExcluded := excluded[value]
		switch {
		case captured && isExcluded:
			t.Errorf("%s is excluded (%s), and %s holds it", value, reason, dir)
		case captured:
			t.Logf("%s: %s", value, dir)
		case isExcluded:
			t.Logf("%s: excluded: %s", value, reason)
		default:
			t.Errorf("no listener log of the head capture holds a record of %s", value)
		}
	}
}

// The relay log records the head capture's listeners wrote give each record's every field: each
// kind's ids, cause and sequences, each bind's id, branch, own deliver subject, holder evidence,
// process start and judging read with its source, and each gain's start with its bind id, the
// consumer's creation time and delivered count and its move flag, joined to its bind by the bind
// id. Every record line of every log is given, read whole or in pieces as a running listener's
// output arrives; a record of another session gives nothing for this one; the log of the listener
// with the setting off gives none; a record that does not read, or lacks a field its kind carries,
// fails.
func TestTheListenerLogGivesEachRelayEvent(t *testing.T) {
	t.Parallel()
	at := func(text string) *time.Time { return new(capturedTime(t, text)) }
	m0a := func(r RelayRecord) RelayRecord {
		r.MachineID, r.Instance, r.ProcessID, r.SessionID, r.RelayID = "machine-0", "m0a", "25d38f012c935dbaa2bd1fa704218a4b", "cap-rel-a", "i3POmCF253Gg42efEeuAmt"
		return r
	}
	m1b := func(r RelayRecord) RelayRecord {
		r.MachineID, r.Instance, r.ProcessID = "machine-1", "m1b", "0eb2bb36a994e7b91c68be30e2df2a15"
		return r
	}
	m6a := func(r RelayRecord) RelayRecord {
		r.MachineID, r.Instance, r.ProcessID = "machine-6", "m6a", "be41effbfc744b1e4eb0299200b94d8e"
		return r
	}
	logs := map[string]string{
		"m0a": headCapture + "/processes/m0a", "m1a": headCapture + "/processes/m1a", "m1b": headCapture + "/processes/m1b",
		"m6a": headCapture + "/listener-relay-events/processes/m6a", "m1c": headCapture + "/listener-relay-events/stop-tries/processes/m1c",
	}
	for _, row := range []struct {
		name     string
		instance string
		want     RelayRecord
	}{
		{"a relay start at a first registration", "m0a", m0a(RelayRecord{At: *at("2026-12-12T08:33:45.592482596Z"), Event: "relay_start", RunID: "i3POmCF253Gg42efEeuAko", Cause: "registration", LastSeq: 11, MoveKind: "none"})},
		{"a run replacement of a new delivery epoch", "m0a", m0a(RelayRecord{At: *at("2026-12-12T08:33:54.301350726Z"), Event: "run_replaced", RunID: "i3POmCF253Gg42efEeuBBr", Cause: "new_epoch"})},
		{"a forget at a receipt pause", "m0a", m0a(RelayRecord{At: *at("2026-12-12T08:34:01.437546002Z"), Event: "forget", RunID: "i3POmCF253Gg42efEeuBBr", Cause: "pause", StreamSeqs: []uint64{12, 13}})},
		{"the pass's recreation after it", "m0a", m0a(RelayRecord{At: *at("2026-12-12T08:34:03.502017573Z"), Event: "consumer_recreated", RunID: "i3POmCF253Gg42efEeuBBr", LastSeq: 13, Boundary: 13})},
		{"a run replacement that resumes a run that ended", "m0a", m0a(RelayRecord{At: *at("2026-12-12T08:34:13.831914937Z"), Event: "run_replaced", RunID: "i3POmCF253Gg42efEeuBzn", Cause: "resumed_after_end"})},
		{"a run replacement while the run returns", "m0a", m0a(RelayRecord{At: *at("2026-12-12T08:34:19.647844916Z"), Event: "run_replaced", RunID: "i3POmCF253Gg42efEeuCQq", Cause: "returning"})},
		{"the first listener's relay end at the machine move", "m0a", m0a(RelayRecord{At: *at("2026-12-12T08:34:24.510529906Z"), Event: "relay_end", RunID: "i3POmCF253Gg42efEeuCQq", Cause: "not_ours"})},
		{"a bind with no holder, its read time from the stream read", "m0a", RelayRecord{At: *at("2026-12-12T08:32:09.505010516Z"), Event: "bind", MachineID: "machine-0", Instance: "m0a", ProcessID: "25d38f012c935dbaa2bd1fa704218a4b",
			BindID: "i3POmCF253Gg42efEeu96r", Branch: "none", DeliverSubject: "_INBOX.m0a.i3POmCF253Gg42efEeu94m", ProcessStart: at("2026-12-12T08:32:09.179581302Z"), ReadAt: at("2026-12-12T08:32:09.437596039Z"), ReadAtSource: "stream_info"}},
		{"a relay start at the second listener, a machine move", "m1a", RelayRecord{At: *at("2026-12-12T08:34:24.511700432Z"), Event: "relay_start", MachineID: "machine-1", Instance: "m1a", ProcessID: "47ec6fc14eb9bd4ff5006b76665f2def",
			SessionID: "cap-rel-a", RelayID: "VgPPIU4lFWrorrncBsoMCu", RunID: "VgPPIU4lFWrorrncBsoMBA", Cause: "registration", LastSeq: 15, MoveKind: "machine"}},
		{"the old process's relay end at its stop", "m1a", RelayRecord{At: *at("2026-12-12T08:34:30.290793017Z"), Event: "relay_end", MachineID: "machine-1", Instance: "m1a", ProcessID: "47ec6fc14eb9bd4ff5006b76665f2def",
			SessionID: "cap-rel-a", RelayID: "VgPPIU4lFWrorrncBsoMCu", RunID: "VgPPIU4lFWrorrncBsoMBA", Cause: "listener_stopping"}},
		{"the new process's bind, holder, its read time from the durable's info answer", "m1b", m1b(RelayRecord{At: *at("2026-12-12T08:34:31.355324119Z"), Event: "bind", BindID: "OQe60Jf7HgZsL1cHS76buX", Branch: "holder",
			DeliverSubject: "_INBOX.m1a.VgPPIU4lFWrorrncBsoLDw", HolderPushBound: new(true), HolderDeliverSubject: "_INBOX.m1a.VgPPIU4lFWrorrncBsoLDw", HolderCreated: at("2026-12-12T08:32:10.126109116Z"),
			ProcessStart: at("2026-12-12T08:34:29.094438058Z"), ReadAt: at("2026-12-12T08:34:29.354087396Z"), ReadAtSource: "consumer_info"})},
		{"its gain's relay start, a binding move", "m1b", m1b(RelayRecord{At: *at("2026-12-12T08:34:31.357308495Z"), Event: "relay_start", SessionID: "cap-rel-a", RelayID: "OQe60Jf7HgZsL1cHS76cGE", RunID: "OQe60Jf7HgZsL1cHS76cBt",
			BindID: "OQe60Jf7HgZsL1cHS76buX", Cause: "binding", LastSeq: 18, MoveKind: "binding", ConsumerCreated: at("2026-12-12T08:34:19.58531179Z"), ConsumerDelivered: new(uint64(3)), MoveCounted: new(true)})},
		{"a forget at a pull's end", "m1b", m1b(RelayRecord{At: *at("2026-12-12T08:34:37.165718165Z"), Event: "forget", SessionID: "cap-rel-a", RelayID: "OQe60Jf7HgZsL1cHS76cGE", RunID: "OQe60Jf7HgZsL1cHS76cBt", Cause: "pull_end", StreamSeqs: []uint64{19}})},
		{"a relay end at the binding's loss", "m6a", m6a(RelayRecord{At: *at("2026-12-12T08:35:27.054052815Z"), Event: "relay_end", SessionID: "cap-rel-d", RelayID: "eBsEf77WBWjK04BitRvQWk", RunID: "eBsEf77WBWjK04BitRvQSF", Cause: "binding_lost"})},
		{"the rebind, same", "m6a", m6a(RelayRecord{At: *at("2026-12-12T08:35:27.11957267Z"), Event: "bind", BindID: "eBsEf77WBWjK04BitRvRgk", Branch: "same", DeliverSubject: "_INBOX.m6a.eBsEf77WBWjK04BitRvRcF",
			ProcessStart: at("2026-12-12T08:34:54.411437398Z"), ReadAt: at("2026-12-12T08:35:27.058359244Z"), ReadAtSource: "stream_info"})},
		{"the rebind's gain's relay start, which counts no move", "m6a", m6a(RelayRecord{At: *at("2026-12-12T08:35:27.120963126Z"), Event: "relay_start", SessionID: "cap-rel-d", RelayID: "eBsEf77WBWjK04BitRvRuF", RunID: "eBsEf77WBWjK04BitRvRpk",
			BindID: "eBsEf77WBWjK04BitRvRgk", Cause: "binding", LastSeq: 23, MoveKind: "none", ConsumerCreated: at("2026-12-12T08:34:55.145370012Z"), ConsumerDelivered: new(uint64(1)), MoveCounted: new(false)})},
		{"a bind with no holder that read a durable no process held", "m1c", RelayRecord{At: *at("2026-12-12T08:35:33.944293885Z"), Event: "bind", MachineID: "machine-1", Instance: "m1c", ProcessID: "d00c447adc4181d1a43df95ccbc017e5",
			BindID: "wxR0h9hNFbmTjZ3OM610Qk", Branch: "none", DeliverSubject: "_INBOX.m1a.VgPPIU4lFWrorrncBsoLDw", HolderPushBound: new(false), HolderDeliverSubject: "_INBOX.m1a.VgPPIU4lFWrorrncBsoLDw",
			HolderCreated: at("2026-12-12T08:32:10.126109116Z"), ProcessStart: at("2026-12-12T08:35:33.686670335Z"), ReadAt: at("2026-12-12T08:35:33.943986303Z"), ReadAtSource: "consumer_info"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			log := capturedListenerLog(t, logs[row.instance])
			want, err := json.Marshal(row.want)
			if err != nil {
				t.Fatal(err)
			}
			var found []string
			for _, r := range log.Records {
				got, err := json.Marshal(r)
				if err != nil {
					t.Fatal(err)
				}
				if r.At.Equal(row.want.At) && r.Event == row.want.Event {
					found = append(found, string(got))
				}
			}
			if len(found) != 1 || found[0] != string(want) {
				t.Errorf("the log of %s gives %s, want %s", row.instance, found, want)
			}
		})
	}
	t.Run("every record line of every log is given, and each gain's start joins its bind by bind id", func(t *testing.T) {
		t.Parallel()
		for _, listener := range headListeners(t) {
			log, err := ParseListenerLog(listener.output)
			if err != nil {
				t.Fatalf("the log of %s: %v", listener.dir, err)
			}
			if lines := strings.Count(string(listener.output), `"msg":"`+relayRecordMessage+`"`); len(log.Records) != lines {
				t.Errorf("the log of %s gives %d records of its %d record lines", listener.dir, len(log.Records), lines)
			}
			binds := map[string]RelayRecord{}
			for _, r := range log.Records {
				if r.Event == relayEventBind {
					binds[r.BindID] = r
				}
			}
			for _, r := range log.Records {
				if r.Event != relayEventStart || r.BindID == "" {
					continue
				}
				if bind, ok := binds[r.BindID]; !ok || bind.ProcessID != r.ProcessID || r.ConsumerCreated == nil || r.ConsumerDelivered == nil || r.MoveCounted == nil {
					t.Errorf("the log of %s gives the gain's start %+v with no bind of its process by its bind id, or without its move judgment's inputs", listener.dir, r)
				}
			}
		}
	})
	t.Run("the log read in pieces as a running listener's output arrives gives the same", func(t *testing.T) {
		t.Parallel()
		output := capturedOutput(t, logs["m0a"])
		whole, err := ParseListenerLog(output)
		if err != nil {
			t.Fatal(err)
		}
		for _, size := range []int{1, 777, 4096} {
			follow := newListenerLogFollow()
			for data := output; len(data) > 0; data = data[min(size, len(data)):] {
				if err := follow.take(1, data[:min(size, len(data))]); err != nil {
					t.Fatalf("pieces of %d bytes: %v", size, err)
				}
			}
			got, err := json.Marshal(follow.snapshot())
			if err != nil {
				t.Fatal(err)
			}
			if want, _ := json.Marshal(whole); !bytes.Equal(got, want) || follow.streams[1].taken != int64(len(output)) {
				t.Errorf("pieces of %d bytes give %s, want %s", size, got, want)
			}
		}
	})
	t.Run("a record of another session gives nothing for this one", func(t *testing.T) {
		t.Parallel()
		log := capturedListenerLog(t, logs["m0a"])
		var of []string
		for _, r := range log.Records {
			if r.SessionID == "cap-rel-b" {
				of = append(of, r.Event+"/"+r.Cause+"/"+r.RelayID)
			}
		}
		if want := []string{"relay_start/registration/i3POmCF253Gg42efEeuD0D", "relay_end/session_gone/i3POmCF253Gg42efEeuD0D"}; !slices.Equal(of, want) {
			t.Errorf("listener-0's records of cap-rel-b are %v, want %v", of, want)
		}
		for _, r := range capturedListenerLog(t, logs["m1a"]).Records {
			if r.SessionID == "cap-rel-b" {
				t.Errorf("listener-1, which never relayed cap-rel-b, gives its record %+v", r)
			}
		}
	})
	t.Run("the log with the setting off gives none", func(t *testing.T) {
		t.Parallel()
		log := capturedListenerLog(t, headCapture+"/processes/m2a")
		if len(log.Records) != 0 || log.ProcessID != "" || log.MachineID != "machine-2" || log.ControlAddr != "127.0.0.1:39831" {
			t.Errorf("the log of m2a, with ENVOY_RELAY_LOG unset, gives %+v", log)
		}
	})
	t.Run("a forget of cause other, an edit of the captured forget of the receipt pause step, reads as the captured one does", func(t *testing.T) {
		t.Parallel()
		captured := capturedLine(t, capturedFixture(t, headCapture+"/listener-relay-events/grep/m0a-cap-rel-a.txt"), `"event":"forget"`, `"cause":"pause"`)
		edited := replaceOnce(t, captured, `"cause":"pause"`, `"cause":"other"`)
		want, err := ParseListenerLog([]byte(captured))
		if err != nil {
			t.Fatal(err)
		}
		got, err := ParseListenerLog([]byte(edited))
		if err != nil || len(got.Records) != 1 || len(want.Records) != 1 {
			t.Fatalf("the forget of cause other gives %+v, %v", got, err)
		}
		want.Records[0].Cause = "other"
		if !jsonEqual(t, got, want) {
			t.Errorf("the forget of cause other gives %+v, want the captured record with cause other, %+v", got.Records[0], want.Records[0])
		}
	})
	t.Run("a record that does not read, or lacks a field its kind carries, fails", func(t *testing.T) {
		t.Parallel()
		output := capturedOutput(t, logs["m0a"])
		start := capturedLine(t, output, `"event":"relay_start"`, `"run_id":"i3POmCF253Gg42efEeuAko"`)
		end := capturedLine(t, output, `"event":"relay_end"`, `"session_id":"cap-rel-a"`)
		forget := capturedLine(t, output, `"event":"forget"`, `"stream_seqs":[12,13]`)
		recreated := capturedLine(t, output, `"event":"consumer_recreated"`, `"session_id":"cap-rel-a"`)
		m1bOutput := capturedOutput(t, logs["m1b"])
		bind := capturedLine(t, m1bOutput, `"event":"bind"`)
		gain := capturedLine(t, m1bOutput, `"event":"relay_start"`)
		for name, line := range map[string]string{
			"cut short":                            start[:len(start)/2],
			"a relay start with no relay id":       replaceOnce(t, start, `"relay_id":"i3POmCF253Gg42efEeuAmt",`, ""),
			"a relay start with no last_seq":       replaceOnce(t, start, `"last_seq":11,`, ""),
			"a relay start with no move_kind":      replaceOnce(t, start, `,"move_kind":"none"`, ""),
			"a cause outside the list":             replaceOnce(t, start, `"cause":"registration"`, `"cause":"restart"`),
			"a process id of no process":           replaceOnce(t, start, `"process_id":"25d38f012c935dbaa2bd1fa704218a4b"`, `"process_id":"m0a"`),
			"an event of no kind":                  replaceOnce(t, start, `"event":"relay_start"`, `"event":"relay_paused"`),
			"a relay end with no open receipts":    replaceOnce(t, end, `,"open_receipts":0`, ""),
			"a forget with no stream sequences":    replaceOnce(t, forget, `,"stream_seqs":[12,13]`, ""),
			"a recreation with no boundary":        replaceOnce(t, recreated, `,"boundary":13`, ""),
			"a bind of no branch":                  replaceOnce(t, bind, `"branch":"holder"`, `"branch":"other"`),
			"a bind with part of its holder":       replaceOnce(t, bind, `,"holder_created":"2026-12-12T08:32:10.126109116Z"`, ""),
			"a bind with a read and no source":     replaceOnce(t, bind, `,"read_at_source":"consumer_info"`, ""),
			"a bind with no process start":         replaceOnce(t, bind, `"process_start":"2026-12-12T08:34:29.094438058Z",`, ""),
			"a gain's start with no creation time": replaceOnce(t, gain, `"consumer_created":"2026-12-12T08:34:19.58531179Z",`, ""),
			"a record of another process":          start + "\n" + replaceOnce(t, end, `"process_id":"25d38f012c935dbaa2bd1fa704218a4b"`, `"process_id":"0eb2bb36a994e7b91c68be30e2df2a15"`),
		} {
			if _, err := ParseListenerLog([]byte("not a JSON line\n" + line + "\n")); err == nil || !strings.Contains(err.Error(), "line ") {
				t.Errorf("%s reads, or its error names no line: %v", name, err)
			}
		}
	})
}

// jsonEqual is whether a and b encode alike.
func jsonEqual(t *testing.T, a, b any) bool {
	t.Helper()
	x, err := json.Marshal(a)
	if err != nil {
		t.Fatal(err)
	}
	y, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	return bytes.Equal(x, y)
}
