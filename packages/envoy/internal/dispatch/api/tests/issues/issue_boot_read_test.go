//go:build testhooks

package issues_test

import (
	"bytes"
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func TestTheBootReadAnswersWhatTheFullReadAnswers(t *testing.T) {
	t.Parallel()
	counter := &testserver.RoundTrips{}
	options, database := testserver.TracedIssueReadOptions(t, counter)
	rig := testserver.NewBrokerTokenRigOn(t, options)
	ctx := context.Background()

	if created := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v2/projects", map[string]string{
		"key": "BOOT", "name": "Boot Read",
	}, "alice"); created.Code != http.StatusCreated {
		t.Fatalf("create project BOOT: status=%d body=%s", created.Code, created.Body.String())
	}
	for _, statement := range []string{
		`insert into architecture_sources (project_key, id, repo, branch, installation_id, created_by)
			values ('BOOT', 1, 'acme/arch', 'main', 1, '{"kind":"system","id":"test"}')`,
		`insert into architecture_snapshots (id, project_key, commit, files) values (910, 'BOOT', 'c1', '{}')`,
		`insert into components (project_key, id, title, prose, parent, snapshot_id, source_id) values
			('BOOT', 'platform', 'The platform', '', null, 910, 1),
			('BOOT', 'api', 'Public API', '', 'platform', 910, 1)`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("seed components: %v", err)
		}
	}

	createIssue := func(body map[string]any) model.Issue {
		t.Helper()
		body["project"] = "BOOT"
		body["force"] = true
		resp := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues", body, "alice")
		if resp.Code != http.StatusCreated {
			t.Fatalf("create issue %v: status=%d body=%s", body["title"], resp.Code, resp.Body.String())
		}
		return apitest.DecodeBody[model.Issue](t, resp)
	}

	parent := createIssue(map[string]any{
		"title":      "Parent issue",
		"priority":   2,
		"components": map[string]any{"mode": "explicit", "ids": []string{"platform"}},
	})
	child := createIssue(map[string]any{
		"title":          "Boot read subject",
		"parent":         parent.Key,
		"external_links": []map[string]string{{"url": "https://example.invalid/boot", "label": "Boot"}},
	})
	apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+child.Key, "notes.md", "# Notes\n\nBoot read.\n")
	_ = createIssue(map[string]any{"title": "Grandchild", "parent": child.Key})
	other := createIssue(map[string]any{"title": "Other issue"})
	if resp := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+child.Key+"/comments",
		map[string]any{"body": "Advance last_seq on child."}, "alice"); resp.Code != http.StatusCreated {
		t.Fatalf("post comment on %s: status=%d body=%s", child.Key, resp.Code, resp.Body.String())
	}

	compareOK := func(t *testing.T, key string) (boot, full map[string]json.RawMessage, lastSeq int) {
		t.Helper()
		bootResp := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, issueRowReadPath(key), nil, "alice")
		fullResp := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v2/issues/"+key, nil, "alice")
		if bootResp.Code != http.StatusOK || fullResp.Code != http.StatusOK {
			t.Fatalf("%s: boot=%d (%s) full=%d (%s), want 200 in both",
				key, bootResp.Code, bootResp.Body.String(), fullResp.Code, fullResp.Body.String())
		}
		boot = apitest.DecodeBody[map[string]json.RawMessage](t, bootResp)
		full = apitest.DecodeBody[map[string]json.RawMessage](t, fullResp)
		if _, has := boot["artifacts"]; has {
			t.Errorf("%s: boot read carried artifacts: %s", key, boot["artifacts"])
		}
		if _, has := full["artifacts"]; !has {
			t.Errorf("%s: full read lacked artifacts", key)
		}
		for _, member := range slices.Sorted(maps.Keys(full)) {
			if member == "artifacts" {
				continue
			}
			got, held := boot[member]
			if !held || !bytes.Equal(got, full[member]) {
				t.Errorf("%s: member %s differs: boot=%s (held=%t) full=%s", key, member, got, held, full[member])
			}
		}
		for _, member := range slices.Sorted(maps.Keys(boot)) {
			if _, held := full[member]; !held {
				t.Errorf("%s: boot read carried extra member %s=%s", key, member, boot[member])
			}
		}
		if err := json.Unmarshal(boot["last_seq"], &lastSeq); err != nil {
			t.Fatalf("%s: decode last_seq %s: %v", key, boot["last_seq"], err)
		}
		return boot, full, lastSeq
	}

	t.Run("readable issue and appended event", func(t *testing.T) {
		_, _, seqBefore := compareOK(t, child.Key)
		if resp := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+child.Key+"/comments",
			map[string]any{"body": "Move last_seq by one."}, "alice"); resp.Code != http.StatusCreated {
			t.Fatalf("append event via comment: status=%d body=%s", resp.Code, resp.Body.String())
		}
		_, _, seqAfter := compareOK(t, child.Key)
		if seqAfter != seqBefore+1 {
			t.Errorf("last_seq moved from %d to %d after one appended event, want %d", seqBefore, seqAfter, seqBefore+1)
		}
	})

	t.Run("ancestor priority and components change", func(t *testing.T) {
		beforeBoot, _, _ := compareOK(t, child.Key)
		if resp := apitest.DispatchRequest(t, rig.Handler, http.MethodPatch, "/api/v1/issues/"+parent.Key, map[string]any{
			"priority":   1,
			"components": map[string]any{"mode": "explicit", "ids": []string{"api"}},
		}, "alice"); resp.Code != http.StatusOK {
			t.Fatalf("patch ancestor %s: status=%d body=%s", parent.Key, resp.Code, resp.Body.String())
		}
		afterBoot, _, _ := compareOK(t, child.Key)
		if bytes.Equal(beforeBoot["resolved_priority"], afterBoot["resolved_priority"]) {
			t.Errorf("resolved_priority did not change after ancestor patch: %s", afterBoot["resolved_priority"])
		}
		if bytes.Equal(beforeBoot["components"], afterBoot["components"]) {
			t.Errorf("components did not change after ancestor patch: %s", afterBoot["components"])
		}
	})

	t.Run("two issues with differing last_seq", func(t *testing.T) {
		_, _, childSeq := compareOK(t, child.Key)
		_, _, otherSeq := compareOK(t, other.Key)
		if childSeq == otherSeq {
			t.Fatalf("test setup: %s and %s have the same last_seq %d, want them to differ", child.Key, other.Key, childSeq)
		}
	})

	t.Run("no credential", func(t *testing.T) {
		bootResp := httptest.NewRecorder()
		rig.Handler.ServeHTTP(bootResp, httptest.NewRequest(http.MethodGet, issueRowReadPath(child.Key), nil))
		fullResp := httptest.NewRecorder()
		rig.Handler.ServeHTTP(fullResp, httptest.NewRequest(http.MethodGet, "/api/v2/issues/"+child.Key, nil))
		bootCode, _ := testserver.RefusalOf(t, bootResp)
		fullCode, _ := testserver.RefusalOf(t, fullResp)
		if bootResp.Code != http.StatusUnauthorized || bootResp.Code != fullResp.Code || bootCode != fullCode {
			t.Errorf("no credential: boot=%d %s, full=%d %s; want matching 401 refusal",
				bootResp.Code, bootCode, fullResp.Code, fullCode)
		}
	})

	t.Run("read-only token carrying a cut", func(t *testing.T) {
		caller := testserver.NewBrokerCaller(t)
		cut := apitest.DatabaseCut(t, rig.Database)
		apitest.AwaitDatabasePast(t, rig.Database, cut.Time())
		apitest.AsOfWrite(t, rig.Handler, http.MethodPatch, "/api/v1/issues/"+child.Key, map[string]any{"title": "Renamed after the cut"}, "alice")
		const cutToken = "boot-read-cut-token"
		testserver.SayCutToken(t, rig, caller, cutToken, cut)
		bootResp := rig.Serve(caller.Presenting(t, http.MethodGet, issueRowReadPath(child.Key), cutToken, nil))
		fullResp := rig.Serve(caller.Presenting(t, http.MethodGet, "/api/v2/issues/"+child.Key, cutToken, nil))
		for name, resp := range map[string]*httptest.ResponseRecorder{"boot": bootResp, "full": fullResp} {
			if resp.Code != http.StatusOK || resp.Header().Get(contracts.DispatchAsOfHeader) != cut.String() {
				t.Fatalf("cut token, the %s read: %d %s, want 200 as of %s", name, resp.Code, resp.Body.String(), cut)
			}
		}
		if named := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, testserver.WithAsOf(t, "/api/v2/issues/"+child.Key, cut), nil, "alice"); !bytes.Equal(named.Body.Bytes(), fullResp.Body.Bytes()) {
			t.Errorf("as_of answers %d %s, want what the token's cut answers, %s", named.Code, named.Body.String(), fullResp.Body.String())
		}
		boot := apitest.DecodeBody[map[string]json.RawMessage](t, bootResp)
		full := apitest.DecodeBody[map[string]json.RawMessage](t, fullResp)
		if string(full["title"]) != `"Boot read subject"` {
			t.Errorf("cut token: the title is %s, want the one of the cut", full["title"])
		}
		if _, held := full["artifacts"]; !held {
			t.Errorf("cut token: the full read holds no artifacts: %s", fullResp.Body.String())
		}
		delete(full, "artifacts")
		if !maps.EqualFunc(boot, full, func(a, b json.RawMessage) bool { return bytes.Equal(a, b) }) {
			t.Errorf("cut token: the boot read answers %s, want the full read's own fields, %s", bootResp.Body.String(), fullResp.Body.String())
		}
	})

	t.Run("unknown key", func(t *testing.T) {
		bootResp := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, issueRowReadPath("BOOT-9999"), nil, "alice")
		fullResp := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v2/issues/BOOT-9999", nil, "alice")
		bootCode, _ := testserver.RefusalOf(t, bootResp)
		fullCode, _ := testserver.RefusalOf(t, fullResp)
		if bootResp.Code != http.StatusNotFound || fullResp.Code != http.StatusNotFound ||
			bootCode != apicode.IssueNotFound.Name() || fullCode != apicode.IssueNotFound.Name() {
			t.Errorf("unknown key: boot=%d %s, full=%d %s; want 404 %s in both",
				bootResp.Code, bootCode, fullResp.Code, fullCode, apicode.IssueNotFound.Name())
		}
	})
}
