package specstore

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/specchange"
	"github.com/sjawhar/envoy/internal/dispatch/specgraph"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

var person = model.Actor{Kind: "user", ID: "alice"}

// issue is the name of the nth issue whose change request a test approves. The store keeps an
// issue's name as the provenance of what its approval wrote and reads nothing else of it.
func issue(n int) string { return fmt.Sprintf("<issue %d>", n) }

// request is the change request of issue holding blocks, each `<id>|<block>`.
func request(issue string, blocks ...string) specchange.Request {
	var read []specchange.Block
	for _, block := range blocks {
		id, text, _ := strings.Cut(block, "|")
		read = append(read, specchange.Block{Address: issue + "/spec#" + id, Text: text})
	}
	return specchange.FromBlocks(issue, read)
}

func statement(id, text, attributes string) string {
	return id + "|:::requirement{#" + id + " kind=\"behavior\"" + attributes + "}\n" + text + "\n:::\n"
}

func check(id, serves, claim, attributes string) string {
	return id + "|:::check{#" + id + " statement=\"" + serves + "\" subject=\"code\" procedure=\"agent\"" + attributes + "}\n" +
		"Claim: " + claim + "\n\nProcedure: An agent reads it.\n\nFailing example: A build that breaks it.\n:::\n"
}

// apply runs Apply for issue in a transaction of its own and commits it. It answers every failure,
// so a goroutine of a test may call it.
func apply(store *store.Store, issue string, blocks ...string) (Applied, error) {
	return applyChecks(store, issue, true, blocks...)
}

// applyChecks is apply of an approval request that names the issue's Verification document where
// checksIncluded, and does not otherwise.
func applyChecks(store *store.Store, issue string, checksIncluded bool, blocks ...string) (Applied, error) {
	ctx := context.Background()
	tx, err := store.Pool.Begin(ctx)
	if err != nil {
		return Applied{}, err
	}
	defer tx.Rollback(ctx)
	applied, err := Apply(ctx, tx, Input{Project: "CORE", Repo: "acme/app", Request: request(issue, blocks...), ChecksIncluded: checksIncluded,
		Provenance: Provenance{Act: ActApproval, Issue: issue, Person: person}, Who: person}, RunNow(ctx, tx))
	if err != nil {
		return Applied{}, err
	}
	return applied, tx.Commit(ctx)
}

// hold writes blocks into the approved spec as issue's nodes, each as the version after its last,
// with none of Apply's judgments: a fault the approved spec already holds.
func hold(t *testing.T, database *store.Store, issue string, blocks ...string) {
	t.Helper()
	ctx := context.Background()
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		state, err := Read(ctx, tx, "CORE", "acme/app")
		if err != nil {
			return err
		}
		var plan []planned
		for _, proposal := range request(issue, blocks...).Proposals {
			plan = append(plan, planned{id: proposal.ID, node: withoutPosition(proposal.Node)})
		}
		nodes, tuples, _, err := writesOf(state, plan, Provenance{Act: ActApproval, Issue: issue, Person: person}, person, time.Now().UTC())
		if err != nil {
			return err
		}
		return RunNow(ctx, tx)(func(b *store.WriteBatch) error {
			graphstore.QueueWrite(b, nodes, tuples)
			return nil
		})
	}); err != nil {
		t.Fatalf("hold %s: %v", issue, err)
	}
}

func mustApply(t *testing.T, store *store.Store, issue string, blocks ...string) Applied {
	t.Helper()
	applied, err := apply(store, issue, blocks...)
	if err != nil {
		t.Fatalf("approve %s: %v", issue, err)
	}
	return applied
}

// current is the current text of each node of the approved spec, by id, removed nodes left out.
func current(t *testing.T, store *store.Store) map[string]string {
	t.Helper()
	state, err := Read(context.Background(), store.Pool, "CORE", "acme/app")
	if err != nil {
		t.Fatalf("read the approved spec: %v", err)
	}
	texts := map[string]string{}
	for id, history := range state.Nodes {
		if version := history.Current(); version != nil {
			block, err := version.Document()
			if err != nil {
				t.Fatalf("print %s: %v", id, err)
			}
			texts[id] = block
		}
	}
	return texts
}

// refusedAsRetired is whether err refuses an approval for writing an id the approved spec removed.
func refusedAsRetired(err error) bool {
	var refusal *Refusal
	return errors.As(err, &refusal) && refusal.Code == RefusalNodeInvalid && strings.Contains(refusal.Detail, "retired-id")
}

// The approved spec keeps each version and each removal of a node in the order they were written,
// numbers each version after the one before, and prints each from its fields; specgraph.Approved
// reads the same nodes, a removed one as removed.
func TestTheApprovedSpecKeepsEachVersionOfANode(t *testing.T) {
	database := storetest.Open(t)
	mustApply(t, database, issue(1), statement("a-bill-is-sent", "A bill is sent.", ""), statement("a-bill-is-kept", "A bill is kept.", ""))
	mustApply(t, database, issue(2), statement("a-bill-is-sent", "A bill is sent once.", ` base="1"`))
	mustApply(t, database, issue(3), statement("a-bill-is-kept", "A bill is kept.", ` base="1" removes="true"`))
	history, err := ReadNode(context.Background(), database.Pool, "CORE", "acme/app", "a-bill-is-sent")
	if err != nil || history == nil {
		t.Fatalf("read a-bill-is-sent: %v, %v", history, err)
	}
	if len(history.Versions) != 2 || history.Versions[0].Version != 1 || history.Versions[1].Version != 2 ||
		history.Versions[0].Provenance.Issue != issue(1) || history.Versions[1].Provenance.Issue != issue(2) {
		t.Errorf("a-bill-is-sent holds %+v, want version 1 of %s and version 2 of %s", history.Versions, issue(1), issue(2))
	}
	approved, err := Approved(context.Background(), database.Pool, "CORE", "acme/app")
	if err != nil {
		t.Fatalf("build the approved spec: %v", err)
	}
	kept := approved.Nodes["a-bill-is-kept"]
	if !kept.Removed || len(kept.Versions) != 1 {
		t.Errorf("a-bill-is-kept reads %+v, want removed with its one version", kept)
	}
	sent := approved.Nodes["a-bill-is-sent"]
	if sent.Removed || !strings.Contains(sent.Versions[1].Document, "A bill is sent once.") {
		t.Errorf("a-bill-is-sent reads %+v, want version 2 current", sent)
	}
	if _, err := apply(database, issue(4), statement("a-bill-is-kept", "A bill is kept again.", "")); !refusedAsRetired(err) {
		t.Errorf("writing the removed id again answers %v, want it refused as a retired id", err)
	}
}

// An approved text that breaks a rule of the form of The Spec, which an approval does not refuse
// (a check with no failing example), is a version the next request reads at its base: a later
// approval that holds it as context, changes it or removes it is judged against it, and none of them
// fails on reading it.
func TestAnApprovedTextThatBreaksARuleOfTheFormIsReadAtItsBase(t *testing.T) {
	database := storetest.Open(t)
	// noExample is the check id serving a-bill-is-sent, with no failing example.
	noExample := func(id, attributes string) string {
		return id + "|:::check{#" + id + " statement=\"a-bill-is-sent\" subject=\"code\" procedure=\"agent\"" + attributes + "}\n" +
			"Claim: A sent bill reads sent.\n\nProcedure: An agent reads it.\n:::\n"
	}
	mustApply(t, database, issue(1), statement("a-bill-is-sent", "A bill is sent.", ""),
		noExample("a-sent-bill-reads-sent", ""), noExample("a-sent-bill-is-kept", ""))
	if applied := mustApply(t, database, issue(2), noExample("a-sent-bill-reads-sent", ` base="1"`)); len(applied.Written) != 0 {
		t.Errorf("holding a-sent-bill-reads-sent as context wrote %+v, want nothing", applied.Written)
	}
	mustApply(t, database, issue(3), check("a-sent-bill-reads-sent", "a-bill-is-sent", "A sent bill reads sent.", ` base="1"`))
	mustApply(t, database, issue(4), noExample("a-sent-bill-is-kept", ` base="1" removes="true"`))
	texts := current(t, database)
	if !strings.Contains(texts["a-sent-bill-reads-sent"], "A build that breaks it.") {
		t.Errorf("a-sent-bill-reads-sent reads %q, want the failing example its second version added", texts["a-sent-bill-reads-sent"])
	}
	if text, held := texts["a-sent-bill-is-kept"]; held {
		t.Errorf("a-sent-bill-is-kept reads %q, want it removed", text)
	}
}

// A request that brings back an earlier text of a statement brings back the checks of that text:
// each check that served it while that text stood, at the text it held then, and the
// removal of each check that serves it now and did not then.
func TestAnEarlierTextBringsBackItsChecks(t *testing.T) {
	database := storetest.Open(t)
	mustApply(t, database, issue(1),
		statement("a-bill-is-sent", "A bill is sent.", ""),
		check("a-sent-bill-reads-sent", "a-bill-is-sent", "A sent bill reads sent.", ""))
	mustApply(t, database, issue(2),
		statement("a-bill-is-sent", "A bill is sent by mail.", ` base="1"`),
		check("a-sent-bill-reads-sent", "a-bill-is-sent", "A mailed bill reads sent.", ` base="1"`),
		check("a-mailed-bill-has-a-stamp", "a-bill-is-sent", "A mailed bill has a stamp.", ""))
	applied := mustApply(t, database, issue(3), statement("a-bill-is-sent", "A bill is sent.", ` base="2"`))
	texts := current(t, database)
	if !strings.Contains(texts["a-bill-is-sent"], "A bill is sent.\n") {
		t.Errorf("a-bill-is-sent reads %q, want its first text back", texts["a-bill-is-sent"])
	}
	if !strings.Contains(texts["a-sent-bill-reads-sent"], "\nclaim: A sent bill reads sent.\n") {
		t.Errorf("a-sent-bill-reads-sent reads %q, want the claim it held with the first text", texts["a-sent-bill-reads-sent"])
	}
	if text, held := texts["a-mailed-bill-has-a-stamp"]; held {
		t.Errorf("a-mailed-bill-has-a-stamp reads %q, want it removed: it did not serve the first text", text)
	}
	acts := map[string]string{}
	for _, written := range applied.Written {
		acts[written.ID] = written.Act
	}
	if acts["a-bill-is-sent"] != ActApproval || acts["a-sent-bill-reads-sent"] != ActBroughtBack || acts["a-mailed-bill-has-a-stamp"] != ActBroughtBack {
		t.Errorf("the act wrote %+v, want the statement by the approval and both checks brought back with it", applied.Written)
	}
}

// A check a later approval removed comes back when a request restores the text of its statement it
// served, as a version written after its removal, and goes again when a request restores the
// text that removed it. Its id stays retired for any other write: a request that writes it as a new
// node, and not as a check of a restored text, is refused, before the restore and after it.
func TestRestoringAnEarlierTextBringsBackARemovedCheck(t *testing.T) {
	database := storetest.Open(t)
	mustApply(t, database, issue(1),
		statement("a-bill-is-sent", "A bill is sent.", ""),
		check("a-sent-bill-reads-sent", "a-bill-is-sent", "A sent bill reads sent.", ""))
	mustApply(t, database, issue(2),
		statement("a-bill-is-sent", "A bill is sent by mail.", ` base="1"`),
		check("a-sent-bill-reads-sent", "a-bill-is-sent", "A sent bill reads sent.", ` base="1" removes="true"`))
	if _, err := apply(database, issue(3), check("a-sent-bill-reads-sent", "a-bill-is-sent", "A sent bill reads sent again.", "")); !refusedAsRetired(err) {
		t.Fatalf("writing the removed check as a new node answers %v, want it refused as a retired id", err)
	}

	restored, err := apply(database, issue(4), statement("a-bill-is-sent", "A bill is sent.", ` base="2"`))
	if err != nil {
		t.Fatalf("restoring the first text of a-bill-is-sent answers %v, want it approved with the check that text held", err)
	}
	if text := current(t, database)["a-sent-bill-reads-sent"]; !strings.Contains(text, "\nclaim: A sent bill reads sent.\n") {
		t.Errorf("a-sent-bill-reads-sent reads %q, want the claim it held with the first text", text)
	}
	history, err := ReadNode(context.Background(), database.Pool, "CORE", "acme/app", "a-sent-bill-reads-sent")
	if err != nil || history == nil {
		t.Fatalf("read a-sent-bill-reads-sent: %v, %v", history, err)
	}
	if len(history.Versions) != 2 || len(history.Removals) != 1 || history.Versions[1].Version != 2 ||
		history.Versions[1].Provenance.Act != ActBroughtBack || history.Versions[1].Provenance.BroughtBackWith != "a-bill-is-sent" {
		t.Errorf("a-sent-bill-reads-sent holds versions %+v and removals %+v, want version 1, its removal, and version 2 brought back with a-bill-is-sent",
			history.Versions, history.Removals)
	}
	if !writes(restored, "a-sent-bill-reads-sent", ActBroughtBack, false) {
		t.Errorf("the restore wrote %+v, want a-sent-bill-reads-sent brought back", restored.Written)
	}

	reversed := mustApply(t, database, issue(5), statement("a-bill-is-sent", "A bill is sent by mail.", ` base="3"`))
	if text, held := current(t, database)["a-sent-bill-reads-sent"]; held {
		t.Errorf("a-sent-bill-reads-sent reads %q, want it removed again: it did not serve the text restored now", text)
	}
	if !writes(reversed, "a-sent-bill-reads-sent", ActBroughtBack, true) {
		t.Errorf("the second restore wrote %+v, want the removal of a-sent-bill-reads-sent brought back with it", reversed.Written)
	}
	if _, err := apply(database, issue(6), check("a-sent-bill-reads-sent", "a-bill-is-sent", "A sent bill reads sent again.", "")); !refusedAsRetired(err) {
		t.Errorf("writing the removed check as a new node after the restores answers %v, want it refused as a retired id", err)
	}
}

// A request that restores an earlier text of a statement brings back the checks of that text
// whether or not it shows the statement's current checks unchanged beside it: a check the request
// holds as context, at the current version its base names, is no write of the request's, so it
// neither keeps its current text nor keeps a check the earlier text did not have. Only a check the
// request itself changes is left as the request has it.
func TestARestoredTextBringsBackItsChecksBesideTheirCurrentContext(t *testing.T) {
	for _, arm := range []struct {
		name   string
		checks []string
		// claim is the claim a-sent-bill-reads-sent must hold after the restore, and act the act
		// that must have written it.
		claim, act string
	}{
		{name: "no check block in the request", claim: "A sent bill reads sent.", act: ActBroughtBack},
		{name: "the current checks as context", claim: "A sent bill reads sent.", act: ActBroughtBack, checks: []string{
			check("a-sent-bill-reads-sent", "a-bill-is-sent", "A mailed bill reads sent.", ` base="2"`),
			check("a-mailed-bill-has-a-stamp", "a-bill-is-sent", "A mailed bill has a stamp.", ` base="1"`),
		}},
		{name: "a check the request changes", claim: "A sent bill reads sent at once.", act: ActApproval, checks: []string{
			check("a-sent-bill-reads-sent", "a-bill-is-sent", "A sent bill reads sent at once.", ` base="2"`),
		}},
	} {
		t.Run(arm.name, func(t *testing.T) {
			database := storetest.Open(t)
			mustApply(t, database, issue(1),
				statement("a-bill-is-sent", "A bill is sent.", ""),
				check("a-sent-bill-reads-sent", "a-bill-is-sent", "A sent bill reads sent.", ""))
			mustApply(t, database, issue(2),
				statement("a-bill-is-sent", "A bill is sent by mail.", ` base="1"`),
				check("a-sent-bill-reads-sent", "a-bill-is-sent", "A mailed bill reads sent.", ` base="1"`),
				check("a-mailed-bill-has-a-stamp", "a-bill-is-sent", "A mailed bill has a stamp.", ""))
			restored := mustApply(t, database, issue(3), append([]string{statement("a-bill-is-sent", "A bill is sent.", ` base="2"`)}, arm.checks...)...)
			texts := current(t, database)
			if got := texts["a-sent-bill-reads-sent"]; !strings.Contains(got, "\nclaim: "+arm.claim+"\n") {
				t.Errorf("a-sent-bill-reads-sent reads %q after the restore, want the claim %q", got, arm.claim)
			}
			if !writes(restored, "a-sent-bill-reads-sent", arm.act, false) {
				t.Errorf("the restore wrote %+v, want a-sent-bill-reads-sent written by the act %s", restored.Written, arm.act)
			}
			if text, held := texts["a-mailed-bill-has-a-stamp"]; held {
				t.Errorf("a-mailed-bill-has-a-stamp reads %q after the restore, want it removed: it did not serve the first text", text)
			}
			if !writes(restored, "a-mailed-bill-has-a-stamp", ActBroughtBack, true) {
				t.Errorf("the restore wrote %+v, want the removal of a-mailed-bill-has-a-stamp brought back with the statement", restored.Written)
			}
		})
	}
}

// writes is whether the act applied wrote id by act, as a removal where removed.
func writes(applied Applied, id, act string, removed bool) bool {
	for _, written := range applied.Written {
		if written.ID == id {
			return written.Act == act && written.Removed == removed
		}
	}
	return false
}

// Two approvals at one base are judged one after the other: the second waits on the repository's
// lock while the first's transaction is open, and once the first commits it reads what the first
// wrote and is refused as stale.
func TestTheSecondApprovalAtOneBaseWaitsAndIsStale(t *testing.T) {
	database := storetest.Open(t)
	mustApply(t, database, issue(1), statement("a-bill-is-sent", "A bill is sent.", ""))
	ctx := context.Background()
	first, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer first.Rollback(ctx)
	if _, err := Apply(ctx, first, Input{Project: "CORE", Repo: "acme/app",
		Request:    request(issue(2), statement("a-bill-is-sent", "A bill is sent today.", ` base="1"`)),
		Provenance: Provenance{Act: ActApproval, Issue: issue(2), Person: person}, Who: person}, RunNow(ctx, first)); err != nil {
		t.Fatalf("approve %s: %v", issue(2), err)
	}
	second := make(chan error, 1)
	go func() {
		_, err := apply(database, issue(3), statement("a-bill-is-sent", "A bill is sent tomorrow.", ` base="1"`))
		second <- err
	}()
	deadline := time.Now().Add(10 * time.Second)
	for {
		var waiting int
		if err := database.Pool.QueryRow(ctx, `
			select count(*) from pg_locks
			where locktype = 'advisory' and not granted and database = (select oid from pg_database where datname = current_database())
		`).Scan(&waiting); err != nil {
			t.Fatalf("read the waiting locks: %v", err)
		}
		if waiting == 1 {
			break
		}
		select {
		case err := <-second:
			t.Fatalf("the second approval at one base ended while the first was open, with %v: it took no lock", err)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("the second approval at one base never waited on the repository's lock")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err := first.Commit(ctx); err != nil {
		t.Fatalf("commit %s: %v", issue(2), err)
	}
	var refusal *Refusal
	if err := <-second; !errors.As(err, &refusal) || refusal.Code != RefusalStale || len(refusal.Stale) != 1 || refusal.Stale[0].Current != 2 {
		t.Fatalf("the second approval answers %v, want SPEC_REQUEST_STALE naming version 2", err)
	}
	if text := current(t, database)["a-bill-is-sent"]; !strings.Contains(text, "A bill is sent today.") {
		t.Errorf("a-bill-is-sent reads %q, want the first approval's text", text)
	}
}

// Each refusal of an approval, in the order Apply judges them: a stale node; a block that gives no
// node the approved spec can hold - a schema fault of a node the request adds or changes, an id two
// blocks hold, a removal of a node never approved; a check written without the Verification
// document, a check a restored text brings back or removes among them; and, on the approved spec
// the write would leave, a removed id written again, a missing parent and a loop. A fault the
// approved spec already held refuses nothing, and neither does a check with no failing example or
// a structure statement about nothing.
func TestEachRefusalOfAnApprovalInItsOrder(t *testing.T) {
	sent := statement("a-bill-is-sent", "A bill is sent.", "")
	kept := statement("a-bill-is-kept", "A bill is kept.", "")
	retireKept := []string{sent, kept}
	keptRemoved := statement("a-bill-is-kept", "A bill is kept.", ` base="1" removes="true"`)
	keptAgain := statement("a-bill-is-kept", "A bill is kept again.", "")
	readsSent := check("a-sent-bill-reads-sent", "a-bill-is-sent", "A sent bill reads sent.", "")
	// noKind is a requirement block with no kind.
	noKind := func(id, text, attributes string) string {
		return id + "|:::requirement{#" + id + attributes + "}\n" + text + "\n:::\n"
	}
	under := func(id, parent string) string { return statement(id, "A bill is "+id+".", ` under="`+parent+`"`) }
	for _, row := range []struct {
		name string
		// approved is the requests approved before, in order, and held the blocks written into
		// the approved spec after them with no judgment.
		approved [][]string
		held     []string
		blocks   []string
		// noChecks is an approval request that does not name the Verification document.
		noChecks bool
		// code is the refusal, "" for an approval, and names a text its detail holds.
		code, names string
	}{
		{name: "a stale node", approved: [][]string{{sent}},
			blocks: []string{statement("a-bill-is-sent", "A bill is sent today.", "")},
			code:   RefusalStale, names: "a-bill-is-sent (written against no version; the approved spec holds version 1)"},
		{name: "a requirement with no kind",
			blocks: []string{noKind("a-bill-is-paid", "A bill is paid.", "")},
			code:   RefusalNodeInvalid, names: "a-bill-is-paid: schema: node: missing property 'kind'"},
		{name: "a program check with no test part", approved: [][]string{{sent}},
			blocks: []string{"a-sent-bill-reads-sent|:::check{#a-sent-bill-reads-sent statement=\"a-bill-is-sent\" subject=\"code\" procedure=\"program\"}\n" +
				"Claim: A sent bill reads sent.\n\nProcedure: A test reads it.\n\nFailing example: A build that breaks it.\n:::\n"},
			code: RefusalNodeInvalid, names: "a-sent-bill-reads-sent: schema: node: missing property 'test'"},
		{name: "a change that keeps a schema fault the approved spec held", held: []string{noKind("a-bill-is-paid", "A bill is paid.", "")},
			blocks: []string{noKind("a-bill-is-paid", "A bill is paid at once.", ` base="1"`)},
			code:   RefusalNodeInvalid, names: "a-bill-is-paid: schema: node: missing property 'kind'"},
		{name: "an id two blocks hold",
			blocks: []string{sent, statement("a-bill-is-sent", "A bill is sent twice.", "")},
			code:   RefusalNodeInvalid, names: "doubled-id: the request holds a-bill-is-sent in two blocks"},
		{name: "a removal of a node never approved",
			blocks: []string{statement("a-bill-is-paid", "A bill is paid.", ` removes="true"`)},
			code:   RefusalNodeInvalid, names: "removes-nothing: the approved spec holds no node a-bill-is-paid to remove"},
		{name: "a check without the Verification document", approved: [][]string{{sent}}, noChecks: true,
			blocks: []string{readsSent},
			code:   RefusalChecksNotIncluded, names: "a-sent-bill-reads-sent"},
		{name: "a restore that removes a check without the Verification document", noChecks: true,
			approved: [][]string{{sent, readsSent}, {
				statement("a-bill-is-sent", "A bill is sent by mail.", ` base="1"`),
				check("a-mailed-bill-has-a-stamp", "a-bill-is-sent", "A mailed bill has a stamp.", ""),
			}},
			blocks: []string{statement("a-bill-is-sent", "A bill is sent.", ` base="2"`)},
			code:   RefusalChecksNotIncluded, names: "a-mailed-bill-has-a-stamp"},
		{name: "a restore that changes no check without the Verification document", noChecks: true,
			approved: [][]string{{sent, readsSent}, {statement("a-bill-is-sent", "A bill is sent by mail.", ` base="1"`)}},
			blocks:   []string{statement("a-bill-is-sent", "A bill is sent.", ` base="2"`)}},
		{name: "a removed id written again", approved: [][]string{retireKept, {keptRemoved}},
			blocks: []string{keptAgain},
			code:   RefusalNodeInvalid, names: "a-bill-is-kept: retired-id"},
		{name: "a statement under a missing parent",
			blocks: []string{under("a-bill-is-paid", "a-bill-is-owed")},
			code:   RefusalParentMissing, names: `no-parent: the files hold no statement "a-bill-is-owed"`},
		{name: "a loop",
			blocks: []string{under("a-bill-is-paid", "a-bill-is-owed"), under("a-bill-is-owed", "a-bill-is-paid")},
			code:   RefusalLoop, names: "loop: "},
		{name: "a missing parent the approved spec held", held: []string{under("a-bill-is-paid", "a-bill-is-owed")},
			blocks: []string{sent}},
		{name: "a schema fault of a node held as context", held: []string{noKind("a-bill-is-paid", "A bill is paid.", "")},
			blocks: []string{noKind("a-bill-is-paid", "A bill is paid.", ` base="1"`), sent}},
		{name: "a check with no failing example", approved: [][]string{{sent}},
			blocks: []string{"a-sent-bill-reads-sent|:::check{#a-sent-bill-reads-sent statement=\"a-bill-is-sent\" subject=\"code\" procedure=\"agent\"}\n" +
				"Claim: A sent bill reads sent.\n\nProcedure: An agent reads it.\n:::\n"}},
		{name: "a structure statement about nothing",
			blocks: []string{"a-bill-has-one-owner|:::requirement{#a-bill-has-one-owner kind=\"structure\"}\nA bill has one owner.\n:::\n"}},
		{name: "a stale node before a schema fault", approved: [][]string{{sent}},
			blocks: []string{statement("a-bill-is-sent", "A bill is sent today.", ""), noKind("a-bill-is-paid", "A bill is paid.", "")},
			code:   RefusalStale, names: "a-bill-is-sent"},
		{name: "a schema fault before a check without the Verification document", noChecks: true,
			blocks: []string{noKind("a-bill-is-paid", "A bill is paid.", ""), check("a-paid-bill-reads-paid", "a-bill-is-paid", "A paid bill reads paid.", "")},
			code:   RefusalNodeInvalid, names: "missing property 'kind'"},
		{name: "a check without the Verification document before a removed id", approved: [][]string{retireKept, {keptRemoved}}, noChecks: true,
			blocks: []string{keptAgain, readsSent},
			code:   RefusalChecksNotIncluded, names: "a-sent-bill-reads-sent"},
		{name: "a removed id before a missing parent", approved: [][]string{retireKept, {keptRemoved}},
			blocks: []string{keptAgain, under("a-bill-is-paid", "a-bill-is-owed")},
			code:   RefusalNodeInvalid, names: "retired-id"},
		{name: "a missing parent before a loop",
			blocks: []string{under("a-bill-is-paid", "a-bill-is-owed"), under("a-bill-is-owed", "a-bill-is-paid"), under("a-bill-is-due", "a-bill-is-late")},
			code:   RefusalParentMissing, names: "a-bill-is-late"},
	} {
		t.Run(row.name, func(t *testing.T) {
			database := storetest.Open(t)
			for index, blocks := range row.approved {
				mustApply(t, database, issue(index+1), blocks...)
			}
			if len(row.held) > 0 {
				hold(t, database, issue(len(row.approved)+1), row.held...)
			}
			before := current(t, database)
			applied, err := applyChecks(database, "<the request>", !row.noChecks, row.blocks...)
			if row.code == "" {
				if err != nil {
					t.Fatalf("the approval answers %v, want it approved", err)
				}
				return
			}
			var refusal *Refusal
			if !errors.As(err, &refusal) || refusal.Code != row.code || !strings.Contains(refusal.Detail, row.names) {
				t.Fatalf("the approval answers %v, want %s naming %q", err, row.code, row.names)
			}
			if len(applied.Written) != 0 || fmt.Sprint(current(t, database)) != fmt.Sprint(before) {
				t.Errorf("the refused approval wrote %+v, want nothing", applied.Written)
			}
		})
	}
}

// Each rule an approval refuses a node of the merged approved spec for (invalidRules) is a rule of
// a problem specgraph gives, so none of them is a name nothing produces, which would let through
// the nodes it was meant to refuse.
func TestEachRefusedRuleIsOneSpecgraphGives(t *testing.T) {
	t.Parallel()
	given := map[string]bool{}
	for _, kind := range specgraph.ProblemKinds() {
		rule, _, _ := strings.Cut(kind.Format, ":")
		given[rule] = true
	}
	for _, rule := range invalidRules {
		if !given[rule] {
			t.Errorf("invalidRules names %q, which is the rule of no problem specgraph gives", rule)
		}
	}
}
