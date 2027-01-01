package asof_test

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func TestAnAskWhoseWordingNoRecordDatesHasItsWordingUnknownAtTheCut(t *testing.T) {
	w := newWorld(t)
	made := when(t, "2026-11-10T09:00:00Z")
	w.project("ASOF", "carol", made.Add(-time.Hour))
	issue := newIssue("ASOF-1", "ASOF", 1, "Asks", made)
	w.insertIssue(issue)
	w.issueEvent("issue.created", issue, made)
	key := issue.Key

	decided := model.AskEditPrevious{Question: "Ship it?", Options: []model.AskOption{{Label: "yes"}, {Label: "no", Description: "Not yet."}}, Urgency: "med"}
	reworded := model.AskEditPrevious{Question: "Ship it today?", Options: []model.AskOption{{Label: "yes"}, {Label: "no"}, {Label: "later"}}, Multiple: true, Urgency: "high"}
	rewordedAgain := model.AskEditPrevious{Question: "Ship it this week?", Options: decided.Options, Urgency: "low"}
	asks := map[string]string{}
	ask := func(name string, row model.AskEditPrevious) string {
		id := "00000000-0000-4000-8000-0000000000" + name
		asks[id] = name
		w.exec(`insert into asks (id, issue_key, author, question, options, multiple, urgency, created_at) values ($1, $2, $3, $4, $5, $6, $7, $8)`,
			id, key, w.encode(alice), row.Question, w.encode(row.Options), row.Multiple, row.Urgency, made)
		return id
	}
	worded := func(id, state string, wording model.AskEditPrevious) model.Ask {
		withIDs := make([]model.AskOption, len(wording.Options))
		for index, option := range wording.Options {
			option.ID = id[len(id)-2:] + "-o" + string(rune('1'+index))
			withIDs[index] = option
		}
		return model.Ask{ID: id, IssueKey: &key, Author: alice, Kind: "question", Question: wording.Question,
			Options: withIDs, Multiple: wording.Multiple, Urgency: wording.Urgency, State: state, CreatedAt: made}
	}
	opened := func(id string, wording model.AskEditPrevious, at string) {
		w.event(issueOwned(key), "ask.opened", alice, model.NewAskEventPayload(worded(id, "open", wording), model.ReferenceChanges{}, ""), when(t, at))
	}
	answered := func(id string, wording model.AskEditPrevious, at string) {
		w.event(issueOwned(key), "ask.answered", alice, model.NewAskEventPayload(worded(id, "answered", wording), model.ReferenceChanges{}, ""), when(t, at))
	}
	edit := func(id, state string, wording, previous model.AskEditPrevious, at string) {
		w.event(issueOwned(key), "ask.edited", alice,
			model.NewAskEditEventPayload(worded(id, state, wording), previous, alice, model.ReferenceChanges{}, ""), when(t, at))
	}

	restored := ask("a1", decided)
	opened(restored, decided, "2026-11-10T09:00:00Z")
	answered(restored, decided, "2026-11-10T09:10:00Z")
	edit(restored, "answered", reworded, decided, "2026-11-10T09:20:00Z")

	editedLater := ask("a2", reworded)
	opened(editedLater, decided, "2026-11-10T09:00:00Z")
	edit(editedLater, "open", reworded, decided, "2026-11-10T09:40:00Z")

	editedAfterRestore := ask("a3", rewordedAgain)
	opened(editedAfterRestore, decided, "2026-11-10T09:00:00Z")
	edit(editedAfterRestore, "open", reworded, decided, "2026-11-10T09:20:00Z")
	edit(editedAfterRestore, "open", rewordedAgain, decided, "2026-11-10T09:40:00Z")

	answeredLater := ask("a4", decided)
	opened(answeredLater, decided, "2026-11-10T09:00:00Z")
	answered(answeredLater, decided, "2026-11-10T09:40:00Z")

	questionOnly := ask("a5", reworded)
	opened(questionOnly, decided, "2026-11-10T09:00:00Z")
	var payload map[string]any
	if err := json.Unmarshal(w.encode(model.NewAskEditEventPayload(worded(questionOnly, "open", reworded), decided, alice, model.ReferenceChanges{}, "")), &payload); err != nil {
		t.Fatalf("decode the edit's payload: %v", err)
	}
	payload["previous"] = map[string]any{"question": decided.Question}
	w.event(issueOwned(key), "ask.edited", alice, payload, when(t, "2026-11-10T09:40:00Z"))

	openedLater := ask("a6", decided)
	opened(openedLater, decided, "2026-11-10T09:40:00Z")

	unchanged := ask("a7", decided)
	opened(unchanged, decided, "2026-11-10T09:00:00Z")

	for _, row := range []struct {
		cut  string
		want []string
	}{
		{"2026-11-10T09:30:00Z", []string{"a1", "a3"}},
		{"2026-11-10T09:15:00Z", nil},
		{"2026-11-10T09:50:00Z", []string{"a1"}},
	} {
		rows, err := w.database.Pool.Query(context.Background(), asof.AsksWordingUnknownStatement,
			slices.Sorted(maps.Keys(asks)), mustCut(t, row.cut).Time())
		var got []string
		for _, read := range scanAll(t, rows, err) {
			got = append(got, asks[read["id"].(string)])
		}
		slices.Sort(got)
		if !slices.Equal(got, row.want) {
			t.Errorf("at %s the asks whose wording no record gives are %v, want %v (a7 unchanged)", row.cut, got, row.want)
		}
	}
}

func TestACommentAnchorOrphanedWithNoEventThatDatesItIsUnknownAtTheCut(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	made := when(t, "2026-11-10T09:00:00Z")
	w.project("ASOF", "carol", made.Add(-time.Hour))
	issue := newIssue("ASOF-1", "ASOF", 1, "Anchors", made)
	w.insertIssue(issue)
	w.issueEvent("issue.created", issue, made)
	key := issue.Key
	var spec string
	if err := w.database.Pool.QueryRow(ctx, `
		insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by, created_at)
		values ($1, 'ASOF', 'spec', 'spec.md', 'doc', true, $2, $3) returning id::text`, key, w.encode(alice), made).Scan(&spec); err != nil {
		t.Fatalf("insert the spec: %v", err)
	}
	w.exec(`insert into artifact_versions (artifact_id, number, markdown, created_at) values ($1, 1, 'The quick brown fox.', $2)`, spec, made)

	comments := map[string]string{}
	type later struct {
		kind, at, quote string
		orphaned        bool
	}
	comment := func(name string, orphaned bool, events ...later) {
		id := "00000000-0000-4000-8000-0000000000" + name
		comments[id] = name
		posted := newComment(id, key, alice, "Use red.", made)
		posted.Anchor = &model.Anchor{ArtifactID: spec, MarkID: "m-" + name, Quote: "brown"}
		row := *posted.Anchor
		row.Orphaned = orphaned
		w.exec(`insert into comments (id, issue_key, author, body, anchor, created_at) values ($1, $2, $3, $4, $5, $6)`,
			id, key, w.encode(alice), posted.Body, w.encode(row), made)
		w.event(issueOwned(key), "comment.created", alice, commentPayload(posted), made)
		for _, event := range events {
			written := posted
			anchor := *posted.Anchor
			anchor.Quote, anchor.Orphaned = event.quote, event.orphaned
			written.Anchor = &anchor
			w.event(issueOwned(key), event.kind, alice, commentPayload(written), when(t, event.at))
		}
	}
	const after = "2026-11-10T10:30:00Z"
	comment("c1", true)
	comment("c2", true, later{"comment.deleted", after, "brown", true})
	comment("c3", true, later{"comment.anchor_refreshed", after, "brown", true})
	comment("c4", true, later{"comment.resolved", after, "brown", false})
	comment("c5", false, later{"comment.anchor_refreshed", after, "brown", false})
	comment("c6", true, later{"comment.anchor_refreshed", "2026-11-10T09:30:00Z", "brown", true})
	comment("c7", false, later{"comment.anchor_refreshed", after, "quick brown", false})
	comment("c8", false)
	comment("c9", true, later{"comment.resolved", "2026-11-10T09:30:00Z", "brown", false})

	rows, err := w.database.Pool.Query(ctx, asof.CommentAnchorsOrphanedNotGivenStatement,
		slices.Sorted(maps.Keys(comments)), mustCut(t, "2026-11-10T10:00:00Z").Time())
	var got []string
	for _, row := range scanAll(t, rows, err) {
		got = append(got, comments[row["id"].(string)])
	}
	slices.Sort(got)
	if want := []string{"c1", "c2", "c5", "c9"}; !slices.Equal(got, want) {
		t.Errorf("the comments whose anchor's flag no record gives at the cut are %v, want %v "+
			"(c3 a refresh orphaned, c4 a resolve read the flag false, c6 orphaned at the cut, c7 a quote move, c8 never orphaned)", got, want)
	}
}

func TestAnAnchorBlockABackfillPinnedIsUnknownAtTheCut(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	made := when(t, "2026-11-10T09:00:00Z")
	w.project("ASOF", "carol", made.Add(-time.Hour))
	issue := newIssue("ASOF-1", "ASOF", 1, "Anchor blocks", made)
	w.insertIssue(issue)
	w.issueEvent("issue.created", issue, made)
	key := issue.Key
	var spec string
	if err := w.database.Pool.QueryRow(ctx, `
		insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by, created_at)
		values ($1, 'ASOF', 'spec', 'spec.md', 'doc', true, $2, $3) returning id::text`, key, w.encode(alice), made).Scan(&spec); err != nil {
		t.Fatalf("insert the spec: %v", err)
	}

	pinned, empty := "b-brown", ""
	anchor := func(blockID *string) *model.Anchor {
		return &model.Anchor{ArtifactID: spec, BlockID: blockID, MarkID: "m1", Quote: "brown"}
	}
	type later struct {
		at      string
		blockID *string
	}
	comments, asks := map[string]string{}, map[string]string{}
	comment := func(number string, created, row *string, events ...later) {
		id := "00000000-0000-4000-8000-0000000000c" + number
		comments[id] = number
		posted := newComment(id, key, alice, "Use red.", made)
		w.exec(`insert into comments (id, issue_key, author, body, anchor, created_at) values ($1, $2, $3, $4, $5, $6)`,
			id, key, w.encode(alice), posted.Body, w.encode(anchor(row)), made)
		posted.Anchor = anchor(created)
		w.event(issueOwned(key), "comment.created", alice, commentPayload(posted), made)
		for _, event := range events {
			resolved := posted
			resolved.Resolved, resolved.Anchor = true, anchor(event.blockID)
			w.event(issueOwned(key), "comment.resolved", alice, commentPayload(resolved), when(t, event.at))
		}
	}
	ask := func(number string, created, row *string, events ...later) {
		id := "00000000-0000-4000-8000-0000000000a" + number
		asks[id] = number
		w.exec(`insert into asks (id, issue_key, author, question, options, anchor, created_at) values ($1, $2, $3, 'Ship it?', '[]', $4, $5)`,
			id, key, w.encode(alice), w.encode(anchor(row)), made)
		opened := model.Ask{ID: id, IssueKey: &key, Author: alice, Kind: "question", Question: "Ship it?",
			Options: []model.AskOption{}, Urgency: "med", State: "open", CreatedAt: made, Anchor: anchor(created)}
		w.event(issueOwned(key), "ask.opened", alice, model.NewAskEventPayload(opened, model.ReferenceChanges{}, ""), made)
		for _, event := range events {
			resolved := opened
			resolved.State, resolved.Anchor = "resolved", anchor(event.blockID)
			w.event(issueOwned(key), "ask.resolved", alice, model.NewAskEventPayload(resolved, model.ReferenceChanges{}, ""), when(t, event.at))
		}
	}
	const before, after = "2026-11-10T09:30:00Z", "2026-11-10T10:30:00Z"
	for _, write := range []func(string, *string, *string, ...later){comment, ask} {
		write("1", nil, &pinned)
		write("2", nil, &pinned, later{after, &pinned})
		write("3", nil, &pinned, later{after, nil})
		write("4", nil, nil)
		write("5", &pinned, &pinned)
		write("6", &empty, &pinned)
		write("7", nil, &pinned, later{before, &pinned})
	}

	for _, read := range []struct {
		kind, statement string
		items           map[string]string
	}{
		{"comments", asof.CommentAnchorBlocksNotGivenStatement, comments},
		{"asks", asof.AskAnchorBlocksNotGivenStatement, asks},
	} {
		for _, at := range []struct {
			cut  string
			want []string
		}{
			{"2026-11-10T10:00:00Z", []string{"1", "2", "6"}},
			{"2026-11-10T10:45:00Z", []string{"1", "3", "6"}},
		} {
			rows, err := w.database.Pool.Query(ctx, read.statement, slices.Sorted(maps.Keys(read.items)), mustCut(t, at.cut).Time())
			var got []string
			for _, row := range scanAll(t, rows, err) {
				got = append(got, read.items[row["id"].(string)])
			}
			slices.Sort(got)
			if !slices.Equal(got, at.want) {
				t.Errorf("at %s the %s whose anchor's block id no record gives are %v, want %v "+
					"(4 never pinned, 5 pinned at its create, 7 pinned before an event at the cut)", at.cut, read.kind, got, at.want)
			}
		}
	}
}
