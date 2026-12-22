package docs

import (
	"context"
	"errors"
	"log/slog"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/contracts"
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

// Applicability is independent of the way a check is proved, on both the native write
// and browser settlement paths. CI's four rules still apply only to CI derivation.
func TestRepositoryApplicabilityForOrdinaryChecks(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, attributes, invalid string
	}{
		{name: "ordinary before merge", attributes: `ci_repo="acme/legion" run="Read the source head."`},
		{name: "ordinary after merge", attributes: `ci_repo="Acme/Legion.git" when="after_merge" run="Read the source branch."`},
		{name: "ordinary default branch", attributes: `ci_repo="acme/legion" when="default_branch"`},
		{name: "CI derived", attributes: ciCheckKept + ` ci_repo="acme/legion"`},
		{name: "unscoped ordinary", attributes: `run="Read every required head."`},
		{name: "blank scope", attributes: `ci_repo=" " run="Read every required head."`},
		{name: "unscoped CI", attributes: ciCheckKept},
		{name: "owner only", attributes: `ci_repo="acme"`, invalid: "ci_repo"},
		{name: "extra path", attributes: `ci_repo="acme/legion/extra"`, invalid: "ci_repo"},
		{name: "dot segment", attributes: `ci_repo="acme/.."`, invalid: "ci_repo"},
		{name: "invalid CI repository", attributes: ciCheckKept + ` ci_repo="acme/a#b"`, invalid: "ci_repo"},
		{name: "CI run still refused", attributes: ciCheckKept + ` ci_repo="acme/legion" run="Read it."`, invalid: "ci_check"},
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
					t.Fatalf("valid applicability refused: %v", err)
				}
				return
			}
			var invalid *ErrInvalidCICheck
			if !errors.As(err, &invalid) || invalid.Attribute != test.invalid {
				t.Fatalf("write refusal = %v, want the %s rule", err, test.invalid)
			}
		})
	}

	database, service := blockIndexService(t)
	document := writeIndexedDocument(t, database, service, "verification",
		ciCheckOf("ordinary", `run="Read the source head."`))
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
		t.Fatalf("seed ordinary ci_repo in live room: %v", err)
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
	for _, id := range []string{"ordinary", "ci", "broken-ci"} {
		if checks[id].CIRepo != "acme/legion" {
			t.Errorf("%s lost independently valid applicability: %+v", id, checks[id])
		}
	}
	if checks["ci"].CICheck != "go-test" || checks["broken-ci"].CICheck != "" ||
		checks["broken-repo"].CIRepo != "" || checks["both-broken"].CIRepo != "" || checks["both-broken"].CICheck != "" {
		t.Fatalf("settlement did not repair the two attributes independently: %+v", checks)
	}
	if checks["unscoped"].When != "after_merge" || checks["unscoped"].Run != "Read every required branch." || checks["unscoped"].CIRepo != "" {
		t.Fatalf("settlement changed an unscoped ordinary check: %+v", checks["unscoped"])
	}
	if got := invalidChecks(t, database); len(got) != 3 {
		t.Fatalf("settlement emitted %+v, want one refusal for each of the three broken blocks", got)
	}
}

// ciOKRefusal is the message a write is refused with when check c1 introduces ciCheck, a name of
// ci-ok's verdict, which the message names as the rules read it, trimmed.
func ciOKRefusal(ciCheck string) string {
	return `check c1 (ci_check "` + strings.TrimSpace(ciCheck) + `"): ci_check names the job that runs the check, never ci-ok, which judges every job of a run and passes on a run that tested nothing`
}

// A write that introduces a check whose ci_check names ci-ok is refused naming the block and the
// rule: ci-ok is the verdict over every job of a run (.github/workflows/ci.yaml), so it proves no
// one check. Each name ci-ok's job posts its verdict under is ci-ok's, padded with blanks or not:
// `ci-ok` and `ci-ok (<why>)`. A job whose name only begins with the same letters, or names
// another job, is taken. A ci-ok check the document held before the write, unchanged, is not
// introduced, so an edit elsewhere in such a document is taken.
func TestAWriteThatIntroducesACICheckNamingCIOKIsRefused(t *testing.T) {
	t.Parallel()
	const control = `negative_control="Break the build and watch the run fail." `
	for _, test := range []struct {
		ciCheck string
		refused bool
	}{
		{ciCheck: "ci-ok", refused: true},
		{ciCheck: "  ci-ok  ", refused: true},
		{ciCheck: "ci-ok (dispatch)", refused: true},
		{ciCheck: "ci-ok (not tested: needs an approving review at this head)", refused: true},
		{ciCheck: "ci-okay"},
		{ciCheck: "ci-ok-browser-rows"},
		{ciCheck: "go-test"},
	} {
		tree, err := pmdoc.Parse(ciCheckOf("c1", control+`ci_check="`+test.ciCheck+`"`))
		if err != nil {
			t.Fatalf("parse a check naming %q: %v", test.ciCheck, err)
		}
		err = refuseCICheckText(introducedCIChecks(checkBlockNodes(tree), nil))
		if !test.refused {
			if err != nil {
				t.Errorf("a check naming %q = %v, want it taken", test.ciCheck, err)
			}
			continue
		}
		var invalid *ErrInvalidCICheck
		if !errors.As(err, &invalid) || invalid.BlockID != "c1" || invalid.Attribute != "ci_check" || err.Error() != ciOKRefusal(test.ciCheck) {
			t.Errorf("a check naming %q = %v, want %q", test.ciCheck, err, ciOKRefusal(test.ciCheck))
		}
	}

	prior, err := pmdoc.Parse(ciCheckOf("c1", control+`ci_check="ci-ok"`))
	if err != nil {
		t.Fatalf("parse the document before the write: %v", err)
	}
	edited, err := pmdoc.Parse(ciCheckOf("c1", control+`ci_check="ci-ok"`) + "\nA paragraph the write adds.\n")
	if err != nil {
		t.Fatalf("parse the write: %v", err)
	}
	if err := refuseCICheckText(introducedCIChecks(checkBlockNodes(edited), prior)); err != nil {
		t.Errorf("an edit beside a ci-ok check the document held = %v, want it taken", err)
	}
	// The check the document held keeps its ci_check through an edit of its other attributes, and
	// a change to another name of ci-ok's is a ci_check the document did not hold.
	reworded, err := pmdoc.Parse(ciCheckOf("c1", `negative_control="Break a unit test." ci_check="ci-ok"`))
	if err != nil {
		t.Fatalf("parse the write changing the negative control: %v", err)
	}
	if err := refuseCICheckText(introducedCIChecks(checkBlockNodes(reworded), prior)); err != nil {
		t.Errorf("a new negative control on a ci-ok check the document held = %v, want it taken", err)
	}
	renamed, err := pmdoc.Parse(ciCheckOf("c1", control+`ci_check="ci-ok (dispatch)"`))
	if err != nil {
		t.Fatalf("parse the write renaming the ci_check: %v", err)
	}
	if err := refuseCICheckText(introducedCIChecks(checkBlockNodes(renamed), prior)); err == nil || err.Error() != ciOKRefusal("ci-ok (dispatch)") {
		t.Errorf("a ci-ok check renamed to ci-ok (dispatch) = %v, want %q", err, ciOKRefusal("ci-ok (dispatch)"))
	}
}

// A browser's write is never refused, so settlement repairs what it leaves: a check whose ci_check
// names ci-ok where the document's newest version written before contracts.CIOKEvidenceEnd did not
// hold that ci_check on the block loses it, in the live document, and one block.invalid names the
// block, the rule and block_type check. That holds where a later version holds it, as a document
// edit's snapshot of the live room stores a browser's check before settlement reads it. A check the
// version from before the end held with ci-ok keeps it, and no event is added: a document written
// before ci-ok stopped proving checks keeps its check CI's, and the results read decides what its
// runs prove. Each version holding ci-ok is stored as a writer that runs no such repair stores it.
func TestSettlementRefusesACICheckNamingCIOKTheDocumentDidNotHoldBeforeTheEnd(t *testing.T) {
	t.Parallel()
	const ciOK = `negative_control="Break the build and watch the run fail." ci_check="ci-ok"`
	for _, test := range []struct {
		name string
		// stored is the version 1 the document is given before the browser's write: "" keeps the
		// one the write of the document stored now, holding go-test.
		stored string
		// before says that version was written before the end.
		before bool
		kept   bool
	}{
		{name: "introduced by the browser"},
		{name: "held only by a version written after the end", stored: "ci-ok"},
		{name: "held by a version written before the end", stored: "ci-ok", before: true, kept: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			database, service := blockIndexService(t)
			document := writeIndexedDocument(t, database, service, "verification", ciCheckOf("c1", ciCheckKept))
			if test.stored != "" {
				created := time.Now()
				if test.before {
					created = contracts.CIOKEvidenceEnd.Add(-24 * time.Hour)
				}
				tag, err := database.Pool.Exec(context.Background(), `
					update artifact_versions set markdown = replace(markdown, 'ci_check="go-test"', 'ci_check="`+test.stored+`"'), created_at = $2
					where artifact_id = $1 and markdown like '%ci_check="go-test"%'`, document, created)
				if err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("store the version holding %s: %d rows, %v; want 1", test.stored, tag.RowsAffected(), err)
				}
			}
			browserReplaceText(t, service, document, ciCheckOf("c1", ciOK), model.Actor{Kind: "user", ID: "bob"})
			settleBrowserWrite(t, service, document)
			got := invalidChecks(t, database)
			if test.kept {
				if checks := liveCIChecks(t, service, document); checks["c1"] != "ci-ok" {
					t.Fatalf("the live document's ci_check of c1 is %q after settlement, want ci-ok kept", checks["c1"])
				}
				if len(got) != 0 {
					t.Fatalf("settlement emitted %+v, want no refusal", got)
				}
				return
			}
			if checks := liveCIChecks(t, service, document); checks["c1"] != "" {
				t.Fatalf("the live document's ci_check of c1 is %q after settlement, want it deleted", checks["c1"])
			}
			if len(got) != 1 || got[0].BlockID != "c1" || got[0].Reason != ciCheckRuleCIOK || got[0].BlockType != "check" {
				t.Fatalf("settlement emitted %+v, want one block.invalid of c1 for %q", got, ciCheckRuleCIOK)
			}
		})
	}
}

// ciOKBaselineHeldRead is ciOKBaselineQuery held 6 s in Postgres before it answers, as a document
// with thousands of versions written after contracts.CIOKEvidenceEnd holds the walk cold. Postgres
// runs pg_sleep only for a row the walk finds, so the document needs a version written before that
// instant: with none, the read answers no row at once.
const ciOKBaselineHeldRead = `
		select coalesce(markdown, ''), 0 from artifact_versions, pg_sleep(6)
		where artifact_id = $1::uuid and created_at < $2
		order by number desc limit 1
	`

// A settlement whose read of the document's newest version from before contracts.CIOKEvidenceEnd
// runs past ciOKBaselineBound ends that read there and settles: its transaction ends far inside
// the 5 s each transaction keeps, the browser's ci-ok check is left as it is, since settlement
// cannot tell it from one the document held, no block.invalid is added, and the warning that says
// so is logged.
func TestASettlementWhoseCIOKBaselineReadRunsPastItsBoundLeavesTheCheckAndEndsInTime(t *testing.T) {
	t.Parallel()
	const ciOK = `negative_control="Break the build and watch the run fail." ci_check="ci-ok"`
	database, service := blockIndexService(t)
	logs, logger := testLogger(slog.LevelWarn)
	service.logger = logger
	service.ciOKBaselineRead = ciOKBaselineHeldRead
	document := writeIndexedDocument(t, database, service, "verification", ciCheckOf("c1", ciCheckKept))
	tag, err := database.Pool.Exec(context.Background(), `
		update artifact_versions set created_at = $2 where artifact_id = $1 and number = 1`,
		document, contracts.CIOKEvidenceEnd.Add(-24*time.Hour))
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("store version 1 as written before the end: %d rows, %v; want 1", tag.RowsAffected(), err)
	}
	browserReplaceText(t, service, document, ciCheckOf("c1", ciOK), model.Actor{Kind: "user", ID: "bob"})
	waitForLandedAppends(t, service, document)
	state := service.room(document)
	state.mu.Lock()
	generation := state.roomGeneration
	state.mu.Unlock()
	began := time.Now()
	service.settleRoom(document, generation)
	took := time.Since(began)
	if took > 3*time.Second {
		t.Errorf("the settlement took %s with its baseline read held 6 s, want under 3s: the read ran past its bound inside the transaction", took)
	}
	state.mu.Lock()
	failed, failures := state.failed, state.settleFailures
	state.mu.Unlock()
	if failed != nil || failures != 0 {
		t.Fatalf("settlement failed (%v, %d failures), want it settled", failed, failures)
	}
	if checks := liveCIChecks(t, service, document); checks["c1"] != "ci-ok" {
		t.Errorf("the live document's ci_check of c1 is %q after settlement, want ci-ok left as it is", checks["c1"])
	}
	if got := invalidChecks(t, database); len(got) != 0 {
		t.Errorf("settlement emitted %+v, want no refusal", got)
	}
	if !strings.Contains(logs.String(), "dispatch: settlement leaves each ci_check naming ci-ok as it is") {
		t.Errorf("the settlement logged %q, want the warning that it leaves each ci-ok check as it is", logs.String())
	}
}
