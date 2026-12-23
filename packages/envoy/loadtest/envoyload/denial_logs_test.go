package envoyload

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// tapServers are the server_names of the spike's three-server capture cluster, server-<n> in
// testdata/captured/taps being tapServers[n].
var tapServers = []string{"nats-0", "nats-1", "nats-2"}

// tapCapture reads a file of testdata/captured/taps.
func tapCapture(t *testing.T, path ...string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(append([]string{"testdata", "captured", "taps"}, path...)...))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// tapLog is server n's own log, as nats-server -l wrote it in the spike Job.
func tapLog(t *testing.T, n int) []byte {
	t.Helper()
	return tapCapture(t, "logs", fmt.Sprintf("server-%d.log", n))
}

// logPart is one collected part of server's log: data at offset, with the manifest entry the
// collector records for it.
func logPart(server, object string, index int, offset int64, data []byte, eof bool) ServerLogPart {
	data = bytes.Clone(data)
	return ServerLogPart{
		Server:     server,
		OutputPart: OutputPart{Index: index, Offset: offset, Length: int64(len(data)), Object: object, SHA256: sha256Hex(data)},
		Data:       data,
		EOF:        eof,
	}
}

// logParts is server's log data collected in parts that end at each of cuts and at the end, the
// last one reaching the log's end.
func logParts(server, object string, data []byte, cuts ...int) []ServerLogPart {
	bounds := append(append([]int{0}, cuts...), len(data))
	parts := make([]ServerLogPart, 0, len(bounds)-1)
	for i := 0; i+1 < len(bounds); i++ {
		parts = append(parts, logPart(server, object, i, int64(bounds[i]), data[bounds[i]:bounds[i+1]], i+2 == len(bounds)))
	}
	return parts
}

// tapLogParts are the three servers' logs, each collected in parts ending at cuts.
func tapLogParts(t *testing.T, cuts ...int) []ServerLogPart {
	t.Helper()
	var parts []ServerLogPart
	for n, server := range tapServers {
		parts = append(parts, logParts(server, fmt.Sprintf("taps/logs/server-%d.log", n), tapLog(t, n), cuts...)...)
	}
	return parts
}

func collectDenials(t *testing.T, servers []string, parts []ServerLogPart) ServerDenials {
	t.Helper()
	denials, err := CollectServerDenials(servers, parts)
	if err != nil {
		t.Fatal(err)
	}
	return denials
}

// denialKeys are the keys of denials, in order.
func denialKeys(denials []ServerDenial) []DenialKey {
	keys := make([]DenialKey, len(denials))
	for i, d := range denials {
		keys[i] = d.DenialKey
	}
	return keys
}

// TestDenialLogOffsetsDeduplicateCollectionNotEvents reads the spike's three server logs
// (testdata/captured/taps/logs/server-<n>.log), whose nine Publish Violation lines are the denied
// STREAM.INFO, stream publish and NEXT of each server's raw block. A denial is the line at one byte
// offset of one server-process generation's log: collecting a span twice reads it once, while two
// identical lines at two offsets, or the same line again after a restart, are two denials.
func TestDenialLogOffsetsDeduplicateCollectionNotEvents(t *testing.T) {
	t.Parallel()
	const (
		next   = "$JS.API.CONSUMER.MSG.NEXT.ENVOY_NOTIFICATIONS.CAPTURE_MISSING"
		info   = "$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS"
		stream = "capture.stream"
	)
	type wantDenial struct {
		offset  int64
		cid     uint64
		subject string
	}
	// want are the denial lines of each log: grep -b 'Publish Violation' logs/server-<n>.log.
	want := map[string][]wantDenial{
		"nats-0": {{6032, 62, info}, {6319, 80, stream}, {6478, 82, next}},
		"nats-1": {{6062, 73, info}, {6246, 83, stream}, {6405, 85, next}},
		"nats-2": {{5643, 82, info}, {5827, 92, stream}, {5986, 94, next}},
	}
	// serverIDs are the ID lines of each log's start banner.
	serverIDs := map[string]string{
		"nats-0": "NCV4W2574E2SRYQXNNOHHYID7OFYPI4NYZSK7BRG2ABGH5WROEQHHQUL",
		"nats-1": "NBNQMBOVHLS2SDVSDOUMDFK66MXCBMGQ46PG66W7AH2U4QXDHP3V7S6Z",
		"nats-2": "NCUKAD5Z6GBNEES2KBG6NQA4HLU6RPUA7PAWBVQCVH4KV6GLC4ZAHDM2",
	}
	log0 := tapLog(t, 0)

	t.Run("the real logs", func(t *testing.T) {
		t.Parallel()
		got := collectDenials(t, tapServers, tapLogParts(t))
		if len(got.Generations) != 3 {
			t.Fatalf("generations %+v, want one for each server", got.Generations)
		}
		for i, g := range got.Generations {
			if g != (ServerGeneration{Server: tapServers[i], Generation: 0, Offset: 0, PID: 29, Name: tapServers[i], ID: serverIDs[tapServers[i]]}) {
				t.Errorf("generation %+v, want %s's first, opening its log with its banner's name and id", g, tapServers[i])
			}
		}
		logs := map[string][]byte{"nats-0": log0, "nats-1": tapLog(t, 1), "nats-2": tapLog(t, 2)}
		var keys []DenialKey
		for _, server := range tapServers {
			for _, w := range want[server] {
				keys = append(keys, DenialKey{Server: server, Generation: 0, Offset: w.offset})
			}
		}
		if !slices.Equal(denialKeys(got.Denials), keys) {
			t.Fatalf("denial keys %v, want %v", denialKeys(got.Denials), keys)
		}
		for i, d := range got.Denials {
			w := want[d.Server][i%3]
			line, _, _ := bytes.Cut(logs[d.Server][d.Offset:], []byte("\n"))
			if d.Line != string(line) {
				t.Errorf("%v: line %q, the log holds %q at its offset", d.DenialKey, d.Line, line)
			}
			if d.ConnID != w.cid || d.Subject != w.subject || d.Kind != DenialPublish || d.Part != 0 || d.ServerID != serverIDs[d.Server] {
				t.Errorf("%v: cid %d, %s %q, part %d, server id %s; want cid %d, publish %q, part 0, server id %s", d.DenialKey, d.ConnID, d.Kind, d.Subject, d.Part, d.ServerID, w.cid, w.subject, serverIDs[d.Server])
			}
			if d.Account != "ENVOY" || d.UserKind != "user" || d.User != "capture-denied" || d.Client != "capture-denied" || d.Name != "capture-denied" || !strings.HasPrefix(d.Address, "127.0.0.1:") {
				t.Errorf("%v: connection %s %q %q, account %q, %s %q; want the raw request's capture-denied in ENVOY", d.DenialKey, d.Address, d.Client, d.Name, d.Account, d.UserKind, d.User)
			}
		}
		if at := time.Date(2026, 12, 9, 23, 45, 42, 971419000, time.UTC); !got.Denials[0].At.Equal(at) {
			t.Errorf("the first denial's time %v, its line says %v", got.Denials[0].At, at)
		}
		// cid 82 is nats-0's denied NEXT and nats-2's denied STREAM.INFO: two connections of two
		// servers, two denials.
		if a, b := got.Denials[2], got.Denials[6]; a.ConnID != 82 || b.ConnID != 82 || a.DenialKey == b.DenialKey {
			t.Errorf("cid 82 gave %v and %v, want two denials", a.DenialKey, b.DenialKey)
		}
	})

	t.Run("a second collection of the same span counts once", func(t *testing.T) {
		t.Parallel()
		once := collectDenials(t, tapServers[:1], logParts("nats-0", "taps/logs/server-0.log", log0))
		// Part 1 ends inside the second denial line and is collected twice; part 2 reads
		// again from byte 6000, before the first denial line, and part 3 is the rest.
		parts := []ServerLogPart{
			logPart("nats-0", "server-0.log", 0, 0, log0[:3000], false),
			logPart("nats-0", "server-0.log", 1, 3000, log0[3000:6400], false),
			logPart("nats-0", "server-0.log", 1, 3000, log0[3000:6400], false),
			logPart("nats-0", "server-0.log", 2, 6000, log0[6000:8000], false),
			logPart("nats-0", "server-0.log", 3, 8000, log0[8000:], true),
		}
		twice := collectDenials(t, tapServers[:1], parts)
		if !slices.Equal(denialKeys(twice.Denials), denialKeys(once.Denials)) || len(twice.Denials) != 3 {
			t.Fatalf("collected again: %v, collected once: %v", denialKeys(twice.Denials), denialKeys(once.Denials))
		}
		for i, d := range twice.Denials {
			if d.Line != once.Denials[i].Line {
				t.Errorf("%v: line %q, collected once %q", d.DenialKey, d.Line, once.Denials[i].Line)
			}
		}
		// Each denial names the first part holding its line's first byte.
		if parts := []int{twice.Denials[0].Part, twice.Denials[1].Part, twice.Denials[2].Part}; !slices.Equal(parts, []int{1, 1, 2}) {
			t.Errorf("the denials' parts %v, want [1 1 2]", parts)
		}
	})

	t.Run("two identical lines at different offsets count twice", func(t *testing.T) {
		t.Parallel()
		// The first denial line again, right after itself: the same connection refused twice
		// in one microsecond would write these bytes. Another server line lies between the
		// first denial and the second, so the copy is cut at the first line's own end.
		end := 6032 + bytes.IndexByte(log0[6032:], '\n') + 1
		first := log0[6032:end]
		data := slices.Concat(log0[:end], first, log0[end:])
		got := collectDenials(t, tapServers[:1], logParts("nats-0", "server-0.log", data, 4000, 7000))
		n := int64(len(first))
		keys := []DenialKey{{"nats-0", 0, 6032}, {"nats-0", 0, int64(end)}, {"nats-0", 0, 6319 + n}, {"nats-0", 0, 6478 + n}}
		if !slices.Equal(denialKeys(got.Denials), keys) {
			t.Fatalf("denial keys %v, want %v", denialKeys(got.Denials), keys)
		}
		if a, b := got.Denials[0], got.Denials[1]; a.Line != b.Line || a.ConnID != b.ConnID || a.Line+"\n" != string(first) {
			t.Errorf("the two denials at %d and %d read %q and %q, want the same line twice", a.Offset, b.Offset, a.Line, b.Line)
		}
	})

	t.Run("a restart's new generation keeps its own offsets", func(t *testing.T) {
		t.Parallel()
		// nats-server -l opens its log for appending, so a restarted nats-0 writes its start
		// banner and lines after its first process's. The second process's lines here are
		// the first's bytes again: a new process numbers its connections from 1 again, so
		// cid 62, 80 and 82 come back on other connections.
		size := int64(len(log0))
		data := slices.Concat(log0, log0)
		got := collectDenials(t, tapServers[:1], logParts("nats-0", "server-0.log", data, 5000, int(size)+2000, int(size)+6400))
		if len(got.Generations) != 2 || got.Generations[0].Offset != 0 || got.Generations[1].Offset != size || got.Generations[1].Generation != 1 {
			t.Fatalf("generations %+v, want the first at byte 0 and the restart at byte %d", got.Generations, size)
		}
		keys := []DenialKey{{"nats-0", 0, 6032}, {"nats-0", 0, 6319}, {"nats-0", 0, 6478}, {"nats-0", 1, size + 6032}, {"nats-0", 1, size + 6319}, {"nats-0", 1, size + 6478}}
		if !slices.Equal(denialKeys(got.Denials), keys) {
			t.Fatalf("denial keys %v, want %v", denialKeys(got.Denials), keys)
		}
		for i := range 3 {
			if a, b := got.Denials[i], got.Denials[i+3]; a.Line != b.Line || a.ConnID != b.ConnID {
				t.Errorf("the restart's denial %v reads %q, the first process's %v %q; want the same line, cid and all", b.DenialKey, b.Line, a.DenialKey, a.Line)
			}
		}
		if parts := []int{got.Denials[3].Part, got.Denials[4].Part, got.Denials[5].Part}; !slices.Equal(parts, []int{2, 2, 3}) {
			t.Errorf("the restart's denials are in parts %v, want [2 2 3]", parts)
		}
	})
}

// TestDenialComparisonRejectsMissingProgramOrLogPart collects the spike's three server logs, each
// in three parts that end at bytes 4000 and 6400, inside its denial lines, and attributes their
// nine denials of user capture-denied. A denial no program generation's user holds, a missing
// part, an offset gap, a changed part and a log that no part reaches the end of each leave the
// comparison incomplete with an error naming why, and nothing counted.
func TestDenialComparisonRejectsMissingProgramOrLogPart(t *testing.T) {
	t.Parallel()
	// programs gives each generation of one program a user of its own: the raw requests of
	// capture-accepted are its generation 0, and those of capture-denied its generation 1.
	programs := map[string]ProgramGeneration{
		"capture-accepted": {Program: "raw-request", Generation: 0},
		"capture-denied":   {Program: "raw-request", Generation: 1},
	}
	withoutDenied := map[string]ProgramGeneration{"capture-accepted": programs["capture-accepted"]}
	// nats1 changes nats-1's parts.
	nats1 := func(change func([]ServerLogPart) []ServerLogPart) func([]ServerLogPart) []ServerLogPart {
		return func(parts []ServerLogPart) []ServerLogPart {
			var out, server []ServerLogPart
			for _, p := range parts {
				if p.Server == "nats-1" {
					server = append(server, p)
				} else {
					out = append(out, p)
				}
			}
			return append(out, change(server)...)
		}
	}
	rows := []struct {
		name     string
		change   func([]ServerLogPart) []ServerLogPart
		programs map[string]ProgramGeneration
		reason   string
	}{
		{"a denial whose user has no program mapping", nil, withoutDenied,
			`is NATS user "capture-denied"'s, which no program generation holds`},
		{"a missing middle part", nats1(func(p []ServerLogPart) []ServerLogPart { return []ServerLogPart{p[0], p[2]} }), programs,
			"server nats-1: part 1 is missing"},
		{"an offset gap", nats1(func(p []ServerLogPart) []ServerLogPart {
			short := logPart("nats-1", p[1].Object, 1, p[1].Offset, p[1].Data[:len(p[1].Data)-10], false)
			return []ServerLogPart{p[0], short, p[2]}
		}), programs, "server nats-1: an offset gap: part 2 begins at byte 6400, and the parts before it end at byte 6390"},
		{"a changed hash", nats1(func(p []ServerLogPart) []ServerLogPart {
			p[1].Data = bytes.Clone(p[1].Data)
			p[1].Data[100] ^= 1
			return p
		}), programs, "server nats-1: part 1 has SHA-256 "},
		{"a missing last part", nats1(func(p []ServerLogPart) []ServerLogPart { return p[:2] }), programs,
			"server nats-1: no part reached the log's end; the last, part 1, ends at byte 6400"},
		{"a server whose log has no part", nats1(func([]ServerLogPart) []ServerLogPart { return nil }), programs,
			"server nats-1: its log has no part"},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			parts := tapLogParts(t, 4000, 6400)
			if row.change != nil {
				parts = row.change(parts)
			}
			// counted is what the comparison would count: the attributions where the logs were
			// collected whole, else the denials of the failed collection.
			denials, err := CollectServerDenials(tapServers, parts)
			counted := len(denials.Denials)
			if err == nil {
				var attributed []AttributedDenial
				attributed, err = AttributeDenials(denials.Denials, row.programs)
				counted = len(attributed)
			}
			if !errors.Is(err, ErrDenialEvidenceIncomplete) || !strings.Contains(err.Error(), row.reason) {
				t.Fatalf("the comparison's error is %v, want it incomplete: %s", err, row.reason)
			}
			if counted != 0 {
				t.Errorf("an incomplete comparison counted %d denials", counted)
			}
		})
	}

	t.Run("a short-lived generation-user maps", func(t *testing.T) {
		t.Parallel()
		denials := collectDenials(t, tapServers, tapLogParts(t, 4000, 6400))
		attributed, err := AttributeDenials(denials.Denials, programs)
		if err != nil {
			t.Fatal(err)
		}
		if len(attributed) != 9 {
			t.Fatalf("%d denials attributed, want the nine of the three logs", len(attributed))
		}
		// Each denied connection's closed record in its server's final /connz
		// (connz-all-final.json, state all) says it lived about two seconds, under any
		// ten-second /connz poll: its user alone maps it.
		type closed struct {
			CID            uint64    `json:"cid"`
			AuthorizedUser string    `json:"authorized_user"`
			Start          time.Time `json:"start"`
			Stop           time.Time `json:"stop"`
		}
		lived := map[string]map[uint64]closed{}
		for n := range tapServers {
			var connz struct {
				ServerID    string   `json:"server_id"`
				Connections []closed `json:"connections"`
			}
			if err := json.Unmarshal(tapCapture(t, fmt.Sprintf("server-%d", n), "connz-all-final.json"), &connz); err != nil {
				t.Fatal(err)
			}
			lived[connz.ServerID] = map[uint64]closed{}
			for _, c := range connz.Connections {
				lived[connz.ServerID][c.CID] = c
			}
		}
		for _, a := range attributed {
			if a.Program != programs["capture-denied"] {
				t.Errorf("%v of user %s went to %+v, want capture-denied's generation %+v", a.DenialKey, a.User, a.Program, programs["capture-denied"])
			}
			c, ok := lived[a.ServerID][a.ConnID]
			if !ok || c.AuthorizedUser != a.User || c.Stop.Sub(c.Start) >= 10*time.Second || a.At.Before(c.Start) || a.At.After(c.Stop) {
				t.Errorf("%v (cid %d at %v): its /connz record %+v is not a connection of user %s that lived under ten seconds around its denial", a.DenialKey, a.ConnID, a.At, c, a.User)
			}
		}
	})
}

// TestServerDenialsAndJSONErrorsAreObservedSeparately reads each server's raw request captures
// (testdata/captured/taps/server-<n>/*.wire) against the three server logs. A denied API request
// (api-permission-denied.wire) and a denied stream publish (publish-permission-denied.wire) have
// a protocol -ERR refusal and no reply, and each is a server denial with its own log line; the
// STREAM.INFO of a missing stream (api-json-error.wire) and the publish to a full stream
// (publish-json-error.wire) are JSON error replies with their err_code and no log line. Neither is
// counted as the other. The accepted and the denied NEXT (next-accepted.wire, next-denied.wire)
// stay identifiable, the denied one with its log line, and neither is an API observation. Every
// observation keeps its file and its frames' offsets.
func TestServerDenialsAndJSONErrorsAreObservedSeparately(t *testing.T) {
	t.Parallel()
	const next = "$JS.API.CONSUMER.MSG.NEXT.ENVOY_NOTIFICATIONS.CAPTURE_MISSING"
	// rows are the captures with the user and subject of each one's raw-request.py command in
	// taps/server-<n>/commands.sh, and what each must show: a refusal, or a JSON error's code and
	// err_code, or neither.
	rows := []struct {
		file, user, subject string
		class               RequestClass
		denied              bool
		code, errCode       int
	}{
		{"api-permission-denied.wire", "capture-denied", "$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS", RequestAPI, true, 0, 0},
		{"api-json-error.wire", "capture-accepted", "$JS.API.STREAM.INFO.CAPTURE_MISSING", RequestAPI, false, 404, 10059},
		{"publish-permission-denied.wire", "capture-denied", "capture.stream", RequestStreamPublish, true, 0, 0},
		{"publish-json-error.wire", "capture-accepted", "capture.stream", RequestStreamPublish, false, 503, 10077},
		{"next-accepted.wire", "capture-accepted", next, RequestNext, false, 0, 0},
		{"next-denied.wire", "capture-denied", next, RequestNext, true, 0, 0},
	}
	denials := collectDenials(t, tapServers, tapLogParts(t))
	joined := map[DenialKey]string{}
	var apiDenials, apiJSONErrors int
	for n, server := range tapServers {
		for _, row := range rows {
			source := filepath.Join("testdata", "captured", "taps", fmt.Sprintf("server-%d", n), row.file)
			capture := tapCapture(t, fmt.Sprintf("server-%d", n), row.file)
			inbox := "_INBOX.capture." + strings.ReplaceAll(row.user, "-", "_")
			obs, err := ObserveRawRequest(source, row.subject, inbox, capture)
			if err != nil {
				t.Fatal(err)
			}
			if obs.Source != source || obs.Class != row.class {
				t.Errorf("%s: source %s, class %s; want class %s", source, obs.Source, obs.Class, row.class)
			}
			denial, err := denials.DenialOf(obs)
			if err != nil {
				t.Fatal(err)
			}
			if row.denied {
				if obs.Refusal == nil || obs.Reply != nil || obs.JSONError != nil {
					t.Fatalf("%s: refusal %v, reply %v, JSON error %v; want a refusal alone", source, obs.Refusal, obs.Reply, obs.JSONError)
				}
				if wire := capture[obs.Refusal.Offset : obs.Refusal.Offset+obs.Refusal.Length]; string(wire) != "-ERR 'Permissions Violation for Publish to "+strconv.Quote(row.subject)+"'\r\n" {
					t.Errorf("%s: the refusal's bytes at wire offset %d are %q", source, obs.Refusal.Offset, wire)
				}
				if denial == nil || denial.Server != server || denial.Kind != DenialPublish || denial.Subject != row.subject || denial.User != row.user || denial.ConnID != obs.ConnID || denial.ServerID != obs.ServerID {
					t.Fatalf("%s: denial %+v, want %s's line of user %s denying %q on cid %d", source, denial, server, row.user, row.subject, obs.ConnID)
				}
				if earlier, ok := joined[denial.DenialKey]; ok {
					t.Errorf("%s and %s both join the denial %v", earlier, source, denial.DenialKey)
				}
				joined[denial.DenialKey] = source
			} else {
				if obs.Refusal != nil || denial != nil {
					t.Errorf("%s: refusal %v and denial %+v, want neither", source, obs.Refusal, denial)
				}
				switch {
				case row.errCode != 0:
					if obs.JSONError == nil || obs.JSONError.Code != row.code || obs.JSONError.ErrCode != row.errCode {
						t.Errorf("%s: JSON error %+v, want code %d and err_code %d", source, obs.JSONError, row.code, row.errCode)
					}
					if obs.Reply == nil || obs.Reply.Op != WireMsg || !bytes.HasPrefix(capture[obs.Reply.Offset:], []byte("MSG "+inbox+" ")) {
						t.Errorf("%s: the reply %+v is not the MSG on %s at its offset", source, obs.Reply, inbox)
					}
				case obs.Reply != nil || obs.JSONError != nil:
					// The accepted NEXT of a missing consumer drew no answer in the
					// spike: neither a missing-consumer error nor a no-responders status.
					t.Errorf("%s: reply %+v, JSON error %+v; the capture holds no answer", source, obs.Reply, obs.JSONError)
				}
			}
			if obs.Class == RequestAPI {
				if denial != nil {
					apiDenials++
				}
				if obs.JSONError != nil {
					apiJSONErrors++
				}
			}
		}
	}
	if len(joined) != len(denials.Denials) || len(joined) != 9 {
		t.Errorf("%d of the logs' %d denial lines joined a wire refusal, want each of the nine exactly once", len(joined), len(denials.Denials))
	}
	if apiDenials != 3 || apiJSONErrors != 3 {
		t.Errorf("the API observations hold %d server denials and %d JSON errors, want the three denied and the three missing-stream STREAM.INFO", apiDenials, apiJSONErrors)
	}

	// A capture cut inside its refusal is a partial frame at the refusal's offset, never a
	// request the server did not refuse.
	source := filepath.Join("testdata", "captured", "taps", "server-0", "api-permission-denied.wire")
	capture := tapCapture(t, "server-0", "api-permission-denied.wire")
	whole, err := ObserveRawRequest(source, rows[0].subject, "_INBOX.capture.capture_denied", capture)
	if err != nil {
		t.Fatal(err)
	}
	_, err = ObserveRawRequest(source, rows[0].subject, "_INBOX.capture.capture_denied", capture[:whole.Refusal.Offset+10])
	var wireErr *WireError
	if !errors.As(err, &wireErr) || !wireErr.Partial || wireErr.Offset != whole.Refusal.Offset {
		t.Errorf("the capture cut inside its refusal read as %v, want a partial frame at wire offset %d", err, whole.Refusal.Offset)
	}
}
