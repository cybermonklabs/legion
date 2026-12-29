package refs

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

var admissionPageLimits = []int{1, 2, 50, 200}

func admissionOffsets(total int) []int {
	return []int{0, 1, max(total-1, 0), total, total + 5}
}

func closureCandidateRows(t *testing.T, ctx context.Context, q store.Queryer, who model.Actor, issue string) (out, in []linkRow) {
	t.Helper()
	out, in, err := readDirectionRows(ctx, q, who, issue, LinksOut|LinksIn, closureStatements)
	if err != nil {
		t.Fatalf("read the links of %s for %s: %v", issue, who.ID, err)
	}
	return out, in
}

type admittedRelation struct {
	name  string
	whole []model.ReferenceLink
	links []admittedLink
}

func admittedRelations(t *testing.T, ctx context.Context, q store.Queryer, who model.Actor) []admittedRelation {
	t.Helper()
	references, err := Closure(ctx, q, who, accessIssue, text.Origins{})
	if err != nil {
		t.Fatalf("read the whole references of %s for %s: %v", accessIssue, who.ID, err)
	}
	out, in := closureCandidateRows(t, ctx, q, who, accessIssue)
	links, err := admitLinks(ctx, q, who, out)
	if err != nil {
		t.Fatalf("admit the links out of %s for %s: %v", accessIssue, who.ID, err)
	}
	linkedFrom, err := admitLinks(ctx, q, who, in)
	if err != nil {
		t.Fatalf("admit the links into %s for %s: %v", accessIssue, who.ID, err)
	}
	members := slices.DeleteFunc(slices.Clone(references.Links), func(link model.ReferenceLink) bool {
		return link.Node.Kind != graphstore.KindArtifact
	})
	return []admittedRelation{
		{"links", references.Links, links},
		{"members", members, admittedDocuments(links)},
		{"linked_from", references.LinkedFrom, linkedFrom},
	}
}

func wholeSlice(whole []model.ReferenceLink, offset, limit int) []model.ReferenceLink {
	slice := []model.ReferenceLink{}
	for index := offset; index < offset+limit && index < len(whole); index++ {
		slice = append(slice, whole[index])
	}
	return slice
}

func requireSameBytes(t *testing.T, what string, got, want []model.ReferenceLink) {
	t.Helper()
	gotBytes, err := json.Marshal(got)
	if err != nil {
		t.Fatalf("%s: encode the page: %v", what, err)
	}
	wantBytes, err := json.Marshal(want)
	if err != nil {
		t.Fatalf("%s: encode the whole read's slice: %v", what, err)
	}
	if string(gotBytes) != string(wantBytes) {
		t.Errorf("%s answers\n%s\nwhere the whole read's slice is\n%s", what, gotBytes, wantBytes)
	}
}

func TestAnAdmittedPageIsTheWholeReadsSliceAtEachOffset(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seedAdmissionStates(t, ctx, database.Pool)
	for _, reader := range admissionReaders {
		for _, relation := range admittedRelations(t, ctx, database.Pool, reader.who) {
			if got, want := admittedList(relation.links), referenceList(relation.whole); !slices.Equal(got, want) {
				t.Errorf("%s, %s: the admission lists\n%s\nwhere the whole read lists\n%s", reader.name, relation.name, strings.Join(got, "\n"), strings.Join(want, "\n"))
			}
			for _, limit := range admissionPageLimits {
				for _, offset := range admissionOffsets(len(relation.whole)) {
					page, total, err := loadAdmittedPage(ctx, database.Pool, reader.who, relation.links, offset, limit, text.Origins{})
					if err != nil {
						t.Fatalf("%s, %s: load the page at offset %d, limit %d: %v", reader.name, relation.name, offset, limit, err)
					}
					if total != len(relation.whole) {
						t.Errorf("%s, %s: the page at offset %d, limit %d counts %d, want the whole read's %d", reader.name, relation.name, offset, limit, total, len(relation.whole))
					}
					requireSameBytes(t, reader.name+", "+relation.name+", offset "+strconv.Itoa(offset)+", limit "+strconv.Itoa(limit), page, wholeSlice(relation.whole, offset, limit))
				}
			}
		}
	}

	relations := admittedRelations(t, ctx, database.Pool, accessOutsider)
	find := func(links []admittedLink, kind, id string) (admittedLink, bool) {
		at := slices.IndexFunc(links, func(link admittedLink) bool { return link.kind == kind && link.id == id })
		if at < 0 {
			return admittedLink{}, false
		}
		return links[at], true
	}
	if link, found := find(relations[0].links, graphstore.KindIssue, "PUB-2"); !found || len(link.rows) != 3 || !slices.Equal(link.kinds, []string{"blocks", "mentions"}) {
		t.Errorf("the outsider's links hold the issue PUB-2 (%t) from %d rows with the kinds %v, want it from the issue and its two retired documents with [blocks mentions]",
			found, len(link.rows), link.kinds)
	}
	if link, found := find(relations[2].links, graphstore.KindIssue, "PUB-2"); !found || len(link.rows) != 2 {
		t.Errorf("the outsider's linked_from holds the issue PUB-2 (%t) from %d rows, want it from the issue and its retired document", found, len(link.rows))
	}
	if _, found := find(relations[2].links, string(ItemComment), admissionUndecodedComment); !found {
		t.Errorf("the outsider's linked_from holds no comment %s, so the error ruling below reads no page that holds it", admissionUndecodedComment)
	}
}

func TestOnlyThePageThatHoldsANodeWhoseLoaderFailsFails(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seedAdmissionStates(t, ctx, database.Pool)
	relations := admittedRelations(t, ctx, database.Pool, accessOutsider)
	setCommentAuthor(t, ctx, database.Pool, admissionUndecodedComment, undecodableAuthor)
	if _, err := Closure(ctx, database.Pool, accessOutsider, accessIssue, text.Origins{}); err == nil {
		t.Fatalf("the whole read of %s answers though a comment that links to it has an author that does not decode, so no loader here fails", accessIssue)
	}
	out, in := closureCandidateRows(t, ctx, database.Pool, accessOutsider, accessIssue)
	held := []string{}
	for _, relation := range relations {
		rows := out
		if relation.name == "linked_from" {
			rows = in
		}
		links, err := admitLinks(ctx, database.Pool, accessOutsider, rows)
		if err != nil {
			t.Fatalf("%s: admit while a comment's author does not decode: %v", relation.name, err)
		}
		if relation.name == "members" {
			links = admittedDocuments(links)
		}
		if got, want := admittedList(links), admittedList(relation.links); !slices.Equal(got, want) {
			t.Errorf("%s: a loader that fails changes what the admission lists:\n%s\nwhere it listed\n%s", relation.name, strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
		at := slices.IndexFunc(links, func(link admittedLink) bool {
			return link.kind == string(ItemComment) && link.id == admissionUndecodedComment
		})
		if at >= 0 {
			held = append(held, relation.name)
		}
		for _, limit := range admissionPageLimits {
			for _, offset := range admissionOffsets(len(links)) {
				what := relation.name + ", offset " + strconv.Itoa(offset) + ", limit " + strconv.Itoa(limit)
				page, total, err := loadAdmittedPage(ctx, database.Pool, accessOutsider, links, offset, limit, text.Origins{})
				holds := at >= offset && at < offset+limit
				switch {
				case holds && err == nil:
					t.Errorf("%s holds the comment whose author does not decode and answers", what)
				case !holds && err != nil:
					t.Errorf("%s holds no node whose loader fails and fails: %v", what, err)
				case !holds:
					if total != len(relation.whole) {
						t.Errorf("%s counts %d, want the whole read's %d", what, total, len(relation.whole))
					}
					requireSameBytes(t, what, page, wholeSlice(relation.whole, offset, limit))
				}
			}
		}
	}
	if !slices.Equal(held, []string{"linked_from"}) {
		t.Errorf("the comment whose author does not decode is admitted to %v, want linked_from alone", held)
	}
}

func TestAPageWhoseAdmittedNodeNoLongerLoadsFailsRatherThanShrinks(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seedAdmissionStates(t, ctx, database.Pool)
	_, in := closureCandidateRows(t, ctx, database.Pool, accessOutsider, accessIssue)
	links, err := admitLinks(ctx, database.Pool, accessOutsider, in)
	if err != nil {
		t.Fatalf("admit the links into %s: %v", accessIssue, err)
	}
	at := slices.IndexFunc(links, func(link admittedLink) bool {
		return link.kind == string(ItemComment) && link.id == accessPublicDocComment
	})
	if at < 0 || len(links) < 2 {
		t.Fatalf("the outsider is admitted %d links into %s and the comment %s at %d, so no page holds it beside a page that does not",
			len(links), accessIssue, accessPublicDocComment, at)
	}
	if _, err := database.Pool.Exec(ctx, `insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event, project_key)
		values ('comment', $1, 'comment', 'author', 'live', now(), $2::jsonb, 0, 'PUB')`, accessPublicDocComment, decodableAuthor); err != nil {
		t.Fatalf("reserve the comment %s for alice: %v", accessPublicDocComment, err)
	}
	if _, _, err := loadAdmittedPage(ctx, database.Pool, accessOutsider, links, at, 1, text.Origins{}); err == nil || !strings.Contains(err.Error(), accessPublicDocComment) {
		t.Errorf("the page that holds the comment %s, which no longer loads for the outsider, answers the error %v, want one that names it", accessPublicDocComment, err)
	}
	other := (at + 1) % len(links)
	if _, _, err := loadAdmittedPage(ctx, database.Pool, accessOutsider, links, other, 1, text.Origins{}); err != nil {
		t.Errorf("the page at offset %d, which does not hold the comment, fails: %v", other, err)
	}
}
