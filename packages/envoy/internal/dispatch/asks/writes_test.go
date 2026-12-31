package asks

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type write = func(ctx context.Context, u *Unsent, lock store.OwnerLock, id string) (Ask, *Event, error)

func rewordTo(words string) write {
	return func(ctx context.Context, u *Unsent, lock store.OwnerLock, id string) (Ask, *Event, error) {
		return Reword(ctx, u, lock, id, Wording{Question: words, Options: []model.AskOption{{Label: "Yes"}}, Urgency: "high"}, worker)
	}
}

func settleTo(ending Ending) write {
	return func(ctx context.Context, u *Unsent, lock store.OwnerLock, id string) (Ask, *Event, error) {
		return Settle(ctx, u, lock, id, ending)
	}
}

func renewTo(documents ...model.AskApprovalDocument) write {
	return func(ctx context.Context, u *Unsent, lock store.OwnerLock, id string) (Ask, *Event, error) {
		return RenewApproval(ctx, u, lock, id, Renewal{Documents: documents}, worker)
	}
}

func handBack(ctx context.Context, u *Unsent, lock store.OwnerLock, id string) (Ask, *Event, error) {
	return HandBack(ctx, u, lock, id, worker)
}

func handTo(login string) write {
	return func(ctx context.Context, u *Unsent, lock store.OwnerLock, id string) (Ask, *Event, error) {
		return HandTo(ctx, u, lock, id, login, alice)
	}
}

func answered(words string) Ending {
	return NowAnswered(model.AskAnswer{User: alice.ID, Selected: []string{}, Text: &words, At: followLockAt}, alice, nil)
}

func withdrawn() Ending {
	return NowWithdrawn(Resolution(model.AskResolutionWithdrawn, "The issue closed.", alice, followLockAt))
}

func removed() Ending {
	return NowRemoved(Resolution("retracted", "The block left.", alice, followLockAt))
}

func TestASecondWriteOfATransactionStartsFromTheFirst(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	seedIssues(t, database)
	document, second := seedDocument(t, database, "spec"), seedDocument(t, database, "verification")
	at := func(id, name string, version, requested int) model.AskApprovalDocument {
		return model.AskApprovalDocument{ArtifactID: id, Name: name, Version: version, RequestedVersion: requested}
	}
	for _, pair := range []struct {
		name          string
		ask           New
		before        []Ending
		first, second write
		want          func(Ask) bool
	}{
		{
			name: "a rewording and an answer", ask: question("Who follows?"),
			first: rewordTo("Who follows the crew?"), second: settleTo(answered("The crew.")),
			want: func(ask Ask) bool {
				return ask.State == StateAnswered && ask.Question == "Who follows the crew?" && ask.Urgency == "high" && *ask.Answer.Text == "The crew."
			},
		},
		{
			name: "a renewal with one document more and its hand-back", ask: request(at(document, "spec", 1, 1)),
			first: renewTo(at(document, "spec", 2, 1), at(second, "verification", 2, 1)), second: handBack,
			want: func(ask Ask) bool {
				return ask.State == StateOpen && slices.Equal(ask.Approval.Documents, []model.AskApprovalDocument{
					at(document, "spec", 2, 2), at(second, "verification", 2, 2),
				})
			},
		},
		{
			name: "the return of a removed block and its new words", ask: blockQuestion(document), before: []Ending{removed()},
			first: settleTo(NowRestored(alice, followLockAt)), second: rewordTo("Who follows the crew?"),
			want: func(ask Ask) bool {
				return ask.State == StateOpen && ask.Resolution == nil && ask.Question == "Who follows the crew?"
			},
		},
		{
			name: "a reopening and a renewal", ask: request(at(document, "spec", 1, 1)), before: []Ending{withdrawn()},
			first: settleTo(NowReopened(alice, followLockAt)), second: renewTo(at(document, "spec", 3, 1)),
			want: func(ask Ask) bool {
				return ask.State == StateOpen && ask.Resolution == nil && ask.Approval.Documents[0].Version == 3
			},
		},
	} {
		t.Run(pair.name, func(t *testing.T) {
			id := seedAsk(t, database, pair.ask)
			for _, ending := range pair.before {
				settleAsk(t, database, id, ending)
			}
			x := begin(t, database)
			x.wrote(pair.first(ctx, x.unsent, x.lock, id))
			left := x.wrote(pair.second(ctx, x.unsent, x.lock, id))
			x.commit()
			if !pair.want(left) {
				t.Errorf("the second write left %+v (approval %+v)", left, left.Approval)
			}
			requireStored(t, database, left)
		})
	}
}

func TestASecondWriteTakesBackTheLinksAndPartsOfTheFirst(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	seedIssues(t, database)
	id := seedAsk(t, database, question("Who follows?"))
	words := func(question string, options ...string) write {
		wording := Wording{Question: question, Urgency: "high"}
		for _, label := range options {
			wording.Options = append(wording.Options, model.AskOption{Label: label})
		}
		return func(ctx context.Context, u *Unsent, lock store.OwnerLock, id string) (Ask, *Event, error) {
			return Reword(ctx, u, lock, id, wording, worker)
		}
	}
	for _, pair := range []struct {
		name          string
		first, second write
		links         []string
		parts         int
		named         [2]string
	}{
		{
			name:  "a wording without the link",
			first: words("Does dispatch://FLOCK-2 follow?", "Yes", "No", "Later"), second: words("Does the crew follow?", "Yes"),
			parts: 2, named: [2]string{"FLOCK-2", "FLOCK-2"},
		},
		{
			name:  "an answer that keeps the link",
			first: words("Does dispatch://FLOCK-2 follow?", "Yes"), second: settleTo(answered("It does.")),
			links: []string{"FLOCK-2"}, parts: 3, named: [2]string{"FLOCK-2", ""},
		},
	} {
		t.Run(pair.name, func(t *testing.T) {
			x := begin(t, database)
			x.wrote(pair.first(ctx, x.unsent, x.lock, id))
			x.wrote(pair.second(ctx, x.unsent, x.lock, id))
			x.commit()
			held, err := refs.HeldTargets(ctx, database.Pool, "ask", id)
			if err != nil {
				t.Fatal(err)
			}
			var links []string
			for _, target := range held {
				links = append(links, target.ID)
			}
			if !slices.Equal(links, pair.links) {
				t.Errorf("the ask holds the links %q, want %q", links, pair.links)
			}
			var parts int
			if err := database.Pool.QueryRow(ctx, `select count(*) from ask_blocks where ask_id = $1 and removed_at is null`, id).Scan(&parts); err != nil {
				t.Fatalf("count the ask's parts: %v", err)
			}
			if parts != pair.parts {
				t.Errorf("the ask holds %d parts, want %d", parts, pair.parts)
			}
			var named [2]string
			if err := database.Pool.QueryRow(ctx, `
				select coalesce(e.names[2], ''), coalesce(e.names[1], '') from (
					select array_agg(coalesce(payload->'references_changed'->0->>'id', '') order by id desc) as names
					from events where payload->>'id' = $1) e
			`, id).Scan(&named[0], &named[1]); err != nil {
				t.Fatalf("read what the events name: %v", err)
			}
			if named != pair.named {
				t.Errorf("the two events name %q as changed, want %q", named, pair.named)
			}
		})
	}
}

func TestAQueuedAskCanBeResolvedBeforeItsInsertRuns(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	seedIssues(t, database)
	document := seedDocument(t, database, "spec")
	stored, closed := seedAsk(t, database, question("Who follows?")), seedAsk(t, database, question("Who leads?"))

	x := begin(t, database)
	x.wrote(Settle(ctx, x.unsent, x.lock, closed, answered("The crew.")))
	queued := x.wrote(Open(ctx, x.unsent, x.lock, blockQuestion(document))).ID
	open, err := OpenOfIssue(ctx, x.unsent, x.lock, "FLOCK-1")
	if err != nil {
		t.Fatalf("read the issue's open asks: %v", err)
	}
	var found []string
	for _, ask := range open {
		found = append(found, ask.Ask.ID)
	}
	if want := slices.Sorted(slices.Values([]string{stored, queued})); !slices.Equal(found, want) {
		t.Fatalf("the open asks of the issue are %v, want %v: the stored one and the queued one, and not %s, which the transaction answered", found, want, closed)
	}
	if last := open[slices.Index(found, queued)]; last.Scope != document || last.Ask.OpenedEventID != nil {
		t.Errorf("the queued ask reads %+v, want document %s as its scope and no opening event yet", last, document)
	}
	var published model.Event
	withdrawals := make(map[string]Ask, len(found))
	for _, id := range found {
		ask, event, err := Settle(ctx, x.unsent, x.lock, id, withdrawn())
		if err != nil {
			t.Fatalf("withdraw ask %s: %v", id, err)
		}
		withdrawals[id] = ask
		if err := x.writes.Queue(func(b *store.WriteBatch) error {
			return event.Append(b, events.NewBroker(), func(written model.Event) {
				if id == queued {
					published = written
				}
			})
		}); err != nil {
			t.Fatalf("queue the withdrawal of ask %s: %v", id, err)
		}
	}
	x.commit()

	for _, id := range found {
		requireStored(t, database, withdrawals[id])
		if types := eventTypes(t, database, id); !slices.Equal(types, []string{"ask.opened", "ask.resolved"}) {
			t.Fatalf("ask %s has the events %v, want its opening before its withdrawal", id, types)
		}
		var opening, named int64
		if err := database.Pool.QueryRow(ctx, `
			select o.id, coalesce((r.payload->>'opened_event_id')::bigint, 0) from events o
			join events r on r.payload->>'id' = o.payload->>'id' and r.type = 'ask.resolved'
			where o.type = 'ask.opened' and o.payload->>'id' = $1
		`, id).Scan(&opening, &named); err != nil {
			t.Fatalf("read the events of ask %s: %v", id, err)
		}
		if named != opening {
			t.Errorf("the withdrawal of ask %s names the opening event %d, want %d", id, named, opening)
		}
		if id == queued {
			payload, ok := published.Payload.(model.AskEventPayload)
			if !ok || payload.OpenedEventID == nil || *payload.OpenedEventID != opening || published.ID == 0 {
				t.Errorf("the published withdrawal is %+v, want the stored event with the opening event %d", published, opening)
			}
			if !withdrawals[id].Author.SameAs(worker) {
				t.Errorf("the queued ask's author is %+v, want %+v", withdrawals[id].Author, worker)
			}
		}
		var causes []string
		if err := database.Pool.QueryRow(ctx, `
			select array_agg(distinct e.type order by e.type) from graph_tuples t join events e on e.id = t.source_event
			where t.from_kind = 'ask' and t.from_id = $1
		`, id).Scan(&causes); err != nil {
			t.Fatalf("read the causes of the facts of ask %s: %v", id, err)
		}
		if !slices.Equal(causes, []string{"ask.opened", "ask.resolved"}) {
			t.Errorf("the facts of ask %s name the causes %v, want its opening and its withdrawal", id, causes)
		}
	}
}

func TestAnAskThatOpensAndEndsInOneTransactionNamesItsLastAnchorInBothEvents(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	seedIssues(t, database)
	document := seedDocument(t, database, "spec")
	quoting := question("Who follows the crew?")
	quoting.Anchor = &model.Anchor{ArtifactID: document, Quote: "the crew", BlockID: new("before")}

	x := begin(t, database)
	ask, opened, err := Open(ctx, x.unsent, x.lock, quoting)
	if err != nil {
		t.Fatalf("open the ask: %v", err)
	}
	ended, resolved, err := Settle(ctx, x.unsent, x.lock, ask.ID, withdrawn())
	if err != nil {
		t.Fatalf("withdraw the ask: %v", err)
	}
	if _, err := RefreshAnchors(ctx, x.unsent, x.lock, []RefreshedAnchor{{ID: ask.ID, Quote: "a crew", BlockID: new("after")}}, alice); err != nil {
		t.Fatalf("move the ask's quote: %v", err)
	}
	x.wrote(ask, opened, nil)
	x.wrote(ended, resolved, nil)
	x.commit()

	rows, err := database.Pool.Query(ctx, `
		select format('%s: %s in %s', type, payload->'anchor'->>'quote', payload->'anchor'->>'block_id')
		from events where payload->>'id' = $1 order by id
	`, ask.ID)
	if err != nil {
		t.Fatalf("read the ask's events: %v", err)
	}
	events, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the ask's events: %v", err)
	}
	if want := []string{"ask.opened: a crew in after", "ask.resolved: a crew in after"}; !slices.Equal(events, want) {
		t.Errorf("the ask's events read %q, want %q: each names the anchor that the transaction leaves", events, want)
	}
}

func TestAnEventThatNobodyQueuedFailsTheCommit(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	seedIssues(t, database)
	id := seedAsk(t, database, question("Who follows?"))
	before := written(t, database)
	x := begin(t, database)
	x.wrote(rewordTo("Who follows the crew?")(ctx, x.unsent, x.lock, id))
	if _, _, err := settleTo(answered("The crew."))(ctx, x.unsent, x.lock, id); err != nil {
		t.Fatal(err)
	}
	if err := x.writes.Commit(ctx); !errors.Is(err, errEventNotAppended) {
		t.Fatalf("commit: %v, want errEventNotAppended", err)
	}
	if after := written(t, database); after != before {
		t.Errorf("the refused commit left\n%s\nwant\n%s", after, before)
	}
}

func TestAnEventQueuedTwiceFailsTheCommit(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	seedIssues(t, database)
	id := seedAsk(t, database, question("Who follows?"))
	before := written(t, database)
	x := begin(t, database)
	left, event, err := rewordTo("Who follows the crew?")(ctx, x.unsent, x.lock, id)
	x.wrote(left, event, err)
	x.wrote(left, event, nil)
	if err := x.writes.Commit(ctx); !errors.Is(err, errEventAppendedTwice) {
		t.Fatalf("commit: %v, want errEventAppendedTwice", err)
	}
	if after := written(t, database); after != before {
		t.Errorf("the refused commit left\n%s\nwant\n%s", after, before)
	}
}

func TestEachEndingComesFromItsStateAloneAndMarksTheLinksItWrites(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	seedIssues(t, database)
	document := seedDocument(t, database, "spec")
	named := model.AskApprovalDocument{ArtifactID: document, Name: "spec", Version: 1, RequestedVersion: 1}
	replacement := model.AskAnswer{User: alice.ID, Selected: []string{}, Text: new("Nobody."), At: followLockAt.Add(time.Hour)}
	resolution := func(kind string) model.AskResolution { return Resolution(kind, "Because.", alice, followLockAt) }
	removedAnswered := removed()
	removedAnswered.from, removedAnswered.change.KeepAnswer = StateAnswered, false
	open := func() New { return question("Who follows FLOCK-2?") }
	approval := request(named)
	approval.Question = ApprovalQuestion([]model.AskApprovalDocument{named}, "FLOCK-2 is ready.")
	for _, row := range []struct {
		name   string
		ask    New
		before []Ending
		ending Ending
		state  string
		event  string
		marks  bool
		beside []string
	}{
		{"answered", open(), nil, answered("The crew."), StateAnswered, "ask.answered", true, nil},
		{"answered, naming a role", open(), nil, NowAnswered(replacement, alice, []string{"role:crew"}), StateAnswered, "ask.answered", true, []string{"named_targets"}},
		{"answered again", open(), []Ending{answered("The crew.")}, NowReanswered(replacement, alice, nil, Given{User: "Alice", At: followLockAt}), StateAnswered, "ask.answered", true, []string{"previous_answer"}},
		{"approved by a carry", approval, nil, NowCarried(model.AskAnswer{User: alice.ID, Selected: []string{"Approve"}, At: followLockAt}, alice), StateAnswered, "ask.answered", true, nil},
		{"resolved", open(), nil, NowResolved(resolution("resolved")), StateResolved, "ask.resolved", true, nil},
		{"withdrawn", open(), nil, withdrawn(), StateResolved, "ask.resolved", false, nil},
		{"removed", approval, nil, removed(), StateResolved, "ask.resolved", false, nil},
		{"left resolved", approval, []Ending{withdrawn()}, NowLeftResolved(resolution(model.AskResolutionWithdrawn)), StateResolved, "ask.resolved", false, nil},
		{"reopened", open(), []Ending{withdrawn()}, NowReopened(alice, followLockAt), StateOpen, "ask.opened", true, nil},
		{"restored open", blockQuestion(document), []Ending{removed()}, NowRestored(alice, followLockAt), StateOpen, "ask.opened", true, []string{"restored"}},
		{"restored answered", blockQuestion(seedDocument(t, database, "plan")), []Ending{answered("FLOCK-2 does."), removedAnswered}, NowRestored(alice, followLockAt), StateAnswered, "ask.answered", false, []string{"restored"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			id := seedAsk(t, database, row.ask)
			for _, ending := range row.before {
				settleAsk(t, database, id, ending)
			}
			var links int
			if err := database.Pool.QueryRow(ctx, `
				with own as (update refs set source_seq = null where from_kind = 'ask' and from_id = $1::text returning 1),
				     parts as (update ask_block_refs set source_seq = null where ask_id = $1::text::uuid returning 1)
				select (select count(*) from own) + (select count(*) from parts)`, id).Scan(&links); err != nil {
				t.Fatalf("take the marks off the ask's links: %v", err)
			}
			x := begin(t, database)
			left := x.wrote(Settle(ctx, x.unsent, x.lock, id, row.ending))
			x.commit()
			if unmarked, err := refs.Unstamped(ctx, database.Pool, "ask", id); err != nil || unmarked != (links > 0 && !row.marks) {
				t.Errorf("the ending leaves the ask's %d links unmarked: %t, %v, want marked: %t", links, unmarked, err, row.marks)
			}
			if types := eventTypes(t, database, id); left.State != row.state || types[len(types)-1] != row.event {
				t.Errorf("the ending left the ask %s with the events %v, want it %s with %s last", left.State, types, row.state, row.event)
			}
			requireLastPayload(t, database, left, row.beside)
			requireStored(t, database, left)

			wrong := NowReopened(alice, followLockAt)
			switch {
			case left.State == StateResolved:
				wrong = answered("Too late.")
			case left.State == StateAnswered:
				wrong = NowReanswered(replacement, alice, nil, Given{User: "bob", At: left.Answer.At})
			}
			x = begin(t, database)
			if _, _, err := Settle(ctx, x.unsent, x.lock, id, wrong); !errors.Is(err, errStateMoved) {
				t.Errorf("an ending that comes from another state or answer: %v, want errStateMoved", err)
			}
		})
	}
}

func TestAWriteOfAnOpenAskFailsOnceItClosed(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	seedIssues(t, database)
	named := model.AskApprovalDocument{ArtifactID: seedDocument(t, database, "spec"), Name: "spec", Version: 1, RequestedVersion: 1}
	id := seedAsk(t, database, request(named))
	settleAsk(t, database, id, withdrawn())
	before := written(t, database)
	for name, write := range map[string]write{
		"Reword": rewordTo("Who follows the crew?"), "RenewApproval": renewTo(named), "HandBack": handBack, "HandTo": handTo("bob"),
	} {
		x := begin(t, database)
		x.wrote(write(ctx, x.unsent, x.lock, id))
		if err := x.writes.Commit(ctx); !errors.Is(err, errStateMoved) {
			t.Errorf("%s of a closed ask: %v, want errStateMoved", name, err)
		}
		if after := written(t, database); after != before {
			t.Errorf("%s of a closed ask left\n%s\nwant\n%s", name, after, before)
		}
	}
}

func TestAnEndingFailsWhereTheRowLeftItsState(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	seedIssues(t, database)
	id := seedAsk(t, database, question("Who follows?"))
	x := begin(t, database)
	x.wrote(settleTo(answered("The crew."))(ctx, x.unsent, x.lock, id))
	if _, err := x.tx.Exec(ctx, `
		update asks set state = 'resolved', resolution = '{"kind":"resolved","reason":"Settled.","actor":{"kind":"user","id":"alice"},"at":"2026-01-01T00:00:00Z"}'
		where id = $1`, id); err != nil {
		t.Fatalf("resolve the ask past its writer: %v", err)
	}
	if err := x.writes.Commit(ctx); !errors.Is(err, errStateMoved) {
		t.Fatalf("commit: %v, want errStateMoved", err)
	}
}

func TestAnAnswerIsReplacedOnlyWhereItIsTheOneNamed(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	seedIssues(t, database)
	id := seedAsk(t, database, question("Who follows?"))
	settleAsk(t, database, id, answered("The crew."))
	before := storedAsk(t, database, id)
	for name, replaced := range map[string]Given{
		"an earlier answer of the same person": {User: "alice", At: followLockAt.Add(-time.Minute)},
		"an answer of another person":          {User: "bob", At: followLockAt},
	} {
		x := begin(t, database)
		answer := model.AskAnswer{User: replaced.User, At: followLockAt.Add(time.Minute)}
		if _, _, err := Settle(ctx, x.unsent, x.lock, id, NowReanswered(answer, alice, nil, replaced)); !errors.Is(err, errStateMoved) {
			t.Errorf("replace %s: %v, want errStateMoved", name, err)
		}
		if err := x.tx.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
	}
	requireStored(t, database, before)
}

func TestASnoozeNeedsTheLockOfItsAsksProject(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	seedIssues(t, database)
	id := seedAsk(t, database, question("Who follows?"))
	snooze := func(tx pgx.Tx, lock store.OwnerLock) error {
		_, _, err := Snooze(ctx, tx, lock, "FLOCK", "alice", id, followLockAt)
		return err
	}
	unsnooze := func(tx pgx.Tx, lock store.OwnerLock) error {
		_, err := Unsnooze(ctx, tx, lock, "FLOCK", "alice", id)
		return err
	}
	for name, write := range map[string]func(pgx.Tx, store.OwnerLock) error{"Snooze": snooze, "Unsnooze": unsnooze} {
		tx := beginLocked(t, database)
		ofIssue := holdOwner(t, tx, store.IssueOwner("FLOCK-1"))
		for held, lock := range map[string]store.OwnerLock{"no lock": {}, "the lock of the ask's issue": ofIssue} {
			if err := write(tx, lock); !errors.Is(err, store.ErrOwnerNotLocked) {
				t.Errorf("%s with %s: %v, want ErrOwnerNotLocked", name, held, err)
			}
		}
		if err := write(tx, holdOwner(t, tx, store.ProjectOwner("FLOCK"))); err != nil {
			t.Errorf("%s with the lock of the ask's project: %v", name, err)
		}
		if err := tx.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
	}
}

func TestAWriteNeedsTheLockOfItsAsksOwner(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	seedIssues(t, database)
	named := model.AskApprovalDocument{ArtifactID: seedDocument(t, database, "spec"), Name: "spec", Version: 1, RequestedVersion: 1}
	id := seedAsk(t, database, request(named))
	owner := store.IssueOwner("FLOCK-1")
	locks := []struct {
		name string
		lock func(*testing.T, pgx.Tx) store.OwnerLock
	}{
		{"an empty value", func(*testing.T, pgx.Tx) store.OwnerLock { return store.OwnerLock{} }},
		{"the lock of another transaction", func(t *testing.T, _ pgx.Tx) store.OwnerLock {
			return holdOwner(t, beginLocked(t, database), owner)
		}},
		{"the lock of a transaction that ended", func(t *testing.T, _ pgx.Tx) store.OwnerLock {
			ended := beginLocked(t, database)
			lock := holdOwner(t, ended, owner)
			if err := ended.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			return lock
		}},
		{"a lock taken after a savepoint that was rolled back", func(t *testing.T, tx pgx.Tx) store.OwnerLock {
			savepoint, err := tx.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			lock := holdOwner(t, savepoint, owner)
			if err := savepoint.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			return lock
		}},
		{"the lock of another owner", func(t *testing.T, tx pgx.Tx) store.OwnerLock {
			return holdOwner(t, tx, store.IssueOwner("FLOCK-2"))
		}},
	}
	eventOf := func(following Following, err error) (Ask, *Event, error) {
		if err != nil {
			return Ask{}, nil, err
		}
		return Ask{}, following.Event(), nil
	}
	for name, write := range map[string]write{
		"Open": func(ctx context.Context, u *Unsent, lock store.OwnerLock, _ string) (Ask, *Event, error) {
			return Open(ctx, u, lock, question("Who else?"))
		},
		"Reword": rewordTo("Who follows the crew?"), "Settle": settleTo(answered("The crew.")),
		"RenewApproval": renewTo(named), "HandBack": handBack, "HandTo": handTo("bob"),
		"RefreshAnchors": func(ctx context.Context, u *Unsent, lock store.OwnerLock, id string) (Ask, *Event, error) {
			_, err := RefreshAnchors(ctx, u, lock, []RefreshedAnchor{{ID: id, Quote: "the crew"}}, alice)
			return Ask{}, nil, err
		},
		"RespellAnchor": func(ctx context.Context, u *Unsent, lock store.OwnerLock, id string) (Ask, *Event, error) {
			_, err := RespellAnchor(ctx, u.writes.Tx(), lock, id)
			return Ask{}, nil, err
		},
		"Follow": func(ctx context.Context, u *Unsent, lock store.OwnerLock, id string) (Ask, *Event, error) {
			return eventOf(Follow(ctx, u, lock, id, "reader", alice, followLockAt))
		},
		"FollowAuthor": func(ctx context.Context, u *Unsent, lock store.OwnerLock, id string) (Ask, *Event, error) {
			return eventOf(FollowAuthor(ctx, u, lock, id, model.Actor{Kind: "session", ID: "reader"}, followLockAt))
		},
		"Unfollow": func(ctx context.Context, u *Unsent, lock store.OwnerLock, id string) (Ask, *Event, error) {
			return eventOf(Unfollow(ctx, u, lock, id, worker.ID, alice, followLockAt))
		},
		"Read": func(ctx context.Context, u *Unsent, lock store.OwnerLock, id string) (Ask, *Event, error) {
			_, err := Locked(ctx, u, lock, id)
			return Ask{}, nil, err
		},
	} {
		t.Run(name, func(t *testing.T) {
			before := written(t, database)
			t.Run("no lock for an ask that was read under one", func(t *testing.T) {
				x := begin(t, database)
				defer x.tx.Rollback(ctx)
				if _, err := Locked(ctx, x.unsent, x.lock, id); err != nil {
					t.Fatal(err)
				}
				if _, _, err := write(ctx, x.unsent, store.OwnerLock{}, id); !errors.Is(err, store.ErrOwnerNotLocked) {
					t.Errorf("%s: %v, want ErrOwnerNotLocked", name, err)
				}
			})
			for _, wrong := range locks {
				t.Run(wrong.name, func(t *testing.T) {
					x := beginWithoutLock(t, database)
					if _, _, err := write(ctx, x.unsent, wrong.lock(t, x.tx), id); !errors.Is(err, store.ErrOwnerNotLocked) {
						t.Fatalf("%s with %s: %v, want ErrOwnerNotLocked", name, wrong.name, err)
					}
					x.commit()
					if after := written(t, database); after != before {
						t.Errorf("%s with %s left\n%s\nwant\n%s", name, wrong.name, after, before)
					}
				})
			}
		})
	}
}

func TestAWriteAfterARefusedReadReadsTheAskAgain(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	seedIssues(t, database)
	id := seedAsk(t, database, question("Who follows?"))
	x := beginWithoutLock(t, database)
	if _, err := Locked(ctx, x.unsent, holdOwner(t, x.tx, store.IssueOwner("FLOCK-2")), id); !errors.Is(err, store.ErrOwnerNotLocked) {
		t.Fatalf("a read under the lock of another owner: %v, want ErrOwnerNotLocked", err)
	}
	settleAsk(t, database, id, withdrawn())

	x.lock = holdOwner(t, x.tx, store.IssueOwner("FLOCK-1"))
	x.wrote(Settle(ctx, x.unsent, x.lock, id, NowReopened(alice, followLockAt)))
	x.commit()
	if stated, want := statedAnswer(t, database, id), []string{graphstore.TupleAnswerState + "=" + StateOpen}; !slices.Equal(stated, want) {
		t.Errorf("the reopened ask's node states %q, want %q: the withdrawal that came after the refused read is taken back", stated, want)
	}
}

func TestTwoWritesOfOneAskRunOneAfterTheOther(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	seedIssues(t, database)
	id := seedAsk(t, database, question("Who follows?"))

	first, second := begin(t, database), beginWithoutLock(t, database)
	first.wrote(rewordTo("Who follows the crew?")(ctx, first.unsent, first.lock, id))
	pid := second.tx.Conn().PgConn().PID()
	type outcome struct {
		left Ask
		err  error
	}
	done := make(chan outcome, 1)
	go func() {
		left, err := func() (Ask, error) {
			lock, err := store.HoldOwner(ctx, second.tx, store.IssueOwner("FLOCK-1"))
			if err != nil {
				return Ask{}, err
			}
			left, event, err := Settle(ctx, second.unsent, lock, id, answered("The crew."))
			if err != nil {
				return Ask{}, err
			}
			if err := second.writes.Queue(func(b *store.WriteBatch) error {
				return event.Append(b, events.NewBroker(), func(model.Event) {})
			}); err != nil {
				return Ask{}, err
			}
			return left, second.writes.Commit(ctx)
		}()
		done <- outcome{left, err}
	}()
	testwait.Eventually(t, "the second write to wait for the first", func() bool {
		queued, err := storetest.QueuedBehind(ctx, first.tx, pid)
		if err != nil {
			t.Fatalf("read what the second write waits on: %v", err)
		}
		return queued
	})
	first.commit()
	answer := <-done
	if answer.err != nil {
		t.Fatalf("the second write: %v", answer.err)
	}
	if answer.left.Question != "Who follows the crew?" || answer.left.State != StateAnswered {
		t.Errorf("the second write left the ask %s with the question %q, want it answered with the words of the first", answer.left.State, answer.left.Question)
	}
	requireStored(t, database, answer.left)
}
