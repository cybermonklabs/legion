//go:build testhooks

package access_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

type shortIDRead struct {
	route string
	path  func(id string) string
}

func (read shortIDRead) Of(name, before, after string) shortIDRead {
	return shortIDRead{read.route + name, func(id string) string { return read.path(before + id + after) }}
}

var (
	toReads = []shortIDRead{
		{"GET /api/v1/references?to=", func(reference string) string { return "/api/v1/references?to=" + url.QueryEscape(reference) }},
		{"GET /api/v2/references?to=", func(reference string) string { return "/api/v2/references?to=" + url.QueryEscape(reference) }},
		{"GET /api/v2/reference-node?to=", func(reference string) string { return "/api/v2/reference-node?to=" + url.QueryEscape(reference) }},
	}
	targetReads = []shortIDRead{
		{"GET /api/v1/reference-targets", func(reference string) string { return "/api/v1/reference-targets?ref=" + url.QueryEscape(reference) }},
		{"GET /api/v2/reference-targets", func(reference string) string { return "/api/v2/reference-targets?ref=" + url.QueryEscape(reference) }},
	}
)

func questionMapReads(kind string) []shortIDRead {
	return []shortIDRead{
		{"GET /api/v1/references/questions", func(id string) string { return "/api/v1/references/questions?kind=" + kind + "&id=" + id }},
		{"GET /api/v2/asks?source=", func(id string) string { return "/api/v2/asks?source=" + kind + ":" + id }},
	}
}

const unheldBlockPrefix = "0123abcd"

type shortIDItem struct {
	name, kind, insert, owner, reference, stem string
}

func privateShortIDItems(rig *testserver.PrivateDocumentRig) []shortIDItem {
	issue, handbook := "dispatch://"+rig.Private.Issue, rig.Private.Address()
	return []shortIDItem{
		{"an ask of the private project's issue", "ask", `insert into asks (id, issue_key, author, question) values ($1::uuid, $2, $3::jsonb, $4)`,
			rig.Private.Issue, issue + "/ask/", "a2"},
		{"a comment of the private project's issue", "comment", `insert into comments (id, issue_key, author, body) values ($1::uuid, $2, $3::jsonb, $4)`,
			rig.Private.Issue, issue + "/comment/", "c2"},
		{"a message of the private project's issue", "message", `insert into messages (id, issue_key, author, body) values ($1::uuid, $2, $3::jsonb, $4)`,
			rig.Private.Issue, issue + "/message/", "d2"},
		{"an ask on the private project's handbook", "ask", `insert into asks (id, artifact_id, author, question) values ($1::uuid, $2::uuid, $3::jsonb, $4)`,
			rig.Private.Document, handbook + "/ask/", "a3"},
		{"a comment on the private project's handbook", "comment", `insert into comments (id, artifact_id, author, body) values ($1::uuid, $2::uuid, $3::jsonb, $4)`,
			rig.Private.Document, handbook + "/comment/", "c3"},
	}
}

func (item shortIDItem) Write(t *testing.T, rig *testserver.PrivateDocumentRig, id, text string) {
	t.Helper()
	apitest.SeedExec(t, rig.Database, item.name, item.insert, id, item.owner, apitest.IdPrefixAuthor, text)
	if item.kind == "ask" && item.owner == rig.Private.Issue {
		apitest.SeedAskOpenedEvent(t, rig.Database, item.owner, id)
	}
}

// TestAShortIDAPrivateItemSharesNamesTheItemTheCallerReads: the question map - GET
// /api/v1/references/questions and the source filter of GET /api/v2/asks - resolves a source's
// short id among every item of its kind, and one that an item of the private project shares with an
// item of the public project names the public item for a caller who does not read the private
// project: the unlisted person, at a browser and by a personal token, is answered the short id with
// the status and the body of the public item's whole id. The owner is the control: for them the
// short id is 409 ID_AMBIGUOUS listing both items. An ask and a comment are written on each
// project's handbook, whose question map the read answers, and a message on each project's issue,
// whose text belongs to no document.
// If this test fails because it is brittle, delete it.
func TestAShortIDAPrivateItemSharesNamesTheItemTheCallerReads(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateDocumentRig(t, testserver.TestServerOptions{})
	apitest.AwaitNoSettlementOwed(t, rig.Database)
	unlisted := rig.DeniedCallers(t)[:2]
	for _, item := range []struct{ kind, insert, private, public, prefix string }{
		{"ask", `insert into asks (id, artifact_id, author, question) values ($1::uuid, $2::uuid, $3::jsonb, $4)`,
			rig.Private.Document, rig.Public.Document, "a5000002"},
		{"comment", `insert into comments (id, artifact_id, author, body) values ($1::uuid, $2::uuid, $3::jsonb, $4)`,
			rig.Private.Document, rig.Public.Document, "c5000002"},
		{"message", `insert into messages (id, issue_key, author, body) values ($1::uuid, $2, $3::jsonb, $4)`,
			rig.Private.Issue, rig.Public.Issue, "d5000002"},
	} {
		hidden, twin := apitest.ChosenID(item.prefix, 1), apitest.ChosenID(item.prefix, 2)
		apitest.SeedExec(t, rig.Database, "the private "+item.kind, item.insert, hidden, item.private, apitest.IdPrefixAuthor, "The private "+item.kind+" that shares its prefix.")
		apitest.SeedExec(t, rig.Database, "the public "+item.kind, item.insert, twin, item.public, apitest.IdPrefixAuthor, "The public "+item.kind+" that shares its prefix.")
		for _, read := range questionMapReads(item.kind) {
			for _, caller := range unlisted {
				named := read.route + ", the " + item.kind + ", " + caller.Name
				short, whole := rig.Answer(caller, http.MethodGet, read.path(item.prefix), "", ""), rig.Answer(caller, http.MethodGet, read.path(twin), "", "")
				shortBody, wholeBody := apitest.ReadTimeField.ReplaceAllString(short.Body.String(), ""), apitest.ReadTimeField.ReplaceAllString(whole.Body.String(), "")
				if short.Code != whole.Code || shortBody != wholeBody {
					t.Errorf("%s: the short id %s a private %s shares with a public one answers %d %s, and the public one's whole id %d %s; want the public one's answer",
						named, item.prefix, item.kind, short.Code, strings.TrimSpace(short.Body.String()), whole.Code, strings.TrimSpace(whole.Body.String()))
				}
			}
			listed := rig.Answer(apitest.ShortIDOwner, http.MethodGet, read.path(item.prefix), "", "")
			if body := listed.Body.String(); listed.Code != http.StatusConflict || !strings.Contains(body, hidden) || !strings.Contains(body, twin) {
				t.Errorf("%s, the %s, the owner: the short id %s answers %d %s, want 409 ID_AMBIGUOUS listing %s and %s",
					read.route, item.kind, item.prefix, listed.Code, strings.TrimSpace(body), hidden, twin)
			}
		}
	}
}

// TestAShortIDOnlyPrivateItemsCarryIsNotAmbiguousToACallerWhoDoesNotReadThem: a reference whose
// short id two items of the private project carry in the owner the reference names - an ask, a
// comment and a message of its issue, and an ask and a comment on its handbook - is answered by GET
// /api/v1/references?to=, GET /api/v2/references?to=, GET /api/v2/reference-node?to= and both
// reference-targets reads, to the unlisted person at a browser and by a personal token, exactly as a short id nothing carries
// (answerDifferences), so no answer lists either item or says the id is ambiguous. The owner is the
// control: ?to= is 409 ID_AMBIGUOUS listing both items, and reference-targets answers the reference
// ambiguous.
func TestAShortIDOnlyPrivateItemsCarryIsNotAmbiguousToACallerWhoDoesNotReadThem(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateDocumentRig(t, testserver.TestServerOptions{})
	unlisted := rig.DeniedCallers(t)[:2]
	for _, item := range privateShortIDItems(rig) {
		two, none := item.stem+"000002", item.stem+"000009"
		first, second := apitest.ChosenID(two, 1), apitest.ChosenID(two, 2)
		for _, id := range []string{first, second} {
			item.Write(t, rig, id, "The private "+item.kind+" that shares its prefix.")
		}
		ambiguous := func(answer string) bool { return strings.Contains(answer, `"ambiguous":true`) }
		listsBoth := func(answer string) bool { return strings.Contains(answer, first) && strings.Contains(answer, second) }
		for _, group := range []struct {
			reads  []shortIDRead
			status int
			names  func(string) bool
		}{
			{toReads, http.StatusConflict, listsBoth},
			{targetReads, http.StatusOK, ambiguous},
		} {
			for _, whole := range group.reads {
				read := whole.Of("", item.reference, "")
				for _, caller := range unlisted {
					shared, nothing := rig.Answer(caller, http.MethodGet, read.path(two), "", ""), rig.Answer(caller, http.MethodGet, read.path(none), "", "")
					if differences := apitest.AnswerDifferences(shared, nothing, strings.NewReplacer(none, two)); len(differences) > 0 {
						t.Errorf("%s, %s, %s: the short id %s two private items carry %s; want the answer of the short id %s, which nothing carries",
							read.route, item.name, caller.Name, two, strings.Join(differences, "; "), none)
					}
				}
				listed := rig.Answer(apitest.ShortIDOwner, http.MethodGet, read.path(two), "", "")
				if listed.Code != group.status || !group.names(listed.Body.String()) {
					t.Errorf("%s, %s, the owner: the short id %s answers %d %s, want %d naming the id ambiguous",
						read.route, item.name, two, listed.Code, strings.TrimSpace(listed.Body.String()), group.status)
				}
			}
		}
	}
}

// TestAShortIDThatNamesNothingTheCallerReadsKeepsTheIDItWrote: an id written short that names
// nothing the caller reads is kept as written by every read that resolves one - GET
// /api/v1/references?to=, GET /api/v2/references?to= and GET /api/v2/reference-node?to= (wholeReference), GET
// /api/v1/references/questions and the source filter of GET /api/v2/asks (questionSourceID),
// and both reference-targets reads (wholeReferences) - and each answer names the id as written. For
// an ask, a comment and a message of the private project's issue, and an ask and a comment on its
// handbook, each named as the item and as a block of it, the unlisted person, at a browser and by
// a personal token, is answered a short id only the private item carries exactly as a short id
// nothing carries (answerDifferences), since the prefix lookup leaves that item out for them
// (refs.Viewer.Projects). A block of the public project's handbook written as a prefix no block
// carries keeps its block id for every caller. The owner is the control: the short id only the
// private item carries names that item for them, so no read answers the owner it as the short id
// nothing carries.
func TestAShortIDThatNamesNothingTheCallerReadsKeepsTheIDItWrote(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateDocumentRig(t, testserver.TestServerOptions{})
	unlisted := rig.DeniedCallers(t)[:2]
	for _, item := range privateShortIDItems(rig) {
		one, none := item.stem+"000001", item.stem+"000009"
		item.Write(t, rig, apitest.ChosenID(one, 1), "The private "+item.kind+" no other carries the prefix of.")
		var reads []shortIDRead
		for _, to := range toReads {
			reads = append(reads, to.Of(" of the "+item.kind, item.reference, ""), to.Of(" of a block of the "+item.kind, item.reference, "#b-b1"))
		}
		reads = append(reads, questionMapReads(item.kind)...)
		for _, targets := range targetReads {
			reads = append(reads, targets.Of("", item.reference, ""))
		}
		as := strings.NewReplacer(none, one)
		for _, short := range reads {
			for _, caller := range unlisted {
				named := short.route + ", " + item.name + ", " + caller.Name
				hidden, nothing := rig.Answer(caller, http.MethodGet, short.path(one), "", ""), rig.Answer(caller, http.MethodGet, short.path(none), "", "")
				for _, answer := range []struct {
					written string
					read    *httptest.ResponseRecorder
				}{{one, hidden}, {none, nothing}} {
					if !strings.Contains(answer.read.Body.String(), answer.written) {
						t.Errorf("%s: the short id %s answers %d %s, which loses the id as written", named, answer.written,
							answer.read.Code, strings.TrimSpace(answer.read.Body.String()))
					}
				}
				if differences := apitest.AnswerDifferences(hidden, nothing, as); len(differences) > 0 {
					t.Errorf("%s: the short id %s only the private %s carries %s; want the answer of the short id %s, which nothing carries",
						named, one, item.kind, strings.Join(differences, "; "), none)
				}
			}
			ownerHidden, ownerNothing := rig.Answer(apitest.ShortIDOwner, http.MethodGet, short.path(one), "", ""), rig.Answer(apitest.ShortIDOwner, http.MethodGet, short.path(none), "", "")
			if differences := apitest.AnswerDifferences(ownerHidden, ownerNothing, as); len(differences) == 0 {
				t.Errorf("%s, %s, %s: the short id %s answers as the short id %s, which nothing carries; want the private %s it names",
					short.route, item.name, apitest.ShortIDOwner.Name, one, none, item.kind)
			}
		}
	}

	for _, to := range toReads {
		for _, caller := range slices.Concat(unlisted, []apitest.DocumentCaller{apitest.ShortIDOwner}) {
			answer := rig.Answer(caller, http.MethodGet, to.path(rig.Public.Address()+"#b-"+unheldBlockPrefix), "", "")
			if !strings.Contains(answer.Body.String(), unheldBlockPrefix) {
				t.Errorf("%s of a block of the public project's handbook, %s: the short block id %s answers %d %s, which loses the id as written",
					to.route, caller.Name, unheldBlockPrefix, answer.Code, strings.TrimSpace(answer.Body.String()))
			}
		}
	}
}
