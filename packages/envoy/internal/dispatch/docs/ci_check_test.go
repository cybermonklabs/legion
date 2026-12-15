package docs

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ciCheckKept is the attributes of a check CI proves that keeps every rule while no result is
// recorded against it.
const ciCheckKept = `negative_control="Break the build and watch the run fail." ci_check="go-test"`

// ciCheckOf is check block id carrying attributes as markdown writes them.
func ciCheckOf(id, attributes string) string {
	return ":::check{#" + id + " " + attributes + "}\nThe server builds at the head.\n:::\n"
}

// invalidCheck is one block.invalid event, the members a check's refusal fills in.
type invalidCheck struct {
	BlockID, Reason, BlockType string
	Version                    int
}

// invalidChecks is every block.invalid event of CORE-1, oldest first.
func invalidChecks(t *testing.T, database *store.Store) []invalidCheck {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select payload->>'block_id', payload->>'reason', coalesce(payload->>'block_type', ''), (payload->>'version')::int
		from events where type = 'block.invalid' and issue_key = 'CORE-1' order by id
	`)
	if err != nil {
		t.Fatalf("read the block.invalid events: %v", err)
	}
	found, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (invalidCheck, error) {
		var event invalidCheck
		err := row.Scan(&event.BlockID, &event.Reason, &event.BlockType, &event.Version)
		return event, err
	})
	if err != nil {
		t.Fatalf("scan the block.invalid events: %v", err)
	}
	return found
}

// settleBrowserWrite settles artifactID's room once every update the room holds is durable, as the
// room's settle timer does after a browser's write.
func settleBrowserWrite(t *testing.T, service *Service, artifactID string) {
	t.Helper()
	waitForLandedAppends(t, service, artifactID)
	state := service.room(artifactID)
	state.mu.Lock()
	generation := state.roomGeneration
	state.mu.Unlock()
	service.settleRoom(artifactID, generation)
	state.mu.Lock()
	failed, failures := state.failed, state.settleFailures
	state.mu.Unlock()
	if failed != nil || failures != 0 {
		t.Fatalf("settlement failed (%v, %d failures), want it settled", failed, failures)
	}
}

// liveCIChecks is the ci_check of each check block of the live document by its id, "" for one
// carrying none.
func liveCIChecks(t *testing.T, service *Service, artifactID string) map[string]string {
	t.Helper()
	checks := map[string]string{}
	for _, node := range checkBlockNodes(liveTree(t, service, artifactID)) {
		check := CheckBlockOf(node)
		checks[check.BlockID] = check.CICheck
	}
	return checks
}

// A browser's write is never refused, so settlement holds the check blocks it leaves to the four
// rules: each block carrying a ci_check that breaks one - a block holding a recorded result, a run,
// a when of after_merge, no negative control - loses its ci_check in the live document and in the
// version settlement writes, and one block.invalid names the block, the rule and block_type check
// at that version. A block keeping every rule keeps its ci_check. A later settlement of the same
// document repairs nothing again and adds no event.
func TestSettlementDeletesTheCICheckOfEachBrokenCheckABrowserWrote(t *testing.T) {
	t.Parallel()
	database, service := blockIndexService(t)
	checks := writeIndexedDocument(t, database, service, "verification", ciCheckOf("c1", `negative_control="Break the build and watch the run fail."`))
	if _, err := database.Pool.Exec(context.Background(), `
		insert into check_results (issue_key, check_issue_key, check_artifact_id, check_block_id, check_version, check_sha256, role, commit_sha, verdict, actor)
		values ('CORE-1', 'CORE-1', $1, 'c1', 1, 'digest', 'tester', repeat('a', 40), 'pass', '{"kind":"user","id":"alice"}')
	`, checks); err != nil {
		t.Fatalf("record a result against c1: %v", err)
	}

	browserReplaceText(t, service, checks, strings.Join([]string{
		ciCheckOf("c1", ciCheckKept),
		ciCheckOf("c2", `run="go test ./..." `+ciCheckKept),
		ciCheckOf("c3", `when="after_merge" `+ciCheckKept),
		ciCheckOf("c4", `ci_check="go-test"`),
		ciCheckOf("c5", ciCheckKept),
	}, "\n"), model.Actor{Kind: "user", ID: "bob"})
	settleBrowserWrite(t, service, checks)

	want := []invalidCheck{
		{BlockID: "c1", Reason: ciCheckRuleRecorded, BlockType: "check", Version: 2},
		{BlockID: "c2", Reason: ciCheckRuleRun, BlockType: "check", Version: 2},
		{BlockID: "c3", Reason: ciCheckRuleWhen, BlockType: "check", Version: 2},
		{BlockID: "c4", Reason: ciCheckRuleNegativeControl, BlockType: "check", Version: 2},
	}
	if got := invalidChecks(t, database); !reflect.DeepEqual(got, want) {
		t.Fatalf("block.invalid events = %+v, want %+v", got, want)
	}
	wantLive := map[string]string{"c1": "", "c2": "", "c3": "", "c4": "", "c5": "go-test"}
	if got := liveCIChecks(t, service, checks); !reflect.DeepEqual(got, wantLive) {
		t.Fatalf("the live document's ci_checks = %v, want %v", got, wantLive)
	}
	var version int
	var markdown string
	if err := database.Pool.QueryRow(context.Background(), `
		select number, markdown from artifact_versions where artifact_id = $1 order by number desc limit 1
	`, checks).Scan(&version, &markdown); err != nil {
		t.Fatalf("read the latest version: %v", err)
	}
	if version != 2 || strings.Count(markdown, `ci_check=`) != 1 || !strings.Contains(markdown, `:::check{#c5 `) {
		t.Fatalf("version %d stores %q, want version 2 holding c5's ci_check alone", version, markdown)
	}
	for _, id := range []string{"c1", "c2", "c3", "c4", "c5"} {
		if !strings.Contains(markdown, ":::check{#"+id) {
			t.Fatalf("version 2 stores %q, want check %s kept", markdown, id)
		}
	}

	// A later browser edit elsewhere settles again: nothing breaks a rule now, so no block is
	// repaired and no event is added.
	connection := service.nextConnection.Add(1)
	service.addConnection(checks, connection, model.Actor{Kind: "user", ID: "bob"})
	editLiveTree(t, service, checks, func(tree *pmdoc.Node) *pmdoc.Node {
		later, err := pmdoc.Parse("Later.\n")
		if err != nil {
			t.Fatalf("parse the browser's paragraph: %v", err)
		}
		tree.Children = append(tree.Children, later.Children...)
		return tree
	})
	service.removeConnection(checks, connection)
	settleBrowserWrite(t, service, checks)
	if got := invalidChecks(t, database); !reflect.DeepEqual(got, want) {
		t.Fatalf("block.invalid events after a second settlement = %+v, want the first settlement's %+v alone", got, want)
	}
	if got := liveCIChecks(t, service, checks); !reflect.DeepEqual(got, wantLive) {
		t.Fatalf("the live document's ci_checks after a second settlement = %v, want %v", got, wantLive)
	}
}

// A repair lands only on a block of the type it was made on: a check block's repair takes no
// effect on a block retyped since settlement read the tree, though it still holds the judged
// attributes, nor on a check block a peer changed since, which the settlement that change
// schedules judges again.
func TestACICheckRepairLandsOnlyOnTheCheckItJudged(t *testing.T) {
	t.Parallel()
	broken := ciCheckOf("c1", `run="go test ./..." `+ciCheckKept)
	read, err := pmdoc.Parse(broken)
	if err != nil {
		t.Fatalf("parse the settled document: %v", err)
	}
	judged := CheckAttributesOf(checkBlockNodes(read)[0])
	reconciled := settlementReconciliation{repairs: []blockRepair{{blockID: "c1", blockType: "check", set: deleteJudgedCICheck(judged)}}}

	for _, test := range []struct {
		name, live string
		retyped    bool
		changed    bool
	}{
		{name: "the judged check", live: broken, changed: true},
		{name: "a check whose run a peer removed", live: ciCheckOf("c1", ciCheckKept)},
		{name: "the check retyped to a requirement", live: broken, retyped: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			live, err := pmdoc.Parse(test.live)
			if err != nil {
				t.Fatalf("parse the live document: %v", err)
			}
			if test.retyped {
				live.Children[0].Type = "requirement"
			}
			if changed := reconciled.repairLive(live); changed != test.changed {
				t.Fatalf("repairLive changed the document: %v, want %v", changed, test.changed)
			}
			if _, carries := live.Children[0].Attrs.Block["ci_check"]; carries == test.changed {
				t.Fatalf("the live block carries ci_check: %v, want %v", carries, !test.changed)
			}
		})
	}
}

// A check's marks, subject and program, are read by no rule, so a write that changes only them
// does not introduce the block (introducedCIChecks): a check carrying a ci_check that breaks a
// rule, left by another writer, is not refused for an edit of its marks, as it is not for an edit
// elsewhere in the document. A change of an attribute a rule reads, its run here, introduces the
// block, and the write is refused naming it (refuseCICheckText). No result is read: the run rule
// decides first.
func TestAChangeOfACheckMarkAloneDoesNotJudgeTheChecksCICheckAgain(t *testing.T) {
	t.Parallel()
	prior, err := pmdoc.Parse(ciCheckOf("c1", `run="go test ./..." `+ciCheckKept))
	if err != nil {
		t.Fatalf("parse the document before the write: %v", err)
	}
	for _, marks := range []string{`subject="production"`, `program="dispatch"`, `subject="graph" program="dispatch"`} {
		tree, err := pmdoc.Parse(ciCheckOf("c1", marks+` run="go test ./..." `+ciCheckKept))
		if err != nil {
			t.Fatalf("parse the write adding %s: %v", marks, err)
		}
		introduced := introducedCIChecks(checkBlockNodes(tree), prior)
		if len(introduced) != 0 {
			t.Errorf("a write that adds %s to a check left breaking a rule introduces %v, want no block", marks, introduced)
		}
		if err := refuseCICheckText(introduced); err != nil {
			t.Errorf("a write that adds %s to a check left breaking a rule = %v, want it taken", marks, err)
		}
	}
	tree, err := pmdoc.Parse(ciCheckOf("c1", `subject="production" run="go test ./internal/..." `+ciCheckKept))
	if err != nil {
		t.Fatalf("parse the write changing the run: %v", err)
	}
	var invalid *ErrInvalidCICheck
	if err := refuseCICheckText(introducedCIChecks(checkBlockNodes(tree), prior)); !errors.As(err, &invalid) || invalid.BlockID != "c1" {
		t.Errorf("a write that changes the run of a check left breaking a rule = %v, want ErrInvalidCICheck naming c1", err)
	}
}

// A check carrying ci_repo carries ci_check, on the native write path and in settlement's repair
// of a browser's write alike, as every earlier release holds it: an earlier build's settlement
// deletes a ci_repo with no ci_check beside it, so a build that let one stand would have it
// deleted under its readers while the two serve one database. A write leaving such a check is
// refused naming the rule; settlement deletes that ci_repo, deletes the ci_repo with the ci_check
// of a check whose ci_check breaks a rule, and posts one block.invalid for each. A check CI proves
// keeps a valid ci_repo, and a check carrying no ci_repo, or a blank one, is not judged by it.
func TestACheckCarryingCIRepoCarriesCICheck(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, attributes, invalid, rule string
	}{
		{name: "ordinary before merge", attributes: `ci_repo="acme/legion" run="Read the source head."`, invalid: "ci_repo", rule: ciRepoRuleCICheck},
		{name: "ordinary after merge", attributes: `ci_repo="Acme/Legion.git" when="after_merge" run="Read the source branch."`, invalid: "ci_repo", rule: ciRepoRuleCICheck},
		{name: "ordinary default branch", attributes: `ci_repo="acme/legion" when="default_branch"`, invalid: "ci_repo", rule: ciRepoRuleCICheck},
		{name: "CI derived", attributes: ciCheckKept + ` ci_repo="acme/legion"`},
		{name: "unscoped ordinary", attributes: `run="Read every required head."`},
		{name: "blank scope", attributes: `ci_repo=" " run="Read every required head."`},
		{name: "unscoped CI", attributes: ciCheckKept},
		{name: "owner only", attributes: `ci_repo="acme"`, invalid: "ci_repo", rule: ciRepoRuleCICheck},
		{name: "invalid CI repository", attributes: ciCheckKept + ` ci_repo="acme/a#b"`, invalid: "ci_repo", rule: ciRepoRuleRepository},
		{name: "extra path beside CI", attributes: ciCheckKept + ` ci_repo="acme/legion/extra"`, invalid: "ci_repo", rule: ciRepoRuleRepository},
		{name: "CI run still refused", attributes: ciCheckKept + ` ci_repo="acme/legion" run="Read it."`, invalid: "ci_check", rule: ciCheckRuleRun},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			tree, err := pmdoc.Parse(ciCheckOf("c1", test.attributes))
			if err != nil {
				t.Fatal(err)
			}
			err = refuseCICheckText(introducedCIChecks(checkBlockNodes(tree), nil))
			if test.invalid == "" {
				if err != nil {
					t.Fatalf("a check keeping the rules of ci_check and ci_repo refused: %v", err)
				}
				return
			}
			var invalid *ErrInvalidCICheck
			if !errors.As(err, &invalid) || invalid.Attribute != test.invalid || invalid.Rule != test.rule {
				t.Fatalf("write refusal = %v, want the %s rule %q", err, test.invalid, test.rule)
			}
		})
	}

	database, service := blockIndexService(t)
	document := writeIndexedDocument(t, database, service, "verification",
		ciCheckOf("ordinary", `run="Read the source head."`))
	// A browser peer can set any attribute in the room, ci_repo too, which no build creates yet;
	// once the room holds one, the replacement below may write it beside other checks
	// (pmdoc.Update keeps an element the fragment already holds).
	if err := service.srv.Apply(context.Background(), document, func(doc *crdt.Doc, transact func(func(*crdt.Transaction))) {
		fragment := doc.GetXmlFragment(fragmentName)
		transact(func(txn *crdt.Transaction) {
			for _, child := range fragment.Children() {
				if element, ok := child.(*crdt.YXmlElement); ok && element.NodeName == "check" {
					element.SetAttributeValue(txn, "ci_repo", "acme/legion")
					return
				}
			}
		})
	}); err != nil {
		t.Fatalf("seed ci_repo in the live room: %v", err)
	}
	browserReplaceText(t, service, document, strings.Join([]string{
		ciCheckOf("ordinary", `ci_repo="acme/legion" run="Read the source head."`),
		ciCheckOf("ci", ciCheckKept+` ci_repo="acme/legion"`),
		ciCheckOf("broken-ci", ciCheckKept+` ci_repo="acme/legion" run="Read it."`),
		ciCheckOf("broken-repo", `ci_repo="acme/.." run="Read it."`),
		ciCheckOf("both-broken", ciCheckKept+` ci_repo="acme/.." run="Read it."`),
		ciCheckOf("unscoped", `when="after_merge" run="Read every required branch."`),
	}, "\n"), model.Actor{Kind: "user", ID: "bob"})
	settleBrowserWrite(t, service, document)
	checks := map[string]CheckAttributes{}
	for _, node := range checkBlockNodes(liveTree(t, service, document)) {
		checks[node.ID()] = CheckAttributesOf(node)
	}
	if checks["ci"].CICheck != "go-test" || checks["ci"].CIRepo != "acme/legion" {
		t.Errorf("settlement changed a check CI proves that keeps every rule: %+v", checks["ci"])
	}
	for _, id := range []string{"ordinary", "broken-ci", "broken-repo", "both-broken"} {
		if checks[id].CIRepo != "" || checks[id].CICheck != "" {
			t.Errorf("settlement left %s carrying ci_repo %q and ci_check %q, want neither", id, checks[id].CIRepo, checks[id].CICheck)
		}
	}
	if checks["ordinary"].Run != "Read the source head." || checks["broken-ci"].Run != "Read it." {
		t.Errorf("settlement changed what a repair does not delete: %+v", checks)
	}
	if checks["unscoped"].When != "after_merge" || checks["unscoped"].Run != "Read every required branch." || checks["unscoped"].CIRepo != "" {
		t.Fatalf("settlement changed an unscoped ordinary check: %+v", checks["unscoped"])
	}
	var got []string
	for _, event := range invalidChecks(t, database) {
		got = append(got, event.BlockID+": "+event.Reason)
	}
	want := []string{
		"ordinary: " + ciRepoRuleCICheck,
		"broken-ci: " + ciCheckRuleRun,
		"broken-repo: " + ciRepoRuleCICheck,
		"both-broken: " + ciCheckRuleRun,
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("settlement posted block.invalid %q, want one for each of the four repaired blocks %q", got, want)
	}
}
