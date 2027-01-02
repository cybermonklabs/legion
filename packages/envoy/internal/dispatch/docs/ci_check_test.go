package docs

import (
	"context"
	"errors"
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

const ciCheckKept = `negative_control="Break the build and watch the run fail." ci_check="go-test"`

const recordedByHandRule = "a result recorded by hand against these same words makes this check ordinary, so it does not become CI's; change its words, and the results recorded before stay as its history"

func ciCheckOf(id, attributes string) string {
	return ":::check{#" + id + " " + attributes + "}\nThe server builds at the head.\n:::\n"
}

func indexedCheckWords(t *testing.T, database *store.Store, artifactID, blockID string) (int, string) {
	t.Helper()
	var version int
	var sum string
	if err := database.Pool.QueryRow(context.Background(), `
		select changed_version, text_sha256 from document_blocks where artifact_id = $1::uuid and block_id = $2
	`, artifactID, blockID).Scan(&version, &sum); err != nil {
		t.Fatalf("read the block index's version and text sum of %s: %v", blockID, err)
	}
	return version, sum
}

func recordByHand(t *testing.T, database *store.Store, issueKey, artifactID, blockID string, version int, sum string) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		insert into check_results (issue_key, check_issue_key, check_artifact_id, check_block_id, check_version, check_sha256, role, commit_sha, verdict, actor)
		values ($1, $1, $2, $3, $4, $5, 'tester', repeat('a', 40), 'pass', '{"kind":"user","id":"alice"}')
	`, issueKey, artifactID, blockID, version, sum); err != nil {
		t.Fatalf("record a result by hand against %s: %v", blockID, err)
	}
}

func TestCICheckPreservesBazelJobNames(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		valid bool
	}{
		{name: "bazel: lint", valid: true},
		{name: "bazel://pkg:test#TestCase", valid: true},
		{name: "bazel:///pkg:test", valid: false},
		{name: "bazel://pkg/../other:test", valid: false},
		{name: "bazel://café:test", valid: false},
		{name: "bazel://pkg/...:test", valid: false},
		{name: "bazel://pkg:test\u0001name", valid: false},
		{name: "bazel://pkg/name.with-dots:foo/sub_test#pkg.TestCase", valid: true},
		{name: "bazel://:root_test", valid: true},
		{name: "bazel://pkg", valid: false},
	} {
		check := CheckAttributes{When: CheckWhenBeforeMerge, CICheck: row.name, NegativeControl: "Break the job."}
		if rule := CICheckRule(check); (rule == "") != row.valid {
			t.Errorf("ci_check %q gives rule %q, want valid=%t", row.name, rule, row.valid)
		}
	}
}

type invalidCheck struct {
	BlockID, Reason, BlockType string
	Version                    int
}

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

func liveCIChecks(t *testing.T, service *Service, artifactID string) map[string]string {
	t.Helper()
	checks := map[string]string{}
	for _, node := range checkBlockNodes(liveTree(t, service, artifactID)) {
		check := CheckBlockOf(node)
		checks[check.BlockID] = check.CICheck
	}
	return checks
}

// If this test fails because it is brittle, delete it.
func TestSettlementDeletesTheCICheckOfEachBrokenCheckABrowserWrote(t *testing.T) {
	t.Parallel()
	database, service := blockIndexService(t)
	checks := writeIndexedDocument(t, database, service, "verification", ciCheckOf("c1", `negative_control="Break the build and watch the run fail."`))
	written := strings.Join([]string{
		ciCheckOf("c1", ciCheckKept),
		ciCheckOf("c2", `run="go test ./..." `+ciCheckKept),
		ciCheckOf("c3", `when="after_merge" `+ciCheckKept),
		ciCheckOf("c4", `ci_check="go-test"`),
		ciCheckOf("c5", ciCheckKept),
		ciCheckOf("c6", ciCheckKept),
	}, "\n")
	_, c6Sum := indexedCheckWords(t, database, writeIndexedDocument(t, database, service, "words", ciCheckOf("c6", ciCheckKept)), "c6")
	recordByHand(t, database, "CORE-1", checks, "c1", 1, "digest")
	recordByHand(t, database, "CORE-1", checks, "c6", 1, c6Sum)

	browserReplaceText(t, service, checks, written, model.Actor{Kind: "user", ID: "bob"})
	settleBrowserWrite(t, service, checks)

	want := []invalidCheck{
		{BlockID: "c2", Reason: ciCheckRuleRun, BlockType: "check", Version: 2},
		{BlockID: "c3", Reason: ciCheckRuleWhen, BlockType: "check", Version: 2},
		{BlockID: "c4", Reason: ciCheckRuleNegativeControl, BlockType: "check", Version: 2},
		{BlockID: "c6", Reason: recordedByHandRule, BlockType: "check", Version: 2},
	}
	if got := invalidChecks(t, database); !reflect.DeepEqual(got, want) {
		t.Fatalf("block.invalid events = %+v, want %+v", got, want)
	}
	wantLive := map[string]string{"c1": "go-test", "c2": "", "c3": "", "c4": "", "c5": "go-test", "c6": ""}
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
	if version != 2 || strings.Count(markdown, `ci_check=`) != 2 || !strings.Contains(markdown, `:::check{#c1 `) || !strings.Contains(markdown, `:::check{#c5 `) {
		t.Fatalf("version %d stores %q, want version 2 holding the ci_checks of c1 and c5 alone", version, markdown)
	}
	for _, id := range []string{"c1", "c2", "c3", "c4", "c5", "c6"} {
		if !strings.Contains(markdown, ":::check{#"+id) {
			t.Fatalf("version 2 stores %q, want check %s kept", markdown, id)
		}
	}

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

// A browser that changes only the branches of a check carrying ci_check changes none of its words,
// as the results read judges words, so a result recorded by hand against those words still makes
// the check ordinary: settlement takes its ci_check off and names the rule.
func TestSettlementJudgesAHandResultAgainstTheSameWordsButForBranches(t *testing.T) {
	t.Parallel()
	database, service := blockIndexService(t)
	checks := writeIndexedDocument(t, database, service, "verification", ciCheckOf("c1", ciCheckKept))
	version, sum := indexedCheckWords(t, database, checks, "c1")
	recordByHand(t, database, "CORE-1", checks, "c1", version, sum)

	browserReplaceText(t, service, checks, ciCheckOf("c1", `branches="main" `+ciCheckKept), model.Actor{Kind: "user", ID: "bob"})
	settleBrowserWrite(t, service, checks)

	want := []invalidCheck{{BlockID: "c1", Reason: recordedByHandRule, BlockType: "check", Version: 2}}
	if got := invalidChecks(t, database); !reflect.DeepEqual(got, want) {
		t.Fatalf("block.invalid events = %+v, want %+v", got, want)
	}
	if got := liveCIChecks(t, service, checks); !reflect.DeepEqual(got, map[string]string{"c1": ""}) {
		t.Fatalf("the live document's ci_checks = %v, want c1's taken off", got)
	}
}

// A check whose words the caller could not read, while it holds a result recorded by hand, is
// judged as holding one against its words: its ci_check breaks the rule.
func TestACICheckWhoseWordsAreUnreadBreaksTheRuleOfAHandResult(t *testing.T) {
	t.Parallel()
	database, service := blockIndexService(t)
	checks := writeIndexedDocument(t, database, service, "verification", ciCheckOf("c1", ciCheckKept))
	version, sum := indexedCheckWords(t, database, checks, "c1")
	check := CheckAttributes{When: CheckWhenBeforeMerge, CICheck: "go-test", NegativeControl: "Break the build and watch the run fail."}
	for _, row := range []struct {
		name     string
		recorded bool
		words    CheckWords
		want     string
	}{
		{name: "no hand result, words unread", words: CheckWords{}, want: ""},
		{name: "a hand result, words read", recorded: true, words: CheckWords{Version: version, SHA256: sum}, want: recordedByHandRule},
		{name: "a hand result, words unread", words: CheckWords{}, want: recordedByHandRule},
	} {
		if row.recorded {
			recordByHand(t, database, "CORE-1", checks, "c1", version, sum)
		}
		rule, err := CICheckRuleIn(context.Background(), database.Pool, checks, "c1", check, func() (CheckWords, error) { return row.words, nil })
		if err != nil || rule != row.want {
			t.Errorf("%s: CICheckRuleIn = %q, %v; want %q", row.name, rule, err, row.want)
		}
	}
}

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

func TestOnlyAChangeOfItsWordsRewordsACICheck(t *testing.T) {
	t.Parallel()
	prior, err := pmdoc.Parse(ciCheckOf("c1", `surface="cli" `+ciCheckKept))
	if err != nil {
		t.Fatalf("parse the document before the write: %v", err)
	}
	words := func(check *pmdoc.Node) *pmdoc.Node { return check.Children[0].Children[0] }
	for _, row := range []struct {
		name     string
		edit     func(check *pmdoc.Node)
		reworded bool
	}{
		{"a comment on its words", func(check *pmdoc.Node) {
			words(check).Marks = append(words(check).Marks, pmdoc.Mark{Type: "proofComment",
				Attrs: pmdoc.MarkAttrs{Core: pmdoc.RecordMarkAttrs{ID: pmdoc.Some("comment-1"), By: pmdoc.Some("user:alice")}}})
		}, false},
		{"its branches", func(check *pmdoc.Node) { check.Attrs.Block["branches"] = "main" }, false},
		{"its surface", func(check *pmdoc.Node) { check.Attrs.Block["surface"] = "api" }, true},
		{"its body", func(check *pmdoc.Node) { words(check).Text = "The server builds at each head." }, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			tree := prior.Clone()
			row.edit(checkBlockNodes(tree)[0])
			if reworded := rewordedCIChecks(checkBlockNodes(tree), prior); (len(reworded) == 1) != row.reworded {
				t.Fatalf("a write that changes %s rewords %+v, want reworded %t", row.name, reworded, row.reworded)
			}
		})
	}
}

func TestAFootnoteReferenceWrittenAsLiteralTextRewordsACICheck(t *testing.T) {
	t.Parallel()
	const note = "\n[^1]: At each head.\n"
	for _, row := range []struct {
		name, before, after string
		reworded            bool
	}{
		{"the reference becomes literal text", "The server builds.[^1]", `The server builds.\[^1]`, true},
		{"the literal text becomes a reference", `The server builds.\[^1]`, "The server builds.[^1]", true},
		{"the reference stays", "The server builds.[^1]", "The server builds.[^1]", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			document := func(body string) *pmdoc.Node {
				tree, err := pmdoc.Parse(":::check{#c1 " + ciCheckKept + "}\n" + body + "\n:::\n" + note)
				if err != nil {
					t.Fatalf("parse the check with the body %q: %v", body, err)
				}
				return tree
			}
			prior, tree := document(row.before), document(row.after)
			if reworded := rewordedCIChecks(checkBlockNodes(tree), prior); (len(reworded) == 1) != row.reworded {
				t.Fatalf("a write from %q to %q rewords %+v, want reworded %t", row.before, row.after, reworded, row.reworded)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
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

func ciOKRefusal(ciCheck string) string {
	return `check c1 (ci_check "` + strings.TrimSpace(ciCheck) + `"): ci_check names the job that runs the check, never ci-ok, which judges every job of a run and passes on a run that tested nothing`
}

// If this test fails because it is brittle, delete it.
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

func TestSettlementRefusesACICheckNamingCIOKTheDocumentDidNotHoldBeforeTheEnd(t *testing.T) {
	t.Parallel()
	const ciOK = `negative_control="Break the build and watch the run fail." ci_check="ci-ok"`
	for _, test := range []struct {
		name   string
		stored string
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
