//go:build unix

package processor_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/intake/cilane"
	"github.com/sjawhar/envoy/internal/intake/intaketest"
	"github.com/sjawhar/envoy/internal/intake/pending"
	"github.com/sjawhar/envoy/internal/intake/proctest"
	"github.com/sjawhar/envoy/testcheckout"
)

// ciMember is one member of the CI-lane payload's roster: its type, and whether the transport
// schema requires it present and not null.
type ciMember struct {
	kind     string
	required bool
}

// The types of the roster's members: the schema's version, a string that is required and not
// empty, a string or null, a routing identifier (an int64 above zero), an int64 or null, a job's
// labels (an array of strings and nulls, or null), an object of the roster, and a check run's App
// (an object of the roster, or null).
const (
	ciVersion  = "version"
	ciName     = "name"
	ciText     = "text"
	ciID       = "id"
	ciInteger  = "integer"
	ciLabels   = "labels"
	ciObject   = "object"
	ciNullable = "nullable object"
)

// ciRoster is the complete field roster of the contract's "Compact CI observations", by the object
// that holds each member ("" for the payload itself): every member the strict decoder takes, and
// no other.
var ciRoster = map[string]map[string]ciMember{
	"": {
		"schema_version": {ciVersion, true},
		"kind":           {ciName, true},
		"action":         {ciText, false},
		"repo":           {ciName, true},
		"repository_id":  {ciID, true},
		"delivery_guid":  {ciName, true},
		"workflow_job":   {ciObject, false},
		"workflow_run":   {ciObject, false},
		"check_run":      {ciObject, false},
	},
	"workflow_job": {
		"job_id":            {ciID, true},
		"run_id":            {ciInteger, false},
		"run_attempt":       {ciInteger, false},
		"check_run_url":     {ciText, false},
		"status":            {ciText, false},
		"conclusion":        {ciText, false},
		"created_at":        {ciText, false},
		"started_at":        {ciText, false},
		"completed_at":      {ciText, false},
		"runner_id":         {ciInteger, false},
		"runner_name":       {ciText, false},
		"runner_group_name": {ciText, false},
		"labels":            {ciLabels, false},
	},
	"workflow_run": {
		"run_id":         {ciID, true},
		"run_attempt":    {ciInteger, false},
		"path":           {ciText, false},
		"event":          {ciText, false},
		"status":         {ciText, false},
		"conclusion":     {ciText, false},
		"run_started_at": {ciText, false},
		"updated_at":     {ciText, false},
	},
	"check_run": {
		"check_run_id": {ciID, true},
		"status":       {ciText, false},
		"completed_at": {ciText, false},
		"app":          {ciNullable, false},
	},
	"app": {
		"id": {ciInteger, false},
	},
}

// decodeCIObservation is the strict decoder of a CI-lane payload: one JSON object of the roster's
// members alone, each once, each of its type, every number an integer decoded straight into an
// int64, schema_version 1, and exactly one of the three objects, the one its kind names. A member
// absent from the payload is absent from the answer, a null is a nil value, and an empty string or
// array is kept empty, so a test reads the presence as the publisher wrote it.
func decodeCIObservation(data []byte) (map[string]any, error) {
	observation, err := decodeCIObject(data, "")
	if err != nil {
		return nil, err
	}
	kind := observation["kind"].(string)
	if !slices.Contains(cilane.Kinds(), kind) {
		return nil, fmt.Errorf("kind %q is no kind of the CI lane", kind)
	}
	for _, other := range cilane.Kinds() {
		if _, held := observation[other]; held != (other == kind) {
			return nil, fmt.Errorf("a payload of kind %s holds the object %s: %t", kind, other, held)
		}
	}
	return observation, nil
}

// decodeCIObject decodes raw, the roster's object named object, member by member.
func decodeCIObject(raw []byte, object string) (map[string]any, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if open, err := decoder.Token(); err != nil || open != json.Delim('{') {
		return nil, fmt.Errorf("%q is no JSON object: %v", object, err)
	}
	roster := ciRoster[object]
	decoded := map[string]any{}
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return nil, err
		}
		name := token.(string)
		if _, twice := decoded[name]; twice {
			return nil, fmt.Errorf("%q holds the member %q twice", object, name)
		}
		member, known := roster[name]
		if !known {
			return nil, fmt.Errorf("%q holds the member %q, which the roster does not name", object, name)
		}
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return nil, err
		}
		if decoded[name], err = decodeCIMember(name, member, value); err != nil {
			return nil, fmt.Errorf("%q.%s: %w", object, name, err)
		}
	}
	if _, err := decoder.Token(); err != nil {
		return nil, err
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("%q holds data after its object", object)
	}
	for name, member := range roster {
		if value, held := decoded[name]; member.required && (!held || value == nil) {
			return nil, fmt.Errorf("%q has no %s", object, name)
		}
	}
	return decoded, nil
}

// decodeCIMember decodes one member's value by its type.
func decodeCIMember(name string, member ciMember, raw json.RawMessage) (any, error) {
	if string(raw) == "null" {
		if member.kind == ciVersion || member.kind == ciName || member.kind == ciID || member.kind == ciObject {
			return nil, errors.New("is null")
		}
		return nil, nil
	}
	integer := func() (int64, error) {
		if !jsonInteger(raw) {
			return 0, fmt.Errorf("%s is no integer", raw)
		}
		return strconv.ParseInt(string(raw), 10, 64)
	}
	switch member.kind {
	case ciVersion:
		n, err := integer()
		if err != nil || n != 1 {
			return nil, fmt.Errorf("schema version %s is not 1", raw)
		}
		return n, nil
	case ciName, ciText:
		var s string
		if raw[0] != '"' || json.Unmarshal(raw, &s) != nil {
			return nil, fmt.Errorf("%s is no string", raw)
		}
		if member.kind == ciName && s == "" {
			return nil, errors.New("is empty")
		}
		return s, nil
	case ciID, ciInteger:
		n, err := integer()
		if err != nil {
			return nil, err
		}
		if member.kind == ciID && n <= 0 {
			return nil, fmt.Errorf("%d is no identifier", n)
		}
		return n, nil
	case ciLabels:
		var elements []json.RawMessage
		if raw[0] != '[' || json.Unmarshal(raw, &elements) != nil {
			return nil, fmt.Errorf("%s is no array", raw)
		}
		labels := make([]any, 0, len(elements))
		for _, element := range elements {
			value, err := decodeCIMember(name, ciMember{kind: ciText}, element)
			if err != nil {
				return nil, err
			}
			labels = append(labels, value)
		}
		return labels, nil
	case ciObject, ciNullable:
		return decodeCIObject(raw, name)
	}
	return nil, fmt.Errorf("the roster names no type %q", member.kind)
}

// jsonInteger reports whether raw is a JSON integer: an optional minus and digits, no fraction
// and no exponent.
func jsonInteger(raw []byte) bool {
	digits := bytes.TrimPrefix(raw, []byte("-"))
	if len(digits) == 0 {
		return false
	}
	for _, c := range digits {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

// ciCase is one delivery of TestTheProcessorPublishesTheCompactCILane: its small case under
// testdata/ci-lane, its event and the repository its subject names.
type ciCase struct {
	file, event, owner, repo, action string
}

// ciCases are the deliveries of TestTheProcessorPublishesTheCompactCILane: one workflow_job of each
// action the pinned octokit/webhooks schema names (payload-schemas/api.github.com/workflow_job at
// aa80c24a3f55354465b8b1438d33dd5602956d0d: completed, in_progress, queued and waiting), one of an
// action no list names, one from a repository no list names, one check_run and one workflow_run.
var ciCases = []ciCase{
	{"workflow_job-queued", cilane.WorkflowJob, "example-owner", "example-repo", "queued"},
	{"workflow_job-in_progress", cilane.WorkflowJob, "example-owner", "example-repo", "in_progress"},
	{"workflow_job-waiting", cilane.WorkflowJob, "example-owner", "example-repo", "waiting"},
	{"workflow_job-completed", cilane.WorkflowJob, "example-owner", "example-repo", "completed"},
	{"workflow_job-unlisted-action", cilane.WorkflowJob, "example-owner", "example-repo", "an_action_no_list_names"},
	{"workflow_job-unlisted-repository", cilane.WorkflowJob, "unlisted-owner", "unlisted.repo", "completed"},
	{"check_run-completed", cilane.CheckRun, "example-owner", "example-repo", "completed"},
	{"workflow_run-completed", cilane.WorkflowRun, "example-owner", "example-repo", "completed"},
}

// ciCaseBody is the body of c's small case.
func ciCaseBody(t testing.TB, c ciCase) []byte {
	t.Helper()
	body, err := os.ReadFile(filepath.Join("testdata", "ci-lane", c.file+".json"))
	require.NoError(t, err)
	return body
}

// ciGUID is the delivery GUID of the case of index i.
func ciGUID(i int) string { return fmt.Sprintf("a1d2c3e4-0000-4000-8000-0000000c1a%02d", i) }

// ciMessagesOf is each message of ENVOY_CI_EVENTS published for the delivery guid: under the
// publication id of its dedupe key alone or its token, or naming the GUID in its envelope.
func ciMessagesOf(t testing.TB, rig *proctest.Rig, guid string) []*natsgo.RawStreamMsg {
	t.Helper()
	var found []*natsgo.RawStreamMsg
	for _, msg := range rig.CIPublished(t) {
		var item contracts.Envelope
		require.NoError(t, json.Unmarshal(msg.Data, &item), "a message of %s is no envelope", bus.CIEventsStream)
		id := msg.Header.Get(natsgo.MsgIdHdr)
		if item.SourceEventID == guid || id == "github."+guid || id == "github:token:"+bus.SenderToken(guid) {
			found = append(found, msg)
		}
	}
	return found
}

// ciKindCounts is how many of cases are of each kind.
func ciKindCounts(cases []ciCase) map[string]int64 {
	counts := map[string]int64{}
	for _, c := range cases {
		counts[c.event]++
	}
	return counts
}

// The processor publishes one compact CI observation for each GitHub delivery of workflow_job,
// workflow_run and check_run of the configured App (R20): a workflow_job of each action of the
// pinned schema, one of an action no list names, one from a repository no list names, a check_run
// and a workflow_run, each through the receiver. For each it reads exactly one publication of
// ENVOY_CI_EVENTS, on notifications.ci.<owner>.<repo>.<kind> with the owner and the name made
// subject tokens, under the dedupe key alone as its publication id, in the standard
// Envelope of source github, source_event_id the GUID and dedupe_key github.<GUID>, whose payload,
// a JSON string, the strict decoder of the contract's roster decodes and equals the case's golden
// byte for byte: identifiers above 2^53 exact, each absent member absent, each null null, each
// empty string and array empty, labels in their order, and no dropped group (steps, the sender,
// head branches and SHAs, pull requests, the App's slug). It counts each publication by kind once
// ENVOY_CI_EVENTS acknowledged it, and nothing more.
func TestTheProcessorPublishesTheCompactCILane(t *testing.T) {
	t.Parallel()
	rig := stateRig(t)
	at := rig.StartReceiver(t, intaketest.ReceiverSetup{})
	p := rig.StartProcessor(t, proctest.ProcessorSetup{})
	for i, c := range ciCases {
		requireStored(t, send(t, at, githubDelivery{event: c.event, id: ciGUID(i), body: ciCaseBody(t, c)}), c.file)
	}
	awaitAcknowledged(t, rig)
	require.Len(t, rig.CIPublished(t), len(ciCases), "ENVOY_CI_EVENTS holds another count of publications than the deliveries sent")
	for i, c := range ciCases {
		t.Run(c.file, func(t *testing.T) {
			guid := ciGUID(i)
			messages := ciMessagesOf(t, rig, guid)
			require.Len(t, messages, 1, "the delivery %s has %d publications, want one", guid, len(messages))
			msg := messages[0]
			topic := bus.CISubjects + "." + contracts.SanitizeSubjectSegment(c.owner) + "." + contracts.SanitizeSubjectSegment(c.repo) + "." + c.event
			require.Equal(t, topic, msg.Subject)
			require.Equal(t, "github."+guid, msg.Header.Get(natsgo.MsgIdHdr))
			var item contracts.Envelope
			require.NoError(t, json.Unmarshal(msg.Data, &item))
			require.NoError(t, item.Validate())
			require.Equal(t, "github", item.Source)
			require.Equal(t, guid, item.SourceEventID)
			require.Equal(t, "github."+guid, item.DedupeKey)
			require.Equal(t, topic, item.Topic)
			require.Equal(t, c.event+" "+c.action, item.PayloadSummary, "the summary is the kind and the action alone")
			observation, err := decodeCIObservation([]byte(item.Payload))
			require.NoError(t, err, "the payload %s", item.Payload)
			require.Equal(t, c.event, observation["kind"])
			require.Equal(t, c.action, observation["action"])
			require.Equal(t, c.owner+"/"+c.repo, observation["repo"])
			require.Equal(t, guid, observation["delivery_guid"])
			for _, dropped := range []string{"steps", "sender", "head_sha", "head_branch", "pull_requests", "slug", "installation", "workflow_name", "node_id"} {
				require.NotContains(t, item.Payload, `"`+dropped+`"`, "the payload copies the dropped member %s", dropped)
			}
			requireCIGolden(t, c.file, item.Payload)
		})
	}
	t.Run("presence and identifiers as the source has them", func(t *testing.T) {
		job := func(i int) map[string]any {
			messages := ciMessagesOf(t, rig, ciGUID(i))
			require.Len(t, messages, 1)
			var item contracts.Envelope
			require.NoError(t, json.Unmarshal(messages[0].Data, &item))
			observation, err := decodeCIObservation([]byte(item.Payload))
			require.NoError(t, err)
			if object, ok := observation[cilane.WorkflowJob].(map[string]any); ok {
				return object
			}
			for _, kind := range []string{cilane.CheckRun, cilane.WorkflowRun} {
				if object, ok := observation[kind].(map[string]any); ok {
					return object
				}
			}
			t.Fatalf("the observation %v holds no object", observation)
			return nil
		}
		queued, inProgress, waiting, completed, unlisted := job(0), job(1), job(2), job(3), job(4)
		require.Equal(t, int64(9007199254740993), queued["job_id"], "an identifier above 2^53 went through a float64")
		require.Equal(t, int64(9007199254740995), queued["run_id"])
		require.Equal(t, int64(9007199254741001), completed["runner_id"])
		require.Contains(t, queued, "conclusion", "a null conclusion was dropped")
		require.Nil(t, queued["conclusion"])
		require.Contains(t, queued, "runner_id")
		require.Nil(t, queued["runner_id"], "a null runner id was written as a value")
		require.NotContains(t, waiting, "conclusion", "an absent conclusion was written")
		require.NotContains(t, waiting, "runner_id", "an absent runner id was written as null or zero")
		require.NotContains(t, waiting, "completed_at")
		require.Equal(t, []any{}, inProgress["labels"], "an empty label list was not kept empty")
		require.Equal(t, []any{"z-last", nil, "a-first"}, unlisted["labels"], "labels lost their order or their null")
		require.Equal(t, "", unlisted["status"], "an empty status was not kept empty")
		require.Equal(t, "", unlisted["runner_name"])
		require.NotContains(t, unlisted, "started_at")
		check := job(6)
		require.Equal(t, int64(9007199254741005), check["check_run_id"])
		require.Equal(t, map[string]any{"id": int64(1000015)}, check["app"], "the check run's App holds more than its id")
		run := job(7)
		require.Equal(t, int64(9007199254740995), run["run_id"])
		require.Contains(t, run, "conclusion")
		require.Nil(t, run["conclusion"])
	})
	t.Run("each publication ENVOY_CI_EVENTS acknowledged is counted by kind, and no other", func(t *testing.T) {
		for kind, want := range ciKindCounts(ciCases) {
			require.Equal(t, want, intaketest.Count(p.Metrics, pending.PublishedMetric, map[string]string{"kind": kind}), "publications of %s counted", kind)
		}
		require.Equal(t, int64(len(rig.CIPublished(t))), intaketest.Count(p.Metrics, pending.PublishedMetric, nil))
		require.Zero(t, intaketest.Count(p.Metrics, pending.GapsMetric, nil))
	})
	t.Run("control: the strict decoder refuses", func(t *testing.T) {
		for name, payload := range map[string]string{
			"an unknown member":             `{"schema_version":1,"kind":"check_run","repo":"o/r","repository_id":1,"delivery_guid":"g","check_run":{"check_run_id":1},"sender":{}}`,
			"a duplicate member":            `{"schema_version":1,"kind":"check_run","repo":"o/r","repository_id":1,"repository_id":1,"delivery_guid":"g","check_run":{"check_run_id":1}}`,
			"a dropped group in the object": `{"schema_version":1,"kind":"workflow_job","repo":"o/r","repository_id":1,"delivery_guid":"g","workflow_job":{"job_id":1,"steps":[]}}`,
			"an identifier as a float":      `{"schema_version":1,"kind":"check_run","repo":"o/r","repository_id":1.0,"delivery_guid":"g","check_run":{"check_run_id":1}}`,
			"another schema version":        `{"schema_version":2,"kind":"check_run","repo":"o/r","repository_id":1,"delivery_guid":"g","check_run":{"check_run_id":1}}`,
			"another kind's object":         `{"schema_version":1,"kind":"check_run","repo":"o/r","repository_id":1,"delivery_guid":"g","workflow_run":{"run_id":1}}`,
			"a routing identifier null":     `{"schema_version":1,"kind":"check_run","repo":"o/r","repository_id":1,"delivery_guid":"g","check_run":{"check_run_id":null}}`,
			"a wrong type":                  `{"schema_version":1,"kind":"check_run","repo":"o/r","repository_id":1,"delivery_guid":"g","check_run":{"check_run_id":1,"status":7}}`,
		} {
			_, err := decodeCIObservation([]byte(payload))
			require.Error(t, err, "the strict decoder takes %s", name)
		}
	})
}

// requireCIGolden requires that payload is the golden of the case file byte for byte, rewriting
// the golden under -update.
func requireCIGolden(t *testing.T, file, payload string) {
	t.Helper()
	path := filepath.Join("testdata", "ci-lane", file+".golden.json")
	written := payload + "\n"
	if *updateGoldens {
		require.NoError(t, os.WriteFile(path, []byte(written), 0o644))
	}
	golden, err := os.ReadFile(path)
	require.NoError(t, err, "read %s; run the test with -update to write it", path)
	require.Equal(t, string(golden), written, "the payload differs from %s; run the test with -update where the change is intended", path)
}

// recordedDir is the directory of the recorded GitHub payloads (packages/envoy/scripts/fixtures/
// github/recorded), which intaketest's data carries.
func recordedDir(t testing.TB) string {
	t.Helper()
	_, here, _, _ := runtime.Caller(0)
	return testcheckout.Runfile(filepath.Join(filepath.Dir(here), "..", "..", "..", "scripts", "fixtures", "github", "recorded"))
}

// recordedWorkflowJobs are the recorded workflow_job payloads the measurement names, one for each
// action of the pinned schema, which the recorded payloads' sibling records.
var recordedWorkflowJobs = []string{"workflow_job-queued.json", "workflow_job-in_progress.json", "workflow_job-waiting.json", "workflow_job-completed.json"}

// recordedCommittedDigests parses dir/SOURCES.md at runtime and returns each payload section's
// Committed SHA256 digest keyed by filename.
func recordedCommittedDigests(t testing.TB, dir string) map[string]string {
	t.Helper()
	sourcesPath := filepath.Join(dir, "SOURCES.md")
	raw, err := os.ReadFile(sourcesPath)
	require.NoError(t, err, "read %s", sourcesPath)

	digests := make(map[string]string)
	var current string
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimRight(line, "\r")
		if name, ok := strings.CutPrefix(line, "### "); ok {
			current = strings.TrimSpace(name)
			continue
		}
		if strings.HasPrefix(line, "#") {
			current = ""
			continue
		}
		if current == "" {
			continue
		}
		rest, ok := strings.CutPrefix(line, "- Committed SHA256: ")
		if !ok {
			continue
		}
		rest = strings.TrimSpace(rest)
		require.True(t, strings.HasPrefix(rest, "`") && strings.HasSuffix(rest, "`"),
			"%s section %s has malformed Committed SHA256 line %q", sourcesPath, current, line)
		digest := strings.TrimSuffix(strings.TrimPrefix(rest, "`"), "`")
		decoded, err := hex.DecodeString(digest)
		require.NoError(t, err, "%s section %s has non-hex Committed SHA256 %q", sourcesPath, current, digest)
		require.Len(t, decoded, sha256.Size, "%s section %s has wrong Committed SHA256 length %q", sourcesPath, current, digest)
		require.Equal(t, strings.ToLower(digest), digest, "%s section %s has uppercase Committed SHA256 %q", sourcesPath, current, digest)
		_, dup := digests[current]
		require.False(t, dup, "%s section %s defines Committed SHA256 more than once", sourcesPath, current)
		digests[current] = digest
	}
	return digests
}

// For each kind and action, the exact UTF-8 bytes of the CI-lane payload and of the encoded
// Envelope, apart from the subject and the headers, of the recorded payloads under
// packages/envoy/scripts/fixtures/github/recorded (R20; the contract's "Encoded-size evidence"):
// workflow_job-queued.json, workflow_job-in_progress.json, workflow_job-waiting.json,
// workflow_job-completed.json, and each check_run-*.json and workflow_run-*.json. Each file is a
// row of its own, which fails where the file has no matching Committed SHA256 entry in SOURCES.md,
// does not project, or does not decode with the strict decoder; a kind with no recorded file fails
// its own row. It writes one line for each, the format and the encoder pinned: the file, its kind
// and action, the source body's bytes and sha256, the payload's bytes and the Envelope's. The
// recorded payloads are octokit/webhooks' payload examples at a pinned commit, scrubbed (documented
// in SOURCES.md), not live captures, so the bytes are observed sizes of examples and no bound. A
// recorded workflow_job payload that is absent fails its own row, naming the issue that records it.
func TestTheCILaneMeasuresEachKind(t *testing.T) {
	t.Parallel()
	dir := recordedDir(t)
	committed := recordedCommittedDigests(t, dir)
	files := slices.Clone(recordedWorkflowJobs)
	for _, kind := range []string{cilane.CheckRun, cilane.WorkflowRun} {
		matched, err := filepath.Glob(filepath.Join(dir, kind+"-*.json"))
		require.NoError(t, err)
		t.Run(kind+" has a recorded payload", func(t *testing.T) {
			require.NotEmpty(t, matched, "no recorded %s payload under %s", kind, dir)
		})
		for _, path := range matched {
			files = append(files, filepath.Base(path))
		}
	}
	t.Logf("CI-lane encoded sizes: format schema_version %d, payload and Envelope by Go %s encoding/json (json.Marshal, no indentation, no trailing newline), subject and NATS headers apart", cilane.SchemaVersion, runtime.Version())
	t.Logf("| file | kind | action | body bytes | body sha256 | payload bytes | Envelope bytes |")
	for _, file := range files {
		t.Run(file, func(t *testing.T) {
			body, err := os.ReadFile(filepath.Join(dir, file))
			if errors.Is(err, os.ErrNotExist) && slices.Contains(recordedWorkflowJobs, file) {
				t.Fatalf("the recorded payload %s is absent: workflow_job-*.json absent; waiting on INFRA-8775", file)
			}
			require.NoError(t, err, "read the recorded payload %s", file)
			wantDigest, ok := committed[file]
			require.True(t, ok, "SOURCES.md has no Committed SHA256 entry for %s", file)
			sum := sha256.Sum256(body)
			gotDigest := hex.EncodeToString(sum[:])
			require.Equal(t, wantDigest, gotDigest, "the recorded payload %s differs from SOURCES.md's Committed SHA256", file)
			kind, action, _ := strings.Cut(strings.TrimSuffix(file, ".json"), "-")
			item, err := cilane.Envelope(kind, "a1d2c3e4-0000-4000-8000-0000000c1b00", body)
			require.NoError(t, err, "the recorded payload %s does not project", file)
			observation, err := decodeCIObservation([]byte(item.Payload))
			require.NoError(t, err, "the payload of %s does not decode strictly", file)
			require.Equal(t, kind, observation["kind"])
			envelope, err := json.Marshal(item)
			require.NoError(t, err)
			require.True(t, json.Valid([]byte(item.Payload)) && !strings.ContainsAny(item.Payload, "\n\t"), "the payload is not compact JSON")
			require.Contains(t, string(envelope), `"payload":"{\"schema_version\":1,`, "the Envelope does not carry the payload as a JSON string")
			t.Logf("| %s | %s | %s | %d | %s | %d | %d |", file, kind, action, len(body), gotDigest, len(item.Payload), len(envelope))
		})
	}
}
