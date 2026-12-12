//go:build intake_harness && unix

package harness

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/loadtest/envoyload"
)

// ciMeasureSinkBytes is the measurement's own sink: large enough to hold one publication of every
// GitHub delivery of the corpus, so no publication of the measurement is refused. It is the
// measurement's input alone, never a native run's selected limit.
const ciMeasureSinkBytes = 1 << 30

// ciShape is the measured stored size of the CI-lane publications of one delivery kind.
type ciShape struct {
	Event                   string         `json:"event"`
	Action                  string         `json:"action"`
	Deliveries              int            `json:"deliveries_sent"`
	ExpectedPublications    int            `json:"expected_publications"`
	ExpectedNoOutput        int            `json:"expected_no_output"`
	ExpectedNoOutputReasons map[string]int `json:"expected_no_output_reasons,omitempty"`
	Publications            int            `json:"publications"`
	MinStoredBytes          uint64         `json:"min_stored_bytes"`
	MaxStoredBytes          uint64         `json:"max_stored_bytes"`
	TotalStoredBytes        uint64         `json:"total_stored_bytes"`
	MaxSubjectBytes         int            `json:"max_subject_bytes"`
	MaxHeaderBytes          int            `json:"max_header_bytes"`
	MaxPayloadBytes         int            `json:"max_payload_bytes"`
}

// ciMeasureInput records one sent delivery and its independent expected CI-lane outcome.
type ciMeasureInput struct {
	ID             string `json:"id"`
	Source         string `json:"source"`
	Event          string `json:"event"`
	Action         string `json:"action"`
	BodyBytes      int    `json:"body_bytes"`
	Projectable    bool   `json:"projectable"`
	NoOutputReason string `json:"no_output_reason,omitempty"`
}

// ciMeasureNoOutput is one input the independent contract marks as producing no CI publication.
type ciMeasureNoOutput struct {
	ID     string `json:"id"`
	Source string `json:"source"`
	Event  string `json:"event"`
	Action string `json:"action"`
	Reason string `json:"reason"`
}

// ciMeasureSummary is the complete raw-byte and expected-delivery reconciliation of ENVOY_CI_EVENTS.
type ciMeasureSummary struct {
	Accounted               uint64
	StreamBytes             uint64
	StreamMsgs              uint64
	Unmapped                int
	ExpectedCount           int
	NoOutputCount           int
	NoOutputReasons         map[string]int
	NoOutputInputs          []ciMeasureNoOutput
	MissingExpected         []string
	DuplicateExpected       []string
	NonProjectablePublished []string
	Kinds                   map[string]bool
	Shapes                  []*ciShape
}

// Complete reports whether at least one projectable input was expected, every expected delivery ID
// published exactly once, no non-projectable input published, and the stream holds no other message.
func (s ciMeasureSummary) Complete() bool {
	return s.ExpectedCount > 0 &&
		len(s.MissingExpected) == 0 &&
		len(s.DuplicateExpected) == 0 &&
		len(s.NonProjectablePublished) == 0 &&
		s.Unmapped == 0 &&
		int(s.StreamMsgs) == s.ExpectedCount
}

// TestIntakeCIEventsStoredBytes measures the stored bytes NATS accounts for each actual CI-lane
// publication shape, on the NATS version the launcher builds: the verified corpus's every GitHub
// delivery at the mix, its two minute templates and its failing-lane volume bodies go once each
// through the real receiver and processor, and each message ENVOY_CI_EVENTS then holds is read raw,
// its subject, headers (the message id among them) and payload, and sized by the file store's
// accounting of that version. The sum must equal the stream's own stored bytes, which proves the
// accounting on this server. The result is the per-kind input of each native run's derived
// CI-sink limit; this test selects no run's limit.
func TestIntakeCIEventsStoredBytes(t *testing.T) {
	// Not parallel: it starts a complete multi-process stack.
	run := os.Getenv("RUN")
	if run == "" {
		t.Fatal("RUN names the directory the measurement writes to")
	}
	verdict := NewVerdict("ci-sink-measurement")
	t.Cleanup(func() { verdict.Write(t, filepath.Join(run, "verdict-ci-sink-measurement.json")) })
	corpus := tenfoldLoadCorpus(t, t.TempDir())
	raw, err := os.ReadFile(filepath.Join(corpus.ViewDir, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	var view envoyload.CorpusManifest
	if err := json.Unmarshal(raw, &view); err != nil {
		t.Fatal(err)
	}
	stack := Start(t, Options{Dir: filepath.Join(run, "measure-stack"), CIEventsMaxBytes: ciMeasureSinkBytes})
	stack.RecordBinaries(t, verdict)
	version, err := exec.Command(stack.Binaries["nats-server"], "--version").CombinedOutput()
	if err != nil {
		t.Fatalf("read the NATS server's version: %v", err)
	}

	sends := map[string]ciMeasureInput{}
	refused := 0
	n := 0
	send := func(source, event, action string, body []byte) {
		n++
		id := fmt.Sprintf("%08x-0000-4000-8000-%012x", 0xc1a5, n)
		sends[id] = ciMeasurePlanInput(id, source, event, action, body)
		if status := stack.SendGitHub(t, id, event, body); status/100 != 2 {
			refused++
		}
	}
	for _, d := range view.Deliveries {
		body, err := os.ReadFile(filepath.Join(corpus.ViewDir, filepath.FromSlash(d.BodyFile)))
		if err != nil {
			t.Fatal(err)
		}
		event := d.Event
		if event == "" {
			event = d.Headers["X-GitHub-Event"]
		}
		send(d.BodyFile, event, d.Action, body)
	}
	for _, body := range append(append([]tenfoldBody(nil), corpus.Templates...), corpus.Volume...) {
		send(body.Line.Body, body.Line.Event, body.Line.Action, body.Bytes)
	}
	verdict.Assert(t, "every-measurement-delivery-answered-2xx", refused == 0, map[string]any{"sent": len(sends), "not_2xx": refused})

	// The processor has finished once its delivery durables hold nothing and the CI stream stops
	// growing.
	_, js := stack.Provisioning(t)
	var last uint64
	stableSince := time.Now()
	drainDeadline := time.Now().Add(waitBound(t, 30*time.Minute))
	drainCtx, cancelDrain := context.WithDeadline(context.Background(), drainDeadline)
	defer cancelDrain()
	drained := testwait.Holds(time.Until(drainDeadline), time.Second, func() bool {
		if drainCtx.Err() != nil {
			return false
		}
		for _, durable := range []string{bus.IntakeGitHubDurable, bus.IntakeCIPendingDurable} {
			stream := bus.IntakeDeliveriesStream
			if durable == bus.IntakeCIPendingDurable {
				stream = bus.IntakeCIPendingStream
			}
			asking, cancel := context.WithTimeout(drainCtx, 3*time.Second)
			info, err := js.ConsumerInfo(stream, durable, nats.Context(asking))
			cancel()
			if err != nil || info.NumPending != 0 || info.NumAckPending != 0 {
				stableSince = time.Now()
				return false
			}
		}
		if drainCtx.Err() != nil {
			return false
		}
		asking, cancel := context.WithTimeout(drainCtx, 3*time.Second)
		info, err := js.StreamInfo(bus.CIEventsStream, nats.Context(asking))
		cancel()
		if err != nil {
			return false
		}
		if info.State.LastSeq != last {
			last, stableSince = info.State.LastSeq, time.Now()
			return false
		}
		return time.Since(stableSince) >= 10*time.Second
	})
	verdict.Assert(t, "processor-drained", drained, map[string]any{"ci_events_last_seq": last})

	nc, _ := stack.Provisioning(t)
	info, err := js.StreamInfo(bus.CIEventsStream)
	if err != nil {
		t.Fatal(err)
	}
	summary := ciMeasureCollect(t, nc, info, sends)
	verdict.Assert(t, "file-store-accounting-equals-stored-bytes", summary.Accounted == summary.StreamBytes, map[string]any{
		"accounted_bytes": summary.Accounted, "stream_stored_bytes": summary.StreamBytes, "messages": summary.StreamMsgs})
	verdict.Assert(t, "every-publication-mapped-to-its-delivery", summary.Unmapped == 0, map[string]any{"unmapped": summary.Unmapped})
	verdict.Assert(t, "every-expected-ci-delivery-published-once", summary.Complete(), map[string]any{
		"expected_publications":     summary.ExpectedCount,
		"stream_messages":           summary.StreamMsgs,
		"expected_no_output":        summary.NoOutputCount,
		"no_output_reasons":         summary.NoOutputReasons,
		"missing_expected_count":    len(summary.MissingExpected),
		"missing_expected":          tenfoldFirst(summary.MissingExpected, 100),
		"duplicate_expected":        tenfoldFirst(summary.DuplicateExpected, 100),
		"non_projectable_published": tenfoldFirst(summary.NonProjectablePublished, 100),
	})
	writeJSON(t, filepath.Join(run, "ci-events-measurement.json"), map[string]any{
		"nats_server_version":               strings.TrimSpace(string(version)),
		"corpus_manifest_sha256":            corpus.ManifestSHA256,
		"corpus_name":                       corpus.Name,
		"formula":                           "stored = 22 + subject + message (+ 4 + headers where headers are present) + 8: nats-server file store per-message accounting",
		"deliveries_sent":                   len(sends),
		"expected_publications":             summary.ExpectedCount,
		"expected_no_output":                summary.NoOutputCount,
		"expected_no_output_reasons":        summary.NoOutputReasons,
		"expected_no_output_inputs":         summary.NoOutputInputs,
		"ci_kinds":                          summary.Kinds,
		"stream_stored_bytes":               summary.StreamBytes,
		"stream_messages":                   summary.StreamMsgs,
		"sink_max_bytes":                    ciMeasureSinkBytes,
		"publications_per_delivery_at_most": 1,
		"publication_message_id":            "github.<X-GitHub-Delivery>",
		"shapes":                            summary.Shapes,
	})
}

// The independent expectation reads a body as the CI lane's contract reads it: each member the
// contract names matches in any case, spelled with a character that folds to one of its letters,
// or with escapes, in the body, its repository, the event's object and its app; of several
// matching members the last in its object counts, as a whole value with nothing of an earlier
// one, whichever order the two come in; and the body stays strict JSON with int64 ids.
func TestCIMeasureExpectationFoldsNamesAndTakesTheLastMember(t *testing.T) {
	const repo = `"repository":{"id":1,"full_name":"owner/repo"}`
	nested := func(levels int) string {
		return `{"x":` + strings.Repeat("[", levels) + strings.Repeat("]", levels) + `,` + repo + `,"check_run":{"id":2}}`
	}
	for _, row := range []struct {
		name, event, body string
		projectable       bool
		reason            string
	}{
		{"mixed-case names at every level", "check_run", `{"ACTION":"completed","Repository":{"Id":1,"FULL_NAME":"owner/repo"},"Check_Run":{"iD":2,"Status":"completed","APP":{"Id":3}}}`, true, ""},
		{"a mixed-case member of the event's object is checked", "check_run", `{` + repo + `,"check_run":{"id":2,"STATUS":5}}`, false, "invalid_check_run_status"},
		{"a mixed-case member of the app is checked", "check_run", `{` + repo + `,"check_run":{"id":2,"App":{"ID":"3"}}}`, false, "invalid_check_run_app_id"},
		{"names spelled with characters that fold to their letters", "check_run", `{"repoſitory":{"id":1,"full_name":"owner/repo"},"chec\u212a_run":{"id":2}}`, true, ""},
		{"a member named with a folding character is checked", "check_run", `{` + repo + `,"check_run":{"id":2,"ſtatus":5}}`, false, "invalid_check_run_status"},
		{"escaped names", "workflow_job", `{"\u0061ction":"completed","\u0072epository":{"\u0069d":1,"full\u005fname":"owner/repo"},"workflow\u005Fjob":{"id":2,"l\u0061bels":["linux",null]}}`, true, ""},
		{"a member with an escaped name is checked", "workflow_job", `{` + repo + `,"workflow_job":{"id":2,"l\u0061bels":[7]}}`, false, "invalid_workflow_job_label_element"},

		{"a repeated repository, the object first", "check_run", `{"repository":{"id":1,"full_name":"owner/repo"},"REPOSITORY":null,"check_run":{"id":2}}`, false, "missing_repository_object"},
		{"a repeated repository, the object last", "check_run", `{"REPOSITORY":null,"repository":{"id":1,"full_name":"owner/repo"},"check_run":{"id":2}}`, true, ""},
		{"a repeated action, the string first", "check_run", `{"action":"completed","Action":7,` + repo + `,"check_run":{"id":2}}`, false, "non_string_action"},
		{"a repeated action, the string last", "check_run", `{"Action":7,"action":"completed",` + repo + `,"check_run":{"id":2}}`, true, ""},
		{"a repeated event object, the object first", "check_run", `{` + repo + `,"check_run":{"id":2},"CHECK_RUN":"queued"}`, false, "missing_check_run_object"},
		{"a repeated event object, the object last", "check_run", `{` + repo + `,"CHECK_RUN":"queued","check_run":{"id":2}}`, true, ""},
		{"a repeated repository id, the number first", "check_run", `{"repository":{"id":1,"full_name":"owner/repo","ID":"1"},"check_run":{"id":2}}`, false, "invalid_repository_id"},
		{"a repeated repository id, the number last", "check_run", `{"repository":{"ID":"1","full_name":"owner/repo","id":1},"check_run":{"id":2}}`, true, ""},
		{"a repeated full name, the owner and name first", "check_run", `{"repository":{"id":1,"full_name":"owner/repo","Full_Name":"repo"},"check_run":{"id":2}}`, false, "invalid_repository_full_name"},
		{"a repeated full name, the owner and name last", "check_run", `{"repository":{"id":1,"Full_Name":"repo","full_name":"owner/repo"},"check_run":{"id":2}}`, true, ""},
		{"a repeated event id, the positive one first", "check_run", `{` + repo + `,"check_run":{"id":2,"Id":0}}`, false, "invalid_check_run_id"},
		{"a repeated event id, the positive one last", "check_run", `{` + repo + `,"check_run":{"Id":0,"id":2}}`, true, ""},
		{"a repeated status, the string first", "check_run", `{` + repo + `,"check_run":{"id":2,"status":"completed","Status":5}}`, false, "invalid_check_run_status"},
		{"a repeated status, the string last", "check_run", `{` + repo + `,"check_run":{"id":2,"Status":5,"status":"completed"}}`, true, ""},
		{"a repeated app, the object first", "check_run", `{` + repo + `,"check_run":{"id":2,"app":{"id":3},"APP":7}}`, false, "invalid_check_run_app"},
		{"a repeated app, the object last", "check_run", `{` + repo + `,"check_run":{"id":2,"APP":7,"app":{"id":3}}}`, true, ""},
		{"a repeated app id, the integer first", "check_run", `{` + repo + `,"check_run":{"id":2,"app":{"id":3,"Id":1.5}}}`, false, "invalid_check_run_app_id"},
		{"a repeated app id, the integer last", "check_run", `{` + repo + `,"check_run":{"id":2,"app":{"Id":1.5,"id":3}}}`, true, ""},
		{"a repeated escaped run attempt, the integer first", "workflow_run", `{` + repo + `,"workflow_run":{"id":2,"run_attempt":1,"run\u005Fattempt":"1"}}`, false, "invalid_workflow_run_run_attempt"},
		{"a repeated escaped run attempt, the integer last", "workflow_run", `{` + repo + `,"workflow_run":{"id":2,"run\u005Fattempt":"1","run_attempt":1}}`, true, ""},
		{"repeated labels, the strings first", "workflow_job", `{` + repo + `,"workflow_job":{"id":2,"labels":["linux"],"Labels":[1]}}`, false, "invalid_workflow_job_label_element"},
		{"repeated labels, the strings last", "workflow_job", `{` + repo + `,"workflow_job":{"id":2,"Labels":[1],"labels":["linux"]}}`, true, ""},
		{"two repository objects, the complete one first", "check_run", `{"repository":{"id":1,"full_name":"owner/repo"},"Repository":{"full_name":"owner/repo"},"check_run":{"id":2}}`, false, "invalid_repository_id"},
		{"two repository objects, the complete one last", "check_run", `{"Repository":{"full_name":"owner/repo"},"repository":{"id":1,"full_name":"owner/repo"},"check_run":{"id":2}}`, true, ""},
		{"two event objects, the one with a bad app first", "check_run", `{` + repo + `,"check_run":{"id":2,"app":{"id":"3"}},"Check_Run":{"id":2}}`, true, ""},
		{"two event objects, the one with a bad app last", "check_run", `{` + repo + `,"Check_Run":{"id":2},"check_run":{"id":2,"app":{"id":"3"}}}`, false, "invalid_check_run_app_id"},

		{"an id above 2^53 stays an int64", "check_run", `{` + repo + `,"check_run":{"id":9007199254740993}}`, true, ""},
		{"an id past int64", "check_run", `{` + repo + `,"check_run":{"id":9223372036854775808}}`, false, "invalid_check_run_id"},
		{"a fractional id", "check_run", `{` + repo + `,"check_run":{"id":2.0}}`, false, "invalid_check_run_id"},
		{"data after the object", "check_run", `{` + repo + `,"check_run":{"id":2}} {}`, false, "invalid_json_body"},
		{"a trailing comma", "check_run", `{` + repo + `,"check_run":{"id":2},}`, false, "invalid_json_body"},
		{"a missing comma", "check_run", `{` + repo + ` "check_run":{"id":2}}`, false, "invalid_json_body"},
		{"an unclosed object", "check_run", `{` + repo + `,"check_run":{"id":2}`, false, "invalid_json_body"},
		{"a null body", "check_run", `null`, false, "null_json_body"},
		{"an array body", "check_run", `[]`, false, "invalid_json_body"},
		{"nesting 10000 levels deep, the JSON decoder's bound", "check_run", nested(9999), true, ""},
		{"nesting 10001 levels deep, past the JSON decoder's bound", "check_run", nested(10000), false, "invalid_json_body"},
	} {
		t.Run(row.name, func(t *testing.T) {
			projectable, reason := ciMeasureExpectation(row.event, []byte(row.body))
			if projectable != row.projectable || reason != row.reason {
				t.Fatalf("%s %.200s = (%t, %q), want (%t, %q)", row.event, row.body, projectable, reason, row.projectable, row.reason)
			}
		})
	}
}

// ciMeasurePlanInput classifies one sent delivery independently of production projection code.
func ciMeasurePlanInput(id, source, event, action string, body []byte) ciMeasureInput {
	projectable, reason := ciMeasureExpectation(event, body)
	return ciMeasureInput{
		ID:             id,
		Source:         source,
		Event:          event,
		Action:         action,
		BodyBytes:      len(body),
		Projectable:    projectable,
		NoOutputReason: reason,
	}
}

// ciMeasureCollect reads every raw message stored in ENVOY_CI_EVENTS and reconciles raw byte
// accounting, per-shape sizes, and exact expected-delivery completeness against sends.
func ciMeasureCollect(t testing.TB, nc *nats.Conn, info *nats.StreamInfo, sends map[string]ciMeasureInput) ciMeasureSummary {
	t.Helper()
	summary := ciMeasureSummary{
		StreamBytes:     info.State.Bytes,
		StreamMsgs:      info.State.Msgs,
		NoOutputReasons: map[string]int{},
		Kinds:           map[string]bool{},
	}
	shapes := map[string]*ciShape{}
	seenCounts := map[string]int{}
	for seq := info.State.FirstSeq; info.State.Msgs > 0 && seq <= info.State.LastSeq; seq++ {
		subject, headers, data := ciRawMessage(t, nc, seq)
		stored := ciFileStoreSize(len(subject), len(headers), len(data))
		summary.Accounted += stored
		header, err := nats.DecodeHeadersMsg(headers)
		if err != nil {
			t.Fatalf("decode the headers of CI message %d: %v", seq, err)
		}
		msgID := header.Get(nats.MsgIdHdr)
		deliveryID, hasPrefix := strings.CutPrefix(msgID, "github.")
		origin, ok := sends[deliveryID]
		if !hasPrefix || !ok {
			summary.Unmapped++
			continue
		}
		seenCounts[deliveryID]++
		if !origin.Projectable {
			summary.NonProjectablePublished = append(summary.NonProjectablePublished, fmt.Sprintf("%s (%s/%s: %s)", deliveryID, origin.Event, origin.Action, origin.NoOutputReason))
		}
		key := origin.Event + "/" + origin.Action
		shape := shapes[key]
		if shape == nil {
			shape = &ciShape{Event: origin.Event, Action: origin.Action, MinStoredBytes: stored}
			shapes[key] = shape
		}
		shape.Publications++
		shape.TotalStoredBytes += stored
		shape.MinStoredBytes = min(shape.MinStoredBytes, stored)
		shape.MaxStoredBytes = max(shape.MaxStoredBytes, stored)
		shape.MaxSubjectBytes = max(shape.MaxSubjectBytes, len(subject))
		shape.MaxHeaderBytes = max(shape.MaxHeaderBytes, len(headers))
		shape.MaxPayloadBytes = max(shape.MaxPayloadBytes, len(data))
	}
	for _, origin := range sends {
		key := origin.Event + "/" + origin.Action
		shape := shapes[key]
		if shape == nil {
			shape = &ciShape{Event: origin.Event, Action: origin.Action}
			shapes[key] = shape
		}
		shape.Deliveries++
		if origin.Projectable {
			summary.ExpectedCount++
			shape.ExpectedPublications++
			switch count := seenCounts[origin.ID]; {
			case count == 0:
				summary.MissingExpected = append(summary.MissingExpected, origin.ID)
			case count > 1:
				summary.DuplicateExpected = append(summary.DuplicateExpected, fmt.Sprintf("%s (seen %d)", origin.ID, count))
			}
		} else {
			summary.NoOutputCount++
			summary.NoOutputReasons[origin.NoOutputReason]++
			summary.NoOutputInputs = append(summary.NoOutputInputs, ciMeasureNoOutput{
				ID:     origin.ID,
				Source: origin.Source,
				Event:  origin.Event,
				Action: origin.Action,
				Reason: origin.NoOutputReason,
			})
			shape.ExpectedNoOutput++
			if shape.ExpectedNoOutputReasons == nil {
				shape.ExpectedNoOutputReasons = map[string]int{}
			}
			shape.ExpectedNoOutputReasons[origin.NoOutputReason]++
		}
		summary.Kinds[origin.Event] = ciMeasureIsCIEvent(origin.Event)
	}
	sort.Strings(summary.MissingExpected)
	sort.Strings(summary.DuplicateExpected)
	sort.Strings(summary.NonProjectablePublished)
	sort.Slice(summary.NoOutputInputs, func(i, j int) bool {
		return summary.NoOutputInputs[i].ID < summary.NoOutputInputs[j].ID
	})
	rows := make([]*ciShape, 0, len(shapes))
	for _, shape := range shapes {
		rows = append(rows, shape)
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].Event != rows[j].Event {
			return rows[i].Event < rows[j].Event
		}
		return rows[i].Action < rows[j].Action
	})
	summary.Shapes = rows
	return summary
}

func ciMeasureIsCIEvent(event string) bool {
	switch event {
	case "workflow_job", "workflow_run", "check_run":
		return true
	default:
		return false
	}
}

// ciMeasureExpectation independently decides whether a sent App-hook GitHub delivery
// must produce a CI-lane publication under the compact CI observation contract, without
// invoking production projection code. It reads each member the contract names as the
// contract does (ciMeasureObject.get): by a name that matches under Unicode case folding,
// the last of several such members counting.
func ciMeasureExpectation(event string, body []byte) (bool, string) {
	if !ciMeasureIsCIEvent(event) {
		return false, "event_not_ci_kind:" + event
	}
	root, err := ciMeasureDecode(body)
	if err != nil {
		return false, "invalid_json_body"
	}
	if root == nil {
		return false, "null_json_body"
	}
	doc, ok := root.(ciMeasureObject)
	if !ok {
		return false, "invalid_json_body"
	}
	if action := doc.get("action"); action != nil {
		if _, ok := action.(string); !ok {
			return false, "non_string_action"
		}
	}
	repoObj, ok := doc.get("repository").(ciMeasureObject)
	if !ok {
		return false, "missing_repository_object"
	}
	if _, ok := ciMeasurePositiveInt64(repoObj.get("id")); !ok {
		return false, "invalid_repository_id"
	}
	fullName, ok := repoObj.get("full_name").(string)
	if !ok {
		return false, "invalid_repository_full_name"
	}
	owner, repo, hasSlash := strings.Cut(fullName, "/")
	if !hasSlash || owner == "" || repo == "" || strings.Contains(repo, "/") {
		return false, "invalid_repository_full_name"
	}
	subject := bus.CISubjects + "." + contracts.SanitizeSubjectSegment(owner) + "." + contracts.SanitizeSubjectSegment(repo) + "." + event
	if strings.ContainsAny(subject, " \t\r\n*>\x00") || strings.Contains(subject, "..") {
		return false, "invalid_ci_subject"
	}
	kindObj, ok := doc.get(event).(ciMeasureObject)
	if !ok {
		return false, "missing_" + event + "_object"
	}
	if _, ok := ciMeasurePositiveInt64(kindObj.get("id")); !ok {
		return false, "invalid_" + event + "_id"
	}
	switch event {
	case "workflow_job":
		if reason := ciMeasureOptionalInt64s(kindObj, event, "run_id", "run_attempt", "runner_id"); reason != "" {
			return false, reason
		}
		if reason := ciMeasureOptionalStrings(kindObj, event, "check_run_url", "status", "conclusion", "created_at", "started_at", "completed_at", "runner_name", "runner_group_name"); reason != "" {
			return false, reason
		}
		if labels := kindObj.get("labels"); labels != nil {
			items, ok := labels.([]any)
			if !ok {
				return false, "invalid_workflow_job_labels"
			}
			for _, item := range items {
				if item != nil {
					if _, ok := item.(string); !ok {
						return false, "invalid_workflow_job_label_element"
					}
				}
			}
		}
	case "workflow_run":
		if reason := ciMeasureOptionalInt64s(kindObj, event, "run_attempt"); reason != "" {
			return false, reason
		}
		if reason := ciMeasureOptionalStrings(kindObj, event, "path", "event", "status", "conclusion", "run_started_at", "updated_at"); reason != "" {
			return false, reason
		}
	case "check_run":
		if reason := ciMeasureOptionalStrings(kindObj, event, "status", "completed_at"); reason != "" {
			return false, reason
		}
		if app := kindObj.get("app"); app != nil {
			appObj, ok := app.(ciMeasureObject)
			if !ok {
				return false, "invalid_check_run_app"
			}
			if reason := ciMeasureOptionalInt64s(appObj, "check_run_app", "id"); reason != "" {
				return false, reason
			}
		}
	}
	return true, ""
}

// ciMeasureMaxDepth is encoding/json's bound on the nesting of arrays and objects: a body nested
// deeper does not decode.
const ciMeasureMaxDepth = 10000

// ciMeasureObject is one JSON object as its source holds it: each member in source order, a
// repeated name included, so a lookup takes the member the CI lane's contract takes.
type ciMeasureObject []ciMeasureMember

// ciMeasureMember is one member of a JSON object: its name with each escape decoded, and its
// value as ciMeasureDecode decodes one.
type ciMeasureMember struct {
	name  string
	value any
}

// get answers the value of the last member whose name equals name under Unicode case folding
// (strings.EqualFold), and nil where no member's does or that member is null. The compact CI
// observation contract reads each member it names that way, in the body, its repository, the
// event's object and its app: a name in any case, or spelled with a character that folds to one
// of its letters, matches, and of several matching members the last in the object counts, its
// whole value and nothing of an earlier one.
func (o ciMeasureObject) get(name string) any {
	for i := len(o) - 1; i >= 0; i-- {
		if strings.EqualFold(o[i].name, name) {
			return o[i].value
		}
	}
	return nil
}

// ciMeasureDecode decodes body as one JSON value with only white space after it: an object as a
// ciMeasureObject, an array as []any, a number as its json.Number text, and a string, a boolean or
// null as encoding/json decodes one into an any. It refuses a body that is not JSON, data after
// the value, and nesting deeper than ciMeasureMaxDepth.
func ciMeasureDecode(body []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	value, err := ciMeasureValue(dec, 0)
	if err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("data follows the JSON value")
	}
	return value, nil
}

// ciMeasureValue decodes the next JSON value of dec, which depth arrays and objects enclose.
func ciMeasureValue(dec *json.Decoder, depth int) (any, error) {
	token, err := dec.Token()
	if err != nil {
		return nil, err
	}
	delim, ok := token.(json.Delim)
	if !ok {
		return token, nil
	}
	if depth >= ciMeasureMaxDepth {
		return nil, fmt.Errorf("the JSON value nests deeper than %d arrays and objects", ciMeasureMaxDepth)
	}
	if delim == '[' {
		items := []any{}
		for dec.More() {
			item, err := ciMeasureValue(dec, depth+1)
			if err != nil {
				return nil, err
			}
			items = append(items, item)
		}
		if _, err := dec.Token(); err != nil {
			return nil, err
		}
		return items, nil
	}
	object := ciMeasureObject{}
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return nil, err
		}
		name, ok := key.(string)
		if !ok {
			return nil, fmt.Errorf("an object member's name is %v, not a string", key)
		}
		value, err := ciMeasureValue(dec, depth+1)
		if err != nil {
			return nil, err
		}
		object = append(object, ciMeasureMember{name: name, value: value})
	}
	if _, err := dec.Token(); err != nil {
		return nil, err
	}
	return object, nil
}

func ciMeasurePositiveInt64(v any) (int64, bool) {
	num, ok := v.(json.Number)
	if !ok {
		return 0, false
	}
	n, err := num.Int64()
	return n, err == nil && n > 0
}

func ciMeasureOptionalInt64s(obj ciMeasureObject, prefix string, fields ...string) string {
	for _, field := range fields {
		v := obj.get(field)
		if v == nil {
			continue
		}
		num, ok := v.(json.Number)
		if !ok {
			return "invalid_" + prefix + "_" + field
		}
		if _, err := num.Int64(); err != nil {
			return "invalid_" + prefix + "_" + field
		}
	}
	return ""
}

func ciMeasureOptionalStrings(obj ciMeasureObject, prefix string, fields ...string) string {
	for _, field := range fields {
		v := obj.get(field)
		if v == nil {
			continue
		}
		if _, ok := v.(string); !ok {
			return "invalid_" + prefix + "_" + field
		}
	}
	return ""
}

// ciRawMessage reads one stored message of ENVOY_CI_EVENTS as the server holds it: its subject,
// its raw header block and its payload.
func ciRawMessage(t testing.TB, nc *nats.Conn, seq uint64) (string, []byte, []byte) {
	t.Helper()
	request, _ := json.Marshal(map[string]uint64{"seq": seq})
	reply, err := nc.Request("$JS.API.STREAM.MSG.GET."+bus.CIEventsStream, request, 10*time.Second)
	if err != nil {
		t.Fatalf("get CI message %d: %v", seq, err)
	}
	var answer struct {
		Message *struct {
			Subject string `json:"subject"`
			Hdrs    string `json:"hdrs"`
			Data    string `json:"data"`
		} `json:"message"`
		Error *struct {
			Description string `json:"description"`
		} `json:"error"`
	}
	if err := json.Unmarshal(reply.Data, &answer); err != nil || answer.Message == nil {
		t.Fatalf("read CI message %d: %v %s", seq, err, reply.Data)
	}
	headers, err := base64.StdEncoding.DecodeString(answer.Message.Hdrs)
	if err != nil {
		t.Fatal(err)
	}
	data, err := base64.StdEncoding.DecodeString(answer.Message.Data)
	if err != nil {
		t.Fatal(err)
	}
	return answer.Message.Subject, headers, data
}

// ciFileStoreSize is the file store's accounting of one message (nats-server's
// fileStoreMsgSizeRaw), the size StreamInfo's stored bytes sums.
func ciFileStoreSize(subject, headers, data int) uint64 {
	if headers == 0 {
		return uint64(22 + subject + data + 8)
	}
	return uint64(22 + subject + 4 + headers + data + 8)
}
