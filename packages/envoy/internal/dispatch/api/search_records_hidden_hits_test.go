package api

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// A search's record, for a reader who neither made the search nor sees every project: the fields that the search stored,
// those that hold one value whatever it found, and those that hold only the hits this reader sees.
var (
	searchRecordStoredFields = []string{
		"id", "searched_at", "source", "caller_kind", "caller_id", "real_caller", "client", "words", "words_cut", "filters",
		"keywords_only", "page_limit", "page_offset", "pipeline_version",
	}
	searchRecordEmptyFields = map[string]any{
		"total": nil, "fallback_reason": nil, "embedder": nil, "text_version": nil, "embed_us": nil, "http_status": nil,
		"broadened": false, "steps": []any{}, "shape": "", "status": "", "total_us": float64(0), "less_embed_us": float64(0),
	}
	searchRecordHitFields = []string{"results", "opened_hits"}
)

// A field that the record gains is decided for such a reader before it is served: it is in one of the three lists.
func TestEachFieldOfASearchRecordIsDecidedForAReaderWhoMissesAProject(t *testing.T) {
	t.Parallel()
	for _, field := range reflect.VisibleFields(reflect.TypeFor[searchRecordRead]()) {
		if !field.IsExported() {
			continue
		}
		name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
		lists := 0
		if _, emptied := searchRecordEmptyFields[name]; emptied {
			lists++
		}
		for _, list := range [][]string{searchRecordStoredFields, searchRecordHitFields} {
			if slices.Contains(list, name) {
				lists++
			}
		}
		if lists != 1 {
			t.Errorf("the field %q of a search's record is in %d of the lists, want one: can its value tell that a hidden item was found?", name, lists)
		}
	}
}

// signsOfHiddenHits is what in a record, as a reader who misses a project got it, could tell that the search found an item
// they do not see.
func signsOfHiddenHits(got, stored map[string]any) []string {
	var signs []string
	for name, value := range got {
		if empty, emptied := searchRecordEmptyFields[name]; emptied && !reflect.DeepEqual(value, empty) {
			signs = append(signs, fmt.Sprintf("%s is %v", name, value))
		}
		if slices.Contains(searchRecordStoredFields, name) && !reflect.DeepEqual(value, stored[name]) {
			signs = append(signs, fmt.Sprintf("%s is %v and was stored as %v", name, value, stored[name]))
		}
	}
	for index, result := range got["results"].([]any) {
		result := result.(map[string]any)
		if result["rank"] != float64(index+1) {
			signs = append(signs, fmt.Sprintf("the rank %v at place %d", result["rank"], index+1))
		}
		if result["id"] == nil {
			signs = append(signs, fmt.Sprintf("a result at place %d with its rank alone", index+1))
		}
	}
	for _, hit := range got["opened_hits"].([]any) {
		if hit.(map[string]any)["id"] == nil {
			signs = append(signs, "an opened hit with its rank alone")
		}
	}
	return signs
}

// A reader who neither made a search nor sees every project reads its record as if it had found only what they see. Who
// made it, and whoever sees every project, read what the search stored, and so does everybody while nothing is hidden.
func TestASearchRecordTellsNoOutsiderThatItFoundSomethingHidden(t *testing.T) {
	t.Parallel()
	handler, database, deps, _ := newRegisteredTestServer(t, testServerOptions{})
	const limited = "dave@example.com"
	seen := []string{createInteractionIssue(t, handler, "SEEN", "First seen", "").Key}
	for _, title := range []string{"Second seen", "Third seen"} {
		seen = append(seen, asOfIssue(t, handler, map[string]any{"project": "SEEN", "title": title}).Key)
	}
	hidden := createInteractionIssue(t, handler, "HIDDEN", "Hidden", "").Key
	ofTwoProjects, gone := uuid.NewString(), uuid.NewString()
	seedExec(t, database, "a message", `insert into messages (id, issue_key, author, body)
		values ($1::uuid, $2, '{"kind":"user","id":"alice"}', 'Words of two projects.')`, ofTwoProjects, seen[0])
	seedExec(t, database, "the messages' triggers off", `alter table public.messages disable trigger user`)
	seedExec(t, database, "the message's second project", `update messages set target_project_keys = array['HIDDEN'] where id = $1::uuid`, ofTwoProjects)
	seedExec(t, database, "the messages' triggers on", `alter table public.messages enable trigger user`)
	seedExec(t, database, "bob and erin, full members, and dave, a limited one", `insert into people (email, member_kind)
		values ('bob', 'full'), ('erin', 'full'), ($1, 'restricted') on conflict (email) do update set member_kind = excluded.member_kind`, limited)
	accessWrite(t, database, "name dave on SEEN's access list", func(tx pgx.Tx) error {
		_, _, err := access.AddPrincipal(t.Context(), tx, deps.Events, "SEEN", access.PrincipalPerson, limited, model.Actor{Kind: "user", ID: "alice"})
		return err
	})

	const inSeen = `{"projects":["SEEN"],"project_count":1}`
	at := time.Now()
	issues := func(keys ...string) seededSearchRecord {
		return seededSearchRecord{at: at, callerID: "erin", filters: "{}", kinds: slices.Repeat([]string{"issue"}, len(keys)), ids: keys}
	}
	mixed := issues(seen[0], hidden, gone, seen[1], seen[2])
	mixed.kinds[2] = "comment"
	inOne := issues(seen[0], ofTwoProjects, seen[1])
	inOne.filters, inOne.kinds[1] = inSeen, "message"
	byLimited := inOne
	byLimited.callerID = limited
	byToken, byShared := issues(hidden), issues(hidden)
	byToken.callerKind, byShared.callerKind = "token", "shared-token"
	ended := func(status string, keys ...string) seededSearchRecord {
		search := seededSearchRecord{at: at, callerID: "erin", filters: "{}"}
		if len(keys) > 0 {
			search = issues(keys...)
		}
		search.status = status
		return search
	}
	searches := seedSearchRecords(t, database, mixed, issues(seen...), inOne, issues(hidden),
		seededSearchRecord{at: at, callerID: "erin", filters: "{}"}, byToken, byShared, byLimited,
		ended("timed_out", hidden), ended("timed_out"), ended("failed", hidden), ended("failed"))
	withHidden, ofSeen, onlyHidden, empty, shared, ofLimited := searches[0], searches[2], searches[3], searches[4], searches[6], searches[7]
	seedExec(t, database, "each search that found a hit, with a value in each field", `
		update search_records set broadened = true, embedder = 'seeded set', text_version = 3, embed_us = 40, total_us = 15000000,
			fallback_reason = 'meaning_timeout', steps = '[{"name":"display","us":7,"outcome":"ok"}]'
		where cardinality(result_ids) > 0`)
	for id, rank := range map[string]int{hidden: 2, seen[2]: 5} {
		if opened := openHit(t, handler, "/api/v2", withHidden, "erin", uuid.NewString(), map[string]any{"kind": "issue", "id": id, "rank": rank}); opened.Code != http.StatusCreated {
			t.Fatalf("erin opens %s: %d %s", id, opened.Code, opened.Body.String())
		}
	}

	read := func(version, login, filter, value string) map[string]map[string]any {
		t.Helper()
		query := url.Values{"from": {at.UTC().Add(-time.Hour).Format(time.RFC3339Nano)}, "to": {at.UTC().Add(time.Hour).Format(time.RFC3339Nano)}}
		if filter != "" {
			query.Set(filter, value)
		}
		response := dispatchRequest(t, handler, http.MethodGet, version+"/search-records?"+query.Encode(), nil, login)
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s/search-records as %s: %d %s", version, login, response.Code, response.Body.String())
		}
		var page struct {
			Items []map[string]any `json:"items"`
			Total int              `json:"total"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &page); err != nil {
			t.Fatal(err)
		}
		if page.Total != len(page.Items) {
			t.Errorf("%s: %s reads %d records of %s %q and the total %d", version, login, len(page.Items), filter, value, page.Total)
		}
		records := map[string]map[string]any{}
		for _, item := range page.Items {
			records[item["id"].(string)] = item
		}
		return records
	}
	ranks := func(items any) []int {
		found := []int{}
		for _, item := range items.([]any) {
			found = append(found, int(item.(map[string]any)["rank"].(float64)))
		}
		return found
	}

	versions := []string{"/api/v1", "/api/v2"}
	stored := map[string]map[string]map[string]any{}
	for _, version := range versions {
		stored[version] = read(version, "alice", "", "")
		if got := stored[version]; len(got) != len(searches) || got[withHidden]["total"] != float64(5) || !slices.Equal(ranks(got[withHidden]["results"]), []int{1, 2, 3, 4, 5}) {
			t.Fatalf("%s: with every project public alice reads %v, want the %d searches as they were stored", version, got, len(searches))
		}
		if second := stored[version][ofSeen]["results"].([]any)[1].(map[string]any); second["id"] != ofTwoProjects {
			t.Fatalf("%s: alice reads the message of two projects as %v, want its id", version, second)
		}
		for _, login := range []string{"bob", "erin"} {
			if got := read(version, login, "", ""); !reflect.DeepEqual(got, stored[version]) {
				t.Errorf("%s: with every project public %s reads %v, want what alice reads, %v", version, login, got, stored[version])
			}
		}
		own := read(version, limited, "", "")
		if len(own) != 1 || own[ofLimited]["total"] != float64(3) || own[ofLimited]["total_us"] != float64(15000000) || !slices.Equal(ranks(own[ofLimited]["results"]), []int{1, 2, 3}) {
			t.Errorf("%s: a limited member reads %v, want the search they made alone, as it was stored", version, own)
		}
	}

	makeProjectPrivateTo(t, database, deps.Events, "HIDDEN", "alice")
	for _, version := range versions {
		if got := read(version, "alice", "", ""); !reflect.DeepEqual(got, stored[version]) {
			t.Errorf("%s: alice, who sees every project, reads %v, want each search as it was stored, %v", version, got, stored[version])
		}
		erins, bobs := read(version, "erin", "", ""), read(version, "bob", "", "")
		if len(erins) != len(searches) || len(bobs) != len(searches) {
			t.Fatalf("%s: erin reads %d searches and bob %d, want %d each: the rule takes no record away", version, len(erins), len(bobs), len(searches))
		}
		for _, search := range searches {
			if signs := signsOfHiddenHits(bobs[search], stored[version][search]); len(signs) != 0 {
				t.Errorf("%s: bob can tell by %q what was found in %v", version, signs, stored[version][search])
			}
			if search == shared || search == ofLimited {
				if signs := signsOfHiddenHits(erins[search], stored[version][search]); len(signs) != 0 {
					t.Errorf("%s: erin can tell by %q what was found by a search that is not hers, %v", version, signs, stored[version][search])
				}
				continue
			}
			for name, want := range stored[version][search] {
				got := erins[search][name]
				if slices.Contains(searchRecordHitFields, name) {
					got, want = ranks(got), ranks(want)
				}
				if !reflect.DeepEqual(got, want) {
					t.Errorf("%s: erin reads %s of a search she made as %v, want %v as it was stored", version, name, got, want)
				}
			}
		}
		for _, hits := range []struct {
			what, search, field string
			want                []int
		}{
			{"without the hidden hit and the one that is gone", withHidden, "results", []int{1, 2, 3}},
			{"the third seen issue alone, with its place among those", withHidden, "opened_hits", []int{3}},
			{"without the message that a second project hides", ofSeen, "results", []int{1, 2}},
		} {
			if got := ranks(bobs[hits.search][hits.field]); !slices.Equal(got, hits.want) {
				t.Errorf("%s: bob reads %s of the ranks %v, want %v: %s", version, hits.field, got, hits.want, hits.what)
			}
		}
		same := func(record map[string]any) map[string]any {
			record = maps.Clone(record)
			delete(record, "id")
			delete(record, "searched_at")
			return record
		}
		for what, search := range map[string]string{
			"whose one hit is hidden":                      onlyHidden,
			"whose one hit is hidden, stored as timed_out": searches[8],
			"that found nothing, stored as timed_out":      searches[9],
			"whose one hit is hidden, stored as failed":    searches[10],
			"that found nothing, stored as failed":         searches[11],
		} {
			if got, none := same(bobs[search]), same(bobs[empty]); !reflect.DeepEqual(got, none) {
				t.Errorf("%s: bob reads a search %s as %v, and one that found nothing and is stored as ok as %v, want the same", version, what, got, none)
			}
		}

		for login, want := range map[string][5]int{"alice": {9, 3, 8, 2, 2}, "erin": {7, 5, 6, 2, 2}, "bob": {0, 12, 0, 0, 0}} {
			var got [5]int
			for i, by := range [5][2]string{{"fallback_reason", "meaning_timeout"}, {"fallback_reason", "none"}, {"status", "ok"}, {"status", "timed_out"}, {"status", "failed"}} {
				got[i] = len(read(version, login, by[0], by[1]))
			}
			if got != want {
				t.Errorf("%s: %s finds %v searches by fallback_reason meaning_timeout and none and by status ok, timed_out and failed, want %v: those that read so to them", version, login, got, want)
			}
		}

		for name := range searchRecordEmptyFields {
			changed := maps.Clone(bobs[withHidden])
			changed[name] = stored[version][withHidden][name]
			if len(signsOfHiddenHits(changed, stored[version][withHidden])) == 0 {
				t.Errorf("control: %s as it was stored, %v, passes as a record that tells nothing", name, changed[name])
			}
		}
		for what, results := range map[string][]any{
			"a hit with its stored rank":          {map[string]any{"rank": float64(2), "id": seen[1]}},
			"a hit that is gone by its rank only": {map[string]any{"rank": float64(1)}},
		} {
			changed := maps.Clone(bobs[withHidden])
			changed["results"] = results
			if len(signsOfHiddenHits(changed, stored[version][withHidden])) == 0 {
				t.Errorf("control: %s passes as a record that tells nothing", what)
			}
		}
	}
}

// A search belongs to the person who made it, in a browser or with a token of theirs, or to the session that made it.
// A credential that names nobody makes it nobody's.
func TestASearchIsItsPersonsOrItsSessionsOwn(t *testing.T) {
	t.Parallel()
	_, database, _, _ := newRegisteredTestServer(t, testServerOptions{})
	erin, session := model.Viewer{Person: "erin", Open: true}, model.Viewer{Session: "s1", Open: true}
	service := serviceLoginPrefix + "probe"
	for _, search := range []struct {
		kind, id string
		reader   model.Viewer
		own      bool
	}{
		{accesslog.KindUser, "erin", erin, true},
		{accesslog.KindToken, "erin", erin, true},
		{accesslog.KindBrokerToken, "erin", erin, true},
		{accesslog.KindSession, "s1", session, true},
		{accesslog.KindUser, "bob", erin, false},
		{accesslog.KindSession, "s2", session, false},
		{accesslog.KindSession, "erin", erin, false},
		{accesslog.KindUser, "s1", session, false},
		{accesslog.KindBrokerToken, service, model.Viewer{Person: service, Open: true}, false},
		{"shared-token", "erin", erin, false},
		{"anonymous", "", model.Viewer{Open: true}, false},
	} {
		var own bool
		if err := database.Pool.QueryRow(t.Context(), `select `+searchRecordMadeSQL("r", "$3")+` from (values ($1::text, $2::text)) r (caller_kind, caller_id)`,
			search.kind, search.id, access.VisibilityArgument(search.reader)).Scan(&own); err != nil {
			t.Fatalf("read whether the search of %s %q is that of %+v: %v", search.kind, search.id, search.reader, err)
		}
		if own != search.own {
			t.Errorf("the search of %s %q is that of person %q, session %q: %t, want %t", search.kind, search.id, search.reader.Person, search.reader.Session, own, search.own)
		}
	}
}
