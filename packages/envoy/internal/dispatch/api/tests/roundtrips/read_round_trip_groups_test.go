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

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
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
	rows := roundTripRoutes
	if atCut {
		rows = slices.DeleteFunc(slices.Clone(rows), roundTripRoute.refusesACut)
	}
	for _, row := range rows {
		reads = append(reads, roundTripRead{row: row})
	}
	reads = append(reads, roundTripRead{extra: roundTripReplyBlockKinds})
	for _, row := range rows {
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

//nolint:paralleltest // the round-trip tests append to one ROUND_TRIP_REPORT file.
func TestTheInboxReadsSendAFixedNumberOfStatementsAtACut(t *testing.T) {
	testRoundTripReads(t, true, roundTripInboxGroup)
}

//nolint:paralleltest // the round-trip tests append to one ROUND_TRIP_REPORT file.
func TestTheAssignedInboxReadsSendAFixedNumberOfStatementsAtACut(t *testing.T) {
	testRoundTripReads(t, true, roundTripAssignedInboxGroup)
}

//nolint:paralleltest // the round-trip tests append to one ROUND_TRIP_REPORT file.
func TestTheProjectInboxReadsSendAFixedNumberOfStatementsAtACut(t *testing.T) {
	testRoundTripReads(t, true, roundTripProjectInboxGroup)
}

var roundTripCorpora = map[int]threadCorpus{}

func openRoundTripCorpus(t *testing.T, n int) (*store.Store, threadCorpus) {
	t.Helper()
	database := storetest.OpenFilled(t, storetest.Filled{
		Key: fmt.Sprintf("the round-trip thread corpus of %d items of each kind (fillRoundTripCorpus)", n),
		Fill: func(_ context.Context, database *store.Store) error {
			handler, _, served, stop := testserver.NewStoppableTestServer(t, testserver.TestServerOptions{Store: database, Settle: time.Hour})
			defer stop()
			defer testwait.Receive(t, "the server's boot mark", api.ServerBootMarkForTest(served))
			(*api.ServerSuggestionTimeoutForTest(served)) = apitest.SpentRelatedAllowance
			roundTripCorpora[n] = fillRoundTripCorpus(t, handler, served, database, n)
			return nil
		},
	})
	corpus, seeded := roundTripCorpora[n]
	if !seeded {
		t.Fatalf("the round-trip corpus of %d items has a template and no corpus", n)
	}
	return database, corpus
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
	for _, n := range []int{1, roundTripItems} {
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
			if atCut {
				// Reads that answer nothing send one count at each size.
				requireRoundTripCorpusHolds(t, rig.Handler, corpus, n, func(path string) string { return targetAt(t, path) })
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
						testRoundTripAsksWithoutReplies(t, rig, n, when, table, counts)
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
		} else {
			stages = append(slices.Clip(stages), apitest.SeenAgentsStage)
		}
		t.Run(row.label(), func(t *testing.T) {
			runRoundTripRead(t, limited, table, row, row.label()+" (a limited member)", slices.Concat(apitest.SightGateStages, []apitest.ReadStage{{owner}}),
				stages, status, code, testserver.WithAsOf(t, row.Target(corpus), cut), n, "cut", names, descriptions, counts)
		})
	}
	for _, row := range roundTripRoutes {
		if !readsSightInSnapshot[row.pattern] {
			continue
		}
		t.Run(row.label()+" at present", func(t *testing.T) {
			stages, status, code := row.expected("present")
			if slices.ContainsFunc(stages, func(stage apitest.ReadStage) bool { return slices.Contains(stage, "asks.Followers") }) {
				stages = append(slices.Clip(stages), apitest.SeenAgentsStage)
			}
			runRoundTripRead(t, limited, table, row, row.label()+" (a limited member at present)", row.gate("present"),
				stages, status, code, row.Target(corpus), n, "present", names, descriptions, counts)
		})
	}
}

func testRoundTripAsksWithoutReplies(t *testing.T, rig testserver.ReadWireRig, n int, when string, table *strings.Builder, counts map[string]readCounts) {
	t.Helper()
	seed, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Store: rig.Database, Settle: time.Hour})
	issue := apitest.CreateInteractionIssue(t, seed, "RBARE", "Asks without replies", "Scale fixture.").Key
	for i := range n {
		apitest.CreateAnswerListAsk(t, seed, issue, fmt.Sprintf("Question %04d without a reply?", i))
	}
	testserver.AwaitBackgroundWrites(t, served)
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
			if row.refusesACut() {
				continue
			}
			target = testserver.WithAsOf(t, target, cut)
		}
		stages, status, code := row.expected(when)
		t.Run(form.target, func(t *testing.T) {
			runRoundTripRead(t, rig, table, row, "GET "+form.target+" (no ask has a reply)", row.gate(when), stages, status, code, target, n, when, names, descriptions, counts)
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
