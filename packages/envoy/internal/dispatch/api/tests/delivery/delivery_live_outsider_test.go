//go:build testhooks

package delivery_test

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery/measures"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// TestAnOutsiderFindsNothingOfAPrivateProjectInTheDeliveryViews: VAULT is private to one full member.
// That member and another hold the timeline, the measures and the pipeline over real sockets, and so
// does an agent of the listed member whose token names HUB alone. The listed member's timeline shows
// VAULT's issue, its unowned P0, its component, its session, the group of that session and one of
// HUB's, that session as the first or the last writer of two groups of HUB's sessions, the issue of its
// pull request that waited for a deploy as the window began, and sixteen pull requests that VAULT
// hides: by the issue of the delivery, of the stored head or of both, beside one of HUB's too, by a
// link of VAULT's issue, alone, beside a link of HUB's or on a pull request of HUB's, to the pull
// request itself, also with a slash at its end, to its files or to a comment or a review of it, or by a
// key in the pull request's own title or branch, also one that no issue has, in small letters in a
// branch, or beside a link of HUB's. Its pipeline counts the runs of three of those, by the run's pull
// request number, by its commit alone, by its branch alone, or by one of these beside the other of a
// pull request of HUB's, one of the three with its head stored under other letters of the repository's
// name; two of no known pull request, by the commit and by the number; and two whose own branch names
// VAULT's issue: in small letters on the commit of a pull request of HUB's, and with the number of one
// that is not stored and that HUB's issue links. Each view tells the listed member the last error,
// which names VAULT's issue. The outsider's and the agent's views show none of that, nor the key of the
// VAULT parent that HUB's Fig repair has its priority from: they keep what HUB holds or alone links,
// the group of HUB's session alone, the two groups that VAULT's session wrote to, without its title and
// with that of HUB's session, the pull request of HUB's session in the other group under that session's
// own title, HUB's pull request by VAULT's session without that session's title, the pull request that
// names no issue, the runs of HUB's pull requests, by the number, the commit or the branch, a failing
// job of both projects with HUB's run alone, HUB's slowest job alone, and that there is an error.
// Another error of VAULT's, a P0, a merge, a new title of its session and a failed run then reach the
// listed member, and no frame that the two others are sent up to HUB's next P0 and failed run names
// them.
func TestAnOutsiderFindsNothingOfAPrivateProjectInTheDeliveryViews(t *testing.T) {
	t.Parallel()
	world := newOutsiderViewWorld(t)
	for i := range int64(measures.SlowestMinResults) {
		world.failRun(t, outsiderRun{id: 6000 + i, number: 9071, ago: 30 * time.Hour, jobs: []string{"numbat suite"}})
		world.failRun(t, outsiderRun{id: 6500 + i, number: 9072, ago: 30 * time.Hour, jobs: []string{"damson suite"}})
	}
	world.makeVault(t, model.ProjectPrivate)
	listed, outsiders := world.openAll(t)

	requireAllOf(t, "the listed member's timeline", listed.bodies["timeline"], append([]string{"no such session", "Mirabelle notes", `"priority_from":"` + world.outage + `"`}, world.shownToListed...))
	requireAllOf(t, "the listed member's measures", listed.bodies["measures"], []string{`"key":"` + world.outage + `"`, "Axolotl", "no such session"})
	requireAllOf(t, "the listed member's pipeline", listed.bodies["pipeline"], []string{"no such session"})
	for view, body := range listed.bodies {
		requireAllOf(t, "the listed member's "+view, body, []string{`"last_event_at":"`})
	}
	requireChecks(t, "the listed member's pipeline", listed.bodies["pipeline"], 2*measures.SlowestMinResults+12, []string{
		"bilby suite: 1 of 1, last in " + outsiderRunURL(7103),
		"degu suite: 1 of 1, last in " + outsiderRunURL(7106),
		"echidna suite: 1 of 1, last in " + outsiderRunURL(7101),
		"jackal suite: 1 of 1, last in " + outsiderRunURL(7107),
		"jerboa suite: 1 of 1, last in " + outsiderRunURL(7105),
		"kinkajou suite: 1 of 1, last in " + outsiderRunURL(7102),
		"medlar suite: 1 of 1, last in " + outsiderRunURL(outsiderMedlarRun),
		"plum suite: 2 of 2, last in " + outsiderRunURL(7101),
		"potto suite: 1 of 1, last in " + outsiderRunURL(7110),
		"quandong suite: 1 of 1, last in " + outsiderRunURL(outsiderQuandongRun),
		"tarsier suite: 1 of 1, last in " + outsiderRunURL(7108),
		"wallaby suite: 1 of 1, last in " + outsiderRunURL(7109),
	}, []string{"damson suite", "numbat suite"})
	for _, page := range outsiders {
		page.requireNothingOfVaultSoFar(t, "at first", append([]string{"numbat"}, world.vaultMarkers...))
		for view, body := range page.bodies {
			requireTheFixedError(t, page.who+"'s "+view, body)
		}
		requireAllOf(t, page.who+"'s timeline", page.bodies["timeline"], []string{"Plum harvest", "plum jam", "Fig repair", "fig repair",
			"Cherry outage", "Orchard", "kiwi bump", "Sorrel backlog", "Damson crew", "Bullace crew", "Mirabelle notes", "Plum notes", "medlar jelly", `"parent_agent":"Medlar notes"`,
			"loquat link", "rowan jelly", `"created_by":{"kind":"session","id":"` + vaultSession + `"}`, `"updated_by":{"kind":"session","id":"` + vaultSession + `"}`, "#9072", "#9075", "#9077", "#9086", "#9089", "#9090"})
		requireAllOf(t, page.who+"'s measures", page.bodies["measures"], []string{"Cherry outage", "Fig repair"})
		requireChecks(t, page.who+"'s pipeline", page.bodies["pipeline"], measures.SlowestMinResults+3, []string{
			"medlar suite: 1 of 1, last in " + outsiderRunURL(outsiderMedlarRun),
			"plum suite: 1 of 1, last in " + outsiderRunURL(outsiderPlumRun),
			"quandong suite: 1 of 1, last in " + outsiderRunURL(outsiderQuandongRun),
		}, []string{"damson suite"})
	}

	world.fail(t, "record issue.deployed for acme/widgets#9071 on "+world.vault+": the ibis session ended")
	listed.takeUntilError(t, "the ibis session ended")
	world.merge(t, outsiderMerge{number: 9076, ago: 4 * time.Hour, title: "feat: ibex export", delivered: world.vault, head: world.vault, session: vaultSession})
	world.file(t, "VAULT", "Ibex outage", map[string]any{"priority": 0})
	world.entitle(t, "VAULT", vaultSession, "Ibex notes")
	world.failRun(t, outsiderRun{id: 7104, number: 9071, ago: time.Hour, jobs: []string{"ibex suite"}})
	world.hub.PassQuiet(t)
	listed.takeUntil(t, "views with VAULT's P0, merge, new session title and failed run", func(page *outsiderPage) bool {
		return showsP0("Ibex outage")(page) && page.shows("timeline", "ibex export") && page.shows("timeline", "Ibex notes") && page.shows("pipeline", "ibex suite")
	})
	world.file(t, "HUB", "Quince outage", map[string]any{"priority": 0})
	world.failRun(t, outsiderRun{id: 7003, number: 9072, ago: time.Hour, jobs: []string{"quince suite"}})
	world.hub.PassQuiet(t)
	for _, page := range outsiders {
		page.takeWithout(t, append([]string{"ibis", "Ibex", "ibex", "numbat", "runs/7104"}, world.vaultMarkers...), "views with HUB's next P0 and failed run", func(page *outsiderPage) bool {
			return showsP0("Quince outage")(page) && page.shows("pipeline", "quince suite")
		})
	}
}

// TestAnErrorOfAProjectThatStartsWhileAPageIsOpenReachesNoOneOutsideIt: VAULT is private and all three
// pages are open; the listed member's page, which sees every project, has the words of the last error.
// A third member then starts NEST, private at once or public until each page is sent a P0 of HUB's, and
// the last error names one of its issues. No frame of any page has the words of that error. The listed
// member's page is sent that there is one, and the two others, who are told that sentence already, are
// sent no frame for the next error of VAULT's.
func TestAnErrorOfAProjectThatStartsWhileAPageIsOpenReachesNoOneOutsideIt(t *testing.T) {
	t.Parallel()
	for name, start := range map[string]func(t *testing.T, world *outsiderViewWorld, pages []*outsiderPage){
		"private at once": func(t *testing.T, world *outsiderViewWorld, _ []*outsiderPage) {
			world.checked(t, "NEST's start", func() {
				apitest.AccessWrite(t, world.rig.Database, "start NEST as a private project", func(tx pgx.Tx) error {
					return cmp.Or(world.addNest(t)(tx), world.hideNest(t)(tx))
				})
			})
		},
		"public at first": func(t *testing.T, world *outsiderViewWorld, pages []*outsiderPage) {
			apitest.AccessWrite(t, world.rig.Database, "start NEST", world.addNest(t))
			world.file(t, "HUB", "Greengage outage", map[string]any{"priority": 0})
			world.hub.PassQuiet(t)
			for _, page := range pages {
				page.takeUntil(t, "views read while NEST is public", showsP0("Greengage outage"))
				page.takeWhatWasSent(t)
			}
			world.checked(t, "NEST's change", func() {
				apitest.AccessWrite(t, world.rig.Database, "make NEST private", world.hideNest(t))
			})
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			world := newOutsiderViewWorld(t)
			world.makeVault(t, model.ProjectPrivate)
			listed, outsiders := world.openAll(t)
			world.fail(t, "record issue.deployed for acme/widgets#9071 on "+world.vault+": the ibis session ended")
			listed.takeUntilError(t, "the ibis session ended")
			listed.takeWhatWasSent(t)
			for _, page := range outsiders {
				if came := page.takeWhatWasSent(t)[""]; came != 0 {
					t.Errorf("%s was sent %d freshness frames for the next error of VAULT's, want none: their sentence stays", page.who, came)
				}
			}

			start(t, world, append(outsiders, listed))
			world.fail(t, "record issue.deployed for acme/widgets#9099 on NEST-1: the dugong session ended")
			world.file(t, "HUB", "Quince outage", map[string]any{"priority": 0})
			world.hub.PassQuiet(t)
			for _, page := range append(outsiders, listed) {
				for _, frame := range page.takeWithout(t, []string{"NEST", "dugong"}, "views with HUB's next P0 and the freshness with NEST's error", func(page *outsiderPage) bool {
					return showsP0("Quince outage")(page) && (page != listed || page.frames[""] > 0)
				}) {
					if frame.view == "" {
						requireTheFixedError(t, "a freshness frame to "+page.who+" since NEST's start", frame.sent)
					}
				}
			}
		})
	}
}

func TestAReaderWhoSeesEveryProjectKeepsTheEventTimeWhileTheirAccessIsReadAgain(t *testing.T) {
	t.Parallel()
	world := newOutsiderViewWorld(t)
	checks := pauseNotes(world.hub.Hub)
	listed, _ := world.openAll(t)
	world.hub.SettlePastQuiet(t)
	listed.takeWhatWasSent(t)

	check := checks.At(testserver.NoteIs("access check begin"))
	world.makeVault(t, model.ProjectPrivate)
	check.Wait(t, "of the check that VAULT's change owes")
	apitest.SeedExec(t, world.rig.Database, "a GitHub event, and no error any more", `update delivery_settings set last_error = null, last_event_at = now()`)
	listed.takeUntil(t, "freshness without the error", func(page *outsiderPage) bool { return page.frames[""] > 0 })
	requireAllOf(t, "the listed member's freshness without the error", listed.taken[len(listed.taken)-1].sent, []string{`"last_event_at":"`, `"last_error":null`})
	check.proceed()
}

// TestAReaderWhoSeesEveryProjectKeepsTheCountWhileTheirAccessIsReadAgain holds the check that VAULT's change owes, with no last
// error and no last event stored. The sources turn stale meanwhile. The listed member hears so while that check is still held, with
// the count of the one pull request that can no longer be fetched, and with no other count before that.
func TestAReaderWhoSeesEveryProjectKeepsTheCountWhileTheirAccessIsReadAgain(t *testing.T) {
	t.Parallel()
	world := newOutsiderViewWorld(t)
	checks := pauseNotes(world.hub.Hub)
	apitest.SeedExec(t, world.rig.Database, "no error and no event", `update delivery_settings set last_error = null, last_event_at = null`)
	listed, _ := world.openAll(t)
	world.loseFetch(t, 9072)
	listed.takeUntilUnfetchable(t, 1)
	world.hub.SettlePastQuiet(t)
	listed.takeWhatWasSent(t)

	check := checks.At(testserver.NoteIs("access check begin"))
	world.makeVault(t, model.ProjectPrivate)
	check.Wait(t, "of the check that VAULT's change owes")
	longAgo := world.hub.Clock.Now().Add(-2 * core.DeliveryStaleAfterForTest)
	apitest.SeedExec(t, world.rig.Database, "a reconcile of long ago", `update delivery_settings set last_reconcile_at = $1`, longAgo)
	world.hub.WaitFreshnessHeard(t, "the hub to hear the reconcile of long ago", func(heard core.DeliveryFreshnessHeardForTest) bool {
		at := core.DeliveryFreshnessHeardLastReconcileAtForTest(&heard)
		return at != nil && at.Equal(longAgo.Truncate(time.Microsecond))
	})
	for stale := false; !stale; {
		frame := listed.take(t, "the listed member's freshness with the stale sources")
		if frame.view != "" {
			continue
		}
		stale = strings.Contains(string(frame.sent), `"stale":["prs","runs","ci"]`)
		if got := unfetchableIn(t, frame.sent); got != 1 {
			t.Errorf("a freshness frame to the listed member counts %d unfetchable pull requests, want 1: %s", got, frame.sent)
		}
	}
	check.proceed()
}

// TestAPageHearsACountOnceForAllItsViews: VAULT is private, and the outsider's page has the timeline of 28 days and the
// pipeline of seven open. A pull request of HUB's that merged eight days ago can no longer be fetched, which the timeline alone
// reads, and the page hears so. The page then gives up the timeline, and one of VAULT's that merged today cannot be fetched
// either. The pipeline is read again and counts HUB's for the first time, and the page hears nothing.
func TestAPageHearsACountOnceForAllItsViews(t *testing.T) {
	t.Parallel()
	world := newOutsiderViewWorld(t)
	world.merge(t, outsiderMerge{number: 9090, ago: 8 * 24 * time.Hour, title: "feat: greengage jam", delivered: world.plum, head: world.plum})
	world.makeVault(t, model.ProjectPrivate)
	world.hearNotices(t)
	page := world.openViews(t, "the outsider", apitest.AsUser(outsideMember), map[string]core.DeliveryLiveView{
		"timeline": testserver.PresetView(core.DeliveryLiveTimelineForTest, 28, ""), "pipeline": testserver.LivePipelineView(nil),
	})
	world.hub.SettlePastQuiet(t)
	page.takeWhatWasSent(t)

	world.loseFetch(t, 9090)
	page.takeUntilUnfetchable(t, 1)
	world.hub.SettlePastQuiet(t)
	page.takeWhatWasSent(t)

	mark := world.hub.Mark()
	page.leave(t, "timeline")
	world.loseFetch(t, 9071)
	world.hub.WaitFor(t, mark, "the pipeline's read of VAULT's pull request", func(note core.DeliveryHubNoteForTest) bool {
		return testserver.NoteIs("recompute end")(note) && strings.HasPrefix(core.DeliveryHubNoteViewForTest(&note), core.DeliveryLivePipelineForTest+"|")
	})
	world.hub.SettlePastQuiet(t)
	if came := page.takeWhatWasSent(t); came[""] != 0 {
		t.Errorf("the outsider's page was sent %d freshness frames for a pull request of VAULT's, want none: %v", came[""], came)
	}
}

// TestADeliveryPageCountsTheUnfetchablePullRequestsThatItsReaderSees: VAULT is private. A pull request of VAULT's can no
// longer be fetched, and then one of HUB's. The listed member's open page is told both. The outsider's and the agent's are
// sent nothing for the first and count the second alone, and so does a page that a second outsider opens after that. The
// listed member's views say where the log of the deliveries stood and when it last changed, and the others' do not.
func TestADeliveryPageCountsTheUnfetchablePullRequestsThatItsReaderSees(t *testing.T) {
	t.Parallel()
	world := newOutsiderViewWorld(t)
	world.makeVault(t, model.ProjectPrivate)
	listed, outsiders := world.openAll(t)
	world.hub.SettlePastQuiet(t)
	for _, page := range append(outsiders, listed) {
		page.takeWhatWasSent(t)
	}

	world.loseFetch(t, 9071)
	listed.takeUntilUnfetchable(t, 1)
	world.hub.Settle(t)
	for _, page := range outsiders {
		if came := page.takeWhatWasSent(t); len(came) != 0 {
			t.Errorf("%s was sent %v for a pull request of VAULT's that can no longer be fetched, want nothing", page.who, came)
		}
	}

	world.loseFetch(t, 9072)
	listed.takeUntilUnfetchable(t, 2)
	for _, page := range outsiders {
		page.takeUntilUnfetchable(t, 1)
	}
	later := world.open(t, "the second outsider", apitest.AsUser(secondOutside))
	later.takeFirstVerdicts(t)
	for page, want := range map[*outsiderPage]int{world.openListed(t): 2, later: 1} {
		if got := unfetchableIn(t, page.bodies["timeline"]); got != want {
			t.Errorf("%s's timeline counts %d unfetchable pull requests, want %d", page.who, got, want)
		}
	}
	for _, page := range append(outsiders, later) {
		for _, frame := range page.taken {
			if frame.view == "" {
				if count := unfetchableIn(t, frame.sent); count > 1 {
					t.Errorf("a freshness frame to %s counts %d unfetchable pull requests, want 1 at most: %s", page.who, count, frame.sent)
				}
			} else if seq, changedAt := positionIn(t, frame.sent); seq != "0" || changedAt != nil {
				t.Errorf("a frame of the %s to %s gives the log's position %s and its last change at %v, want neither", frame.view, page.who, seq, changedAt)
			}
		}
	}
	for _, frame := range listed.taken {
		if frame.view == "" {
			continue
		}
		if seq, changedAt := positionIn(t, frame.sent); seq == "0" || changedAt == nil {
			t.Errorf("a frame of the %s to %s gives the log's position %s and its last change at %v, want both", frame.view, listed.who, seq, changedAt)
		}
	}
}

// TestADeliveryPageLosesAProjectThatTurnsPrivateWhileItIsOpen: the members and the listed member's
// agent hold the three views while VAULT is public, and all see it. VAULT then turns private to the
// listed member, and no later frame to the two others holds anything of it, a removed row's key
// included: each of the three views is sent whole, without VAULT. That is so where another error of
// VAULT's, a P0 of VAULT's and one of HUB's follow, and where nothing is written and only the clock
// moves on, until a pull request of HUB's leaves the window. It is so too where the check of the open
// pages that VAULT's change owes loses its connection, and where that check is still to come as the
// clock moves on and the one of a view that the pull request leaves loses its own: each view is then
// read again, and that read checks its readers. In the last of these, the pages are sent their views
// while the check that VAULT's change owes still waits. What HUB holds stays in each view.
func TestADeliveryPageLosesAProjectThatTurnsPrivateWhileItIsOpen(t *testing.T) {
	t.Parallel()
	turned := func(t *testing.T, world *outsiderViewWorld, _ *storetest.StatementGate, _ *notePause, _ []*outsiderPage) {
		world.turnVault(t, model.ProjectPrivate)
	}
	for name, follows := range map[string]struct {
		turn    func(t *testing.T, world *outsiderViewWorld, gate *storetest.StatementGate, notes *notePause, outsiders []*outsiderPage)
		drive   func(t *testing.T, world *outsiderViewWorld, listed *outsiderPage)
		reached func(page *outsiderPage) bool
	}{
		"a write follows": {
			turn: turned,
			drive: func(t *testing.T, world *outsiderViewWorld, listed *outsiderPage) {
				world.fail(t, "record issue.deployed for acme/widgets#9071 on "+world.vault+": the ibis session ended")
				listed.takeUntilError(t, "the ibis session ended")
				world.file(t, "VAULT", "Ibex outage", map[string]any{"priority": 0})
				world.file(t, "HUB", "Quince outage", map[string]any{"priority": 0})
				world.hub.PassQuiet(t)
				listed.takeUntil(t, "views with VAULT's P0", showsP0("Ibex outage"))
			},
			reached: showsP0("Quince outage"),
		},
		"only the clock moves on": {
			turn: turned,
			drive: func(t *testing.T, world *outsiderViewWorld, _ *outsiderPage) {
				world.hub.Settle(t)
				world.hub.Clock.Advance(11 * time.Minute)
			},
			reached: withoutTheLeavingPull,
		},
		"the check of the change fails": {
			turn: func(t *testing.T, world *outsiderViewWorld, gate *storetest.StatementGate, _ *notePause, _ []*outsiderPage) {
				lost := testserver.LoseNextAccessCheck(gate)
				world.turnVault(t, model.ProjectPrivate)
				testwait.Receive(t, "the check of VAULT's change to lose its connection", lost)
			},
			drive:   func(t *testing.T, world *outsiderViewWorld, _ *outsiderPage) { world.hub.SettlePastQuiet(t) },
			reached: cameEach,
		},
		"the clock moves on and the check then fails": {
			turn: func(t *testing.T, world *outsiderViewWorld, gate *storetest.StatementGate, notes *notePause, outsiders []*outsiderPage) {
				change := notes.At(testserver.NoteIs("access check begin"))
				world.makeVault(t, model.ProjectPrivate)
				change.Wait(t, "of the check that VAULT's change owes")
				expiry := notes.At(testserver.RecomputeBegin(core.DeliveryCauseExpiryForTest))
				world.hub.Clock.Advance(11 * time.Minute)
				expiry.Wait(t, "of a view that its oldest pull request leaves")
				lost := testserver.LoseNextAccessCheck(gate)
				expiry.proceed()
				testwait.Receive(t, "the check of that view's readers to lose its connection", lost)
				for _, page := range outsiders {
					page.takeWithout(t, world.vaultMarkers, "views read again while the check that VAULT's change owes waits", withoutTheLeavingPull)
				}
				change.proceed()
			},
			drive:   func(t *testing.T, world *outsiderViewWorld, _ *outsiderPage) { world.hub.SettlePastQuiet(t) },
			reached: withoutTheLeavingPull,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			gate := storetest.NewStatementGate()
			world := newOutsiderViewWorldOn(t, apitest.TracePublicSocketStore(t, storetest.Open(t), gate))
			notes := pauseNotes(world.hub.Hub)
			listed, outsiders := world.openAll(t)
			for _, page := range outsiders {
				requireAllOf(t, page.who+"'s timeline while VAULT is public", page.bodies["timeline"], append([]string{"sloe wine"}, world.shownToListed...))
				requireAllOf(t, page.who+"'s measures while VAULT is public", page.bodies["measures"], []string{"Axolotl"})
				requireAllOf(t, page.who+"'s pipeline while VAULT is public", page.bodies["pipeline"], world.vaultJobs)
			}
			clear(listed.frames)
			for _, page := range outsiders {
				page.taken = nil
			}
			follows.turn(t, world, gate, notes, outsiders)
			follows.drive(t, world, listed)
			listed.takeUntil(t, "views once "+name, follows.reached)
			requireAllOf(t, "the listed member's timeline", listed.bodies["timeline"], world.shownToListed)
			for _, page := range outsiders {
				page.takeWithout(t, append([]string{"Ibex", "ibis"}, world.vaultMarkers...), "views once "+name+" and a pipeline without VAULT", func(page *outsiderPage) bool {
					return follows.reached(page) && !page.shows("pipeline", "echidna")
				})
				came := map[string]bool{"": true}
				for _, frame := range page.taken {
					if !came[frame.view] && !frame.whole {
						t.Errorf("the first %s that %s is sent after VAULT turned private is no snapshot: %.300s", frame.view, page.who, frame.sent)
					}
					came[frame.view] = true
				}
				for view, body := range page.bodies {
					requireNothingOfVault(t, page.who+"'s "+view+" once "+name, body, world.vaultMarkers)
				}
				for view, ofHub := range map[string]string{"timeline": "#9072", "measures": "Cherry outage", "pipeline": "plum suite"} {
					requireAllOf(t, page.who+"'s "+view+" once "+name, page.bodies[view], []string{ofHub})
				}
			}
		})
	}
}

// TestAPageThatResumesAfterAProjectTurnedPrivateGetsTheViewWhole: the outsider's page has the timeline of
// a public VAULT and loses its socket. VAULT turns private, and the page comes back with what it holds.
// It gets the timeline whole, with HUB's rows and without VAULT's: a delta would say which of its rows
// went.
func TestAPageThatResumesAfterAProjectTurnedPrivateGetsTheViewWhole(t *testing.T) {
	t.Parallel()
	world := newOutsiderViewWorld(t)
	world.hearNotices(t)
	subscribe := testserver.DeliverySubscribe("timeline", testserver.PresetView(core.DeliveryLiveTimelineForTest, 7, ""))
	client := world.rig.DialBuild(t, "dev", apitest.AsUser(outsideMember))
	client.Send(t, subscribe)
	before := client.Snapshot(t, "timeline")
	requireAllOf(t, "the timeline while VAULT is public", before.Body, world.shownToListed)
	revisions := func(snapshot core.DeliveryLiveSnapshot) []byte {
		encoded, err := json.Marshal(snapshot.Revs)
		if err != nil {
			t.Fatalf("write the revisions of the timeline: %v", err)
		}
		return encoded
	}
	requireAllOf(t, "the revisions of the timeline while VAULT is public", revisions(before), []string{"#9071", "#9080"})
	_ = client.Conn.Close()
	world.makeVault(t, model.ProjectPrivate)

	var err error
	if subscribe.Resume, err = json.Marshal(core.DeliveryLiveResume{Seq: before.Seq, Revs: before.Revs}); err != nil {
		t.Fatalf("write the resume: %v", err)
	}
	client = world.rig.DialBuild(t, "dev", apitest.AsUser(outsideMember))
	client.Send(t, subscribe)
	after := client.Snapshot(t, "timeline")
	requireNothingOfVault(t, "the answer to the resume", after.Body, world.vaultMarkers)
	requireNothingOfVault(t, "what the answer to the resume says of its rows' revisions", revisions(after), world.vaultMarkers)
	requireAllOf(t, "the answer to the resume", after.Body, []string{"#9072"})
	requireAllOf(t, "what the answer to the resume says of its rows' revisions", revisions(after), []string{"#9072"})
}

// TestAReaderWhoJoinsWhileAViewIsMadeWaitsForItsOwnRead: VAULT is private, and the outsider's timeline
// shows HUB's plum jam. While the hub makes the timeline again, an issue of VAULT's links that pull
// request, which marks no view, and a second person who sees as little opens the timeline. The body that
// the hub was making comes from rows of before the link: once from the rows that it kept, as the oldest
// pull request leaves the timeline's week, and once from a read that already has its rows. The first body
// that the second person gets is without plum jam.
func TestAReaderWhoJoinsWhileAViewIsMadeWaitsForItsOwnRead(t *testing.T) {
	t.Parallel()
	for name, made := range map[string]struct {
		holds func(core.DeliveryHubNoteForTest) bool
		drive func(t *testing.T, world *outsiderViewWorld)
		gone  []string
	}{
		"from the rows that it kept": {
			holds: testserver.RecomputeBegin(core.DeliveryCauseExpiryForTest),
			drive: func(t *testing.T, world *outsiderViewWorld) { world.hub.Clock.Advance(11 * time.Minute) },
			gone:  []string{"sloe wine"},
		},
		"from a read that has its rows": {
			holds: testserver.NoteIs("recompute read"),
			drive: func(t *testing.T, world *outsiderViewWorld) {
				world.file(t, "HUB", "Quince outage", map[string]any{"priority": 0})
				world.hub.WaitForEventCursor(t, apitest.EventHead(t, world.rig.Database), "HUB's next P0")
				world.hub.Clock.Advance(core.ViewQuietForTest)
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			world := newOutsiderViewWorld(t)
			pause := pauseNotes(world.hub.Hub)
			world.makeVault(t, model.ProjectPrivate)
			world.hearNotices(t)
			view := testserver.PresetView(core.DeliveryLiveTimelineForTest, 7, "")
			client := world.rig.DialBuild(t, "dev", apitest.AsUser(outsideMember))
			client.Send(t, testserver.DeliverySubscribe("timeline", view))
			requireAllOf(t, "the outsider's timeline", client.Snapshot(t, "timeline").Body, []string{"plum jam"})
			world.hub.Settle(t)
			world.hub.SettlePastQuiet(t)
			caller := model.BrowserActor(secondOutside)
			viewer, err := access.Resolve(t.Context(), world.rig.Database.Pool, caller)
			if err != nil {
				t.Fatalf("read what the second outsider sees: %v", err)
			}
			caller.Viewer = &viewer

			making := pause.At(made.holds)
			made.drive(t, world)
			making.Wait(t, "of the timeline that is made "+name)
			apitest.SeedExec(t, world.rig.Database, "a link of VAULT's issue", `insert into issue_external_links (issue_key, url, kind)
				values ($1, 'https://github.com/acme/widgets/pull/9072', 'url')`, world.vault)
			second, joining := testserver.NewFakeLiveConn(), testserver.SubscribeFrame("timeline", view)
			joining.Caller, joining.MissesProject = caller, true
			joining.ReaderEpoch = api.ServerSocketAccessForTest(world.rig.Served).Epoch()
			world.hub.Hub.Subscribe(second, joining)
			making.proceed()

			for {
				switch frame := second.Next(t, "the second outsider's first timeline").(type) {
				case core.DeliveryLiveFreshness:
				case core.DeliveryLiveSnapshot:
					requireNothingOfVault(t, "the second outsider's first timeline", frame.Body, slices.Concat([]string{"plum jam", "#9072"}, made.gone, world.vaultMarkers))
					requireAllOf(t, "the second outsider's first timeline", frame.Body, []string{"medlar jelly"})
					return
				default:
					t.Fatalf("frame = %+v, want the timeline whole", frame)
				}
			}
		})
	}
}

// TestAViewThatIsCheckedFirstTellsNoWordsThatAnotherWouldStillSee: the outsiders hold the three views
// while VAULT is public, and VAULT turns private to the listed member while the check of the open
// views stands still, so each view asks what its reader sees at its own next read. A P0 of HUB's has
// the timeline and the measures read, and never the pipeline, which goes on as the reader of before:
// the last error, which names VAULT's issue, comes with neither of the two answers. Where nothing is
// written, and only the clock moves on until a pull request of HUB's leaves the window, the timeline is
// read as today's reader too.
func TestAViewThatIsCheckedFirstTellsNoWordsThatAnotherWouldStillSee(t *testing.T) {
	t.Parallel()
	for name, follows := range map[string]struct {
		drive   func(t *testing.T, world *outsiderViewWorld)
		reached func(page *outsiderPage) bool
		read    []string
		unread  string
	}{
		"a P0 of HUB's follows": {
			drive: func(t *testing.T, world *outsiderViewWorld) {
				world.file(t, "HUB", "Quince outage", map[string]any{"priority": 0})
				world.hub.WaitForEventCursor(t, apitest.EventHead(t, world.rig.Database), "HUB's next P0")
				world.hub.Clock.Advance(core.ViewQuietForTest)
			},
			reached: func(page *outsiderPage) bool { return showsP0("Quince outage")(page) && page.frames[""] >= 2 },
			read:    []string{"timeline", "measures"},
			unread:  "pipeline",
		},
		"only the clock moves on": {
			drive:   func(t *testing.T, world *outsiderViewWorld) { world.hub.Clock.Advance(11 * time.Minute) },
			reached: func(page *outsiderPage) bool { return !page.shows("timeline", "sloe wine") },
			read:    []string{"timeline"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			world := newOutsiderViewWorld(t)
			held, stands := make(chan struct{}), atomic.Bool{}
			observe := (*core.DeliveryHubObserveForTest(world.hub.Hub))
			(*core.DeliveryHubObserveForTest(world.hub.Hub)) = func(note core.DeliveryHubNoteForTest) {
				observe(note)
				if stands.Load() && testserver.NoteIs("access check begin")(note) {
					<-held
				}
			}
			testcleanup.Add(t, func() { close(held) })
			_, outsiders := world.openAll(t)

			stands.Store(true)
			epoch := api.ServerSocketAccessForTest(world.rig.Served).Epoch()
			world.makeVault(t, model.ProjectPrivate)
			testwait.Receive(t, "the access notice to invalidate the socket epoch", epoch)
			follows.drive(t, world)
			for _, page := range outsiders {
				page.takeWithout(t, world.vaultMarkers, "views once "+name, follows.reached)
				for _, view := range follows.read {
					requireNothingOfVault(t, page.who+"'s "+view+" once "+name, page.bodies[view], world.vaultMarkers)
				}
				if sent := page.frames[follows.unread]; follows.unread != "" && sent != 0 {
					t.Errorf("%s was sent the %s %d times, want the case of a view that nothing read again", page.who, follows.unread, sent)
				}
			}
		})
	}
}

// TestTheDeliveryViewsAreTheSameBytesForEveryMemberWhileNothingIsPrivate: with VAULT public both
// members and the listed member's agent are sent the same bytes in each of the three views, but for
// the window's ends and the time of the read, which are the clock's. The listed member is sent them
// again while VAULT is private, and the two others once it is public again.
func TestTheDeliveryViewsAreTheSameBytesForEveryMemberWhileNothingIsPrivate(t *testing.T) {
	t.Parallel()
	world := newOutsiderViewWorld(t)
	listed, outsiders := world.openAll(t)
	same := func(when string, page *outsiderPage) {
		t.Helper()
		for view, want := range listed.bodies {
			if got, want := withoutClock(page.bodies[view]), withoutClock(want); got != want {
				t.Errorf("%s %s: but for the clock's times the %s is\n%s\nwant the bytes the listed member was sent first\n%s", page.who, when, view, got, want)
			}
		}
	}
	for _, page := range outsiders {
		same("while VAULT is public", page)
	}
	world.turnVault(t, model.ProjectPrivate)
	same("while VAULT is private", world.openListed(t))
	world.turnVault(t, model.ProjectPublic)
	for _, page := range world.openOutsiders(t) {
		same("once VAULT is public again", page)
	}
}

// TestAPullRequestThatMovesBeforeItIsJudgedStaysOut: VAULT is private, and the outsider opens the
// timeline alone. Once its rows are read, and before the stored rows say which of them are hidden, one
// pull request that VAULT-1 held is HUB's, and two others no longer name it, in the title and in the
// branch. The rows still say so, and the first timeline names none of them.
func TestAPullRequestThatMovesBeforeItIsJudgedStaysOut(t *testing.T) {
	t.Parallel()
	gate := storetest.NewStatementGate()
	world := newOutsiderViewWorldOn(t, apitest.TracePublicSocketStore(t, storetest.Open(t), gate))
	world.makeVault(t, model.ProjectPrivate)
	world.hearNotices(t)
	moved := make(chan error, 1)
	gate.Arm(func(query pgx.TraceQueryStartData) bool { return query.SQL == core.PullRequestIssuesSQLForTest },
		func(ctx context.Context, _ *pgx.Conn) {
			var deliveries, heads int
			err := world.rig.Database.Pool.QueryRow(ctx, `
				with delivered as (
					update delivery_pull_requests set issue_key = $1, title = replace(title, $2, 'it'), attribution_branch_keys = array_remove(attribution_branch_keys, $2)
					where number in (9071, 9080, 9081) returning number
				), headed as (
					update pull_request_heads set issue_key = $1, title = replace(title, $2, 'it'), head_ref = replace(head_ref, $2, 'it')
					where number in (9071, 9080, 9081) returning number
				)
				select (select count(*) from delivered), (select count(*) from headed)`, world.plum, world.vault).Scan(&deliveries, &heads)
			if err == nil && (deliveries != 3 || heads != 3) {
				err = fmt.Errorf("%d deliveries and %d stored heads moved, want 3 of each", deliveries, heads)
			}
			moved <- err
		})

	page := &outsiderPage{who: "the outsider", client: world.rig.DialBuild(t, "dev", apitest.AsUser(outsideMember)), bodies: map[string]json.RawMessage{}, frames: map[string]int{}}
	page.client.Send(t, testserver.DeliverySubscribe("timeline", testserver.PresetView(core.DeliveryLiveTimelineForTest, 7, "")))
	page.takeUntil(t, "first timeline", func(page *outsiderPage) bool { return page.frames["timeline"] > 0 })
	select {
	case err := <-moved:
		if err != nil {
			t.Fatalf("move the pull requests: %v", err)
		}
	default:
		t.Fatal("the timeline came before anything read which pull requests are hidden")
	}
	requireNothingOfVault(t, "the first timeline", page.bodies["timeline"], world.vaultMarkers)
	requireAllOf(t, "the first timeline", page.bodies["timeline"], []string{"plum jam"})
}

// TestPeopleWhoSeeTheSameShareADeliveryView: VAULT is private, and the outsider holds the three views.
// A second person who sees as little then opens them and gets the same bytes, but for the clock's
// times. The hub keeps no view of their own for them, and reads views three times for them at most.
func TestPeopleWhoSeeTheSameShareADeliveryView(t *testing.T) {
	t.Parallel()
	world := newOutsiderViewWorld(t)
	world.makeVault(t, model.ProjectPrivate)
	_, outsiders := world.openAll(t)
	world.hub.SettlePastQuiet(t)
	mark, views := world.hub.Mark(), world.views()
	second := world.open(t, "the second outsider", apitest.AsUser(secondOutside))
	if now := world.views(); now != views {
		t.Errorf("the hub keeps %d views once a second person who sees the same opened three, want the %d of before", now, views)
	}
	if reads := world.hub.Count(mark, testserver.NoteIs("recompute begin")); reads > len(outsiderViews) {
		t.Errorf("the hub read views %d times for a second person who sees the same, want %d at most", reads, len(outsiderViews))
	}
	for view, body := range second.bodies {
		if got, want := withoutClock(body), withoutClock(outsiders[0].bodies[view]); got != want {
			t.Errorf("the second outsider's %s is\n%s\nwant the outsider's\n%s", view, got, want)
		}
	}
}

// TestAPersonWhoJoinsADeliveryViewFindsNothingHiddenSinceItsLastRead: VAULT is private, and two members
// outside it hold the three views. One of them is put on its list, and their open page gets all of it.
// The other's views show a pull request that no issue names, and its run. An issue of VAULT's then
// links that pull request, which has nobody's view of HUB alone read again, and a newcomer who sees
// what the outsider sees opens the three views: they hold neither the pull request nor its run. Another
// issue of VAULT's links a pull request of HUB's, and the second member is taken off the list: no frame
// that their page is sent until each of the three views came again holds anything of VAULT or of the
// two pull requests. The listed member still finds both.
func TestAPersonWhoJoinsADeliveryViewFindsNothingHiddenSinceItsLastRead(t *testing.T) {
	t.Parallel()
	world := newOutsiderViewWorld(t)
	world.failRun(t, outsiderRun{id: 7201, number: 9077, ago: 2 * time.Hour, jobs: []string{"kiwi suite"}})
	world.makeVault(t, model.ProjectPrivate)
	readsOfHUBAlone := func(since int) int {
		return world.hub.Count(since, func(note core.DeliveryHubNoteForTest) bool {
			view := core.DeliveryHubNoteViewForTest(&note)
			return testserver.NoteIs("recompute begin")(note) && strings.Contains(view, "\x00") && !strings.Contains(view, "VAULT")
		})
	}
	mark := world.hub.Mark()
	_, outsiders := world.openAll(t)
	if reads := readsOfHUBAlone(mark); reads < len(outsiderViews) {
		t.Fatalf("the hub read %d views of HUB alone for the outsider, want each of the %d", reads, len(outsiderViews))
	}
	member := world.open(t, "the second member", apitest.AsUser(secondOutside))
	member.takeFirstVerdicts(t)
	world.checked(t, "the second member's place on VAULT's list", func() { world.listForVault(t, secondOutside) })
	member.takeUntil(t, "views with VAULT", func(page *outsiderPage) bool {
		return page.shows("timeline", "narwhal") && page.shows("measures", "Axolotl") && page.shows("pipeline", "echidna")
	})
	requireAllOf(t, "the second member's timeline once VAULT's list names them", member.bodies["timeline"], world.shownToListed)
	requireAllOf(t, "the outsider's timeline before VAULT links the pull requests", outsiders[0].bodies["timeline"], []string{"kiwi bump", "#9077", "rowan jelly", "#9090"})
	requireAllOf(t, "the outsider's pipeline before VAULT links the pull requests", outsiders[0].bodies["pipeline"], []string{"kiwi suite", "runs/7201"})

	world.hub.SettlePastQuiet(t)
	mark = world.hub.Mark()
	world.linkFromVault(t, "Kinglet ledger", 9077)
	if reads := readsOfHUBAlone(mark); reads != 0 {
		t.Errorf("the hub read %d views of HUB alone after VAULT's link, want the case of views that nothing read again", reads)
	}
	joined := world.open(t, "the newcomer", apitest.AsUser(newcomer))
	joined.takeFirstVerdicts(t)
	hidden := append([]string{"Kinglet", "kiwi", "#9077", "runs/7201"}, world.vaultMarkers...)
	joined.requireNothingOfVaultSoFar(t, "after VAULT's link", hidden)
	requireAllOf(t, "the newcomer's timeline", joined.bodies["timeline"], []string{"plum jam", "rowan jelly"})

	world.linkFromVault(t, "Lapwing ledger", 9090)
	member.takeWhatWasSent(t)
	world.dropFromVault(t, secondOutside)
	member.takeWithout(t, append([]string{"Lapwing", "rowan", "#9090"}, hidden...), "views without VAULT", cameEach)
	requireAllOf(t, "the listed member's timeline", world.openListed(t).bodies["timeline"], []string{"kiwi bump", "rowan jelly"})
}

// TestARunningReadOfAProjectThatTurnsPrivateReachesNoOneOutsideIt: the outsiders share the three views with the listed
// member while nothing is private. A P0 and a merge of VAULT owe each view a read; the hub makes the three beside one
// another, and all of them have their rows when VAULT turns private and one of its deliveries fails. The check that
// VAULT's change owes every reader waits until they ended, so only the one that each read makes for itself, or the
// one that the failure makes, stands between VAULT and the outsiders, whichever read ends first.
func TestARunningReadOfAProjectThatTurnsPrivateReachesNoOneOutsideIt(t *testing.T) {
	t.Parallel()
	const failure = "the ibis session ended"
	timeline, measures, pipeline := core.DeliveryLiveTimelineForTest, core.DeliveryLiveMeasuresForTest, core.DeliveryLivePipelineForTest
	for name, row := range map[string]struct {
		order       []string
		failedFirst bool
	}{
		"the timeline first":            {order: []string{timeline, measures, pipeline}},
		"the measures first":            {order: []string{measures, pipeline, timeline}},
		"the pipeline first":            {order: []string{pipeline, timeline, measures}},
		"the failure before every read": {order: []string{timeline, measures, pipeline}, failedFirst: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			world := newOutsiderViewWorld(t)
			pauses := map[string]*notePause{}
			for _, kind := range row.order {
				pauses[kind] = pauseNotes(world.hub.Hub)
			}
			checks := pauseNotes(world.hub.Hub)
			listed, outsiders := world.openAll(t)
			world.hub.SettlePastQuiet(t)
			listed.takeWhatWasSent(t)
			for _, page := range outsiders {
				page.takeWhatWasSent(t)
				page.taken = nil
			}

			world.merge(t, outsiderMerge{number: 9101, ago: time.Minute, title: "feat: ibex export", delivered: world.vault})
			world.file(t, "VAULT", "Ibex outage", map[string]any{"priority": 0})
			reads := map[string]*pausePoint{}
			for _, kind := range row.order {
				reads[kind] = pauses[kind].At(func(note core.DeliveryHubNoteForTest) bool {
					return core.DeliveryHubNoteWhatForTest(&note) == "recompute read" && strings.HasPrefix(core.DeliveryHubNoteViewForTest(&note), kind+"|")
				})
			}
			world.hub.PassQuiet(t)
			views := map[string]string{}
			for _, kind := range row.order {
				note := reads[kind].Wait(t, "of the "+kind+"'s read, beside the others")
				views[kind] = core.DeliveryHubNoteViewForTest(&note)
			}
			check := checks.At(testserver.NoteIs("access check begin"))
			world.makeVault(t, model.ProjectPrivate)
			check.Wait(t, "of the check that VAULT's change owes")
			fail := func() {
				world.fail(t, "record issue.deployed for acme/widgets#9101 on "+world.vault+": "+failure)
				listed.takeUntilError(t, failure)
			}
			if row.failedFirst {
				fail()
			}
			for _, kind := range row.order {
				mark := world.hub.Mark()
				reads[kind].proceed()
				world.hub.WaitFor(t, mark, "the end of the "+kind+"'s read", func(note core.DeliveryHubNoteForTest) bool {
					return core.DeliveryHubNoteWhatForTest(&note) == "recompute end" && core.DeliveryHubNoteViewForTest(&note) == views[kind]
				})
			}
			if !row.failedFirst {
				fail()
			}
			listed.takeUntil(t, "views with VAULT's P0", showsP0("Ibex outage"))
			check.proceed()
			world.hub.SettlePastQuiet(t)
			markers := append([]string{"Ibex", "ibex", "#9101", failure}, world.vaultMarkers...)
			for _, page := range outsiders {
				page.takeWithout(t, markers, "views without VAULT", cameEach)
				page.takeWhatWasSent(t)
				page.requireNothingOfVaultSoFar(t, "since VAULT turned private", markers)
			}
		})
	}
}

// TestAReaderWhoLeavesAPrivateProjectWhileACheckMovesThemIsSentNothingOfIt: VAULT is private and the listed member's
// three views are made. The outsider comes onto VAULT's list, and the check that this owes has read what they see now
// when they are taken off it again. That check then moves them into the listed member's views, and none of the bodies
// kept there reaches them.
func TestAReaderWhoLeavesAPrivateProjectWhileACheckMovesThemIsSentNothingOfIt(t *testing.T) {
	t.Parallel()
	world := newOutsiderViewWorld(t)
	pause := pauseNotes(world.hub.Hub)
	world.makeVault(t, model.ProjectPrivate)
	_, outsiders := world.openAll(t)
	world.hub.SettlePastQuiet(t)
	outsider := outsiders[0]
	outsider.takeWhatWasSent(t)

	check := pause.At(testserver.NoteIs("readers read"))
	world.listForVault(t, outsideMember)
	check.Wait(t, "of the check that the outsider's place on VAULT's list owes")
	epoch := api.ServerSocketAccessForTest(world.rig.Served).Epoch()
	apitest.AccessWrite(t, world.rig.Database, "take the outsider off VAULT's list", func(tx pgx.Tx) error {
		_, _, err := access.RemovePrincipal(t.Context(), tx, world.hub.Deps.Events, "VAULT", access.PrincipalPerson, outsideMember, model.Actor{Kind: "user", ID: listedMember})
		return err
	})
	testwait.Receive(t, "the access notice to invalidate the socket epoch", epoch)
	check.proceed()
	outsider.takeWithout(t, world.vaultMarkers, "views after they left VAULT's list", cameEach)
}

// TestASessionFindsItselfInItsOwnDeliveryViewsAndNoOtherReaderDoes: VAULT is private, and one of its
// sessions, which works in HUB too, opens the three views with a token for HUB alone. It finds its own
// title and the groups that hold it or that it wrote to, and nothing else of VAULT. Another session of
// the same person, the outsider and the listed member's agent open the views after it, and none of them
// is sent what the first one's views say of itself.
func TestASessionFindsItselfInItsOwnDeliveryViewsAndNoOtherReaderDoes(t *testing.T) {
	t.Parallel()
	world := newOutsiderViewWorld(t)
	world.makeVault(t, model.ProjectPrivate)
	world.hearNotices(t)
	itself := world.openSession(t, vaultSession, "Okapi notes")
	world.hub.Settle(t)
	world.hub.SettlePastQuiet(t)
	requireAllOf(t, itself.who+"'s timeline", itself.bodies["timeline"], append([]string{"Plum harvest"}, vaultSessionWords...))
	ofVault := slices.DeleteFunc(slices.Clone(world.vaultMarkers), func(marker string) bool {
		return marker == "VAULT" || slices.Contains(vaultSessionWords, marker)
	})
	for view, body := range itself.bodies {
		requireNothingOfVault(t, itself.who+"'s "+view, body, append([]string{"VAULT-", "VAULT/"}, ofVault...))
	}
	others := append(world.openOutsiders(t), world.openSession(t, hubSession, "Plum notes"))
	others[len(others)-1].takeFirstVerdicts(t)
	for _, page := range others {
		requireAllOf(t, page.who+"'s timeline", page.bodies["timeline"], []string{"Plum harvest", "Damson crew"})
		page.requireNothingOfVaultSoFar(t, "after the session of the Okapi notes", world.vaultMarkers)
	}
}
