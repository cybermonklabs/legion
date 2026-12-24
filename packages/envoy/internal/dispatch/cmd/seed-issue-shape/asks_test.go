package seedissueshape

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type plannedAsk struct {
	state    string
	group    *AskGroup
	answerer json.RawMessage
}

func (s Shape) plannedAsks() []plannedAsk {
	var planned []plannedAsk
	for _, state := range []struct {
		name  string
		count int
	}{{"open", s.OpenAsks}, {"answered", s.AnsweredAsks}, {"resolved", s.ResolvedAsks}} {
		var groups []*AskGroup
		if s.Facts != nil {
			for index := range s.Facts.Asks {
				if g := &s.Facts.Asks[index]; g.State == state.name {
					for range g.N {
						groups = append(groups, g)
					}
				}
			}
		}
		for n := range state.count {
			ask := plannedAsk{state: state.name}
			if n < len(groups) {
				ask.group = groups[n]
			}
			planned = append(planned, ask)
		}
	}
	return planned
}

func replies(planned []plannedAsk) int {
	total := 0
	for _, ask := range planned {
		if ask.group != nil {
			total += ask.group.Replies
		}
	}
	return total
}

func isNull(actor json.RawMessage) bool { return bytes.Equal(bytes.TrimSpace(actor), []byte("null")) }

type askReply struct {
	id, author, body string
	turn             *string
	at               time.Time
}

func replyThread(question, n int, at time.Time, lastAuthor json.RawMessage, lastTurn *string) []askReply {
	thread := make([]askReply, n)
	for k := range thread {
		thread[k] = askReply{id: uuid.NewString(), author: shapeActor, body: fmt.Sprintf("Reply %d to question %d.", k+1, question),
			at: at.Add(time.Duration(k+1) * time.Second)}
	}
	if n > 0 {
		thread[n-1].author, thread[n-1].turn = actorJSON(lastAuthor, shapeActor), lastTurn
	}
	return thread
}

func queueReplies(b *store.WriteBatch, issueKey, artifactID *string, askID string, thread []askReply, handedBack bool) {
	if len(thread) == 0 {
		return
	}
	var ids, authors, bodies []string
	var turns []*string
	var created []time.Time
	for _, reply := range thread {
		ids, authors, bodies = append(ids, reply.id), append(authors, reply.author), append(bodies, reply.body)
		turns, created = append(turns, reply.turn), append(created, reply.at)
	}
	b.Queue("reply to ask "+askID, `
		insert into comments (id, issue_key, artifact_id, author, body, ask_id, turn, created_at)
		select r.id, $1, $2::uuid, r.author::jsonb, r.body, $3::uuid, r.turn, r.at
		from unnest($4::uuid[], $5::text[], $6::text[], $7::text[], $8::timestamptz[]) r(id, author, body, turn, at)`,
		issueKey, artifactID, askID, ids, authors, bodies, turns, created)
	if handedBack {
		b.Queue("hand ask "+askID+" back", `update asks set handed_back_reply_id = $2 where id = $1`, askID, thread[len(thread)-1].id)
	}
}

func (s *seeder) approvalOf(named []writtenArtifact, count int, moved bool) *model.AskApproval {
	documents := make([]model.AskApprovalDocument, 0, max(count, 1))
	for index := range max(count, 1) {
		document := model.AskApprovalDocument{Version: 1}
		if index < len(named) {
			document.ArtifactID, document.Name, document.Version = named[index].id, named[index].Filename, max(named[index].newest(), 1)
		} else {
			document.ArtifactID, document.Name = uuid.NewString(), fmt.Sprintf("removed-%d.md", s.placeholder("removed document"))
		}
		document.RequestedVersion = document.Version
		if index == 0 && moved {
			document.Version = max(document.Version, 2)
			document.RequestedVersion = document.Version - 1
		}
		documents = append(documents, document)
	}
	return &model.AskApproval{Documents: documents}
}

func askOptions(n int) (string, []model.AskOption, error) {
	stored := make([]map[string]string, n)
	read := make([]model.AskOption, n)
	for k := range n {
		label, description := fmt.Sprintf("Option %d", k+1), optionDescription(k+1)
		stored[k], read[k] = map[string]string{"label": label, "description": description}, model.AskOption{Label: label, Description: description}
	}
	encoded, err := json.Marshal(stored)
	return string(encoded), read, err
}

const optionDescriptionBytes = 94

func optionDescription(n int) string {
	text := fmt.Sprintf("What choosing option %d means for the work: its cost, its risk and what it leaves undone", n)
	return text + strings.Repeat(".", max(optionDescriptionBytes-len(text), 0))
}

type askRow struct {
	author, options string
	anchor          *string
	handedBack      bool
	thread          []askReply
	places          graphstore.AskPlaces
}

func (s *seeder) writeAsks(ctx context.Context, tx pgx.Tx, shape Shape, planned []plannedAsk, at time.Time,
	written []writtenArtifact, reviewAsks map[string]string) error {
	if len(planned) == 0 {
		return nil
	}
	issue := shape.Key
	var documents, unloaded, requested []writtenArtifact
	for _, a := range written {
		if a.ownerKind == ownerIssue && a.owner == issue && a.Kind == "doc" {
			documents = append(documents, a)
			if !a.TextTarget {
				unloaded = append(unloaded, a)
			}
			if a.Facts != nil && a.Facts.Approval != nil && a.Facts.Approval.Request != nil {
				requested = append(requested, a)
			}
		}
	}
	opened := make([]model.Ask, 0, len(planned))
	rows := make([]askRow, 0, len(planned))
	leads := map[string][]int{}
	var approvals []int
	blocks, otherApprovals := 0, 0
	for n := 1; n <= len(planned); n++ {
		ask := model.Ask{
			ID: uuid.NewString(), IssueKey: &issue, Author: seedActor, State: asks.StateOpen,
			Question: fmt.Sprintf("Question %d of the shaped issue?", n), CreatedAt: at.Add(time.Duration(n) * time.Second),
			Options: []model.AskOption{}, Urgency: "med", Kind: "question",
		}
		row := askRow{author: shapeActor, options: "[]"}
		g := planned[n-1].group
		if g == nil {
			opened, rows = append(opened, ask), append(rows, row)
			continue
		}
		var err error
		if row.options, ask.Options, err = askOptions(g.Options); err != nil {
			return err
		}
		row.author = actorJSON(g.Author, shapeActor)
		if author := decodedActor(row.author); author != nil {
			ask.Author = *author
		}
		ask.Kind, ask.Multiple, ask.Urgency = g.Kind, g.Multiple, cmp.Or(g.Urgency, "med")
		if g.AskedOf {
			person, by, handed := fmt.Sprintf("person-%d@example.com", s.placeholder("person")), seedActor.ID, ask.CreatedAt.Add(10*time.Second)
			ask.AskedOf, ask.AskedOfBy, ask.AskedOfAt = &person, &by, &handed
		}
		if g.Edited {
			edited := ask.CreatedAt.Add(20 * time.Second).UTC().Format(time.RFC3339Nano)
			ask.EditedAt = &edited
		}
		if g.Anchored {
			anchor := model.Anchor{ArtifactID: uuid.NewString(), MarkID: fmt.Sprintf("mark-%d", s.placeholder("mark")), Version: 1,
				Quote: "A passage the ask quotes."}
			if len(documents) > 0 {
				anchor.ArtifactID, anchor.Version = documents[0].id, max(documents[0].newest(), 1)
				row.places.Anchor = documents[0].ref
			}
			encoded, err := json.Marshal(anchor)
			if err != nil {
				return err
			}
			text := string(encoded)
			ask.Anchor, row.anchor = &anchor, &text
		}
		if holders := unloaded; g.Block && (len(holders) > 0 || g.State != asks.StateOpen) {
			if len(holders) == 0 {
				holders = documents
			}
			document := holders[blocks%len(holders)]
			blocks++
			blockID := fmt.Sprintf("b-ask-%d", s.placeholder("block ask"))
			ask.BlockID, ask.BlockArtifactID = &blockID, &document.id
			row.places.Anchor, row.places.Document = document.ref, document.ref
		}
		if g.Kind == "approval" {
			var named []writtenArtifact
			switch {
			case g.State == "open" && len(requested) > 0:
				named, requested = []writtenArtifact{requested[0]}, requested[1:]
				row.handedBack = named[0].Facts.Approval.Request.HandedBack && g.Replies > 0
			case len(documents) > 0:
				named = []writtenArtifact{documents[otherApprovals%len(documents)]}
				otherApprovals++
			}
			for _, candidate := range slices.Concat(requested, documents) {
				if len(named) >= g.ApprovalDocuments {
					break
				}
				if !slices.ContainsFunc(named, func(a writtenArtifact) bool { return a.id == candidate.id }) {
					named = append(named, candidate)
				}
			}
			ask.Approval = s.approvalOf(named, g.ApprovalDocuments, g.ApprovalMoved)
			if len(named) > 0 {
				leads[named[0].id] = append(leads[named[0].id], n-1)
			}
			approvals = append(approvals, n-1)
		}
		row.thread = replyThread(n, g.Replies, ask.CreatedAt.Add(30*time.Second), g.LastReply, g.LastTurn)
		opened, rows = append(opened, ask), append(rows, row)
	}
	if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		for index, ask := range opened {
			row := rows[index]
			nodes, facts, marked := graphstore.AskFacts(ask.ID, shape.project(), nil, seedActor, ask.CreatedAt,
				graphstore.NoEvent, row.places)
			node := graphstore.PlanUncaused(nodes, facts)
			graphstore.QueueNodes(b, node)
			nodeKind, nodeAddress := graphstore.AskRowNode(ask.ID, marked)
			var approval *string
			if ask.Approval != nil {
				encoded, err := json.Marshal(ask.Approval)
				if err != nil {
					return err
				}
				text := string(encoded)
				approval = &text
			}
			b.Queue("open ask "+ask.ID, `
				insert into asks (id, issue_key, author, question, created_at, node_kind, node_address, kind, options, multiple,
				                  urgency, anchor, approval, block_id, block_artifact_id, edited_at, asked_of, asked_of_by, asked_of_at)
				values ($1, $2, $3::jsonb, $4, $5, $6, $7, $8, $9::jsonb, $10, $11, $12::jsonb, $13::jsonb, $14, $15::uuid,
				        $16::timestamptz, $17, $18, $19)`,
				ask.ID, issue, row.author, ask.Question, ask.CreatedAt, nodeKind, nodeAddress, ask.Kind, row.options, ask.Multiple,
				ask.Urgency, row.anchor, approval, ask.BlockID, ask.BlockArtifactID, ask.EditedAt, ask.AskedOf, ask.AskedOfBy, ask.AskedOfAt)
			if err := s.broker.QueueAppend(b, model.Event{
				IssueKey: &issue, Type: "ask.opened", Actor: seedActor,
				Payload: model.NewAskEventPayload(ask, model.ReferenceChanges{}, ""),
			}, appended); err != nil {
				return err
			}
			graphstore.QueueCaused(b, node, graphstore.LatestEvent)
			queueReplies(b, &issue, nil, ask.ID, row.thread, row.handedBack)
		}
		return nil
	}); err != nil {
		return fmt.Errorf("open the issue's %d asks: %w", len(opened), err)
	}
	for _, document := range documents {
		named := leads[document.id]
		if len(named) == 0 {
			named = approvals
		}
		if len(named) == 0 {
			continue
		}
		pick := named[0]
		for _, index := range named {
			if planned[index].state == "answered" {
				pick = index
				break
			}
		}
		reviewAsks[document.id] = opened[pick].ID
	}
	type settle struct {
		settled asks.Settled
		held    *graphstore.Uncaused
		event   model.Event
	}
	var settles []settle
	for index, ask := range opened {
		state := planned[index].state
		if state == "open" {
			continue
		}
		g := planned[index].group
		decided := ask.CreatedAt.Add(time.Minute)
		who := seedActor
		if answerer := planned[index].answerer; len(answerer) > 0 {
			if actor := decodedActor(string(answerer)); actor != nil {
				who = *actor
			}
		}
		var change asks.Change
		var payload any
		eventType := "ask.answered"
		if state == "answered" {
			text := fmt.Sprintf("An answer to question %d.", len(settles)+1)
			answer := model.AskAnswer{User: who.ID, Selected: []string{}, Text: &text, At: decided}
			if g != nil {
				if !g.AnswerText {
					answer.Text = nil
				}
				if g.AnswerSelected != nil {
					for k := range *g.AnswerSelected {
						answer.Selected = append(answer.Selected, fmt.Sprintf("Option %d", k+1))
					}
				}
			}
			change = asks.Answered(answer)
			ask.State, ask.Answer = asks.StateAnswered, &answer
			payload = model.AskAnsweredEventPayload{AskEventPayload: model.NewAskEventPayload(ask, model.ReferenceChanges{}, "")}
		} else {
			resolution := model.AskResolution{Kind: "resolved", Reason: "Resolved by the seed.", Actor: seedActor, At: decided}
			change = asks.Resolved(resolution)
			ask.State, ask.Resolution = asks.StateResolved, &resolution
			eventType = "ask.resolved"
			payload = model.NewAskEventPayload(ask, model.ReferenceChanges{}, "")
		}
		held := &graphstore.Uncaused{}
		change.Who, change.At, change.Held, change.From = who, decided, held, asks.StateOpen
		settled, err := asks.PlanSettle(ctx, tx, ask.ID, change)
		if err != nil {
			return fmt.Errorf("plan the %s of ask %s: %w", eventType, ask.ID, err)
		}
		settles = append(settles, settle{settled: settled, held: held,
			event: model.Event{IssueKey: &issue, Type: eventType, Actor: who, Payload: payload}})
	}
	if len(settles) == 0 {
		return nil
	}
	if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		for _, plan := range settles {
			if err := plan.settled.Queue(b); err != nil {
				return err
			}
			if err := s.broker.QueueAppend(b, plan.event, appended); err != nil {
				return err
			}
			graphstore.QueueCaused(b, *plan.held, graphstore.LatestEvent)
		}
		return nil
	}); err != nil {
		return fmt.Errorf("answer and resolve the issue's asks: %w", err)
	}
	return nil
}

func (s *seeder) writeReviewedAsks(ctx context.Context, tx pgx.Tx, written []writtenArtifact, reviewAsks map[string]string) error {
	selected := 1
	for _, document := range written {
		if document.ownerKind != ownerIssue || document.Kind != "doc" || s.shaped[document.owner] || reviewAsks[document.id] != "" ||
			document.Facts == nil || document.Facts.Approval == nil || document.Facts.Approval.Latest == nil || !document.Facts.Approval.Latest.Ask {
			continue
		}
		group := AskGroup{N: 1, State: "answered", Kind: "approval", Options: 2, Urgency: "high", ApprovalDocuments: 1, AnswerSelected: &selected}
		planned := []plannedAsk{{state: "answered", group: &group, answerer: document.Facts.Approval.Latest.Actor}}
		if err := s.writeAsks(ctx, tx, Shape{Key: document.owner}, planned, document.createdAt, []writtenArtifact{document}, reviewAsks); err != nil {
			return fmt.Errorf("the ask the latest review of %s names: %w", document.ref, err)
		}
	}
	return nil
}

func (s *seeder) writeApprovalRequests(ctx context.Context, tx pgx.Tx, written []writtenArtifact, reviewAsks map[string]string) error {
	return store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		for _, document := range written {
			if document.ownerKind != ownerProject || document.Kind != "doc" || document.Facts == nil ||
				document.Facts.Approval == nil || document.Facts.Approval.Request == nil {
				continue
			}
			request := document.Facts.Approval.Request
			named := []writtenArtifact{document}
			for _, other := range written {
				if len(named) < request.Documents && other.id != document.id && other.Kind == "doc" &&
					other.ownerKind == document.ownerKind && other.owner == document.owner {
					named = append(named, other)
				}
			}
			author := actorJSON(request.Author, shapeActor)
			opened := document.createdAt.Add(time.Duration(document.Versions) * time.Second)
			ask := model.Ask{
				ID: uuid.NewString(), ArtifactID: &document.id, Author: seedActor, State: asks.StateOpen, Kind: "approval",
				Question: "Approve " + document.Filename + "?", CreatedAt: opened, Urgency: "high",
				Options:  []model.AskOption{{Label: "Approve"}, {Label: "Request changes"}},
				Approval: s.approvalOf(named, request.Documents, request.Moved),
			}
			if actor := decodedActor(author); actor != nil {
				ask.Author = *actor
			}
			approval, err := json.Marshal(ask.Approval)
			if err != nil {
				return err
			}
			b.Queue("open the approval request of "+document.ref, `
				insert into asks (id, artifact_id, author, question, created_at, kind, options, urgency, approval)
				values ($1, $2::uuid, $3::jsonb, $4, $5, 'approval', $6::jsonb, 'high', $7::jsonb)`,
				ask.ID, document.id, author, ask.Question, ask.CreatedAt,
				`[{"label": "Approve", "description": ""}, {"label": "Request changes", "description": ""}]`, string(approval))
			if err := s.broker.QueueAppend(b, model.Event{
				ArtifactID: &document.id, Type: "ask.opened", Actor: seedActor,
				Payload: model.NewAskEventPayload(ask, model.ReferenceChanges{}, ""),
			}, appended); err != nil {
				return err
			}
			thread := replyThread(1, request.Replies, opened.Add(30*time.Second), nil, request.LastTurn)
			queueReplies(b, nil, &document.id, ask.ID, thread, request.HandedBack)
			reviewAsks[document.id] = ask.ID
		}
		return nil
	})
}

func (s *seeder) writeReviews(ctx context.Context, tx pgx.Tx, written []writtenArtifact, reviewAsks map[string]string, afterVersions bool) error {
	var ids, states, kinds, actors []string
	var numbers []int
	var reasons, askIDs []*string
	var seqs []*int64
	var created []time.Time
	for _, document := range written {
		if document.Facts == nil || document.Facts.Approval == nil || document.Facts.Approval.Reviews == 0 {
			continue
		}
		approval := document.Facts.Approval
		latest := approval.Latest
		if (latest != nil && latest.SHA256) != afterVersions {
			continue
		}
		version := document.newest()
		if latest != nil {
			version -= latest.Behind
		}
		for j := range approval.Reviews {
			state, kind, actor := "approved", "person", shapeActor
			var reason, ask *string
			var seq *int64
			if latest != nil && latest.Seq {
				value := int64(j + 1)
				seq = &value
			}
			if j == approval.Reviews-1 && latest != nil {
				state, kind, actor = latest.State, cmp.Or(latest.Kind, "person"), actorJSON(latest.Actor, shapeActor)
				if latest.Reason {
					text := "The reason of the latest review."
					reason = &text
				}
				if id, held := reviewAsks[document.id]; held && latest.Ask {
					ask = &id
				}
			}
			ids, states, kinds, actors = append(ids, document.id), append(states, state), append(kinds, kind), append(actors, actor)
			numbers, reasons, askIDs, seqs = append(numbers, version), append(reasons, reason), append(askIDs, ask), append(seqs, seq)
			created = append(created, document.createdAt.Add(time.Duration(document.Versions)*time.Second+time.Duration(j+1)*time.Minute))
		}
	}
	if len(ids) == 0 {
		return nil
	}
	if _, err := tx.Exec(ctx, `
		insert into artifact_reviews (artifact_id, version, state, kind, actor, reason, ask_id, event_seq, created_at)
		select r.id, r.version, r.state, r.kind, r.actor::jsonb, r.reason, r.ask, r.seq, r.at
		from unnest($1::uuid[], $2::int[], $3::text[], $4::text[], $5::text[], $6::text[], $7::uuid[], $8::bigint[], $9::timestamptz[])
		     r(id, version, state, kind, actor, reason, ask, seq, at)`,
		ids, numbers, states, kinds, actors, reasons, askIDs, seqs, created); err != nil {
		return fmt.Errorf("write %d reviews: %w", len(ids), err)
	}
	return nil
}
