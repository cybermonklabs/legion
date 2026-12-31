//go:build testhooks

package roundtrips_test

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	askroutes "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks/routes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type roundTripGroup string

const (
	roundTripAskGroup              roundTripGroup = "ask reads"
	roundTripThreadGroup           roundTripGroup = "reply thread and comment reads"
	roundTripInboxGroup            roundTripGroup = "Inbox reads"
	roundTripAssignedInboxGroup    roundTripGroup = "assigned Inbox reads"
	roundTripProjectInboxGroup     roundTripGroup = "project Inbox reads"
	roundTripDisplayTreeGroup      roundTripGroup = "display-tree reads"
	roundTripInboxDisplayTreeGroup roundTripGroup = "Inbox display-tree reads"
	roundTripLimitedMemberGroup    roundTripGroup = "a limited member's ask reads"
)

type roundTripExtra string

const (
	roundTripRowRead         roundTripExtra = ""
	roundTripReplyBlockKinds roundTripExtra = "reply-block-kinds"
	roundTripDisplayTrees    roundTripExtra = "display-trees"
	roundTripMissingRoots    roundTripExtra = "missing-roots"
	roundTripStoredRoster    roundTripExtra = "stored-roster"
	roundTripLimitedMember   roundTripExtra = "limited-member"
	roundTripNoReplies       roundTripExtra = "no-replies"
	roundTripDeletedPosts    roundTripExtra = "deleted-posts"
)

type roundTripRead struct {
	extra roundTripExtra
	row   roundTripRoute
}

func roundTripReads(atCut bool) []roundTripRead {
	var reads []roundTripRead
	for _, row := range roundTripRoutes {
		reads = append(reads, roundTripRead{row: row})
	}
	reads = append(reads, roundTripRead{extra: roundTripReplyBlockKinds})
	for _, row := range roundTripRoutes {
		reads = append(reads, roundTripRead{extra: roundTripDisplayTrees, row: row})
	}
	if !atCut {
		reads = append(reads, roundTripRead{extra: roundTripMissingRoots}, roundTripRead{extra: roundTripStoredRoster}, roundTripRead{extra: roundTripDeletedPosts})
	} else {
		reads = append(reads, roundTripRead{extra: roundTripLimitedMember})
	}
	return append(reads, roundTripRead{extra: roundTripNoReplies})
}

func roundTripGroupOf(read roundTripRead, atCut bool) roundTripGroup {
	inbox := read.row.pattern == apitest.InboxRoute
	switch {
	case read.extra == roundTripReplyBlockKinds && atCut:
		return roundTripDisplayTreeGroup
	case read.extra == roundTripReplyBlockKinds:
		return roundTripAskGroup
	case read.extra == roundTripDisplayTrees && inbox:
		return roundTripInboxDisplayTreeGroup
	case read.extra == roundTripDisplayTrees, read.extra == roundTripDeletedPosts:
		return roundTripDisplayTreeGroup
	case read.extra == roundTripMissingRoots, read.extra == roundTripStoredRoster, read.extra == roundTripNoReplies:
		return roundTripThreadGroup
	case read.extra == roundTripLimitedMember:
		return roundTripLimitedMemberGroup
	case inbox && atCut && read.row.query == "assignee=me":
		return roundTripAssignedInboxGroup
	case inbox && atCut && strings.HasPrefix(read.row.query, "project="):
		return roundTripProjectInboxGroup
	case inbox:
		return roundTripInboxGroup
	}
	switch read.row.pattern {
	case apitest.SingleAskRoute, v2AskRoute, apitest.IssueAsksRoute, apitest.V2IssueAsksRoute, artifactAsksRoute, v2ArtifactAsksRoute:
		return roundTripAskGroup
	default:
		return roundTripThreadGroup
	}
}

//nolint:paralleltest // the round-trip tests append to one ROUND_TRIP_REPORT file.
func TestTheAskReadsSendEachStageInOneRoundTrip(t *testing.T) {
	testRoundTripReads(t, false, roundTripAskGroup)
}

//nolint:paralleltest // it empties the process's display-tree cache (pmdoc.ForgetDisplayTreesForTest), and the round-trip tests append to one ROUND_TRIP_REPORT file.
func TestTheDisplayTreeReadsSendEachStageInOneRoundTrip(t *testing.T) {
	testRoundTripReads(t, false, roundTripDisplayTreeGroup)
}

//nolint:paralleltest // it empties the process's display-tree cache (pmdoc.ForgetDisplayTreesForTest), and the round-trip tests append to one ROUND_TRIP_REPORT file.
func TestTheInboxDisplayTreeReadsSendEachStageInOneRoundTrip(t *testing.T) {
	testRoundTripReads(t, false, roundTripInboxDisplayTreeGroup)
}

//nolint:paralleltest // the round-trip tests append to one ROUND_TRIP_REPORT file.
func TestTheReplyThreadAndCommentReadsSendEachStageInOneRoundTrip(t *testing.T) {
	testRoundTripReads(t, false, roundTripThreadGroup)
}

//nolint:paralleltest // the round-trip tests append to one ROUND_TRIP_REPORT file.
func TestTheInboxReadsSendEachStageInOneRoundTrip(t *testing.T) {
	testRoundTripReads(t, false, roundTripInboxGroup)
}

// TestTheFirstPartOfTheRoundTripCorpusHoldsItsRepliesAndWordingsAtACut is the first of the four
// cases that open api_round_trips_at_a_cut_test and make the corpus templates its cases that count
// reads clone, so no fill lands in one of those. The 1,000-item corpus is a chain of templates, one
// per part of its fill (roundTripCorpusParts); each of the first three cases opens the next one, so
// it pays one part and checks at a cut the kinds that part adds. Each part ends in an analyze, so
// no case plans its reads from statistics that autovacuum took halfway through the copies.
// openRoundTripCorpusPart makes the parts before the one it opens where no case has, so a run of
// one case alone, or in any order, fills the same corpus.
//
// This case opens the part that writes the handler's items, the copies of ask replies, backlinks
// and comment replies, and the long ask's wordings. A read at a cut omits the backlink count, which
// the fill reads at the present.
//
//nolint:paralleltest // a parallel case would wait for the serial ones, and the fill would land in the first of them.
func TestTheFirstPartOfTheRoundTripCorpusHoldsItsRepliesAndWordingsAtACut(t *testing.T) {
	handler, corpus, at := openRoundTripCorpusPartAtACut(t, 1000, 1)
	read := apitest.RoundTripSeedRead[askroutes.AskRead](t, handler, at("/api/v1/asks/"+corpus.ask))
	apitest.RequireSeedCount(t, "long-ask replies", len(read.Replies), 1000)
	apitest.RequireSeedCount(t, "long-ask edits", len(read.Edits), 1000)
	comments := apitest.RoundTripSeedRead[core.CommentReadForTest](t, handler, at("/api/v1/comments/"+corpus.comment))
	apitest.RequireSeedCount(t, "comment thread replies", len(comments.Replies), 1000)
}

// TestTheSecondPartOfTheRoundTripCorpusHoldsItsAsksAtACut opens the part that writes the copies of
// issue asks and document asks.
//
//nolint:paralleltest // a parallel case would wait for the serial ones, and the fill would land in the first of them.
func TestTheSecondPartOfTheRoundTripCorpusHoldsItsAsksAtACut(t *testing.T) {
	handler, corpus, at := openRoundTripCorpusPartAtACut(t, 1000, 2)
	requireRoundTripListedAsksHold(t, handler, corpus, 1000, at)
	requireRoundTripInboxHolds(t, handler, 1000, at)
}

// TestTheThirdPartOfTheRoundTripCorpusHoldsItsAnswersAtACut opens the part that writes the
// personal threads, whose pages serve no cut, and the long ask's answers.
//
//nolint:paralleltest // a parallel case would wait for the serial ones, and the fill would land in the first of them.
func TestTheThirdPartOfTheRoundTripCorpusHoldsItsAnswersAtACut(t *testing.T) {
	handler, corpus, at := openRoundTripCorpusPartAtACut(t, 1000, len(roundTripCorpusParts))
	read := apitest.RoundTripSeedRead[askroutes.AskRead](t, handler, at("/api/v1/asks/"+corpus.ask))
	apitest.RequireSeedCount(t, "long-ask answers", len(read.Answers), 1000)
}

//nolint:paralleltest // a parallel case would wait for the serial ones, and the fill would land in the first of them.
func TestTheOneItemRoundTripCorpusHoldsEachKindAtACut(t *testing.T) {
	handler, corpus, at := openRoundTripCorpusPartAtACut(t, 1, len(roundTripCorpusParts))
	requireRoundTripCorpusHolds(t, handler, corpus, 1, at)
}

//nolint:paralleltest // the round-trip tests append to one ROUND_TRIP_REPORT file.
func TestTheAskReadsSendAFixedNumberOfStatementsAtACut(t *testing.T) {
	testRoundTripReads(t, true, roundTripAskGroup)
}

//nolint:paralleltest // the round-trip tests append to one ROUND_TRIP_REPORT file.
func TestTheLimitedMembersAskReadsSendAFixedNumberOfStatementsAtACut(t *testing.T) {
	testRoundTripReads(t, true, roundTripLimitedMemberGroup)
}

//nolint:paralleltest // the round-trip tests append to one ROUND_TRIP_REPORT file.
func TestTheReplyThreadAndCommentReadsSendAFixedNumberOfStatementsAtACut(t *testing.T) {
	testRoundTripReads(t, true, roundTripThreadGroup)
}

//nolint:paralleltest // it empties the process's display-tree cache (pmdoc.ForgetDisplayTreesForTest), and the round-trip tests append to one ROUND_TRIP_REPORT file.
func TestTheDisplayTreeReadsSendAFixedNumberOfStatementsAtACut(t *testing.T) {
	testRoundTripReads(t, true, roundTripDisplayTreeGroup)
}

//nolint:paralleltest // it empties the process's display-tree cache (pmdoc.ForgetDisplayTreesForTest), and the round-trip tests append to one ROUND_TRIP_REPORT file.
func TestTheInboxDisplayTreeReadsSendAFixedNumberOfStatementsAtACut(t *testing.T) {
	testRoundTripReads(t, true, roundTripInboxDisplayTreeGroup)
}

var roundTripCorpora = map[int]threadCorpus{}

func openRoundTripCorpus(t *testing.T, n int) (*store.Store, threadCorpus) {
	t.Helper()
	database := openRoundTripCorpusPart(t, n, len(roundTripCorpusParts))
	corpus, seeded := roundTripCorpora[n]
	if !seeded {
		t.Fatalf("the round-trip corpus of %d items has a template and no corpus", n)
	}
	return database, corpus
}

func openRoundTripCorpusPart(t *testing.T, n, part int) *store.Store {
	t.Helper()
	var filled *storetest.Filled
	for at, fill := range roundTripCorpusParts[:part] {
		filled = &storetest.Filled{
			Key:  fmt.Sprintf("the round-trip thread corpus of %d items of each kind through part %d (roundTripCorpusParts)", n, at+1),
			From: filled,
			Fill: func(_ context.Context, database *store.Store) error {
				handler, _, served, stop := testserver.NewStoppableTestServer(t, testserver.TestServerOptions{Store: database, Settle: time.Hour})
				defer stop()
				defer testwait.Receive(t, "the server's boot mark", api.ServerBootMarkForTest(served))
				(*api.ServerSuggestionTimeoutForTest(served)) = apitest.SpentRelatedAllowance
				fill(t, handler, served, database, n)
				return nil
			},
		}
	}
	return storetest.OpenFilled(t, *filled)
}

func openRoundTripCorpusPartAtACut(t *testing.T, n, part int) (http.Handler, threadCorpus, func(path string) string) {
	t.Helper()
	database := openRoundTripCorpusPart(t, n, part)
	cut := apitest.DatabaseCut(t, database)
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: database, Settle: time.Hour})
	return handler, roundTripSeedOf(t, n).c, func(path string) string { return testserver.WithAsOf(t, path, cut) }
}

func testRoundTripReads(t *testing.T, atCut bool, group roundTripGroup) {
	t.Helper()
	var reads []roundTripRead
	for _, read := range roundTripReads(atCut) {
		if roundTripGroupOf(read, atCut) == group {
			reads = append(reads, read)
		}
	}
	if len(reads) == 0 {
		t.Fatalf("no round-trip read is in the group of %s (atCut %t)", group, atCut)
	}
	table := roundTripTable(t, atCut)
	when := "present"
	if atCut {
		when = "cut"
	}
	counts := map[string]readCounts{}
	for _, n := range []int{1, 1000} {
		t.Run(fmt.Sprintf("n=%d", n), func(t *testing.T) {
			database, corpus := openRoundTripCorpus(t, n)
			var cut asof.Cut
			if atCut {
				cut = apitest.DatabaseCut(t, database)
			}
			names, descriptions := testserver.RoundTripStatementNames(t, cut)
			rig := testserver.NewReadWireRig(t, database, 2, testserver.TestServerOptions{})
			first, second := rig.Acquire(t), rig.Acquire(t)
			first.Release()
			second.Release()
			targetAt := func(t *testing.T, target string) string {
				if atCut {
					return testserver.WithAsOf(t, target, cut)
				}
				return target
			}
			for i, read := range reads {
				switch read.extra {
				case roundTripRowRead:
					t.Run(read.row.label(), func(t *testing.T) {
						runRoundTripRow(t, rig, table, read.row, targetAt(t, read.row.Target(corpus)), n, when, names, descriptions, counts)
					})
				case roundTripDisplayTrees:
					if i > 0 && reads[i-1].extra == roundTripDisplayTrees {
						continue
					}
					t.Run(string(read.extra), func(t *testing.T) {
						for _, tree := range reads[i:] {
							if tree.extra != roundTripDisplayTrees {
								break
							}
							t.Run(tree.row.label(), func(t *testing.T) {
								runDisplayTreeRow(t, rig, table, tree.row, targetAt(t, tree.row.Target(corpus)), n, when, names, descriptions, counts)
							})
						}
					})
				case roundTripReplyBlockKinds:
					t.Run(string(read.extra), func(t *testing.T) {
						testRoundTripReplyBlockKinds(t, rig, corpus, targetAt, n, when, table, names, descriptions, counts)
					})
				case roundTripMissingRoots:
					t.Run(string(read.extra), func(t *testing.T) {
						testRoundTripMissingRoots(t, rig, n, when, table, names, descriptions)
					})
				case roundTripStoredRoster:
					t.Run(string(read.extra), func(t *testing.T) {
						seed, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: rig.Database, Settle: time.Hour})
						testRoundTripRoster(t, rig.Database, seed, rig.Handler, n, table, names, descriptions, counts)
					})
				case roundTripLimitedMember:
					t.Run(string(read.extra), func(t *testing.T) {
						testRoundTripLimitedMember(t, rig, corpus, n, table, counts)
					})
				case roundTripNoReplies:
					t.Run(string(read.extra), func(t *testing.T) {
						seed, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: rig.Database, Settle: time.Hour})
						testRoundTripAsksWithoutReplies(t, rig, seed, n, when, table, counts)
					})
				case roundTripDeletedPosts:
					t.Run(string(read.extra), func(t *testing.T) {
						testRoundTripDeletedPosts(t, rig, corpus, n, table, names, descriptions, counts)
					})
				default:
					t.Fatalf("no reader for the round-trip read %q", read.extra)
				}
			}
		})
	}
}

func testRoundTripLimitedMember(t *testing.T, rig testserver.ReadWireRig, corpus threadCorpus, n int, table *strings.Builder, counts map[string]readCounts) {
	t.Helper()
	testserver.SeedMember(t, rig.Database, core.Deps{}, apitest.AccessRestricted, "restricted", "")
	for _, project := range []string{"RHEAVY", "RINB"} {
		granted := apitest.DispatchRequest(t, rig.Handler, http.MethodPut, "/api/v2/projects/"+project+"/access/persons/"+apitest.AccessRestricted, nil, "alice")
		if granted.Code != http.StatusOK {
			t.Fatalf("grant %s to the limited member: %d %s", project, granted.Code, granted.Body.String())
		}
	}
	cut := apitest.DatabaseCut(t, rig.Database)
	names, descriptions := testserver.RoundTripStatementNames(t, cut)
	limited := rig
	limited.Login = apitest.AccessRestricted
	for _, row := range roundTripRoutes {
		if row.query != "" || row.pattern != apitest.SingleAskRoute && row.pattern != apitest.IssueAsksRoute {
			continue
		}
		stages, status, code := row.expected("cut")
		for i, stage := range stages {
			if at := slices.Index(stage, "asof.AskAnchorBlocksNotGivenStatement"); at >= 0 {
				stages[i] = slices.Insert(slices.Clone(stage), at+1, "pastWaitingOnStatement")
			}
		}
		owner := "seenAskStatement"
		if row.pattern == apitest.IssueAsksRoute {
			owner = "sightIssueStatement"
		}
		t.Run(row.label(), func(t *testing.T) {
			runRoundTripRead(t, limited, table, row, row.label()+" (a limited member)", slices.Concat(apitest.SightGateStages, []apitest.ReadStage{{owner}}),
				stages, status, code, testserver.WithAsOf(t, row.Target(corpus), cut), n, "cut", names, descriptions, counts)
		})
	}
}

func testRoundTripAsksWithoutReplies(t *testing.T, rig testserver.ReadWireRig, seed http.Handler, n int, when string, table *strings.Builder, counts map[string]readCounts) {
	t.Helper()
	question := func(i int) []string { return []string{fmt.Sprintf("Question %04d without a reply?", i)} }
	issue := apitest.CreateInteractionIssue(t, seed, "RBARE", "Asks without replies", "Scale fixture.").Key
	ask := apitest.CreateAnswerListAsk(t, seed, issue, question(0)[0])
	copyRoundTripUnit(t, rig.Database, roundTripUnit{ids: []string{ask.ID}, tokens: question(0)}, 1, n, question)
	cut := apitest.DatabaseCut(t, rig.Database)
	names, descriptions := testserver.RoundTripStatementNames(t, cut)
	for _, form := range []struct{ pattern, query, target string }{
		{apitest.IssueAsksRoute, "thread=1", "/api/v1/issues/" + issue + "/asks?thread=1"},
		{apitest.InboxRoute, "project=RDOC", "/api/v1/inbox?project=RBARE"},
		{apitest.V2AsksRoute, "project=RINB&state=open&include=thread", "/api/v2/asks?project=RBARE&state=open&include=thread"},
	} {
		listed := apitest.DispatchRequest(t, seed, http.MethodGet, form.target, nil, rig.Login).Body.String()
		if held := strings.Count(listed, "without a reply?"); held < n && form.pattern != apitest.V2AsksRoute {
			t.Fatalf("%s holds %d of the %d asks: %.300s", form.target, held, n, listed)
		}
		row, target := roundTripRowOf(t, form.pattern, form.query), form.target
		if when == "cut" {
			target = testserver.WithAsOf(t, target, cut)
		}
		stages, status, code := row.expected(when)
		t.Run(form.target, func(t *testing.T) {
			runRoundTripRead(t, rig, table, row, "GET "+form.target+" (no ask has a reply)", apitest.SightGateStages, stages, status, code, target, n, when, names, descriptions, counts)
		})
	}
}

func testRoundTripDeletedPosts(t *testing.T, rig testserver.ReadWireRig, corpus threadCorpus, n int, table *strings.Builder,
	names map[string]string, descriptions map[string]bool, counts map[string]readCounts) {
	t.Helper()
	deleted, err := rig.Database.Pool.Exec(t.Context(), `
		update comments
		set body = '', suggestion = null, replies_to_block = null, deleted_at = now(), deleted_by = '{"kind":"user","id":"alice"}'::jsonb
		where $1 in (id, reply_to)
	`, corpus.comment)
	if err != nil {
		t.Fatal(err)
	}
	apitest.RequireSeedCount(t, "deleted posts of the comment thread", int(deleted.RowsAffected()), n+1)
	for _, row := range []roundTripRoute{roundTripRowOf(t, apitest.V1CommentRoute, ""), roundTripRowOf(t, apitest.V2CommentRoute, "")} {
		t.Run(row.label(), func(t *testing.T) {
			pmdoc.ForgetDisplayTreesForTest()
			stages, status, code := row.expected("present")
			response, read := rig.Request(t, row.Target(corpus), true)
			measurement := measureRead(t, names, descriptions, read)
			label := row.label() + " (Dispatch-Trees: 1, every post deleted)"
			reportReadResponse(t, table, label, n, "present", "cold", response, measurement, status, code)
			row.requireStages(t, measurement, "present", status, stages)
			compareRoundTripSizes(t, counts, label, n, measurement)
		})
	}
}
