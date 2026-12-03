package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/searchorigin"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The read of the search records: GET /api/v1/search-records and its /api/v2 path list the records
// search_record.go stores, one a search, with the hits a person opened from each
// (search_opened_hits.go), a window of searched_at a page at a time from a position, as a reader
// of a whole UTC day reads it: one that compares a day before a change to ranking with a day
// after it, or one that takes a person's searches as candidates for a set of graded queries.
// Every name an item carries is theirs to read, so each is the record's own column's where it has
// one.
//
// A reader reads a record under the rules that hold every other record of Dispatch
// (searchRecordSeenSQL): by the projects its filters name, or as a row of no project, and by its
// caller where that caller is a person or a session. A record the reader may not see is neither
// listed nor counted. A listed record shows its words, filters, caller and client. Its results and
// opened hits are each a kind and an id, which the read resolves for the caller as the reference
// graph resolves a node for its reader (refs.TargetNodes) and holds to the projects the caller
// sees (the request's viewer, store.ViewerFrom): an item is named only where both admit it, and
// every other, a deleted post's among them, is listed by its rank alone.
//
// A search's caller is told a real one - a person, an agent session or the answerer - by
// realCallerSQL, the one statement of that rule, which both the real_callers filter and each
// item's real_caller read.

// realCallerClientPrefixes are the clients an agent session searches with, each the start of a
// record's client (its User-Agent): the dispatch command's own, dispatch/<version> (<package>),
// Bun/<version> before it, which Bun's own fetch sends and which a session on an earlier release
// still sends, and the plugins' own Dispatch clients, pi-envoy, claude-envoy and codex-envoy.
// Every other client is no agent session's: dispatch-client/, which the client library's tests and
// tools send, the search quality probe's dispatch-search-quality/, and the Go and Python defaults
// the test clients send. It is the
// one list of them: realCallerSQL renders the rule from it, and the route's description names it.
var realCallerClientPrefixes = []string{"dispatch/", "pi-envoy/", "claude-envoy/", "codex-envoy/", "Bun/"}

// realCallerSQL is the real-caller rule over the search_records row alias names, true for the
// search of a real caller: the answerer's (source answerer), a person's (caller kind user), or an
// agent session's (a client that starts with one of realCallerClientPrefixes). It is the one place
// the rule is written, so the real_callers filter and each item's real_caller cannot disagree, and
// it is decided when a record is read, not when it is stored: a client the list gains reads as an
// agent session's in every record, the stored ones included. A start is compared as written
// (starts_with), so neither _ nor % in a client reads as a pattern.
func realCallerSQL(alias string) string {
	clauses := []string{
		alias + ".source = " + store.QuoteLiteral(searchorigin.AnswererSource),
		alias + ".caller_kind = " + store.QuoteLiteral(accesslog.KindUser),
	}
	for _, prefix := range realCallerClientPrefixes {
		clauses = append(clauses, "starts_with("+alias+".client, "+store.QuoteLiteral(prefix)+")")
	}
	return "(" + strings.Join(clauses, " or ") + ")"
}

// searchRecordSeenSQL is the reader rule over the search_records row alias names, for the viewer
// viewerParam binds as the visibility argument (access.VisibilityArgument): true for a record the
// reader may see, under the rules that hold every other record.
//
// The projects a record's filters name are the projects it keeps (at most searchRecordProjectKeys
// of them, the keys the record shows) and its number_project. A record that names some is seen
// when the reader sees each of them (access.ProjectClause), or, as an open reader, when the key
// names no private project it does not see (access.HiddenPrivateProjectClause), as for a key no
// project holds. A record whose search named more projects than it kept (project_count above the
// keys it holds) cannot name the rest, so only a reader who sees every project of the deployment
// sees it, judged now: a flag set when it was stored would go stale once a project turned private.
// A record that names none is a search over every project its maker saw, private ones included, so
// only its maker and a reader who sees every project of the deployment see it, as the record that
// cannot name the rest (dispatch://INFRA-7328/comment/69297690-93bf-43c6-9102-2151cfdde232). With
// no project private every open reader sees every project, so it passes every open reader, as
// before a project could be private; never a restricted member's other than her own.
// search_records' policy holds the same rule (dispatch_search_record_visible, migration
// 20261203144126_search_record_of_no_project), and the maker is matched as its strict match does
// (searchRecordMakerSQL).
//
// A record whose caller names a person is seen only by a reader the person rule lets see that
// person (access.PersonClause): a person's browser (caller kind user), a personal agent token
// (kind token, by its owner) and a broker token acting for a person (kind broker-token, by that
// person). A broker token's writer that names no person - a service (serviceLoginPrefix) or a
// results token's run (brokerResultsWriterPrefix) - adds no rule. A record whose caller is a
// session is seen only by a reader the session rule lets see that session (access.SessionClause).
// Any other caller kind adds no rule.
func searchRecordSeenSQL(alias, viewerParam string) string {
	open := access.OpenClause(viewerParam)
	kept := `coalesce(` + alias + `.filters->'projects', '[]'::jsonb)`
	named := `(select key from jsonb_array_elements_text(` + kept + `) as projects (key)
		union all select ` + alias + `.filters->>'number_project' where ` + alias + `.filters ? 'number_project')`
	// Uncorrelated, so the statement runs it once for the page and its count, not once a row.
	everyProject := `not exists (select from projects every_project where not ` + access.ProjectClause("every_project.key", viewerParam) + `)`
	caller, kind := alias+".caller_id", alias+".caller_kind"
	person := access.PersonClause(caller, viewerParam)
	return `((case when ` + alias + `.filters ? 'projects' or ` + alias + `.filters ? 'number_project'
		then not exists (select from ` + named + ` as named (key) where not (` + access.ProjectClause("named.key", viewerParam) +
		` or (` + open + ` and not ` + access.HiddenPrivateProjectClause("named.key", viewerParam) + `)))
		else ` + searchRecordMakerSQL(alias, viewerParam) + ` or ` + everyProject + ` end)
	and (coalesce((` + alias + `.filters->>'project_count')::int, 0) <= jsonb_array_length(` + kept + `) or ` + everyProject + `)
	and (case
		when ` + kind + ` in (` + store.QuoteLiteral(accesslog.KindUser) + `, ` + store.QuoteLiteral(accesslog.KindToken) + `) then ` + person + `
		when ` + kind + ` = ` + store.QuoteLiteral(accesslog.KindBrokerToken) + `
			then starts_with(` + caller + `, ` + store.QuoteLiteral(serviceLoginPrefix) + `)
				or starts_with(` + caller + `, ` + store.QuoteLiteral(brokerResultsWriterPrefix) + `) or ` + person + `
		when ` + kind + ` = ` + store.QuoteLiteral(accesslog.KindSession) + ` then ` + access.SessionClause(caller, viewerParam) + `
		else true end))`
}

// searchRecordMakerSQL is true where the viewer viewerParam binds made the search_records row
// alias names, as search_records' policy matches its maker for a record of no project
// (dispatch_search_record_visible, 20261203144126): a session's search by the viewer's session, and
// a person's browser's, a personal token's and a broker token's that acts for a person by the
// viewer's person, each login in its canonical form; and the search of a caller that names neither
// (the shared token, a service, a results run, an anonymous request) by a viewer that names
// neither, as every request of such a credential is.
func searchRecordMakerSQL(alias, viewerParam string) string {
	caller, kind := alias+".caller_id", alias+".caller_kind"
	person := `public.dispatch_canonical_login(` + caller + `) = ` + access.ViewerPerson(viewerParam)
	namesNoViewer := `(` + access.ViewerPerson(viewerParam) + ` is null and ` + viewerParam + `::jsonb->>'session' is null)`
	return `coalesce(case
		when ` + kind + ` = ` + store.QuoteLiteral(accesslog.KindSession) + ` then ` + caller + ` = ` + viewerParam + `::jsonb->>'session'
		when ` + kind + ` in (` + store.QuoteLiteral(accesslog.KindUser) + `, ` + store.QuoteLiteral(accesslog.KindToken) + `) then ` + person + `
		when ` + kind + ` = ` + store.QuoteLiteral(accesslog.KindBrokerToken) + `
			then case when starts_with(` + caller + `, ` + store.QuoteLiteral(serviceLoginPrefix) + `)
				or starts_with(` + caller + `, ` + store.QuoteLiteral(brokerResultsWriterPrefix) + `) then ` + namesNoViewer + ` else ` + person + ` end
		else ` + namesNoViewer + ` end, false)`
}

// searchRecordsList is the read's page: 100 records where a request names no limit, and 500 at
// most, so a day of about 30,000 searches, the real callers' and one busy hour of test clients',
// is some sixty pages.
var searchRecordsList = listBounds{Default: 100, Max: 500}

// searchedAtPosition is the read's position, as every log route has one: a record's searched_at,
// and its id to break a tie between two searches of one instant, as the index on the two orders
// them.
var searchedAtPosition = positionField{Field: "searched_at,id", Type: positionTimeAndID}

// searchRecordsWindowMax is the widest window one read of the records takes. Every reader reads
// one UTC day at a time, and the bound holds the page's exact total, which counts every record the
// window and the filters keep, to one day of records.
const searchRecordsWindowMax = 24 * time.Hour

// searchRecordsWindowRefusal is the read's refusal of a window wider than searchRecordsWindowMax,
// or of no window (searchRecordsWindowFits).
var searchRecordsWindowRefusal = apicode.Refusal{Condition: apicode.SearchRecordsWindowOverADay, Code: apicode.SearchRecordsWindowOver24Hours}

// searchRecordsQuery is the query of GET /api/v1/search-records and its /api/v2 path: the window
// on searched_at, the positions, the page and the filters. A filter left out keeps every record.
type searchRecordsQuery struct {
	pageQuery
	// From and To bound the window: from inclusive, to exclusive, both required and at most
	// searchRecordsWindowMax apart (searchRecordsWindowFits).
	From *time.Time `query:"from"`
	To   *time.Time `query:"to"`
	// After keeps the records searched after this position, oldest first, and Before those
	// searched before it: each `<RFC3339 time>,<id>`, read by readSearchedPosition rather than by
	// the decoder, so one that is no position is the log's own refusal, naming the field.
	After  *string `query:"after"`
	Before *string `query:"before"`
	// CallerKind keeps one kind of caller, as the request's access-log line names it.
	CallerKind string `query:"caller_kind" enum:"user,session,token,service,broker-token,shared-token,anonymous"`
	// ClientPrefix keeps the records whose client starts with it, compared as written.
	ClientPrefix string `query:"client_prefix"`
	// Source keeps one source: one of the three search routes, or the answerer.
	Source string `query:"source" enum:"/api/v1/search,/api/v1/search/results,/api/v2/search-results,answerer"`
	// KeywordsOnly keeps the keyword-only searches, or the full ones.
	KeywordsOnly *bool `query:"keywords_only"`
	// FallbackReason keeps the searches whose meaning half fell back for that reason, and none
	// those that did not fall back.
	FallbackReason string `query:"fallback_reason" enum:"no_embedder,embed_timeout,embed_cancelled,embed_failed,meaning_timeout,none"`
	// Status keeps one status of a search.
	Status string `query:"status" enum:"ok,failed,timed_out,canceled"`
	// RealCallers, true, keeps the searches of real callers alone (realCallerSQL); false, the
	// default, keeps every caller's.
	RealCallers bool `query:"real_callers"`
}

// searchRecordRead is one item of the read: one search's record, every column of its row as the
// record holds it (search_record.go), with what the read adds beside them: less_embed_us, the
// search's time less its query embedding's step; real_caller (realCallerSQL); the ranked results,
// and the hits a person opened from it, oldest first.
type searchRecordRead struct {
	ID              string                `json:"id"`
	SearchedAt      time.Time             `json:"searched_at"`
	Source          string                `json:"source"`
	CallerKind      string                `json:"caller_kind"`
	CallerID        string                `json:"caller_id"`
	Client          string                `json:"client"`
	Words           string                `json:"words"`
	WordsCut        bool                  `json:"words_cut"`
	Filters         searchRecordFilters   `json:"filters"`
	KeywordsOnly    bool                  `json:"keywords_only"`
	PageLimit       int                   `json:"page_limit"`
	PageOffset      int                   `json:"page_offset"`
	Total           *int                  `json:"total"`
	Broadened       bool                  `json:"broadened"`
	Shape           string                `json:"shape"`
	FallbackReason  *string               `json:"fallback_reason"`
	Embedder        *string               `json:"embedder"`
	TextVersion     *int                  `json:"text_version"`
	Steps           []searchStep          `json:"steps"`
	TotalUS         int64                 `json:"total_us"`
	EmbedUS         *int64                `json:"embed_us"`
	LessEmbedUS     int64                 `json:"less_embed_us"`
	Status          string                `json:"status"`
	HTTPStatus      *int                  `json:"http_status"`
	PipelineVersion string                `json:"pipeline_version"`
	RealCaller      bool                  `json:"real_caller"`
	Results         []searchRecordResult  `json:"results"`
	OpenedHits      []searchRecordOpening `json:"opened_hits"`
}

// searchRecordShown is what a result or an opened hit names of its item to a reader who may see
// it (searchRecordReading.shown): its kind and id as the search answered them, its dispatch://
// address, its owner and its title. Each member is left out for a reader who may not see the item,
// and for an item gone since the search, which is then listed by its rank alone.
type searchRecordShown struct {
	Kind  string             `json:"kind,omitempty"`
	ID    string             `json:"id,omitempty"`
	Ref   string             `json:"ref,omitempty"`
	Owner *searchRecordOwner `json:"owner,omitempty"`
	Title string             `json:"title,omitempty"`
}

// searchRecordOwner is what an item a search answered belongs to: its project, and its issue,
// null for a project document and an item written on one.
type searchRecordOwner struct {
	Project  string  `json:"project"`
	IssueKey *string `json:"issue_key"`
}

// searchRecordResult is one result of a record: its 1-based rank in the search's results plus the
// search's offset, as an opened hit names it, and the item where the reader may see it.
type searchRecordResult struct {
	Rank int `json:"rank"`
	searchRecordShown
}

// searchRecordOpening is one hit a person opened from a record's search: its rank, when it was
// opened, and the item where the reader may see it.
type searchRecordOpening struct {
	Rank     int       `json:"rank"`
	OpenedAt time.Time `json:"opened_at"`
	searchRecordShown
}

// searchRecordsWindowFits refuses a window that is no window of at most searchRecordsWindowMax:
// from or to left out, or to more than that after from. A to at or before from is an empty window,
// which fits and lists nothing.
func searchRecordsWindowFits(query searchRecordsQuery) error {
	if query.From == nil || query.To == nil || query.To.Sub(*query.From) > searchRecordsWindowMax {
		return errorf(apicode.SearchRecordsWindowOver24Hours,
			"a read of the search records needs from and to, at most %d hours apart", int(searchRecordsWindowMax.Hours()))
	}
	return nil
}

// searchedPosition is one position of the read: a record's searched_at and id, the id in its
// canonical spelling.
type searchedPosition struct {
	at time.Time
	id string
}

// readSearchedPosition reads the position the parameter name gives, raw, `<RFC3339 time>,<id>`:
// the searched_at and id of a record, as an item names them, the id in any spelling uuid.Parse
// reads; nil where the parameter gives none. One that is no position is refused naming the
// parameter and the two fields, as every log route refuses one: 400 POSITION_INVALID, and at
// /api/v1, which answers no such code, 400 INVALID_QUERY (positionRefusalCode).
func readSearchedPosition(r *http.Request, name string, raw *string) (*searchedPosition, error) {
	if raw == nil {
		return nil, nil
	}
	refusal := errorf(positionRefusalCode(r),
		"%s reads the search records' %s, an RFC3339 time and a record's id joined by a comma; %q is none",
		name, searchedAtPosition.Field, *raw)
	at, id, found := strings.Cut(*raw, ",")
	if !found {
		return nil, refusal
	}
	when, err := time.Parse(time.RFC3339Nano, at)
	if err != nil {
		return nil, refusal
	}
	parsed, err := uuid.Parse(id)
	if err != nil {
		return nil, refusal
	}
	return &searchedPosition{at: when, id: parsed.String()}, nil
}

// positionRefusalCode is the code a position the read cannot take is refused with on r's version:
// POSITION_INVALID, which /api/v2 alone answers, and INVALID_QUERY at /api/v1, where this row is
// served too, which answers no code of its own for a position.
func positionRefusalCode(r *http.Request) apicode.Code {
	if requestAPIVersion(r) == apiV2 {
		return apicode.PositionInvalid
	}
	return apicode.InvalidQuery
}

// listSearchRecords answers GET /api/v1/search-records and its /api/v2 path: one page of the
// records the window and the filters keep and the caller may see, by position
// (pageOfSearchRecords), each with its results and opened hits as the caller may see them
// (readSearchRecordItems), and the exact total of those records, whatever the position. What the
// caller sees is the request's viewer (store.ViewerFrom, which withViewer resolved from its
// credential), for all three steps: the check of after, the page, and its items. An after above
// the newest record the caller may see (searchRecordsReach, under searchRecordSeenSQL) is refused,
// as every log refuses one above the last position it has written.
//
// The two reads of search_records and the read of their opened hits run as the owner
// (store.AsOwnerIn), with searchRecordSeenSQL as their rule: it reads the projects the caller does
// not see (a private project a record names, every project of the deployment), which the row
// security of projects hides from the request role, so under that role it would find none and
// list the record; and the policy of search_records, which passes a record to the request role
// only for the viewer who made it, would hide every other caller's record and its opened hits.
func (s *server) listSearchRecords(w http.ResponseWriter, r *http.Request) {
	caller, _, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	query := v2Query[searchRecordsQuery](r)
	if err := searchRecordsWindowFits(query); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	after, err := readSearchedPosition(r, "after", query.After)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	before, err := readSearchedPosition(r, "before", query.Before)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	viewer, _ := store.ViewerFrom(r.Context())
	if after != nil {
		if err := s.searchRecordsReach(r, *query.After, *after, viewer); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	records, total, err := s.pageOfSearchRecords(r.Context(), query, after, before, viewer)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := s.readSearchRecordItems(r.Context(), caller, viewer, records); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, newPage(records, total, query.pageQuery))
}

// searchRecordsReach refuses an after above the newest record viewer may see, which names no
// record it could read at or after it, naming after and the position's field: the code
// positionRefusalCode names on r's version. Every record the reader may see counts, whatever the
// window and the filters keep (searchRecordSeenSQL), and no other, so a record the reader may not
// see decides nothing here either, as the dismissed threads' after counts the caller's own
// dismissals alone (dismissedAfterWritten).
func (s *server) searchRecordsReach(r *http.Request, raw string, after searchedPosition, viewer model.Viewer) error {
	var reached bool
	if err := store.AsOwnerIn(r.Context(), s.deps.Store.Pool, store.OwnerSearchRecords, func(q store.Queryer) error {
		return q.QueryRow(r.Context(),
			`select exists (select 1 from search_records r where (r.searched_at, r.id) >= ($1, $2::uuid) and `+searchRecordSeenSQL("r", "$3")+`)`,
			after.at, after.id, access.VisibilityArgument(viewer)).Scan(&reached)
	}); err != nil {
		return fmt.Errorf("read the newest search record: %w", err)
	}
	if !reached {
		return errorf(positionRefusalCode(r),
			"after is %q, above the newest search record's %s: no search was recorded at or after it", raw, searchedAtPosition.Field)
	}
	return nil
}

// searchRecordsKept is the predicate over a search_records row, r, of the records a read keeps:
// inside the window ($1 and $2, which the read requires, searchRecordsWindowFits), every filter it
// names ($3 to $9), each left out as a null or, for real_callers, false, and seen by the reader its
// visibility argument $16 binds (searchRecordSeenSQL).
var searchRecordsKept = `r.searched_at >= $1::timestamptz
	and r.searched_at < $2::timestamptz
	and ($3::text is null or r.caller_kind = $3)
	and ($4::text is null or starts_with(r.client, $4))
	and ($5::text is null or r.source = $5)
	and ($6::boolean is null or r.keywords_only = $6)
	and ($7::text is null or r.fallback_reason is not distinct from nullif($7, 'none'))
	and ($8::text is null or r.status = $8)
	and (not $9::boolean or ` + realCallerSQL("r") + `)
	and ` + searchRecordSeenSQL("r", "$16")

// searchRecordsPage is the read of one page in direction (asc or desc): the count of every record
// searchRecordsKept keeps, beside the page of them past the positions ($10 and $11 after, $12 and
// $13 before) at the limit $14 and the offset $15, in one statement and so one snapshot. A page
// of no record is one row of the count, its record's columns null. The page walks the index on
// (searched_at, id) from its position, and the id is ordered as its canonical text is in C, which
// is the order of the uuid itself.
func searchRecordsPage(direction string) string {
	return `
	select counted.total, page.*
	from (select count(*) from search_records r where ` + searchRecordsKept + `) as counted (total)
	left join lateral (
		select r.id::text as id, r.searched_at, r.source, r.caller_kind, r.caller_id, r.client, r.words, r.filters,
		       r.keywords_only, r.page_limit, r.page_offset, r.total, r.broadened, r.shape, r.result_kinds,
		       r.result_ids, r.fallback_reason, r.embedder, r.text_version, r.steps, r.total_us, r.embed_us,
		       r.status, r.http_status, r.pipeline_version, r.words_cut, ` + realCallerSQL("r") + ` as real_caller
		from search_records r
		where ` + searchRecordsKept + `
		  and ($10::timestamptz is null or (r.searched_at, r.id) > ($10, $11::uuid))
		  and ($12::timestamptz is null or (r.searched_at, r.id) < ($12, $13::uuid))
		order by r.searched_at ` + direction + `, r.id ` + direction + `
		limit $14 offset $15
	) page on true
	order by page.searched_at ` + direction + `, page.id collate "C" ` + direction
}

// The page statements of the two orders a read is answered in: oldest first, and newest first for
// a before that comes alone.
var (
	searchRecordsOldestFirst = searchRecordsPage("asc")
	searchRecordsNewestFirst = searchRecordsPage("desc")
)

// pageOfSearchRecords reads one page of the records query keeps and viewer may see, past after and
// before, and the count of every such record its window and filters keep. The page comes oldest
// first, as a reader of a day pages it forward from the last item it read (after), and newest first
// from a before that comes alone, whose page ends at it.
func (s *server) pageOfSearchRecords(ctx context.Context, query searchRecordsQuery, after, before *searchedPosition, viewer model.Viewer) ([]searchRecordRead, int, error) {
	statement := searchRecordsOldestFirst
	if before != nil && after == nil {
		statement = searchRecordsNewestFirst
	}
	var afterAt, beforeAt *time.Time
	var afterID, beforeID *string
	if after != nil {
		afterAt, afterID = &after.at, &after.id
	}
	if before != nil {
		beforeAt, beforeID = &before.at, &before.id
	}
	records := []searchRecordRead{}
	var total int
	err := store.AsOwnerIn(ctx, s.deps.Store.Pool, store.OwnerSearchRecords, func(q store.Queryer) error {
		rows, err := q.Query(ctx, statement,
			query.From, query.To, nullableText(query.CallerKind), nullableText(query.ClientPrefix), nullableText(query.Source),
			query.KeywordsOnly, nullableText(query.FallbackReason), nullableText(query.Status), query.RealCallers,
			afterAt, afterID, beforeAt, beforeID, query.Limit, query.Offset, access.VisibilityArgument(viewer))
		if err != nil {
			return fmt.Errorf("read the search records: %w", err)
		}
		defer rows.Close()
		for rows.Next() {
			var row searchRecordRow
			if err := rows.Scan(append([]any{&total}, row.targets()...)...); err != nil {
				return fmt.Errorf("scan a search record: %w", err)
			}
			if row.id == nil {
				continue
			}
			record, err := row.read()
			if err != nil {
				return err
			}
			records = append(records, record)
		}
		if err := rows.Err(); err != nil {
			return fmt.Errorf("read the search records: %w", err)
		}
		return nil
	})
	if err != nil {
		return nil, 0, err
	}
	return records, total, nil
}

// searchRecordRow is one row of searchRecordsPage past its count, each column nullable, since the
// row of a page of no record is null in every one of them.
type searchRecordRow struct {
	id, source, callerKind, callerID, client, words, shape, status, pipeline *string
	fallback, embedder                                                       *string
	searchedAt                                                               *time.Time
	filters, steps                                                           []byte
	keywordsOnly, broadened, realCaller, wordsCut                            *bool
	pageLimit, pageOffset, total, textVersion, httpStatus                    *int
	totalUS, embedUS                                                         *int64
	kinds, ids                                                               []string
}

// targets are the row's columns in the statement's order.
func (row *searchRecordRow) targets() []any {
	return []any{&row.id, &row.searchedAt, &row.source, &row.callerKind, &row.callerID, &row.client, &row.words,
		&row.filters, &row.keywordsOnly, &row.pageLimit, &row.pageOffset, &row.total, &row.broadened, &row.shape,
		&row.kinds, &row.ids, &row.fallback, &row.embedder, &row.textVersion, &row.steps, &row.totalUS, &row.embedUS,
		&row.status, &row.httpStatus, &row.pipeline, &row.wordsCut, &row.realCaller}
}

// read is the record a row of a record holds, its results by rank and no opened hit yet; each
// column the table holds not null is read as it is, and the read adds less_embed_us.
func (row *searchRecordRow) read() (searchRecordRead, error) {
	record := searchRecordRead{
		ID: *row.id, SearchedAt: *row.searchedAt, Source: *row.source, CallerKind: *row.callerKind,
		CallerID: *row.callerID, Client: *row.client, Words: *row.words, WordsCut: *row.wordsCut, KeywordsOnly: *row.keywordsOnly,
		PageLimit: *row.pageLimit, PageOffset: *row.pageOffset, Total: row.total, Broadened: *row.broadened,
		Shape: *row.shape, FallbackReason: row.fallback, Embedder: row.embedder, TextVersion: row.textVersion,
		TotalUS: *row.totalUS, EmbedUS: row.embedUS, LessEmbedUS: *row.totalUS, Status: *row.status,
		HTTPStatus: row.httpStatus, PipelineVersion: *row.pipeline, RealCaller: *row.realCaller,
		Results: make([]searchRecordResult, len(row.kinds)), OpenedHits: []searchRecordOpening{},
	}
	if row.embedUS != nil {
		record.LessEmbedUS -= *row.embedUS
	}
	if err := json.Unmarshal(row.filters, &record.Filters); err != nil {
		return searchRecordRead{}, fmt.Errorf("decode the filters of search record %s: %w", record.ID, err)
	}
	if err := json.Unmarshal(row.steps, &record.Steps); err != nil {
		return searchRecordRead{}, fmt.Errorf("decode the steps of search record %s: %w", record.ID, err)
	}
	for index := range row.kinds {
		record.Results[index] = searchRecordResult{Rank: record.PageOffset + index + 1,
			searchRecordShown: searchRecordShown{Kind: row.kinds[index], ID: row.ids[index]}}
	}
	return record, nil
}

// searchRecordOpenedHits reads the hits opened from the searches records names, oldest first, as
// each record's opened hits, each naming its item as the request named it.
const searchRecordOpenedHits = `
	select search_id::text, rank, kind, item_id, opened_at from search_opened_hits
	where search_id = any($1::uuid[])
	order by opened_at, id`

// readSearchRecordItems adds to records the hits opened from each, and then holds every result and
// opened hit of the page to what caller may see (searchRecordReading.shown), the page's items
// resolved in one batch: one statement of opened hits for the page and one per kind of item for
// the nodes (refs.TargetNodes), with viewer the projects caller sees (the request's viewer). The
// opened hits are read as the owner (store.AsOwnerIn), as the page is: records holds only records
// searchRecordSeenSQL passed for viewer, and the policy of search_opened_hits follows its record's,
// which passes the request role only the records of the viewer who made them.
func (s *server) readSearchRecordItems(ctx context.Context, caller model.Actor, viewer model.Viewer, records []searchRecordRead) error {
	if len(records) == 0 {
		return nil
	}
	ids := make([]string, len(records))
	at := make(map[string]int, len(records))
	for index, record := range records {
		ids[index], at[record.ID] = record.ID, index
	}
	if err := store.AsOwnerIn(ctx, s.deps.Store.Pool, store.OwnerSearchRecords, func(q store.Queryer) error {
		rows, err := q.Query(ctx, searchRecordOpenedHits, ids)
		if err != nil {
			return fmt.Errorf("read the opened hits of the search records: %w", err)
		}
		defer rows.Close()
		for rows.Next() {
			var search string
			var hit searchRecordOpening
			if err := rows.Scan(&search, &hit.Rank, &hit.Kind, &hit.ID, &hit.OpenedAt); err != nil {
				return fmt.Errorf("scan an opened hit of the search records: %w", err)
			}
			records[at[search]].OpenedHits = append(records[at[search]].OpenedHits, hit)
		}
		if err := rows.Err(); err != nil {
			return fmt.Errorf("read the opened hits of the search records: %w", err)
		}
		return nil
	}); err != nil {
		return err
	}
	reading, err := s.readSearchRecordTargets(ctx, caller, viewer, records)
	if err != nil {
		return err
	}
	for index := range records {
		for result := range records[index].Results {
			shown := &records[index].Results[result].searchRecordShown
			*shown = reading.shown(*shown)
		}
		for hit := range records[index].OpenedHits {
			shown := &records[index].OpenedHits[hit].searchRecordShown
			*shown = reading.shown(*shown)
		}
	}
	return nil
}

// searchRecordReading is what one reader of a page may see of its items: each item's node as the
// graph resolves it for the reader, and the projects the reader sees.
type searchRecordReading struct {
	nodes  map[refs.Target]refs.TargetNode
	viewer model.Viewer
}

// readSearchRecordTargets resolves every item records name, results and opened hits, for caller:
// their nodes in one batch for the reader the record of a write stores (model.Actor.Recorded),
// whose author rule a node reserved for its author reads, beside viewer, the projects caller sees.
// A page that names no item reads none.
func (s *server) readSearchRecordTargets(ctx context.Context, caller model.Actor, viewer model.Viewer, records []searchRecordRead) (searchRecordReading, error) {
	seen := map[refs.Target]bool{}
	var targets []refs.Target
	for _, record := range records {
		for _, result := range record.Results {
			if target := searchHitTarget(result.Kind, result.ID); !seen[target] {
				seen[target] = true
				targets = append(targets, target)
			}
		}
		for _, hit := range record.OpenedHits {
			if target := searchHitTarget(hit.Kind, hit.ID); !seen[target] {
				seen[target] = true
				targets = append(targets, target)
			}
		}
	}
	if len(targets) == 0 {
		return searchRecordReading{}, nil
	}
	nodes, err := refs.TargetNodes(ctx, s.deps.Store.Pool, caller.Recorded(), targets, s.deps.Origins)
	if err != nil {
		return searchRecordReading{}, fmt.Errorf("resolve the items of the search records: %w", err)
	}
	return searchRecordReading{nodes: nodes, viewer: viewer}, nil
}

// searchHitTarget is the node of the reference graph a search's hit of kind names by id: a
// document hit's id is its artifact's uuid, and every other kind search ranks is a node kind of
// that name (searchIndexedKinds).
func searchHitTarget(kind, id string) refs.Target {
	if kind == "document" {
		kind = "artifact"
	}
	return refs.Target{Kind: kind, ID: id}
}

// shown is item, a result or an opened hit as the record names it by kind and id, as the reader
// may see it: with its address, its owner and its title where its node resolves for the reader,
// it is no post its author deleted, and the reader sees its project, as access.ProjectClause
// passes a project; and otherwise nothing but its rank, the zero searchRecordShown. An item no
// node answers - gone since the search, a kind this build does not address, or a node reserved for
// another author - is listed by its rank alone too.
func (reading searchRecordReading) shown(item searchRecordShown) searchRecordShown {
	node, found := reading.nodes[searchHitTarget(item.Kind, item.ID)]
	if !found || node.DeletedAt != nil || !(reading.viewer.All || slices.Contains(reading.viewer.Sees, node.Project)) {
		return searchRecordShown{}
	}
	return searchRecordShown{
		Kind: item.Kind, ID: item.ID, Ref: node.Ref,
		Owner: &searchRecordOwner{Project: node.Project, IssueKey: node.IssueKey}, Title: node.Name,
	}
}
