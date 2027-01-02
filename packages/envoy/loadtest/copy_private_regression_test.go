package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/textversions"
	"github.com/sjawhar/envoy/internal/dispatch/textversions/filltest"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/testwait"
)

func copyTestRequest(t *testing.T, handler http.Handler, method, path, body string) []byte {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Dispatch-User", "alice")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK && rec.Code != http.StatusCreated {
		t.Fatalf("%s %s -> %d: %s", method, path, rec.Code, rec.Body.String())
	}
	if strings.Contains(path, "as_of=") && rec.Header().Get(contracts.DispatchAsOfHeader) == "" {
		t.Fatalf("%s %s answered no %s, so it read the present", method, path, contracts.DispatchAsOfHeader)
	}
	return rec.Body.Bytes()
}

func grantCopyTestReader(t *testing.T, ctx context.Context, pool *store.Pool, projects []string) {
	t.Helper()
	if _, err := pool.Exec(ctx, `insert into project_access (project_key, principal_kind, principal, added_by)
		select p, 'person', 'alice', '{"kind":"user","id":"alice"}'::jsonb from unnest($1::text[]) p on conflict do nothing`, projects); err != nil {
		t.Fatalf("list alice on %v: %v", projects, err)
	}
}

func copySpecOf(t *testing.T, ctx context.Context, pool *store.Pool, issueKey string) string {
	t.Helper()
	var spec string
	if err := pool.QueryRow(ctx, `select id::text from artifacts where issue_key = $1 and is_primary`, issueKey).Scan(&spec); err != nil {
		t.Fatalf("read the spec of %s: %v", issueKey, err)
	}
	return spec
}

// TestTheCopyKeepsAPrivateIssuesRelationshipsAtACut writes, through the server, a private
// project's issue 4 whose parent is issue 1, which holds priority 2, and which issues 2 and 3
// block, and gives it the key-shaped title SECRETPRS-77. Its issue.updated payload also gets an
// untyped object holding parent and needs, and the issue a loadtest.prose_probe event whose top
// level holds them, each naming SECRETPRS-77. After the copy at multiple 2 the newest
// issue.updated of the copy's issue 4 and of its replica, issue 8, names its own parent, blockers
// and ancestors as model.IssueEventPayload reads them; each is then moved off its parent and
// blockers, and GET /api/v1/issues/{key}?as_of= at a cut before the move, which reads the issue from
// its payloads (asof's issues and issue_links shadows), answers its parent and blockers with the
// parent's priority, as the issue stood. No event of the copy holds SECRETPRS-77: a key-shaped
// string in prose and in an untyped parent or needs is replaced.
func TestTheCopyKeepsAPrivateIssuesRelationshipsAtACut(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	const prose = "SECRETPRS-77"
	t.Run("write", func(t *testing.T) {
		handler := newCopyTestServer(t, database)
		copyTestPost(t, handler, "/api/v1/projects", `{"key":"PRIVR","name":"Relationships"}`)
		for _, title := range copySmallTitles {
			copyTestPost(t, handler, "/api/v1/issues", `{"project":"PRIVR","title":"`+title+`"}`)
		}
		copyTestRequest(t, handler, http.MethodPatch, "/api/v1/issues/PRIVR-1", `{"priority":2}`)
		copyTestRequest(t, handler, http.MethodPatch, "/api/v1/issues/PRIVR-4",
			`{"parent":"PRIVR-1","blocked_by":["PRIVR-2","PRIVR-3"],"title":"`+prose+`"}`)
	})
	if t.Failed() {
		t.FailNow()
	}
	for _, stmt := range []string{
		`update events set payload = payload || '{"untyped":{"parent":"` + prose + `","needs":["` + prose + `"]}}'::jsonb
			where issue_key = 'PRIVR-4' and type = 'issue.updated'`,
		`insert into events (issue_key, seq, type, actor, payload, notify)
			values ('PRIVR-4', 1000, 'loadtest.prose_probe', '{"kind":"user","id":"alice"}', '{"parent":"` + prose + `","needs":["` + prose + `"]}', false)`,
		`update projects set visibility = 'private' where key = 'PRIVR'`,
	} {
		if _, err := database.Pool.Exec(ctx, stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	rec, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{
		Multiple: 2, PrivateProjects: []string{}, SkipMigrate: true, RecoveryPoint: time.Now().UTC(),
	})
	if err != nil {
		t.Fatalf("copyDatabase: %v", err)
	}
	if len(rec.PrivateProjects) != 1 || rec.PrivateProjects[0] == "PRIVR" {
		t.Fatalf("the copy's record names the private projects %v, want PRIVR's new key alone", rec.PrivateProjects)
	}
	project := rec.PrivateProjects[0]
	grantCopyTestReader(t, ctx, database.Pool, rec.PrivateProjects)
	var cut time.Time
	if err := database.Pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&cut); err != nil {
		t.Fatal(err)
	}
	t.Run("read the copy", func(t *testing.T) {
		handler := newCopyTestServer(t, database)
		for _, first := range []int{1, 5} {
			key := func(n int) string { return fmt.Sprintf("%s-%d", project, first+n-1) }
			child, parent, blockers := key(4), key(1), []string{key(2), key(3)}
			var raw []byte
			if err := database.Pool.QueryRow(ctx, `select payload from events where issue_key = $1 and type = 'issue.updated' order by seq desc limit 1`, child).Scan(&raw); err != nil {
				t.Fatalf("read the newest issue.updated of %s: %v", child, err)
			}
			var payload model.IssueEventPayload
			if err := json.Unmarshal(raw, &payload); err != nil {
				t.Fatalf("decode the newest issue.updated of %s: %v", child, err)
			}
			if payload.Parent == nil || *payload.Parent != parent || payload.PriorityFrom == nil || *payload.PriorityFrom != parent ||
				!slices.Equal(payload.BlockedBy, blockers) || !slices.Equal(payload.Needs, blockers) || !slices.Equal(payload.Ancestors, []string{parent}) {
				t.Errorf("the newest issue.updated of %s names parent %v, priority_from %v, blocked_by %v, needs %v and ancestors %v; want %s, %s, %v, %v and [%s]",
					child, payload.Parent, payload.PriorityFrom, payload.BlockedBy, payload.Needs, payload.Ancestors, parent, parent, blockers, blockers, parent)
			}
			copyTestRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+child, `{"parent":null,"blocked_by":[]}`)
			raw = copyTestRequest(t, handler, http.MethodGet, "/api/v1/issues/"+child+"?as_of="+url.QueryEscape(cut.UTC().Format(time.RFC3339Nano)), "")
			var issue model.Issue
			if err := json.Unmarshal(raw, &issue); err != nil {
				t.Fatalf("decode %s at the cut: %v", child, err)
			}
			if issue.Parent == nil || *issue.Parent != parent || issue.PriorityFrom == nil || *issue.PriorityFrom != parent ||
				!slices.Equal(issue.BlockedBy, blockers) || !slices.Equal(issue.Needs, blockers) {
				t.Errorf("%s at the cut reads parent %v, priority_from %v, blocked_by %v and needs %v; want %s, %s, %v and %v",
					child, issue.Parent, issue.PriorityFrom, issue.BlockedBy, issue.Needs, parent, parent, blockers, blockers)
			}
		}
	})
	var held int
	if err := database.Pool.QueryRow(ctx, `select count(*) from events where strpos(payload::text, $1) > 0`, prose).Scan(&held); err != nil {
		t.Fatal(err)
	}
	if held != 0 {
		t.Errorf("%d events of the copy still hold %q, a key-shaped string in prose or in an untyped parent or needs", held, prose)
	}
}

// TestTheCopyKeepsCopiedDeltaVersionsSearchableAtTheirCut writes, through the server, a spec of a
// private project whose first version holds QuokkaLedgerSentinel and a spec of a public project
// whose first version holds astrolabe, edits each after a cut, and stores each first version as
// the delta its second builds (storeVersionAsDelta). After the copy at multiple 2 and the later
// fills a served copy runs (store.FillDocumentSearch, textversions.FillToHorizon past the cut), a
// keyword search of documents at the cut, where each first version is its document's newest, finds
// the private spec and its replica by a word of the private first version's copied text, and the
// public spec and its replica by astrolabe. Neither the search nor any version's vector finds
// QuokkaLedgerSentinel.
func TestTheCopyKeepsCopiedDeltaVersionsSearchableAtTheirCut(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	const privateWord = "QuokkaLedgerSentinel"
	var private, public string
	t.Run("write", func(t *testing.T) {
		handler := newCopyTestServer(t, database)
		specs := map[string]string{}
		for _, doc := range []struct{ project, words string }{{"PRIVS", privateWord}, {"PUBS", "astrolabe"}} {
			copyTestPost(t, handler, "/api/v1/projects", `{"key":"`+doc.project+`","name":"Delta search"}`)
			copyTestPost(t, handler, "/api/v1/issues", fmt.Sprintf(`{"project":%q,"title":"Delta version search","spec":%q}`,
				doc.project, "# Spec\n\nShared opening line.\n\nThe older line holds "+doc.words+".\n\nShared closing line.\n"))
			specs[doc.project] = copySpecOf(t, ctx, database.Pool, doc.project+"-1")
		}
		var written time.Time
		if err := database.Pool.QueryRow(ctx, `select max(created_at) from artifact_versions`).Scan(&written); err != nil {
			t.Fatal(err)
		}
		testwait.Until(t, "the database's clock to pass the first versions by 200 ms", func() (time.Time, bool) {
			var now time.Time
			if err := database.Pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&now); err != nil {
				t.Fatal(err)
			}
			return now, now.After(written.Add(200 * time.Millisecond))
		})
		for _, doc := range []struct{ project, words string }{{"PRIVS", privateWord}, {"PUBS", "astrolabe"}} {
			copyTestPost(t, handler, "/api/v1/artifacts/"+specs[doc.project]+"/edits",
				`{"ops":[{"op":"replace","find":"The older line holds `+doc.words+`.","with":"The newer line holds plain words."}]}`)
		}
		private, public = specs["PRIVS"], specs["PUBS"]
	})
	if t.Failed() {
		t.FailNow()
	}
	storeVersionAsDelta(t, ctx, database.Pool, private, 1)
	storeVersionAsDelta(t, ctx, database.Pool, public, 1)
	if _, err := database.Pool.Exec(ctx, `update projects set visibility = 'private' where key = 'PRIVS'`); err != nil {
		t.Fatal(err)
	}
	rec, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{
		Multiple: 2, PrivateProjects: []string{}, SkipMigrate: true, RecoveryPoint: time.Now().UTC(),
	})
	if err != nil {
		t.Fatalf("copyDatabase: %v", err)
	}
	grantCopyTestReader(t, ctx, database.Pool, rec.PrivateProjects)
	var cut, edited time.Time
	if err := database.Pool.QueryRow(ctx, `
		select max(created_at) filter (where number = 1) + interval '100 milliseconds', min(created_at) filter (where number = 2)
		from artifact_versions where artifact_id = any($1::uuid[])`, []string{private, public}).Scan(&cut, &edited); err != nil {
		t.Fatal(err)
	}
	if !edited.After(cut) {
		t.Fatalf("the copy's second versions are from %s, not after the cut %s, so no first version is newest at the cut", edited, cut)
	}
	testwait.Until(t, "the keyword table's fill to store a reach at or past the cut "+cut.String(), func() (string, bool) {
		if err := filltest.ToHorizon(ctx, database, events.NewHorizon(database.Pool), versions.HeadForm); err != nil {
			t.Fatalf("fill the keyword table: %v", err)
		}
		var reach *time.Time
		if err := database.Pool.QueryRow(ctx, `select (select reach from public.search_text_versions_fill where id = 1 and rules >= $1)`, store.TextVersionsRules).Scan(&reach); err != nil {
			t.Fatalf("read the keyword table's reach: %v", err)
		}
		return fmt.Sprint(reach), reach != nil && !reach.Before(cut)
	})
	var copiedWord string
	for word := range strings.FieldsFuncSeq(readDeltaVersion(t, ctx, database.Pool, private), func(r rune) bool { return r < 'a' || r > 'z' }) {
		if slices.Contains(scrubWords, word) {
			copiedWord = word
			break
		}
	}
	if copiedWord == "" {
		t.Fatalf("the private first version's copied text holds no whole made-up word to search for")
	}
	handler := newCopyTestServer(t, database)
	search := func(t *testing.T, q string) displaymodel.SearchResponse {
		t.Helper()
		query := url.Values{"q": {q}, "keywords_only": {"true"}, "kind": {"document"}, "as_of": {cut.UTC().Format(time.RFC3339Nano)}}
		var answer displaymodel.SearchResponse
		if err := json.Unmarshal(copyTestRequest(t, handler, http.MethodGet, "/api/v1/search/results?"+query.Encode(), ""), &answer); err != nil {
			t.Fatalf("decode the search for %q at the cut: %v", q, err)
		}
		return answer
	}
	for _, row := range []struct {
		name, q   string
		documents []string
	}{
		{"the private spec and its replica", copiedWord, []string{private, replicaOf(t, ctx, database.Pool, private)}},
		{"the public spec and its replica", "astrolabe", []string{public, replicaOf(t, ctx, database.Pool, public)}},
	} {
		t.Run(row.name, func(t *testing.T) {
			var found []string
			for _, hit := range search(t, row.q).Results {
				found = append(found, hit.ID)
			}
			for _, document := range row.documents {
				if !slices.Contains(found, document) {
					t.Errorf("a search for %q at the cut finds the documents %v, not %s, whose newest version at the cut is a delta", row.q, found, document)
				}
			}
		})
	}
	if leaked := search(t, privateWord); leaked.Total != 0 || len(leaked.Results) != 0 {
		t.Errorf("a search for %q at the cut answers total %d and %d results, want none", privateWord, leaked.Total, len(leaked.Results))
	}
	var vectors int
	if err := database.Pool.QueryRow(ctx, `select count(*) from artifact_versions v where `+versions.SearchOf("v")+` @@ plainto_tsquery('english', $1)`, privateWord).Scan(&vectors); err != nil {
		t.Fatal(err)
	}
	if vectors != 0 {
		t.Errorf("%d version vectors of the copy hold the lexeme of %q", vectors, privateWord)
	}
}

// TestTheIDRuleKeepsTheBytesOfDeclaredBinaryColumns writes a private and a public project's spec
// whose first version is a delta, and gives each form row a text_sha256, a column copy_rules.go
// names among artifact_version_forms' MetaTextCols, that is not its text's, so neither version
// reads. The private one's 32 bytes are the letters of one word that no other row holds. The public
// one's begin with a login that only the private project's user_issue_state holds, and which also
// stands in the bytea content of a dashboard asset, a file of the server's own build whose digest
// stands beside it. After the id rule the private digest is the made-up one of its version and its
// letters are no word the rule replaces. The rule replaces the login, and the public digest and the
// asset still hold their own bytes.
func TestTheIDRuleKeepsTheBytesOfDeclaredBinaryColumns(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	const (
		hash       = "Hashbytesquokkaxxxxxxxxxxxxxxxxx"
		login      = "zorblatt"
		publicHash = login + " xxxxxxxxxxxxxxxxxxxxxxx"
	)
	var spec, publicSpec string
	t.Run("write", func(t *testing.T) {
		handler := newCopyTestServer(t, database)
		spec = writeEditedSpec(t, ctx, handler, database.Pool, "PRIVH", "Shared opening line.", "plain words")
		publicSpec = writeEditedSpec(t, ctx, handler, database.Pool, "PUBH", "Shared opening line.", "plain words")
	})
	if t.Failed() {
		t.FailNow()
	}
	storeVersionAsDelta(t, ctx, database.Pool, spec, 1)
	storeVersionAsDelta(t, ctx, database.Pool, publicSpec, 1)
	for _, stmt := range []string{
		`update artifact_version_forms f set text_sha256 = convert_to('` + hash + `', 'UTF8')
			from artifact_versions v where v.id = f.version_id and v.artifact_id = '` + spec + `'::uuid and v.number = 1`,
		`update artifact_version_forms f set text_sha256 = convert_to('` + publicHash + `', 'UTF8')
			from artifact_versions v where v.id = f.version_id and v.artifact_id = '` + publicSpec + `'::uuid and v.number = 1`,
		`insert into user_issue_state (login, issue_key) values ('` + login + `', 'PRIVH-1')`,
		`insert into dashboard_assets (path, content, size, sha256)
			values ('/loadtest/asset.txt', convert_to('asset of ` + login + `', 'UTF8'), 17, sha256(convert_to('asset of ` + login + `', 'UTF8')))`,
	} {
		if _, err := database.Pool.Exec(ctx, stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	if err := truncateNonKeptTables(ctx, database.Pool); err != nil {
		t.Fatalf("truncateNonKeptTables: %v", err)
	}
	ids, err := scrubPrivateIDs(ctx, database, []string{"PRIVH"}, nil, 7, nil)
	if err != nil {
		t.Fatalf("scrubPrivateIDs: %v", err)
	}
	if image, replaced := ids.words[hash]; replaced {
		t.Errorf("the id rule replaces the letters of a declared hash as a private word, with %q", image)
	}
	if _, replaced := ids.words[login]; !replaced {
		t.Errorf("the id rule has no made-up word for the private login %q", login)
	}
	digest := func(spec string) (version string, sum []byte) {
		t.Helper()
		if err := database.Pool.QueryRow(ctx, `
			select v.id::text, f.text_sha256 from artifact_version_forms f join artifact_versions v on v.id = f.version_id
			where v.artifact_id = $1::uuid and v.number = 1`, spec).Scan(&version, &sum); err != nil {
			t.Fatal(err)
		}
		return version, sum
	}
	if version, sum := digest(spec); !bytes.Equal(sum, copyVersionMaps{seed: 7}.unreadSum(version)) {
		t.Errorf("the digest of the unreadable private version holds %q after the id rule, want the made-up one of its version, since the source's %q confirms a guess of the private text", sum, hash)
	}
	if _, sum := digest(publicSpec); string(sum) != publicHash {
		t.Errorf("the declared hash of the public version holds %q after the id rule, want its bytes %q", sum, publicHash)
	}
	var asset string
	var digested bool
	if err := database.Pool.QueryRow(ctx, `select convert_from(content, 'UTF8'), sha256(content) = sha256 from dashboard_assets where path = '/loadtest/asset.txt'`).Scan(&asset, &digested); err != nil {
		t.Fatal(err)
	}
	if asset != "asset of "+login || !digested {
		t.Errorf("the asset's content reads %q after the id rule, and the digest beside it is that content's: %t; want its own bytes, %q, and true", asset, digested, "asset of "+login)
	}
}
