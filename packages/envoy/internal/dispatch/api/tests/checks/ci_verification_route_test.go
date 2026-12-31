//go:build testhooks

package checks_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/cievidence"
	"github.com/cybermonklabs/legion/packages/envoy/cirecord"
	"github.com/cybermonklabs/legion/packages/envoy/envoybus/envoybustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/testnatsstream"
)

type countedCIStamps struct {
	reader *cirecord.Reader
	calls  atomic.Int64
}

func (records *countedCIStamps) Stamp(ctx context.Context, owner, repo, number, sha string) (core.CIStamp, bool, error) {
	records.calls.Add(1)
	state, found, err := records.reader.Head(ctx, owner, repo, number, sha)
	if err != nil || !found {
		return core.CIStamp{}, false, err
	}
	return core.CIStamp{VerifiedRev: state.VerifiedRev, VerifiedStream: state.VerifiedStream}, true, nil
}

type ciVerificationRig struct {
	*testserver.PrivateProjectRig
	client *envoybustest.Client
	bucket envoybustest.KeyValue
	reader *countedCIStamps
	issue  string
}

func newCIVerificationRig(t *testing.T, serving testserver.TestServerOptions) *ciVerificationRig {
	t.Helper()
	uri := testnats.URL(t)
	envoybustest.ProvisionStream(t, []string{uri}, testnatsstream.Settings{})
	client := envoybustest.HeldClient(t, uri, envoybustest.WithEnvironment(func(string) (string, bool) { return "", false }))
	bucket := envoybustest.OpenTestBucket(t, client, natsgo.KeyValueConfig{
		Bucket: cievidence.BucketName, Storage: natsgo.MemoryStorage, History: 1,
	})
	reader, err := cirecord.OpenReader(client.Connection(), client.JS())
	if err != nil {
		t.Fatalf("open the CI head reader: %v", err)
	}
	counted := &countedCIStamps{reader: reader}
	serving.CiStamps = counted
	rig := &ciVerificationRig{
		PrivateProjectRig: testserver.NewPrivateProjectRig(t, serving), client: client, bucket: bucket, reader: counted,
	}
	rig.Broker.Says(ciVerificationReadToken, apitest.ReadOnlyToken(rig.Caller.Jkt))
	testserver.SetDefaultRepository(t, rig.Handler, apitest.BrokerTestProject, "acme/widgets")
	rig.issue = rig.PrivateProjectRig.Issue(t, apitest.BrokerTestProject, "Read CI verification", nil)
	return rig
}

const ciVerificationReadToken = "ci-verification-read-only-token"

func (rig *ciVerificationRig) Put(t *testing.T, head cirecord.State) {
	t.Helper()
	encoded, err := json.Marshal(head)
	if err != nil {
		t.Fatalf("encode a CI head record: %v", err)
	}
	rig.putRaw(t, cirecord.Key(head.Owner, head.Repo, head.Number, head.SHA), encoded)
}

func (rig *ciVerificationRig) putRaw(t *testing.T, key string, value []byte) {
	t.Helper()
	if _, err := rig.bucket.PutWithin(testwait.Context(t), key, value); err != nil {
		t.Fatalf("seed CI key %s: %v", key, err)
	}
}

func (rig *ciVerificationRig) Read(t *testing.T, version, issue string, head cirecord.State) *httptest.ResponseRecorder {
	t.Helper()
	return rig.Send(t, ciVerificationReadToken, http.MethodGet, apitest.CiVerificationPath(version, issue, head), nil)
}

func requireCIStamp(t *testing.T, response *httptest.ResponseRecorder, revision, stream string) {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("read CI verification: status=%d body=%s, want 200", response.Code, response.Body.String())
	}
	answer := apitest.DecodeBody[map[string]json.RawMessage](t, response)
	if len(answer) != 2 || string(answer["verified_rev"]) != `"`+revision+`"` || string(answer["verified_stream"]) != `"`+stream+`"` {
		t.Fatalf("CI verification body=%s, want only the decimal strings verified_rev=%q verified_stream=%q", response.Body.String(), revision, stream)
	}
}

func requireNoCIStamp(t *testing.T, what string, response *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	answer := apitest.DecodeBody[map[string]json.RawMessage](t, response)
	var gotCode string
	if err := json.Unmarshal(answer["code"], &gotCode); err != nil {
		t.Fatalf("%s: decode the CI verification refusal: status=%d body=%s: %v", what, response.Code, response.Body.String(), err)
	}
	if response.Code != status || gotCode != code || answer["verified_rev"] != nil || answer["verified_stream"] != nil {
		t.Fatalf("%s: status=%d body=%s, want %d %s with no stamp", what, response.Code, response.Body.String(), status, code)
	}
}

func TestCIVerificationReadsTheStampOfASHA256Head(t *testing.T) {
	t.Parallel()
	rig := newCIVerificationRig(t, testserver.TestServerOptions{})
	head := apitest.CiVerificationHead()
	head.SHA = strings.Repeat("c7", 32)
	rig.Put(t, head)
	for _, version := range []string{"v1", "v2"} {
		requireCIStamp(t, rig.Read(t, version, rig.issue, head), "18446744073709551615", "9007199254740993")
	}
}

func TestCIVerificationReturnsExactDecimalStamps(t *testing.T) {
	t.Parallel()
	rig := newCIVerificationRig(t, testserver.TestServerOptions{})
	apitest.SeedExec(t, rig.Database, "a finished issue that still authorizes reads", `update issues set status = 'done', closed_at = now() where key = $1`, rig.issue)
	for _, row := range []struct {
		revision uint64
		stream   int64
		wantRev  string
		wantID   string
	}{
		{18446744073709551615, 9007199254740993, "18446744073709551615", "9007199254740993"},
		{9007199254740995, 1795305734588519172, "9007199254740995", "1795305734588519172"},
		{0, 0, "0", "0"},
	} {
		head := apitest.CiVerificationHead()
		head.VerifiedRev, head.VerifiedStream = row.revision, row.stream
		rig.Put(t, head)
		for _, version := range []string{"v1", "v2"} {
			requireCIStamp(t, rig.Read(t, version, rig.issue, head), row.wantRev, row.wantID)
		}
	}
	head := apitest.CiVerificationHead()
	head.Owner, head.Repo = strings.ToLower(head.Owner), strings.ToLower(head.Repo)
	for _, version := range []string{"v1", "v2"} {
		requireNoCIStamp(t, version+" another casing of the repository", rig.Read(t, version, rig.issue, head), http.StatusNotFound, "NOT_FOUND")
	}
}

func TestCIVerificationAuthorizesBeforeReadingCI(t *testing.T) {
	t.Parallel()
	rig := newCIVerificationRig(t, testserver.TestServerOptions{})
	head := apitest.CiVerificationHead()
	rig.Put(t, head)
	hidden := rig.PrivateProjectRig.Issue(t, apitest.PrivateTestProject, "A private CI repository", map[string]any{"repo": "acme/widgets"})
	other := rig.PrivateProjectRig.Issue(t, apitest.BrokerTestProject, "A different CI repository", map[string]any{"repo": "acme/other"})
	rig.MakePrivate(t)

	for _, version := range []string{"v1", "v2"} {
		requireCIStamp(t, rig.Read(t, version, rig.issue, head), "18446744073709551615", "9007199254740993")
		var missingBody string
		for _, issue := range []string{apitest.MissingIssue, hidden, other} {
			before := rig.reader.calls.Load()
			response := rig.Read(t, version, issue, head)
			requireNoCIStamp(t, version+" issue "+issue, response, http.StatusNotFound, "NOT_FOUND")
			if rig.reader.calls.Load() != before {
				t.Errorf("%s read the CI backend before refusing issue %s", version, issue)
			}
			if issue == apitest.MissingIssue {
				missingBody = response.Body.String()
			} else if response.Body.String() != missingBody {
				t.Errorf("%s issue %s answers %s, want missing issue's %s", version, issue, response.Body.String(), missingBody)
			}
		}
		before := rig.reader.calls.Load()
		anonymous := rig.Serve(apitest.BrokerRequest(t, http.MethodGet, apitest.CiVerificationPath(version, rig.issue, head), nil, "", ""))
		if anonymous.Code != http.StatusUnauthorized || rig.reader.calls.Load() != before || strings.Contains(anonymous.Body.String(), "verified_") {
			t.Errorf("%s anonymous read: status=%d body=%s, CI calls before=%d after=%d", version, anonymous.Code, anonymous.Body.String(), before, rig.reader.calls.Load())
		}
		privateRead := rig.Send(t, apitest.NamingToken, http.MethodGet, apitest.CiVerificationPath(version, hidden, head), nil)
		requireCIStamp(t, privateRead, "18446744073709551615", "9007199254740993")
	}
}

func TestCIVerificationWithoutReaderStillAuthorizesBeforeFailing(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	rig.Broker.Says(ciVerificationReadToken, apitest.ReadOnlyToken(rig.Caller.Jkt))
	testserver.SetDefaultRepository(t, rig.Handler, apitest.BrokerTestProject, "acme/widgets")
	issue := rig.Issue(t, apitest.BrokerTestProject, "Read CI verification without NATS", nil)
	hidden := rig.Issue(t, apitest.PrivateTestProject, "A private CI repository", map[string]any{"repo": "acme/widgets"})
	rig.MakePrivate(t)
	for _, version := range []string{"v1", "v2"} {
		response := rig.Send(t, ciVerificationReadToken, http.MethodGet, apitest.CiVerificationPath(version, hidden, apitest.CiVerificationHead()), nil)
		requireNoCIStamp(t, version+" a hidden issue", response, http.StatusNotFound, "NOT_FOUND")
		response = rig.Send(t, ciVerificationReadToken, http.MethodGet, apitest.CiVerificationPath(version, issue, apitest.CiVerificationHead()), nil)
		requireNoCIStamp(t, version+" a visible issue", response, http.StatusInternalServerError, "INTERNAL")
	}
}

func TestCIVerificationUsesTheIssuesNearestRepository(t *testing.T) {
	t.Parallel()
	rig := newCIVerificationRig(t, testserver.TestServerOptions{})
	head := apitest.CiVerificationHead()
	rig.Put(t, head)
	parent := rig.PrivateProjectRig.Issue(t, apitest.BrokerTestProject, "A repository ancestor", map[string]any{"repo": "acme/widgets"})
	child := rig.PrivateProjectRig.Issue(t, apitest.BrokerTestProject, "An inherited CI repository", map[string]any{"parent": parent})
	testserver.SetDefaultRepository(t, rig.Handler, apitest.BrokerTestProject, "acme/other")
	for _, version := range []string{"v1", "v2"} {
		requireCIStamp(t, rig.Read(t, version, child, head), "18446744073709551615", "9007199254740993")
		before := rig.reader.calls.Load()
		projectDefault := head
		projectDefault.Repo = "other"
		requireNoCIStamp(t, version+" the project's default repository", rig.Read(t, version, child, projectDefault), http.StatusNotFound, "NOT_FOUND")
		if rig.reader.calls.Load() != before {
			t.Fatalf("%s read CI under the project's default in place of the issue's nearest repository", version)
		}
	}
}

func TestCIVerificationDistinguishesMissingAndFailedReads(t *testing.T) {
	t.Parallel()
	rig := newCIVerificationRig(t, testserver.TestServerOptions{})
	head := apitest.CiVerificationHead()
	key := cirecord.Key(head.Owner, head.Repo, head.Number, head.SHA)
	encoded, err := json.Marshal(head)
	if err != nil {
		t.Fatal(err)
	}
	rig.putRaw(t, "verify."+key, encoded)
	for _, version := range []string{"v1", "v2"} {
		requireNoCIStamp(t, version+" a verify request alone", rig.Read(t, version, rig.issue, head), http.StatusNotFound, "NOT_FOUND")
	}
	wrong := head
	wrong.SHA = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	wrongJSON, err := json.Marshal(wrong)
	if err != nil {
		t.Fatal(err)
	}
	overflowed := head
	overflowed.Overflowed = true
	overflowedJSON, err := json.Marshal(overflowed)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name string
		body []byte
	}{
		{"malformed JSON", []byte(`{`)},
		{"another head", wrongJSON},
		{"overflowed record", overflowedJSON},
		{"overflowed revision", []byte(strings.Replace(string(encoded), "18446744073709551615", "18446744073709551616", 1))},
		{"overflowed stream", []byte(strings.Replace(string(encoded), "9007199254740993", "9223372036854775808", 1))},
	} {
		rig.putRaw(t, key, row.body)
		for _, version := range []string{"v1", "v2"} {
			requireNoCIStamp(t, version+" "+row.name, rig.Read(t, version, rig.issue, head), http.StatusInternalServerError, "INTERNAL")
		}
	}
	rig.Put(t, head)
	requireCIStamp(t, rig.Read(t, "v1", rig.issue, head), "18446744073709551615", "9007199254740993")
	envoybustest.Close(t, rig.client)
	for _, version := range []string{"v1", "v2"} {
		requireNoCIStamp(t, version+" a closed bus", rig.Read(t, version, rig.issue, head), http.StatusInternalServerError, "INTERNAL")
	}
}

func TestCIVerificationFailsClosedOnAuthorizationReadErrors(t *testing.T) {
	t.Parallel()
	for _, column := range []struct{ table, name string }{
		{"projects", "visibility"},
		{"issues", "project_key"},
		{"issues", "repo"},
	} {
		t.Run(column.table+"."+column.name, func(t *testing.T) {
			t.Parallel()
			rig := newCIVerificationRig(t, testserver.TestServerOptions{})
			head := apitest.CiVerificationHead()
			rig.Put(t, head)
			apitest.SeedExec(t, rig.Database, "make the authorization column unreadable",
				fmt.Sprintf("alter table %s rename column %s to ci_verification_unread", column.table, column.name))
			for _, version := range []string{"v1", "v2"} {
				before := rig.reader.calls.Load()
				requireNoCIStamp(t, version+" "+column.table+"."+column.name+" unreadable", rig.Read(t, version, rig.issue, head), http.StatusInternalServerError, "INTERNAL")
				if rig.reader.calls.Load() != before {
					t.Fatalf("%s read CI after authorization failed", version)
				}
			}
			apitest.SeedExec(t, rig.Database, "restore the authorization column",
				fmt.Sprintf("alter table %s rename column ci_verification_unread to %s", column.table, column.name))
			requireCIStamp(t, rig.Read(t, "v2", rig.issue, head), "18446744073709551615", "9007199254740993")
		})
	}
}

func TestCIVerificationRejectsMutationsWithoutChangingCI(t *testing.T) {
	t.Parallel()
	rig := newCIVerificationRig(t, testserver.TestServerOptions{})
	head := apitest.CiVerificationHead()
	rig.Put(t, head)
	key := cirecord.Key(head.Owner, head.Repo, head.Number, head.SHA)
	rig.putRaw(t, "verify."+key, []byte(`{"requested_at":42}`))
	before := rig.ciState(t)
	for _, version := range []string{"v1", "v2"} {
		requireCIStamp(t, rig.Read(t, version, rig.issue, head), "18446744073709551615", "9007199254740993")
		for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
			reads := rig.reader.calls.Load()
			response := rig.Send(t, apitest.ScopedToken, method, apitest.CiVerificationPath(version, rig.issue, head), map[string]string{"verified_rev": "0", "verified_stream": "0"})
			if response.Code < 400 || response.Code >= 500 || rig.reader.calls.Load() != reads {
				t.Errorf("%s %s: status=%d body=%s, CI calls %d -> %d, want refusal and no CI read", method, version, response.Code, response.Body.String(), reads, rig.reader.calls.Load())
			}
		}
	}
	if after := rig.ciState(t); after != before {
		t.Fatalf("CI state changed from %s to %s after reads or mutation attempts", before, after)
	}
}

func (rig *ciVerificationRig) ciState(t *testing.T) string {
	t.Helper()
	info, err := rig.client.JS().StreamInfo("KV_"+cievidence.BucketName, natsgo.Context(testwait.Context(t)))
	if err != nil {
		t.Fatalf("read the CI bucket's state: %v", err)
	}
	return fmt.Sprintf("messages=%d last=%d bytes=%d consumers=%d", info.State.Msgs, info.State.LastSeq, info.State.Bytes, info.State.Consumers)
}
