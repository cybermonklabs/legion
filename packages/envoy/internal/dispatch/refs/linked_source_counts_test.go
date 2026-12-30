package refs

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// linkedCountRestricted is a restricted member whose list names OPEN alone.
const linkedCountRestricted = "frank@example.com"

// linkedCountCase is a target of one kind and how many sources of each sort point at it.
type linkedCountCase struct {
	arm, targetKind, target string
	open, hidden            int
	// reserved counts the sources whose node is reserved for storedCountAuthor.
	reserved int
	// session is a target that nobody but a member of HUSH may see while HUSH is private.
	session bool
	// targetHidden is a target in HUSH, which the count itself leaves out for a reader who may not see it.
	targetHidden bool
}

func (c linkedCountCase) String() string { return c.arm + " to a " + c.targetKind }

func (c linkedCountCase) want(person string, seesHidden, everythingPublic bool) int {
	if c.session && !seesHidden && (person == linkedCountRestricted || !everythingPublic) {
		return 0
	}
	want := c.open
	if seesHidden {
		want += c.hidden
	}
	if person == storedCountAuthor {
		want += c.reserved
	}
	return want
}

// linksInOneProject are the relations, each after the kind it comes from, whose two ends always have one project, so that
// a project hides both.
var linksInOneProject = map[string]string{
	"artifact attached_to":  "a document has the project of its issue",
	"ask anchored_to":       "a question stands on a document of its own issue or project",
	"ask owned_by":          "a question stands on a document of its own project",
	"comment anchored_to":   "a comment stands on a document of its own issue or project",
	"comment owned_by":      "a comment stands on a document of its own project",
	"comment replies_to":    "a comment replies on its own issue or document",
	"comment answers":       "a comment answers one of its own issue or document",
	"block part_of":         "a block has the project of its document",
	"ask_block part_of":     "a block has the project of its question",
	"comment_block part_of": "a block has the project of its comment",
	"message_block part_of": "a block has the projects of its message",
	"component part_of":     "the two addresses are built with the project of one row",
	"component depends_on":  "the two addresses are built with the project of one row",
	"issue affects":         "the row has the project of its issue, and the component's address is built with it",
}

// linkedCountWorld holds a target for each arm of the counts that reads a table of its own.
type linkedCountWorld struct {
	storedCountWorld
	issues, events int
	cases          []linkedCountCase
}

func (w *linkedCountWorld) issue(project string, parent *string) string {
	w.issues++
	key := fmt.Sprintf("%s-%d", project, 100+w.issues)
	w.exec("create "+key, `insert into issues (key, project_key, number, title, parent_key, created_by, rank)
		values ($1, $2, $3, 'An issue', $4, '{"kind":"user","id":"carol@example.com"}', $5)`, key, project, 100+w.issues, parent, fmt.Sprintf("U%06d", w.issues))
	return key
}

func (w *linkedCountWorld) document(project string) (artifact, refKey string) {
	w.t.Helper()
	slug := "linked-" + uuid.NewString()[:8]
	if err := w.database.Pool.QueryRow(w.t.Context(), `insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
		values ($1, $2, $3, $3, 'doc', '{"kind":"user","id":"carol@example.com"}') returning id::text, ref_key`, project+"-1", project, slug).Scan(&artifact, &refKey); err != nil {
		w.t.Fatalf("create a document of %s: %v", project, err)
	}
	return artifact, refKey
}

func (w *linkedCountWorld) item(kind ItemKind, project string) string {
	w.t.Helper()
	id := uuid.NewString()
	if err := pgx.BeginFunc(w.t.Context(), w.database.Pool, func(tx pgx.Tx) error {
		insertItemWithID(w.t, tx, kind, id, project+"-1")
		return nil
	}); err != nil {
		w.t.Fatal(err)
	}
	return id
}

func (w *linkedCountWorld) targetOf(kind, project string) string {
	switch kind {
	case graphstore.KindIssue:
		return w.issue(project, nil)
	case graphstore.KindArtifact:
		_, refKey := w.document(project)
		return refKey
	}
	return w.item(ItemKind(kind), project)
}

func (w *linkedCountWorld) reference(fromKind, fromID, toKind, toID string) {
	w.t.Helper()
	w.exec("refer to "+toID, `insert into refs (from_kind, from_id, to_kind, to_id) values ($1, $2, $3, $4)`, fromKind, fromID, toKind, toID)
}

// reserve records a node that only storedCountAuthor may see. No writer reserves a comment or a block, and a count asks it
// of a source of any kind.
func (w *linkedCountWorld) reserve(kind, id string) {
	w.t.Helper()
	w.exec("reserve "+id, `insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
		values ($1, $2, $1, 'author', 'live', '{}', now(), jsonb_build_object('kind', 'user', 'id', $3::text), 0)`, kind, id, storedCountAuthor)
}

// block writes a block of the item and answers its address.
func (w *linkedCountWorld) block(kind ItemKind, id string) string {
	w.t.Helper()
	tables, _ := kind.tables()
	node := string(kind) + "/" + id + "#b1"
	columns, values, typ := "changed_revision, changed_at", "1, now()", "paragraph"
	switch kind {
	case ItemMessage:
		columns, values = "made_at, changed_at", "now(), now()"
	case ItemAsk:
		typ = "question"
	}
	w.exec("write a block of "+node, `insert into `+tables.blocks+` (`+tables.item+`, block_id, node_id, position, type, text_sha256, excerpt, `+columns+`)
		values ($1::uuid, 'b1', $2, 1, $3, 's', 'e', `+values+`)`, id, node, typ)
	return node
}

// blockLink links a block of the item to the target and answers the block's address.
func (w *linkedCountWorld) blockLink(kind ItemKind, id, toKind, toID string) string {
	w.t.Helper()
	tables, _ := kind.tables()
	node := w.block(kind, id)
	w.exec("link "+node, `insert into `+tables.refs+` (`+tables.item+`, block_id, from_node, to_kind, to_id, kind)
		values ($1::uuid, 'b1', $2, $3, $4, 'mentions')`, id, node, toKind, toID)
	return node
}

func (w *linkedCountWorld) documentBlockLink(project, toKind, toID string, named bool) {
	w.t.Helper()
	artifact, refKey := w.document(project)
	node := refKey + "#b1"
	var nodeKind, address *string
	if named {
		kind := BlockNodeKind
		nodeKind, address = &kind, &node
		w.write("", []graphstore.Node{w.node(BlockNodeKind, node, project, storedCountAuthor, "")}, []graphstore.Tuple{
			w.tuple(BlockNodeKind, node, "mentions", toKind, toID, storedCountAuthor)})
	}
	w.exec("write "+node, `insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at, node_kind, node_address)
		values ($1::uuid, 'b1', $2, 'paragraph', 's', 'e', 1, now(), $3, $4)`, artifact, node, nodeKind, address)
	w.exec("link "+node, `insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version, node_kind, node_address)
		values ($1::uuid, 'b1', $2, $3, $4, 'mentions', 1, $5, $6)`, artifact, node, toKind, toID, nodeKind, address)
}

// undeliveredMessage is the message that the system posts on an issue of OPEN once no session took one of its events for its
// role. The event tells of a child in HUSH, so the message is hidden with either project.
func (w *linkedCountWorld) undeliveredMessage() string {
	w.t.Helper()
	w.events++
	issue, child, id := storedCountOpen+"-1", storedCountHidden+"-1", uuid.NewString()
	var event int64
	if err := w.database.Pool.QueryRow(w.t.Context(), `insert into events (issue_key, seq, type, actor, payload, notify)
		values ($1, $2, 'child.status', '{"kind":"user","id":"carol@example.com"}', jsonb_build_object('child_key', $3::text, 'from', 'todo', 'to', 'done'), true)
		returning id`, issue, 9000+w.events, child).Scan(&event); err != nil {
		w.t.Fatalf("tell %s of its child %s: %v", issue, child, err)
	}
	w.exec("note the undelivered event", `insert into outbox_role_undelivered_notes (event_id, role, issue_key, event_type, keeps, reason, window_opened_at)
		values ($1, 'controller', $2, 'child.status', 1, 'copy_gone', now())`, event, issue)
	w.exec("post the undelivered message", `insert into messages (id, issue_key, author, body, undelivered_role, undelivered_event_ids)
		values ($1::uuid, $2, '{"kind":"system","id":"dispatch-outbox"}', 'Dispatch did not deliver 1 event', 'controller', array[$3::bigint])`, id, issue, event)
	return id
}

// conversationMessage is a message of a session's conversation, which belongs to the project of its writer. It answers
// the message answers, and its block where one is named, and then it takes the projects of that message too.
func (w *linkedCountWorld) conversationMessage(project string, answers, block *string) string {
	w.t.Helper()
	id := uuid.NewString()
	w.exec("write a message of a conversation", `insert into messages (id, target, author, body, in_reply_to, replies_to_block)
		values ($1::uuid, 'session:answering-session', jsonb_build_object('kind', 'user', 'id', 'carol@example.com', 'project', $2::text), 'A message', $3::uuid, $4)`,
		id, project, answers, block)
	return id
}

// newLinkWorld holds the people and the projects of the links' tests, and no link.
func newLinkWorld(t *testing.T) *linkedCountWorld {
	t.Helper()
	database := storetest.Open(t)
	w := &linkedCountWorld{storedCountWorld: storedCountWorld{
		t: t, database: database, request: storetest.Request(t, database), at: time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC),
	}}
	w.exec("create the people", `insert into people (email, member_kind) values ('carol@example.com', 'full'), ($1, 'full'), ($2, 'full'), ($3, 'restricted')`,
		storedCountAuthor, storedCountOutsider, linkedCountRestricted)
	w.exec("create the projects", `insert into projects (key, name, default_assignee, owner, visibility) values
		('`+storedCountOpen+`', 'Open', 'carol@example.com', 'carol@example.com', 'public'),
		('`+storedCountHidden+`', 'Hidden', 'carol@example.com', 'carol@example.com', 'private')`)
	w.exec("create the issues", `insert into issues (key, project_key, number, title, created_by, rank)
		select key || '-1', key, 1, 'First', '{"kind":"user","id":"carol@example.com"}', 'U' from projects`)
	w.exec("list the author on HUSH and the restricted member on OPEN", `insert into project_access (project_key, principal_kind, principal, added_by)
		values ($1, 'person', $2, '{"kind":"user","id":"carol@example.com"}'), ($3, 'person', $4, '{"kind":"user","id":"carol@example.com"}')`,
		storedCountHidden, storedCountAuthor, storedCountOpen, linkedCountRestricted)
	return w
}

func newLinkedCountWorld(t *testing.T) *linkedCountWorld {
	t.Helper()
	w := newLinkWorld(t)
	both := []string{storedCountOpen, storedCountHidden}
	type arm struct {
		name string
		link func(project, toKind, toID string)
	}
	arms := []arm{
		{"a document block's link that names no node", func(p, k, id string) { w.documentBlockLink(p, k, id, false) }},
		{"a document block's link that names its node", func(p, k, id string) { w.documentBlockLink(p, k, id, true) }},
		{"the reference of a document", func(p, k, id string) {
			artifact, _ := w.document(p)
			w.reference(graphstore.KindArtifact, artifact, k, id)
		}},
		{"the reference of a comment that has no node", func(p, k, id string) { w.reference(graphstore.KindComment, w.item(ItemComment, p), k, id) }},
	}
	for _, kind := range itemKinds {
		arms = append(arms,
			arm{"the reference of a " + string(kind), func(p, k, id string) {
				from := w.item(kind, p)
				w.write("", []graphstore.Node{w.node(string(kind), from, p, storedCountAuthor, "")}, nil)
				w.reference(string(kind), from, k, id)
			}},
			arm{"the link of a " + string(kind) + "'s block", func(p, k, id string) { w.blockLink(kind, w.item(kind, p), k, id) }})
	}
	for _, targetKind := range []string{graphstore.KindIssue, graphstore.KindArtifact, graphstore.KindAsk, graphstore.KindComment, graphstore.KindMessage} {
		for _, arm := range arms {
			target := w.targetOf(targetKind, storedCountOpen)
			for _, project := range both {
				arm.link(project, targetKind, target)
			}
			w.cases = append(w.cases, linkedCountCase{arm: arm.name, targetKind: targetKind, target: target, open: 1, hidden: 1})
		}
		hidden := w.targetOf(targetKind, storedCountHidden)
		w.reference(graphstore.KindComment, w.item(ItemComment, storedCountOpen), targetKind, hidden)

		undelivered, undeliveredBlock := w.targetOf(targetKind, storedCountOpen), w.targetOf(targetKind, storedCountOpen)
		w.reference(graphstore.KindMessage, w.undeliveredMessage(), targetKind, undelivered)
		w.blockLink(ItemMessage, w.undeliveredMessage(), targetKind, undeliveredBlock)

		reserved, comment := w.targetOf(targetKind, storedCountOpen), w.item(ItemComment, storedCountOpen)
		w.reserve(graphstore.KindComment, comment)
		w.reference(graphstore.KindComment, comment, targetKind, reserved)
		reservedBlock := w.targetOf(targetKind, storedCountOpen)
		w.reserve(ItemComment.BlockKind(), w.blockLink(ItemComment, w.item(ItemComment, storedCountOpen), targetKind, reservedBlock))

		w.cases = append(w.cases,
			linkedCountCase{arm: "a reference into HUSH", targetKind: targetKind, target: hidden, hidden: 1, targetHidden: true},
			linkedCountCase{arm: "the reference of a message on OPEN that tells of HUSH", targetKind: targetKind, target: undelivered, hidden: 1},
			linkedCountCase{arm: "the block of a message on OPEN that tells of HUSH", targetKind: targetKind, target: undeliveredBlock, hidden: 1},
			linkedCountCase{arm: "the reference of a reserved comment", targetKind: targetKind, target: reserved, reserved: 1},
			linkedCountCase{arm: "the link of a reserved block", targetKind: targetKind, target: reservedBlock, reserved: 1})
	}

	if err := storetest.UseSession(t.Context(), w.database, "answering-session", ""); err != nil {
		t.Fatalf("record a use of the conversation's session: %v", err)
	}
	parent, blocker := w.issue(storedCountOpen, nil), w.issue(storedCountOpen, nil)
	answered, blockAnswered := w.conversationMessage(storedCountOpen, nil, nil), w.conversationMessage(storedCountOpen, nil, nil)
	answeredBlock := w.block(ItemMessage, blockAnswered)
	for _, project := range both {
		w.conversationMessage(project, &answered, nil)
		w.conversationMessage(project, &blockAnswered, &answeredBlock)
		w.issue(project, &parent)
		w.exec("block on "+blocker, `insert into issue_links (issue_key, kind, target_key) values ($1, 'blocked_by', $2)`, project+"-1", blocker)
		w.exec("follow a question of "+project, `insert into ask_followers (ask_id, session_id) values ($1::uuid, 'linked-session')`, w.item(ItemAsk, project))
	}
	w.cases = append(w.cases,
		linkedCountCase{arm: "issue child_of", targetKind: graphstore.KindIssue, target: parent, open: 1, hidden: 1},
		linkedCountCase{arm: "issue blocked_by", targetKind: graphstore.KindIssue, target: blocker, open: 1, hidden: 1},
		linkedCountCase{arm: "message replies_to", targetKind: graphstore.KindMessage, target: answered, open: 1, hidden: 1},
		linkedCountCase{arm: "message replies_to", targetKind: ItemMessage.BlockKind(), target: answeredBlock, open: 1, hidden: 1},
		linkedCountCase{arm: "ask followed_by", targetKind: graphstore.KindSession, target: "linked-session", open: 1, hidden: 1, session: true})
	return w
}

func (w *linkedCountWorld) viewer(person string) (model.Actor, store.Viewer) {
	w.t.Helper()
	who := model.Actor{Kind: "user", ID: person, Credential: &model.Credential{Scopes: model.Scopes}}
	viewer, err := access.Resolve(w.t.Context(), w.database.Pool, who)
	if err != nil {
		w.t.Fatalf("resolve what %s sees: %v", person, err)
	}
	return who, store.Viewer{
		Sees: viewer.Sees, EveryProject: viewer.EveryProject, Person: viewer.Person, Session: viewer.Session, HeldTo: viewer.HeldTo, Open: viewer.Open,
	}
}

// differences are the cases that person, as viewer, counts otherwise than want says, each with its count.
func (w *linkedCountWorld) differences(ctx context.Context, who model.Actor, viewer store.Viewer, want func(linkedCountCase) int) []string {
	w.t.Helper()
	targets, counts := map[string][]string{}, map[string]map[string]int{}
	for _, c := range w.cases {
		targets[c.targetKind] = append(targets[c.targetKind], c.target)
	}
	for kind, ids := range targets {
		counted, err := countedByATest(store.WithViewer(ctx, viewer), w.request.Pool, who, kind, ids, nil)
		if err != nil {
			w.t.Fatalf("%s counts the links to %d targets of kind %s: %v", who.ID, len(ids), kind, err)
		}
		counts[kind] = counted
	}
	var different []string
	for _, c := range w.cases {
		if got, want := counts[c.targetKind][c.target], want(c); got != want {
			different = append(different, fmt.Sprintf("%s: %d, want %d", c, got, want))
		}
	}
	return different
}

func TestABacklinkCountLeavesOutEachHiddenSourceOfALink(t *testing.T) {
	t.Parallel()
	w := newLinkedCountWorld(t)
	covered := map[string]bool{}
	for _, c := range w.cases {
		covered[c.String()] = true
	}
	for target, arms := range backlinkArms {
		for _, arm := range arms {
			relation := arm.fromKind + " " + arm.kind
			if arm.from != "" && linksInOneProject[relation] == "" && !covered[linkedCountCase{arm: relation, targetKind: target}.String()] {
				t.Errorf("the count of a %s takes the %s of a %s, and no case hides one", target, arm.kind, arm.fromKind)
			}
		}
	}

	people := []string{storedCountAuthor, storedCountOutsider, linkedCountRestricted}
	require := func(when string, held map[string]store.Viewer, everythingPublic bool, seesHidden ...string) {
		t.Helper()
		for _, person := range people {
			who, viewer := w.viewer(person)
			if held != nil {
				viewer = held[person]
			}
			sees := map[string]bool{}
			for _, seer := range seesHidden {
				sees[seer] = true
			}
			if different := w.differences(t.Context(), who, viewer, func(c linkedCountCase) int {
				return c.want(person, sees[person], everythingPublic)
			}); len(different) > 0 {
				t.Errorf("%s: %s counts otherwise in %d of %d cases:\n  %s", when, person, len(different), len(w.cases), strings.Join(different, "\n  "))
			}
		}
	}

	require("while HUSH is private", nil, false, storedCountAuthor)
	w.exec("take the author off the list of HUSH", `delete from project_access where project_key = $1`, storedCountHidden)
	require("after the author left HUSH", nil, false)
	w.exec("make HUSH public", `update projects set visibility = 'public' where key = $1`, storedCountHidden)
	require("while every project is public", nil, true, storedCountAuthor, storedCountOutsider)

	held := map[string]store.Viewer{}
	for _, person := range people {
		_, held[person] = w.viewer(person)
	}
	w.exec("make HUSH private again", `update projects set visibility = 'private' where key = $1`, storedCountHidden)
	require("while HUSH is private again", nil, false)
	// A request answers for the state in which it read its viewer.
	require("for a viewer read before HUSH turned private", held, false, storedCountAuthor, storedCountOutsider)

	who, viewer := w.viewer(storedCountOutsider)
	for _, table := range []string{
		"refs", "block_refs", "comment_block_refs", "message_block_refs", "ask_block_refs", "issues", "issue_links", "ask_followers", "graph_tuples",
		"graph_nodes", "comment_blocks", "message_blocks", "ask_blocks", "asks", "comments", "messages", "artifacts",
	} {
		w.exec("take the policies off "+table, `alter table `+table+` disable row level security`)
	}
	control := func(taken string, ctx context.Context, counted func(linkedCountCase) bool) {
		t.Helper()
		if different := w.differences(ctx, who, viewer, func(c linkedCountCase) int {
			return c.want(storedCountOutsider, counted(c), false)
		}); len(different) > 0 {
			t.Errorf("control, without %s: an outsider counts otherwise in %d of %d cases:\n  %s",
				taken, len(different), len(w.cases), strings.Join(different, "\n  "))
		}
	}
	control("the policies", t.Context(), func(c linkedCountCase) bool { return !c.session && !c.targetHidden })
	unasked := WithCountStatement(t.Context(), func(statement, toKind string, _ []string, _ bool) string {
		asked := ` having ` + nothingLimited + ` or ` + VisibleKind(toKind, "edge.to_id", backlinkSeen)
		if strings.Count(statement, asked) != 1 {
			t.Fatalf("the count of a %s does not ask once whether the reader may see its target", toKind)
		}
		return strings.Replace(statement, asked, "", 1)
	})
	control("the policies and the question about the target", unasked, func(linkedCountCase) bool { return true })
}
