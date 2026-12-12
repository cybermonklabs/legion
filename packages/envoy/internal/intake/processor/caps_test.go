//go:build unix

package processor_test

//ci:reads packages/envoy/internal/intake/**/*.go !packages/envoy/internal/intake/**/*_test.go !**/testdata/** TestEveryIntakeSubjectIsWithinItsSizedBound walks intake subject and key builders

import (
	"encoding/base64"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/intake/admin"
	"github.com/sjawhar/envoy/internal/intake/bodies"
	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/intake/handover"
	"github.com/sjawhar/envoy/internal/intake/held"
	"github.com/sjawhar/envoy/internal/intake/hooks"
	"github.com/sjawhar/envoy/internal/intake/intaketest"
	"github.com/sjawhar/envoy/internal/intake/lease"
	"github.com/sjawhar/envoy/internal/intake/pending"
	"github.com/sjawhar/envoy/internal/intake/processor"
	"github.com/sjawhar/envoy/internal/intake/proctest"
	"github.com/sjawhar/envoy/internal/intake/reads"
	"github.com/sjawhar/envoy/internal/intake/reconcile"
	"github.com/sjawhar/envoy/internal/intake/sweep"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A builder added anywhere under intake must be classified here. Identity includes the
// package directory and receiver, so a same-named method or another package cannot inherit an
// existing exclusion. BodyName/ObjectName and constant keys are also exercised below, although
// they do not have a Subject/Key function name.
func TestEveryIntakeSubjectIsWithinItsSizedBound(t *testing.T) {
	t.Run("builder inventory", intakeBuilderInventory)
	t.Run("sized families", intakeSizedFamilies)
	for _, reader := range []string{"timer", "admin list", "gauge", "reclaim"} {
		t.Run("held keys/"+reader, func(t *testing.T) { intakeHeldKeys(t, reader) })
	}
}

func intakeBuilderInventory(t *testing.T) {
	type function struct{ pkg, receiver, name string }
	classified := map[function]string{
		{"delivery", "", "Subject"}:      "sibling-owned builder (INFRA-8776)",
		{"delivery", "", "parseSubject"}: "reader",
		{"handover", "", "CursorKey"}:    "store builder",
		{"held", "", "Key"}:              "store builder",
		{"lease", "", "Key"}:             "store builder",
		{"pending", "", "Subject"}:       "store builder",
		{"pending", "", "parseSubject"}:  "reader",
		{"proctest", "", "headKey"}:      "in-memory helper",
		{"proctest", "", "pullKey"}:      "in-memory helper",
		{"reads", "", "BackoffKey"}:      "store builder",
		{"reads", "", "CallsKey"}:        "store builder",
		{"reads", "", "headKey"}:         "in-memory helper",
		{"reads", "", "repositoryKey"}:   "in-memory helper",
		{"reconcile", "", "ProgressKey"}: "store builder",
		{"selective", "", "displayKey"}:  "in-memory JSON field predicate",
		{"sweep", "", "RecordKey"}:       "store builder",
		{"sweep", "", "PendingKey"}:      "store builder",
		{"sweep", "", "parsePendingKey"}: "reader",
	}
	seen := map[function]bool{}
	root := ".."
	files := 0
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if entry.Name() == "testdata" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		files++
		pkg, err := filepath.Rel(root, filepath.Dir(path))
		if err != nil {
			return err
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || (!strings.HasSuffix(fn.Name.Name, "Subject") && !strings.HasSuffix(fn.Name.Name, "Key")) {
				continue
			}
			id := function{pkg: filepath.ToSlash(pkg), name: fn.Name.Name}
			if fn.Recv != nil {
				receiver := fn.Recv.List[0].Type
				if pointer, ok := receiver.(*ast.StarExpr); ok {
					receiver = pointer.X
				}
				name, ok := receiver.(*ast.Ident)
				require.True(t, ok, "classify receiver of %s in %s", fn.Name.Name, path)
				id.receiver = name.Name
			}
			class, ok := classified[id]
			if !ok {
				t.Errorf("unclassified Subject/Key function: package=%s receiver=%q name=%s (%s)", id.pkg, id.receiver, id.name, path)
				continue
			}
			require.NotEmpty(t, class, "empty classification for %+v", id)
			seen[id] = true
		}
		return nil
	})
	require.NoError(t, err)
	require.Positive(t, files, "the inventory must read real intake source files")
	for id := range classified {
		require.True(t, seen[id], "classified function was not walked: %+v; update the inventory or its Bazel data", id)
	}
}

func intakeSizedFamilies(t *testing.T) {
	const token = "0123456789abcdef0123456789abcdef"
	attempt, copyID, digest := strings.Repeat("a", 22), strings.Repeat("c", 22), strings.Repeat("d", 64)
	// R3 reserves 20 decimal bytes for an int64 installation, even though positive int64s
	// currently use at most 19. This tests the full sizing allowance, not a sampled value.
	installation := strings.Repeat("9", 20)
	guid := strings.Repeat("e", 36)
	at := time.Date(9999, time.December, 31, 23, 59, 0, 0, time.UTC)
	maxKey, maxKVSubject, maxStreamSubject, maxPendingMeta := 0, 0, 0, 0
	kv := func(bucket, key string) {
		t.Helper()
		subject := "$KV." + bucket + "." + key
		require.LessOrEqual(t, len(key), 150, "KV key %s", key)
		require.LessOrEqual(t, len(subject), 173, "KV subject %s", subject)
		if bucket == bus.WebhookRedeliveryBucket {
			require.LessOrEqual(t, len(subject), 88, "sweep KV subject %s", subject)
		}
		maxKey, maxKVSubject = max(maxKey, len(key)), max(maxKVSubject, len(subject))
	}
	stream := func(subject string) {
		t.Helper()
		require.LessOrEqual(t, len(subject), 109, "stream subject %s", subject)
		maxStreamSubject = max(maxStreamSubject, len(subject))
	}
	object := func(bucket, name string) {
		t.Helper()
		require.LessOrEqual(t, len(name), 150, "body object name %s", name)
		// nats.go v1.55.0 object.go:326, encodeName: padded URL-safe base64, not RawURLEncoding.
		subject := "$O." + bucket + ".M." + base64.URLEncoding.EncodeToString([]byte(name))
		require.LessOrEqual(t, len(subject), 236, "body meta subject %s", subject)
		if bucket == bus.IntakeCIPendingBodiesBucket {
			maxPendingMeta = max(maxPendingMeta, len(subject))
		}
		stream("$O." + bucket + ".C." + strings.Repeat("n", 22))
	}
	for _, route := range delivery.Routes() {
		identity := intaketest.Identity(t, route, "sender", digest)
		stream(delivery.Subject(identity, attempt)) // sibling-owned builder
		kv(bus.IntakeHeldBucket, held.Key(identity))
		object(bus.IntakeBodiesBucket, delivery.ObjectName(identity, attempt))
	}
	slackBody := intaketest.Identity(t, delivery.Slack, "", digest)
	slackSubject := delivery.Subject(slackBody, attempt)
	slackKey := held.Key(slackBody)
	slackObject := delivery.ObjectName(slackBody, attempt)
	slackMeta := "$O." + bus.IntakeBodiesBucket + ".M." + base64.URLEncoding.EncodeToString([]byte(slackObject))
	require.LessOrEqual(t, len(slackSubject), 86, "Slack body-token delivery subject")
	require.LessOrEqual(t, len(slackKey), 39, "Slack body-token held key")
	require.LessOrEqual(t, len(slackObject), 127, "Slack body-token object name")
	require.LessOrEqual(t, len(slackMeta), 197, "Slack body-token meta subject")
	stream(slackSubject)
	kv(bus.IntakeHeldBucket, slackKey)
	object(bus.IntakeBodiesBucket, slackObject)
	stream(bus.IntakeDeliveryFenceSubject)
	stream(pending.Subject(token, attempt, copyID))
	stream(bus.IntakeCIPendingFenceSubject)
	githubIdentity := intaketest.Identity(t, delivery.GitHub, "sender", digest)
	object(bus.IntakeCIPendingBodiesBucket, pending.BodyName(delivery.ObjectName(githubIdentity, attempt), copyID))
	kv(bus.IntakeHeldBucket, bus.IntakeHeldFenceKey)
	kv(bus.IntakeStateBucket, handover.RecordKey)
	for _, bucket := range handover.Buckets {
		kv(bus.IntakeStateBucket, handover.CursorKey(bucket))
	}
	for _, loop := range []reads.Loop{reads.LoopReads, reads.LoopReconcile} {
		kv(bus.IntakeStateBucket, lease.Key(string(loop)))
		kv(bus.IntakeStateBucket, reads.CallsKey(installation, loop))
	}
	kv(bus.IntakeStateBucket, lease.Key(held.LeaseName))
	kv(bus.IntakeStateBucket, lease.Key(sweep.LeaseName(hooks.Hook{Kind: hooks.App, ID: strings.Repeat("h", 32)})))
	kv(bus.IntakeStateBucket, reads.BackoffKey(installation))
	kv(bus.IntakeStateBucket, sweep.AppBackoffKey)
	kv(bus.IntakeStateBucket, reconcile.ProgressKey(strings.Repeat("o", 39), strings.Repeat("r", 100)))
	kv(bus.WebhookRedeliveryBucket, handover.MarkerKey)
	kv(bus.WebhookRedeliveryBucket, "cursor")
	kv(bus.WebhookRedeliveryBucket, sweep.RecordKey(guid))
	kv(bus.WebhookRedeliveryBucket, sweep.PendingKey(at, guid))
	require.Equal(t, 150, maxKey, "exercise the longest KV key")
	require.Equal(t, 173, maxKVSubject, "exercise the longest KV subject")
	require.Equal(t, 109, maxStreamSubject, "exercise the longest stream subject")
	require.Equal(t, 236, maxPendingMeta, "exercise the longest pending-body meta subject")
}

// Every held reader gets both routes' malformed tokens and an unrelated fence. Values are
// deliberately undecodable: reading even one invalid key fails the operation as well as the
// wire assertion. The gauge uses the complete List refresh, then its cached samples.
func intakeHeldKeys(t *testing.T, reader string) {
	rig := proctest.NewRig(t)
	clk := clocktest.New(time.Now())
	p := rig.NewProcessor(t, proctest.ProcessorSetup{Clock: clk})
	kv, err := bus.OpenKeyValue(t.Context(), rig.Conn, rig.JS, bus.IntakeHeldBucket)
	require.NoError(t, err)
	store, err := held.Open(kv, clk, held.WithLogger(rig.Logger()))
	require.NoError(t, err)
	var invalid []string
	for _, route := range delivery.Routes() {
		_, err := store.Hold(t.Context(), intaketest.Delivery(route, "valid held record", nil), "refused")
		require.NoError(t, err)
		badTokens := []string{strings.Repeat("a", 31), strings.Repeat("a", 33), strings.Repeat("g", 32), strings.Repeat("A", 32), strings.Repeat("a", 32) + ".extra"}
		if route == delivery.GitHub {
			badTokens = append(badTokens, "body"+strings.Repeat("a", 28))
		} else {
			badTokens = append(badTokens,
				"body"+strings.Repeat("a", 27),
				"body"+strings.Repeat("a", 29),
				"bodyg"+strings.Repeat("a", 27),
				"bodyA"+strings.Repeat("a", 27),
				"BODY"+strings.Repeat("a", 28),
			)
		}
		for _, token := range badTokens {
			key := string(route) + "." + token
			invalid = append(invalid, key)
			_, err := kv.Put(key, []byte("not a held record"))
			require.NoError(t, err)
		}
	}
	_, err = store.Hold(t.Context(), intaketest.Delivery(delivery.Slack, "", []byte(`{"type":"app_rate_limited"}`)), "refused")
	require.NoError(t, err)
	absentBodyKey := "slack.body" + strings.Repeat("0", 28)
	_, err = kv.Put(bus.IntakeHeldFenceKey, []byte("not a held record"))
	require.NoError(t, err)
	// Reclaim reaches a held key through an old body object's name, not the subject index.
	// A dotted token is not an object-name segment, so the four token-shaped cases apply.
	if reader == "reclaim" {
		objects, err := bodies.Open(rig.JS, bus.IntakeBodiesBucket)
		require.NoError(t, err)
		for _, key := range invalid {
			if strings.Count(key, ".") != 1 {
				continue
			}
			name := key + "." + strings.Repeat("d", 64) + ".attempt"
			require.NoError(t, objects.Put(t.Context(), name, []byte("orphan body")))
		}
		_, err = p.Reclaim(t.Context())
		require.NoError(t, err)
		clk.Advance(processor.ReclaimAge)
	}
	calls, err := rig.Conn.SubscribeSync("$JS.API.>")
	require.NoError(t, err)
	defer calls.Unsubscribe()
	switch reader {
	case "timer":
		report, err := p.TryHeld(t.Context())
		require.NoError(t, err)
		require.True(t, report.Leased)
		require.Zero(t, report.Tried, "valid records are not due")
	case "admin list":
		answer := httptest.NewRecorder()
		admin.NewServer("127.0.0.1:0", p).Handler().ServeHTTP(answer, httptest.NewRequest(http.MethodGet, "/admin/held", nil))
		require.Equal(t, http.StatusOK, answer.Code, answer.Body.String())
		var records []held.Record
		require.NoError(t, json.Unmarshal(answer.Body.Bytes(), &records))
		require.Len(t, records, 3)
	case "gauge":
		_, err := p.TryHeld(t.Context())
		require.NoError(t, err)
		require.Equal(t, int64(1), intaketest.Count(p.Metrics, held.HeldMetric, map[string]string{"route": string(delivery.GitHub)}))
		require.Equal(t, int64(2), intaketest.Count(p.Metrics, held.HeldMetric, map[string]string{"route": string(delivery.Slack)}))
	case "reclaim":
		deleted, err := p.Reclaim(t.Context())
		require.Error(t, err, "an invalid held key cannot authorize reclaim")
		require.Zero(t, deleted)
		_, _, err = store.NamesObject(t.Context(), bus.IntakeHeldFenceKey, "unused")
		require.Error(t, err, "fence is not a held record key")
		named, rev, err := store.NamesObject(t.Context(), absentBodyKey, "unused")
		require.NoError(t, err, "absent valid Slack body-token key is not an invalid-token error")
		require.False(t, named)
		require.Zero(t, rev)
	default:
		t.Fatalf("unclassified held-key reader %q", reader)
	}
	lines := logtest.JSONLines(t, rig.Logs.String())
	for _, key := range invalid {
		if reader == "reclaim" && strings.Count(key, ".") != 1 {
			continue
		}
		_, logged := logtest.LineWhere(lines, func(line map[string]any) bool {
			return line["level"] == "ERROR" && line["key"] == key && strings.Contains(strings.ToLower(line["msg"].(string)), "token")
		})
		require.True(t, logged, "%s did not log an invalid-token ERROR naming %s: %s", reader, key, rig.Logs.String())
	}
	for _, line := range lines {
		require.False(t, line["level"] == "ERROR" && line["key"] == bus.IntakeHeldFenceKey,
			"the unread fence is not an invalid-token ERROR: %v", line)
		require.False(t, line["level"] == "ERROR" && line["key"] == absentBodyKey,
			"an absent valid Slack body-token key is not an invalid-token ERROR: %v", line)
	}
	require.NoError(t, rig.Conn.Flush())
	count, _, err := calls.Pending()
	require.NoError(t, err)
	for range count {
		msg, err := calls.NextMsgWithContext(testwait.Context(t))
		require.NoError(t, err)
		if msg.Subject != "$JS.API.STREAM.MSG.GET.KV_"+bus.IntakeHeldBucket {
			continue
		}
		var request struct {
			LastBySubject string `json:"last_by_subj"`
		}
		require.NoError(t, json.Unmarshal(msg.Data, &request))
		for _, key := range append(invalid, bus.IntakeHeldFenceKey) {
			require.NotEqual(t, "$KV."+bus.IntakeHeldBucket+"."+key, request.LastBySubject, "%s read %s", reader, key)
		}
	}
}
