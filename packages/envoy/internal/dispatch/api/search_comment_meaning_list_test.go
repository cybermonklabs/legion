package api

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// secondCommentArmSQL is a comment meaning arm of the test's own beside the moved posts' arm
// (testServerOptions' commentMeaningArms): each comment the table second_comment_arm names, at the
// r it names, in the columns every comment meaning arm writes. It tests no reader's access, so the
// comment kind's meaning list alone stands between its posts of no issue and no document and a
// reader.
const secondCommentArmSQL = `
  select 'comment' as kind, 'meaning' as list, c.issue_key, c.artifact_id, coalesce(c.artifact_id, (c.anchor->>'artifact_id')::uuid), c.id::text, null::text,
         null::text, null::text[],
         i.title, i.status, null::text, null::text, null::text, coalesce(i.updated_at, c.created_at),
         false, a.r
    from second_comment_arm a
    join comments c on c.id = a.id
    left join issues i on i.key = c.issue_key`

// meaningListQuery reads, over a meaning statement's CTEs (readSearchCTE), each place ranked gives
// a comment in the comment kind's meaning list, each comment meaning row kinds holds (the arms'
// rows before the list's step), the statement's total, and the distinct items kinds holds.
const meaningListQuery = `
select 'ranked', id, pos::text from ranked where kind = 'comment' and list = 'meaning'
union all
select 'kinds', id, '' from kinds where kind = 'comment' and list = 'meaning'
union all
select 'total', '', (select total from totals)::text
union all
select 'items', '', (select count(*) from (select distinct kind, id from kinds) k)::text`

// meaningListReading is what one meaning statement held before it ran: each comment's places in
// the comment kind's meaning list, as ranked numbers them; how many comment meaning rows kinds
// held of each comment; the statement's total; and the distinct items kinds held.
type meaningListReading struct {
	places     map[string][]int
	kinds      map[string]int
	total      int
	kindsItems int
	err        error
}

// meaningListObserver keeps a meaningListReading of each meaning statement a server sends, read
// through the statement observer (testServerOptions' statementObserved) in the statement's own
// transaction before it runs.
type meaningListObserver struct {
	mu       sync.Mutex
	readings []meaningListReading
}

func (o *meaningListObserver) observe(ctx context.Context, tx pgx.Tx, statement string, arguments []any) {
	rows, err := readSearchCTE(ctx, tx, statement, arguments, meaningListQuery)
	reading := meaningListReading{places: map[string][]int{}, kinds: map[string]int{}, err: err}
	for _, row := range rows {
		number, _ := strconv.Atoi(row[2])
		switch row[0] {
		case "ranked":
			reading.places[row[1]] = append(reading.places[row[1]], number)
		case "kinds":
			reading.kinds[row[1]]++
		case "total":
			reading.total = number
		case "items":
			reading.kindsItems = number
		}
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	o.readings = append(o.readings, reading)
}

// take is the one reading kept since the last take, failing t unless the server sent exactly one
// meaning statement since then and the observer read it.
func (o *meaningListObserver) take(t *testing.T, what string) meaningListReading {
	t.Helper()
	o.mu.Lock()
	readings := o.readings
	o.readings = nil
	o.mu.Unlock()
	if len(readings) != 1 {
		t.Fatalf("%s sent %d meaning statements, want one", what, len(readings))
	}
	if readings[0].err != nil {
		t.Fatalf("%s: read the meaning statement's CTEs: %v", what, readings[0].err)
	}
	return readings[0]
}

// clear drops every reading kept so far.
func (o *meaningListObserver) clear() {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.readings = nil
}

// carryHistoryReader is one of c-carry-history's readers a post of no issue and no document stays
// hidden from: its name and a read of a target as it.
type carryHistoryReader struct {
	name string
	read func(target string) *httptest.ResponseRecorder
}

// carryHistoryReaders are the four readers of c-carry-history on rig, each reading REL: bob, an
// open person in no conversation; bob's agent token; T, a session outside the conversation, by a
// read-only token; and carol, a restricted member named on REL's access list.
func carryHistoryReaders(t *testing.T, rig *directPostRig) []carryHistoryReader {
	t.Helper()
	ctx := context.Background()
	const carol = "carol@example.com"
	seedExec(t, rig.database, "carol, a restricted member", `insert into people (email, member_kind) values ($1, 'restricted')`, carol)
	tx, err := rig.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the access writes: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, _, err := access.AddPrincipal(ctx, tx, rig.served.deps.Events, "REL", access.PrincipalPerson, carol, model.Actor{Kind: "user", ID: "alice"}); err != nil {
		t.Fatalf("name carol on REL's access list: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the access writes: %v", err)
	}
	token := mintPersonalToken(t, rig.handler, "bob", "bob's agent", nil)
	session := rig.sessionToken(outsideSession, true)
	return []carryHistoryReader{
		{"bob, an open person in no conversation", func(target string) *httptest.ResponseRecorder {
			return dispatchRequest(t, rig.handler, http.MethodGet, target, nil, "bob")
		}},
		{"bob's agent token", func(target string) *httptest.ResponseRecorder {
			request := httptest.NewRequest(http.MethodGet, target, nil)
			request.Header.Set("Authorization", "Bearer "+token.Token)
			return serveSearch(rig.handler, request)
		}},
		{"T, a session outside the conversation", func(target string) *httptest.ResponseRecorder {
			return rig.asSession(t, session, http.MethodGet, target, nil)
		}},
		{"carol, a restricted member", func(target string) *httptest.ResponseRecorder {
			return dispatchRequest(t, rig.handler, http.MethodGet, target, nil, carol)
		}},
	}
}

// TestEveryCommentArmFeedsOneMeaningList holds the comment kind's meaning list
// (searchCommentMeaningList) to being the one step every comment meaning arm passes before a
// kind's depth cut, in each statement that builds it: present search, the related-item check and a
// search at a cut. A second comment arm of the test's own (secondCommentArmSQL), unioned into
// kinds beside the moved posts' arm, offers SearchKindDepth-1 moved posts the moved posts' arm also
// finds, all nearer the query than the body the search is after, a moved post the moved posts'
// arm alone finds; and nearer still a direct post and a carried role post no session owns, posts
// of no issue and no document. Under each of c-carry-history's four readers each statement's list
// holds the body within its first SearchKindDepth places, each moved post once, and neither post of
// no issue and no document, which kinds held; the related-item check lists neither; and the total
// of the related-item check and of the search at a cut, counted from the list, leaves the two out.
// A search names only what the list keeps, so the list is read in process, through the statement
// observer: the related-item check's page is ten rows deep and answers three items, so a found
// body would hold nothing there.
//
// Negative controls, each shown once: the step keyed by arm and comment, and the body falls past
// the first SearchKindDepth places; the list built inside the moved posts' arm alone, and the second
// arm's rows take places and the body falls past them; the owner filter dropped, and the direct
// post is in the list; the total counted from kinds, and it counts the two.
func TestEveryCommentArmFeedsOneMeaningList(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	database.TextVersionsReachMargin = asOfReachMargin
	seedExec(t, database, "the second comment arm's table", `create table second_comment_arm (id uuid primary key, r float8 not null)`)
	observed := &meaningListObserver{}
	embedder := &relatedWordsEmbedder{}
	rig := newDirectPostRigOn(t, testServerOptions{
		store: database, embedder: embedder, statementObserved: observed.observe, relatedBound: meaningVerdictBound(t),
		commentMeaningArms: []searchCommentArm{{name: "meaning_second_comment", sql: secondCommentArmSQL}},
	})

	near := relatedWordsVector("lynx")
	moved := make([]string, contracts.SearchKindDepth-1)
	for index := range moved {
		moved[index] = baseIssueMessage(t, rig.database, rig.issue, "alice", fmt.Sprintf("Lynx tracks by camp %d.", index))
		embedMovedPostAs(t, rig.database, moved[index], embedder.Identity(), "REL", near)
	}
	const bodyText = "Lynx tracks beside the fjord."
	body := baseIssueMessage(t, rig.database, rig.issue, "alice", bodyText)
	embedMovedPostAs(t, rig.database, body, embedder.Identity(), "REL", relatedWordsVector(bodyText))
	ownerless := map[string]string{
		rig.post(t, "v1", directSession, directText("A direct post")): "the direct post",
		rig.ownerlessRolePost(t, directText("A carried role post")):   "the carried role post no session owns",
	}
	for id, what := range ownerless {
		if copies := movedPostCopies(t, rig.database, id); copies != 0 {
			t.Fatalf("%s %s holds %d copies in moved_comment_vectors, want none", what, id, copies)
		}
	}
	seedExec(t, rig.database, "the second arm's moved posts", `insert into second_comment_arm select unnest($1::text[])::uuid, 0.9`, moved)
	seedExec(t, rig.database, "the second arm's posts of no issue and no document", `insert into second_comment_arm select unnest($1::text[])::uuid, 0.99`,
		slices.Collect(maps.Keys(ownerless)))

	readers := carryHistoryReaders(t, rig)
	awaitBackgroundWrites(t, rig.served)
	safeHorizon(t, rig.served)
	cut := databaseCut(t, rig.database)
	fillTextVersionsPast(t, rig.database, cut)
	observed.clear()

	search := "/api/v1/search/results?" + url.Values{"q": {"bobcat"}, "project": {"REL"}, "limit": {"50"}}.Encode()
	statements := []struct {
		name, target string
		// counted is whether the statement counts its total from its arms, as the related-item
		// check's and a search at a cut's do; present search counts fused.
		counted bool
		related bool
	}{
		{name: "present search", target: search},
		{name: "the related-item check", target: "/api/v1/projects/REL/related?" + url.Values{"title": {"bobcat"}}.Encode(), counted: true, related: true},
		{name: "a search at " + cut.String(), target: withAsOf(t, search, cut), counted: true},
	}
	for _, reader := range readers {
		for _, statement := range statements {
			what := statement.name + " as " + reader.name
			response := reader.read(statement.target)
			if response.Code != http.StatusOK {
				t.Fatalf("%s: status=%d body=%s", what, response.Code, response.Body.String())
			}
			reading := observed.take(t, what)
			if places := reading.places[body]; len(places) != 1 || places[0] > contracts.SearchKindDepth {
				t.Errorf("%s: the body %s holds the places %v in the comment kind's meaning list, want one within its first %d",
					what, body, places, contracts.SearchKindDepth)
			}
			for _, id := range moved {
				if places := reading.places[id]; len(places) != 1 {
					t.Errorf("%s: the moved post %s holds the places %v in the comment kind's meaning list, want one", what, id, places)
				}
			}
			for id, kind := range ownerless {
				if reading.kinds[id] == 0 {
					t.Fatalf("%s: kinds holds no row of %s %s, so the list had nothing to leave out", what, kind, id)
				}
				if places := reading.places[id]; len(places) != 0 {
					t.Errorf("%s: %s %s holds the places %v in the comment kind's meaning list, want none", what, kind, id, places)
				}
			}
			if statement.counted && reading.total != reading.kindsItems-len(ownerless) {
				t.Errorf("%s: the statement's total is %d of the %d items kinds holds, want the %d posts of no issue and no document left out",
					what, reading.total, reading.kindsItems, len(ownerless))
			}
			if statement.related {
				suggestions := crossRouteSuggestions(t, what, response)
				if suggestions.Search != relatedMeaningAndKeywords {
					t.Errorf("%s searched %q (%s), want %q", what, suggestions.Search, suggestions.SearchNote, relatedMeaningAndKeywords)
				}
				for _, item := range suggestions.Related {
					if kind, listed := ownerless[item.ID]; listed {
						t.Errorf("%s lists %s %s: %+v", what, kind, item.ID, item)
					}
				}
			}
		}
	}
}
