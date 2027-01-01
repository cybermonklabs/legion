package docs

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

func removedRestoreAsk(id, question string) string {
	return ":::ask{#" + id + " urgency=\"med\" multiple=\"false\"}\n" + question + "\n:::\n\n"
}

// If this test fails because it is brittle, delete it.
func TestTheRestoreTakesBackOnlyWhatNoPersonRemoved(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const requirement = "# Spec\n\n:::requirement{#r1}\nThe store holds the corpus.\n:::\n\n"
	blocks := map[string]string{
		"q-person": removedRestoreAsk("q-person", "Which store holds the corpus?"),
		"q-scoped": removedRestoreAsk("q-scoped", "Which reader reads it first?"),
		"q-agent":  removedRestoreAsk("q-agent", "Which colour does the census print in?"),
		"q-marked": removedRestoreAsk("q-marked", "Which build seeds the corpus?"),
	}
	order := []string{"q-person", "q-scoped", "q-agent", "q-marked"}
	spec := func(kept ...string) string {
		markdown := requirement
		for _, id := range order {
			if slices.Contains(kept, id) {
				markdown += blocks[id]
			}
		}
		return markdown
	}
	issue := newRestoreIssue(t, spec(order...))
	asked := map[string]string{}
	for _, id := range order {
		asked[id] = issue.answer(issue.spec, id, "The answer to "+id+".")
	}
	name := map[string]string{}
	for id, ask := range asked {
		name[ask] = id
	}

	carol := model.Actor{Kind: "user", ID: "carol"}
	owner := "dave"
	scoped := model.Actor{Kind: "session", ID: "ses-scoped", Owner: &owner, Proven: true,
		Act: &model.ActorAct{Session: "ses-scoped", SessionProven: true, Scopes: model.Scopes}}
	versionEvents := map[string]int64{}
	dropAs := func(id string, authors *model.Actor, kept ...string) int {
		t.Helper()
		number := latestVersionNumber(t, issue.service, issue.spec) + 1
		issue.replace(issue.spec, spec(kept...))
		if authors != nil {
			if _, err := issue.database.Pool.Exec(ctx, `update artifact_versions set authors = jsonb_build_array($3::jsonb) where artifact_id = $1 and number = $2`,
				issue.spec, number, actorJSON(t, *authors)); err != nil {
				t.Fatalf("record version %d as the release before recorded it: %v", number, err)
			}
		}
		versionEvents[id] = asThePreviousBuild(t, issue.database, "DOC-1", func(context.Context, pgx.Tx) (model.Event, error) {
			return model.ArtifactVersion.New(model.Event{}, agentOfTheReleaseBefore, model.ArtifactVersionEventPayload{
				ArtifactID: issue.spec, Name: "spec.md", Version: model.Version{Number: number},
			}), nil
		})
		return number
	}
	dropAs("q-person", &carol, "q-scoped", "q-agent", "q-marked")
	scopedVersion := dropAs("q-scoped", &scoped, "q-agent", "q-marked")
	dropAs("q-agent", nil, "q-marked")
	issue.replaceAsPerson(issue.spec, spec())
	marked := heldRemovalsOf(t, issue, asked["q-marked"])
	if len(marked) != 1 || !marked[0].Asserted || marked[0].ToID != "alice" {
		t.Fatalf("the person's own drop of q-marked left the removals %+v, want one asserted to alice", marked)
	}

	decisions := issue.document("decisions-md", "decisions.md", false, "decisions",
		"# Decisions\n\n## Which store holds the corpus\n\nThe person chose the database. Decided in dispatch://DOC-1/ask/"+asked["q-person"]+".\n")
	issue.replace(decisions, "# Decisions\n\n## Which store holds the corpus\n\nThe person chose the database. Decided in dispatch://DOC-1/ask/"+asked["q-person"]+".\n\n"+
		"## Which way the census reads\n\n"+removedRestoreAsk("q-moved", "Which way does the census read?")+
		"\n## Replaced\n\n### Files held the corpus once\n\nFiles held it until dispatch://DOC-1/ask/"+asked["q-person"]+" moved it.\n")
	moved := blockAskOn(t, issue.service, decisions, "q-moved").ID
	name[moved] = "q-moved"
	sections := decisionSectionsOf(liveTree(t, issue.service, decisions))
	if len(sections) != 3 {
		t.Fatalf("the decisions document holds %d sections, want three", len(sections))
	}
	headings := []string{
		refs.BlockAddress(issue.refKey(decisions), sections[0].headingID()),
		refs.BlockAddress(issue.refKey(decisions), sections[2].headingID()),
	}

	work, err := graphcensus.ReadRestoreWork(ctx, issue.database.Pool)
	if err != nil {
		t.Fatalf("read the restore's work: %v", err)
	}
	judged := map[string]bool{}
	for _, item := range work {
		if item.Shape != graphcensus.RestoreReturns {
			continue
		}
		declined, err := ReturnDeclined(ctx, issue.database.Pool, item)
		if err != nil {
			t.Fatalf("judge the return of %s: %v", name[item.Ask], err)
		}
		judged[name[item.Ask]] = declined
	}
	if want := map[string]bool{"q-person": true, "q-scoped": true, "q-agent": false}; !maps.Equal(judged, want) {
		t.Fatalf("the restore's test declines the returns %v, want %v", judged, want)
	}

	step := NewDecisionStep(issue.database, "", nil)
	step.UseDocuments(issue.service)
	var versions int
	for pass := 1; pass <= 3; pass++ {
		answered, err := step.RestoreAndConvert(ctx, "DOC", true, false)
		done, failed := answered.Done, answered.Failed
		if err != nil || len(failed) > 0 {
			t.Fatalf("pass %d answered %v with failures %+v", pass, err, failed)
		}
		if pass > 1 {
			for _, result := range done {
				if len(result.Restored)+len(result.Declined) > 0 || result.SpecVersion > 0 {
					t.Fatalf("pass %d did %+v, want nothing: the first pass did the issue's work", pass, result)
				}
			}
			if now := latestVersionNumber(t, issue.service, issue.spec); now != versions {
				t.Fatalf("pass %d left the spec at version %d, want %d: no pass after the first writes", pass, now, versions)
			}
			continue
		}
		if len(done) != 1 || done[0].Issue != "DOC-1" {
			t.Fatalf("the first pass touched %+v, want DOC-1 alone", done)
		}
		result := done[0]
		var restored []string
		for _, ask := range result.Restored {
			restored = append(restored, name[ask.Ask])
			if name[ask.Ask] == "q-agent" && ask.Read != restoreReadNoPerson {
				t.Errorf("the restore read %q of the version that dropped q-agent, want %q", ask.Read, restoreReadNoPerson)
			}
		}
		slices.Sort(restored)
		if !slices.Equal(restored, []string{"q-agent", "q-moved"}) {
			t.Fatalf("the restore wrote back %v, want q-agent and q-moved alone: q-person and q-scoped left the spec in a version a person wrote, and q-marked in a person's own write", restored)
		}
		declined := map[string]DeclinedAsk{}
		for _, ask := range result.Declined {
			declined[name[ask.Ask]] = ask
		}
		if len(declined) != 2 || declined["q-person"].Person != "carol" || declined["q-scoped"].Person != "dave" {
			t.Fatalf("the restore declined %+v, want q-person to carol and q-scoped to dave", result.Declined)
		}
		if declined["q-scoped"].Version != scopedVersion {
			t.Errorf("the restore declined q-scoped at version %d, want its removing version %d", declined["q-scoped"].Version, scopedVersion)
		}
		if result.Removed != 2 || result.Left != 0 || result.Readings != 0 || result.Decisions != 0 || !result.Retired {
			t.Fatalf("the conversion did %+v, want both sections citing q-person deleted, none left, no reading or decision, the document retired", result)
		}
		versions = latestVersionNumber(t, issue.service, issue.spec)
	}

	tx, err := issue.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin reading the person-removed asks' nodes: %v", err)
	}
	defer tx.Rollback(ctx)
	nodeAnswers, err := askNodeAnswers(ctx, tx, []string{asked["q-person"], asked["q-scoped"], asked["q-marked"]})
	if err != nil {
		t.Fatalf("read the person-removed answers from their nodes: %v", err)
	}
	for id, person := range map[string]string{"q-person": "carol", "q-scoped": "dave", "q-marked": "alice"} {
		node, named := nodeAnswers[asked[id]]
		if !named || !node.Named {
			t.Fatalf("ask %s names no graph node after the restore", id)
		}
		var read asks.Ask
		node.ApplyTo(&read)
		if want := "The answer to " + id + "."; read.State != asks.StateAnswered || read.Answer == nil ||
			read.Answer.User != "alice" || read.Answer.Text == nil || *read.Answer.Text != want {
			answer, err := json.Marshal(read.Answer)
			if err != nil {
				t.Fatal(err)
			}
			t.Errorf("ask %s's node reads state %q answer %s after the restore, want %q by alice", id, read.State, answer, want)
		}
		held := heldRemovalsOf(t, issue, asked[id])
		if len(held) != 1 || !held[0].Asserted || held[0].ToKind != graphstore.KindPerson || held[0].ToID != person {
			t.Errorf("ask %s holds the removals %+v, want one asserted to %s", id, held, person)
			continue
		}
		if event, recorded := versionEvents[id]; recorded && held[0].SourceEvent != event {
			t.Errorf("the removal of ask %s carries the event %d, want %d, the event of the version that dropped it", id, held[0].SourceEvent, event)
		}
	}
	if held := heldRemovalsOf(t, issue, asked["q-agent"]); len(held) != 0 {
		t.Errorf("ask q-agent holds the removals %+v, want none: a session with no act dropped it", held)
	}
	latest := issue.latest(issue.spec)
	for _, id := range []string{"q-person", "q-scoped", "q-marked"} {
		if strings.Contains(latest, "#"+id+" ") {
			t.Errorf("the spec holds the block of %s, which a person removed:\n%s", id, latest)
		}
	}
	for _, id := range []string{"q-agent", "q-moved"} {
		if !strings.Contains(latest, "#"+id+" ") {
			t.Errorf("the spec holds no block of %s, which the restore returns:\n%s", id, latest)
		}
	}
	if strings.Contains(latest, "The person chose the database") || strings.Contains(latest, "Files held it until") {
		t.Errorf("the spec holds a deleted section's words, which no rule writes:\n%s", latest)
	}

	for _, heading := range headings {
		tuples, err := graphstore.History(ctx, issue.database.Pool, refs.BlockNodeKind, heading, graphstore.TupleMovedTo)
		if err != nil {
			t.Fatalf("read the moves of the section's heading: %v", err)
		}
		if len(tuples) != 1 || tuples[0].ToKind != graphstore.KindAsk || tuples[0].ToID != asked["q-person"] || !tuples[0].Asserted {
			t.Fatalf("the section's heading %s holds the moves %+v, want one to the ask q-person %s", heading, tuples, asked["q-person"])
		}
		reached, ok, err := graphstore.MovedTo(ctx, issue.database.Pool, heading)
		if want := "dispatch://DOC-1/ask/" + asked["q-person"]; err != nil || !ok || reached.Ask != asked["q-person"] || reached.Address != want {
			t.Fatalf("MovedTo(%s) = %+v, %t (%v), want the ask's own address %s", heading, reached, ok, err, want)
		}
	}
	var retired bool
	if err := issue.database.Pool.QueryRow(ctx, `select exists (select 1 from artifact_retirements where artifact_id = $1)`, decisions).Scan(&retired); err != nil || !retired {
		t.Fatalf("the decisions document reads retired %t (%v), want it retired", retired, err)
	}
	owed, err := countDecisionStepOwed(ctx, issue.database.Pool)
	if err != nil || owed.DecisionsDocuments != 0 || owed.AnswersLeftSpec != 0 {
		t.Fatalf("the step owes %+v (%v), want no decisions document and no answer whose block left its spec", owed, err)
	}
}

func heldRemovalsOf(t *testing.T, issue *restoreIssue, ask string) []graphstore.Tuple {
	t.Helper()
	held, err := graphstore.History(context.Background(), issue.database.Pool, graphstore.KindAsk, ask, graphstore.TupleRemovedBy)
	if err != nil {
		t.Fatalf("read the removals of ask %s: %v", ask, err)
	}
	return held
}

func TestAnAnswerersOwnLaterDropOfHerAnsweredAskStays(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const head = "# Spec\n\n:::requirement{#r1}\nThe store holds the corpus.\n:::\n\n"
	block := removedRestoreAsk("q-own", "Which store holds the corpus?")
	issue := newRestoreIssue(t, head+block)
	ask := issue.answer(issue.spec, "q-own", "The database we run.")
	issue.replace(issue.spec, strings.Replace(head, "holds the corpus", "holds the whole corpus", 1)+block)
	issue.replace(issue.spec, strings.Replace(head, "holds the corpus", "holds the whole corpus", 1))
	dropped := latestVersionNumber(t, issue.service, issue.spec)
	alice := model.Actor{Kind: "user", ID: "alice"}
	if _, err := issue.database.Pool.Exec(ctx, `update artifact_versions set authors = jsonb_build_array($3::jsonb) where artifact_id = $1 and number = $2`,
		issue.spec, dropped, actorJSON(t, alice)); err != nil {
		t.Fatalf("record version %d as alice's: %v", dropped, err)
	}
	event := asThePreviousBuild(t, issue.database, "DOC-1", func(context.Context, pgx.Tx) (model.Event, error) {
		return model.ArtifactVersion.New(model.Event{}, alice, model.ArtifactVersionEventPayload{
			ArtifactID: issue.spec, Name: "spec.md", Version: model.Version{Number: dropped},
		}), nil
	})

	result := issue.run(false)
	for _, restored := range result.Restored {
		if restored.Ask == ask {
			t.Fatalf("the restore wrote back the ask %s (q-own), which its answerer alice dropped in version %d, a version after the one that first held her answer", ask, dropped)
		}
	}
	if len(result.Declined) != 1 || result.Declined[0] != (DeclinedAsk{Ask: ask, Person: "alice", Version: dropped}) {
		t.Fatalf("the restore declined %+v, want the ask %s to alice at version %d", result.Declined, ask, dropped)
	}
	if held := heldRemovalsOf(t, issue, ask); len(held) != 1 || !held[0].Asserted || held[0].ToID != "alice" || held[0].SourceEvent != event {
		t.Fatalf("the ask %s holds the removals %+v, want one asserted to alice under the event %d", ask, held, event)
	}
	if spec := issue.latest(issue.spec); strings.Contains(spec, "#q-own ") {
		t.Fatalf("the spec holds q-own again:\n%s", spec)
	}
}

func TestAPersonsBrowserDeletionOfAnAnsweredAskStaysThroughTheRestore(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const head = "# Spec\n\n:::requirement{#r1}\nThe store holds the corpus.\n:::\n\n"
	issue := newRestoreIssue(t, head+removedRestoreAsk("q-own", "Which store holds the corpus?"))
	before := latestVersionNumber(t, issue.service, issue.spec)
	ask := issue.answer(issue.spec, "q-own", "The database we run.")
	alice := model.Actor{Kind: "user", ID: "alice"}
	browserReplaceText(t, issue.service, issue.spec, head, alice)
	settleCurrentGeneration(t, issue.service, issue.spec)
	settled := latestVersionNumber(t, issue.service, issue.spec)
	var authors []model.Actor
	if err := issue.database.Pool.QueryRow(ctx, `select authors from artifact_versions where artifact_id = $1 and number = $2`,
		issue.spec, settled).Scan(&authors); err != nil || settled != before+1 || len(authors) != 1 || authors[0].ID != "alice" {
		t.Fatalf("the settlement wrote version %d after %d with the authors %+v (%v), want one version whose one author is alice", settled, before, authors, err)
	}
	if spec := issue.latest(issue.spec); strings.Contains(spec, "#q-own ") {
		t.Fatalf("the settled version holds q-own, which alice's browser deleted:\n%s", spec)
	}

	if held := heldRemovalsOf(t, issue, ask); len(held) != 1 || !held[0].Asserted || held[0].ToID != "alice" {
		t.Errorf("the ask %s holds the removals %+v, want one asserted to alice: her browser deleted its block", ask, held)
	}
	work, err := graphcensus.ReadRestoreWork(ctx, issue.database.Pool)
	if err != nil {
		t.Fatalf("read the restore's work: %v", err)
	}
	for _, item := range work {
		if item.Ask == ask {
			t.Errorf("the finder reads %+v as the restore's work, want none for the ask alice removed", item)
		}
	}
	result := issue.restoreWith([]graphcensus.RestoreWork{{
		Shape: graphcensus.RestoreReturns, Issue: "DOC-1", Ask: ask, BlockID: "q-own",
		Address: refs.BlockAddress(issue.refKey(issue.spec), "q-own"), Spec: issue.refKey(issue.spec),
	}}, false)
	if len(result.Restored) != 0 || result.SpecVersion != 0 {
		t.Fatalf("the restore over the ask's work did %+v, want nothing written: alice removed q-own", result)
	}
	if spec := issue.latest(issue.spec); strings.Contains(spec, "#q-own ") {
		t.Fatalf("the spec holds q-own again:\n%s", spec)
	}
}

func TestAPersonsUnsettledBrowserDeletionOfAnAnsweredAskStaysThroughAnAgentsVersion(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const head = "# Spec\n\n:::requirement{#r1}\nThe store holds the corpus.\n:::\n\n"
	agent := model.Actor{Kind: "session", ID: "session-unsettled-removal"}
	for _, test := range []struct {
		name    string
		version func(t *testing.T, issue *restoreIssue)
	}{
		{"an agent's upload", func(t *testing.T, issue *restoreIssue) {
			issue.write(issue.spec, strings.Replace(head, "holds the corpus", "holds the whole corpus", 1), agent,
				func(ctx context.Context) context.Context { return ctx })
		}},
		{"a snapshot of the room in an agent's name", func(t *testing.T, issue *restoreIssue) {
			if err := joinedWrite(issue.service, func(ctx context.Context) error {
				written, err := issue.service.SnapshotVersion(ctx, issue.spec, agent)
				if err != nil {
					return err
				}
				tx, _ := txFromContext(ctx)
				return causeInWritePhase(ctx, tx, written.Blocks, graphstore.NoEvent)
			}); err != nil {
				t.Fatalf("snapshot the spec: %v", err)
			}
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			issue := newRestoreIssue(t, head+removedRestoreAsk("q-own", "Which store holds the corpus?"))
			before := latestVersionNumber(t, issue.service, issue.spec)
			ask := issue.answer(issue.spec, "q-own", "The database we run.")
			alice := model.Actor{Kind: "user", ID: "alice"}
			browserReplaceText(t, issue.service, issue.spec, head, alice)
			test.version(t, issue)
			if written := latestVersionNumber(t, issue.service, issue.spec); written != before+1 {
				t.Fatalf("the spec stands at version %d after %d, want the agent's write the one version after it", written, before)
			}
			if spec := issue.latest(issue.spec); strings.Contains(spec, "#q-own ") {
				t.Fatalf("the agent's version holds q-own, which alice's browser deleted:\n%s", spec)
			}

			if held := heldRemovalsOf(t, issue, ask); len(held) != 1 || !held[0].Asserted || held[0].ToID != "alice" {
				t.Errorf("the ask %s holds the removals %+v, want one asserted to alice: her browser deleted its block", ask, held)
			}
			work, err := graphcensus.ReadRestoreWork(ctx, issue.database.Pool)
			if err != nil {
				t.Fatalf("read the restore's work: %v", err)
			}
			for _, item := range work {
				if item.Ask == ask {
					t.Errorf("the finder reads %+v as the restore's work, want none for the ask alice removed", item)
				}
			}
			result := issue.restoreWith([]graphcensus.RestoreWork{{
				Shape: graphcensus.RestoreReturns, Issue: "DOC-1", Ask: ask, BlockID: "q-own",
				Address: refs.BlockAddress(issue.refKey(issue.spec), "q-own"), Spec: issue.refKey(issue.spec),
			}}, false)
			if len(result.Restored) != 0 || result.SpecVersion != 0 {
				t.Errorf("the restore over the ask's work did %+v, want nothing written: alice's browser deleted q-own before the agent's version", result)
			}
			if spec := issue.latest(issue.spec); strings.Contains(spec, "#q-own ") {
				t.Fatalf("the spec holds q-own again:\n%s", spec)
			}
		})
	}
}

func TestARefusedWritesAnsweredAskRemovalsStandWhereTheBaseHeldThem(t *testing.T) {
	t.Parallel()
	const head = "# Spec\n\n:::requirement{#r1}\nThe store holds the corpus.\n:::\n\n"
	alice := model.Actor{Kind: "user", ID: "alice"}
	agent := model.Actor{Kind: "session", ID: "session-refused-removal"}
	edited := strings.Replace(head, "holds the corpus", "holds the whole corpus", 1)
	for _, row := range []struct {
		name         string
		browser      bool
		write        func(ctx context.Context, issue *restoreIssue) error
		refused      bool
		edit         bool
		beforeMarker bool
	}{
		{
			name: "a person's batch drop refused after its write", refused: true, edit: true, beforeMarker: true,
			write: func(ctx context.Context, issue *restoreIssue) error {
				_, err := issue.service.ApplyOps(ctx, issue.spec, []model.EditOp{{Op: "delete", Block: "q-own"}, insertRefusedAfterItsText}, alice, nil)
				return err
			},
		},
		{
			name: "a person's upload drop refused after its write", refused: true, edit: true, beforeMarker: true,
			write: func(ctx context.Context, issue *restoreIssue) error {
				_, err := issue.service.ReplaceText(ctx, issue.spec, head+insertRefusedAfterItsText.Markdown, alice, liveDocumentToken(issue.t, issue.service, issue.spec))
				return err
			},
		},
		{
			name: "an upload refused after deciding the room's removal", browser: true, refused: true,
			write: func(ctx context.Context, issue *restoreIssue) error {
				_, err := issue.service.ReplaceText(ctx, issue.spec, head+insertRefusedAfterItsText.Markdown, agent, liveDocumentToken(issue.t, issue.service, issue.spec))
				return err
			},
		},
		{
			name: "an upload taken after deciding the room's removal", browser: true, beforeMarker: true,
			write: func(ctx context.Context, issue *restoreIssue) error {
				_, err := issue.service.ReplaceText(ctx, issue.spec, edited, agent, liveDocumentToken(issue.t, issue.service, issue.spec))
				return err
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			issue := newRestoreIssue(t, head+removedRestoreAsk("q-own", "Which store holds the corpus?"))
			ask := issue.answer(issue.spec, "q-own", "The database we run.")
			if row.browser {
				browserReplaceText(t, issue.service, issue.spec, head, alice)
			}
			var between time.Time
			if err := joinedWrite(issue.service, func(ctx context.Context) error {
				err := row.write(ctx, issue)
				if refused := errors.As(err, new(*ErrInvalidCICheck)); refused != row.refused || !refused && err != nil {
					t.Fatalf("the write answered %v, want the written tree's ci_check refusal %t", err, row.refused)
				}
				between = time.Now()
				versionActor := agent
				if row.edit {
					if _, err := issue.service.ApplyOps(ctx, issue.spec, []model.EditOp{{Op: "replace", Find: "The store holds the corpus.", With: "The store holds the whole corpus."}}, alice, nil); err != nil {
						return err
					}
					versionActor = alice
				}
				written, err := issue.service.SnapshotVersion(ctx, issue.spec, versionActor)
				if err != nil {
					return err
				}
				if !written.Wrote {
					t.Fatal("the write's snapshot wrote no version, so no removal is stated")
				}
				tx, _ := txFromContext(ctx)
				return causeInWritePhase(ctx, tx, written.Blocks, graphstore.NoEvent)
			}); err != nil {
				t.Fatalf("the write: %v", err)
			}
			held := heldRemovalsOf(t, issue, ask)
			if len(held) != 1 || !held[0].Asserted || held[0].ToID != "alice" || held[0].At.Before(between) != row.beforeMarker {
				t.Errorf("the ask %s holds the removals %+v, want one asserted to alice decided before %s %t", ask, held, between, row.beforeMarker)
			}
		})
	}
}

func actorJSON(t *testing.T, actor model.Actor) string {
	t.Helper()
	encoded, err := json.Marshal(actor)
	if err != nil {
		t.Fatalf("encode an actor: %v", err)
	}
	return string(encoded)
}
