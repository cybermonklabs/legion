package docs

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// One renderer answers every read of a document's version. A version the writer rendered from the
// tree holds a version_renders row, written in the transaction that writes the version's tree
// (QueueVersionRender), and renders again from the tree's tuples as of the row's time; every other
// version - each one written before the tree was rendered from at all among them - answers the
// markdown it stores, byte for byte, and says so. A version whose markdown is null holds no bytes,
// and says that rather than answering an empty document. The boundary is the row and not a clock:
// no tuple, whatever it is dated, moves a version that holds no row off its stored bytes. A read at
// a cut takes no fact off a tuple (the graph_tuples shadow holds no row, asof), so there every
// version answers the markdown it stores: a version that renders from the tree stores that render,
// byte for byte, or its row holds no time (tree_mismatch).

// RenderSource is what a Rendering's bytes are, as the version routes name it in their
// Dispatch-Render-Source header.
type RenderSource string

const (
	// RenderedFromTree is a render of the tree's tuples as of a time.
	RenderedFromTree RenderSource = "tree"
	// StoredBytes is a version's stored markdown, byte for byte.
	StoredBytes RenderSource = "stored"
	// NoBytes is a version that stores no markdown: its Markdown is empty and is no document.
	NoBytes RenderSource = "none"
)

// Rendering is a document's markdown as one read answers it, and what those bytes are.
type Rendering struct {
	Markdown string
	Source   RenderSource
}

// RenderAt renders the document artifactID from the tree's tuples as of at, in the text order its
// author wrote: the head where at is now, and a version as of the time
// its version_renders row records (RenderVersion). It reads the document's members, each block
// whose newest in_document dated at or before at names the document (refs.TreeMembers), and of
// each its newest text value, state, text_parent and text_rank dated at or before at, with every
// retraction dated before it applied (refs.TreeFactsOf at a render's cut, refs.TreeCut's Dated). It
// leaves out a member whose state then is gone, and one that holds no text value, no text_parent or
// no text_rank then. It prints the document's text children, the members whose text_parent names
// the document's node, in increasing text_rank, compared byte for byte (a tie, which no pass
// writes, by the lower address), each by its text value: its whole slice of the markdown the
// version was written from, the bytes of its own text children included, so every member prints
// once, and two members of one text each print at their own place. It reads no part_of tuple and
// no rank value, so a node's parent and its place among its siblings change no byte of it. The
// text children's renderings are joined by one blank line and the last line ends; a document that
// holds no text child renders as no bytes at all.
//
// The decisions query node holds no member: the one renderer branches on its node's query and
// renders it by the query's answer as of at (renderDecisions), the function its version write
// stores the bytes of (R15).
//
// who is the reader the render answers, and the render is as if each node who may not see did not
// exist (a node reserved for its author: refs.VisibleNode): a hidden member prints
// nowhere, neither as a top-level text child nor inside the text of the member that holds it,
// whose text loses the hidden member's bytes at the member's own offsets in the rendering
// (memberTree.leaveOut); and the decisions query's answer leaves out the entry of a node who may
// not see, and cuts a hidden block out of the entry that holds it the same way. A render that
// cannot place a hidden member's bytes is refused (ErrHiddenNotPlaced) rather than printed with
// them. A node's visibility never changes after its write, so the render as of any time reads it
// as it stands. The server's own read (model.ServerReader), which compares a version with its
// render, writes the bytes of a version and carries an approval to it, sees every node, as the
// server sees the store (R14).
func RenderAt(ctx context.Context, q Queryer, who model.Actor, artifactID string, at time.Time) (Rendering, error) {
	var refKey, issueKey string
	var decisions bool
	if err := q.QueryRow(ctx, `select a.ref_key, coalesce(a.issue_key, ''), `+refs.DecisionsQuerySQL("a")+` from artifacts a where a.id = $1`,
		artifactID).Scan(&refKey, &issueKey, &decisions); err != nil {
		return Rendering{}, fmt.Errorf("read the document %s to render: %w", artifactID, err)
	}
	cut := refs.TreeCut{At: at, Dated: true}
	if decisions {
		rendered, err := renderDecisions(ctx, q, who, issueKey, cut)
		if err != nil {
			return Rendering{}, err
		}
		return Rendering{Markdown: rendered, Source: RenderedFromTree}, nil
	}
	members, err := refs.TreeMembers(ctx, q, refKey, cut)
	if err != nil {
		return Rendering{}, err
	}
	facts, err := refs.TreeFactsOf(ctx, q, members, cut)
	if err != nil {
		return Rendering{}, fmt.Errorf("read the blocks of %s to render: %w", refKey, err)
	}
	tree := readMemberTree(refKey, members, facts, !readsAsServer(who))
	children := tree.top
	if !readsAsServer(who) {
		hidden, err := hiddenNodes(ctx, q, who, tree.printed())
		if err != nil {
			return Rendering{}, err
		}
		if len(hidden) > 0 {
			if children, err = tree.leaveOut(hidden); err != nil {
				return Rendering{}, fmt.Errorf("leave out the blocks of %s that the reader may not see: %w", refKey, err)
			}
		}
	}
	return Rendering{Markdown: joinTexts(children), Source: RenderedFromTree}, nil
}

// renderDecisions is the readable rendering of the answer of the decisions query of the issue
// issueKey at cut (R15): the nodes the query takes (decisionsTakes) in the order of each node's
// made_at, then its address, each compared byte for byte, and not in the tree's order, so a move,
// which changes a node's place and not its made_at, its address or whether the walk reaches it,
// changes no byte of it. Each node prints as the words a reader knows it by: a decision or a
// reading by its text value at the cut, its whole slice of the version its document stored, and
// an ask by its question, as the conversation's loader answers it (refs.ConversationNodes). The
// entries are joined by one blank line and the last line ends; an answer that takes no node
// renders as no bytes. The version write and the renderer both call it: the drain's at the cut it
// records on the version's row (planRevisions), the renderer as of that row's time (RenderAt). An
// entry of a node who, the reader, may not see is left out, and a block who may not see inside an
// entry is cut out of it (entriesWithoutHidden); the server's own read leaves out nothing.
func renderDecisions(ctx context.Context, q Queryer, who model.Actor, issueKey string, cut refs.TreeCut) (string, error) {
	tree, err := WalkIssueTree(ctx, q, issueKey, cut)
	if err != nil {
		return "", err
	}
	taken, _ := tree.Takes(graphstore.QueryDecisions)
	nodes := make([]TreeNode, 0, len(taken))
	var blocks []refs.Target
	for _, index := range taken {
		node := tree.Nodes[index]
		nodes = append(nodes, node)
		if node.Kind != graphstore.KindAsk {
			blocks = append(blocks, node.target())
		}
	}
	facts, err := refs.TreeFactsOf(ctx, q, blocks, tree.Cut)
	if err != nil {
		return "", fmt.Errorf("read the decisions of %s to render: %w", issueKey, err)
	}
	slices.SortStableFunc(nodes, func(a, b TreeNode) int {
		return cmp.Or(a.MadeAt.Compare(b.MadeAt), strings.Compare(a.Address(), b.Address()))
	})
	var hidden map[refs.Target]struct{}
	var cutWords map[refs.Target]string
	if !readsAsServer(who) {
		targets := make([]refs.Target, len(nodes))
		for index, node := range nodes {
			targets[index] = node.target()
		}
		if hidden, err = hiddenNodes(ctx, q, who, targets); err != nil {
			return "", err
		}
		printed := make([]TreeNode, 0, len(nodes))
		for _, node := range nodes {
			if _, hide := hidden[node.target()]; !hide && node.Kind != graphstore.KindAsk {
				printed = append(printed, node)
			}
		}
		if cutWords, err = entriesWithoutHidden(ctx, q, who, printed, facts, tree.Cut); err != nil {
			return "", fmt.Errorf("leave out the blocks of the decisions of %s that the reader may not see: %w", issueKey, err)
		}
	}
	entries := make([]string, 0, len(nodes))
	for _, node := range nodes {
		if _, hide := hidden[node.target()]; hide {
			continue
		}
		words := facts[node.target()].Values[graphstore.AttributeText]
		if trimmed, held := cutWords[node.target()]; held {
			words = trimmed
		}
		if node.Kind == graphstore.KindAsk {
			words = ""
			if loaded := tree.Conversation[node.target()]; loaded.Excerpt != nil {
				words = loaded.Excerpt.Text
			}
		}
		if words != "" {
			entries = append(entries, words)
		}
	}
	return joinDecisionEntries(entries), nil
}

// joinDecisionEntries joins the entries of a decisions rendering: one blank line between two, a
// line end after the last, and no bytes for none.
func joinDecisionEntries(entries []string) string {
	if len(entries) == 0 {
		return ""
	}
	return strings.Join(entries, "\n\n") + "\n"
}

// DecisionsOfSpec is the rendering of the decisions query's answer (renderDecisions) that the
// create of an issue born converted stores as version 1 of the issue's decisions query node, read
// off the spec's tree in the create's read phase, before the batch that writes the spec's block
// nodes: at the create the query takes the spec's decisions and the readings under them, each a
// node the spec's pass writes in that batch with one made_at, the pass's time, so they print in the
// order of their addresses, which share the room's prefix and so follow their block ids, each by
// its text value, its slice of the spec's rendering (refs.IndexBlocks). No ask of the issue has a
// node yet: the spec's settlement opens each ask its blocks hold once the create has committed
// (reconcileAskBlocks). A reading is one whose nearest typed block around it is a decision.
func DecisionsOfSpec(spec *pmdoc.Node) (string, error) {
	markdown, offsets, err := documentMarkdownWithOffsets(spec)
	if err != nil {
		return "", err
	}
	type decisionBlock struct{ id, text string }
	var taken []decisionBlock
	for index, block := range offsets {
		take := block.Type == decisionType
		if block.Type == refs.ReadingSupertag {
			for around := index - 1; around >= 0; around-- {
				outer := offsets[around]
				if outer.From <= block.From && block.To <= outer.To && pmdoc.IsTypedBlock(outer.Type) {
					take = outer.Type == decisionType
					break
				}
			}
		}
		if take && block.ID != "" {
			taken = append(taken, decisionBlock{id: block.ID, text: markdown[block.From:block.To]})
		}
	}
	slices.SortStableFunc(taken, func(a, b decisionBlock) int { return strings.Compare(a.id, b.id) })
	entries := make([]string, 0, len(taken))
	for _, block := range taken {
		entries = append(entries, block.text)
	}
	return joinDecisionEntries(entries), nil
}

// versionRenderStatement is what a read of version $2 of document $1 needs: the time its
// version_renders row renders it as of, null where it holds none, and only then its stored
// markdown and whether that is null, so a version that renders from the tree reads no stored byte.
const versionRenderStatement = `
	select r.at, r.at is null and v.markdown is null, case when r.at is null then v.markdown end
	from artifact_versions v
	left join version_renders r on r.artifact_id = v.artifact_id and r.number = v.number
	where v.artifact_id = $1 and v.number = $2`

// versionStoredStatement is what a read of version $2 of document $1 at a cut needs: whether its
// stored markdown is null, and that markdown, which the artifact_versions shadow gives.
const versionStoredStatement = `
	select v.markdown is null, v.markdown from artifact_versions v where v.artifact_id = $1 and v.number = $2`

// RenderVersion is version number of the document artifactID as every read of it answers it: with
// a version_renders row, RenderAt as of the row's time; without one, the version's stored markdown
// byte for byte as StoredBytes, and NoBytes, with an empty Markdown, where that markdown is null.
// At a cut ctx carries (asof.CutFrom), which reads no tuple, every version answers its stored
// markdown so, a version that renders from the tree among them: its stored markdown is that render
// as of the row's time, the bytes the read at the cut answered, which the tuples the cut hides
// cannot render again. For a reader other than the server's own, the stored bytes leave out the
// bytes of each block the version held that the reader may not see, placed by what that version
// held of it, and keep the rest byte for byte (withoutHiddenBlocks); a version whose hidden block
// cannot be placed answers ErrHiddenNotPlaced and no bytes. A version the document does not hold
// is pgx.ErrNoRows.
func RenderVersion(ctx context.Context, q Queryer, who model.Actor, artifactID string, number int) (Rendering, error) {
	var at *time.Time
	var empty bool
	var markdown *string
	statement, read := versionRenderStatement, []any{&at, &empty, &markdown}
	if _, atCut := asof.CutFrom(ctx); atCut {
		statement, read = versionStoredStatement, []any{&empty, &markdown}
	}
	if err := q.QueryRow(ctx, statement, artifactID, number).Scan(read...); err != nil {
		return Rendering{}, fmt.Errorf("read version %d of %s: %w", number, artifactID, err)
	}
	switch {
	case at != nil:
		return RenderAt(ctx, q, who, artifactID, *at)
	case empty:
		return Rendering{Source: NoBytes}, nil
	}
	stored, err := withoutHiddenBlocks(ctx, q, who, artifactID, number, *markdown)
	if err != nil {
		return Rendering{}, err
	}
	return Rendering{Markdown: stored, Source: StoredBytes}, nil
}

// readsAsServer says whether who is the server's own reader (model.ServerReader), which sees every
// node: the read the server makes for itself to compare a version with its render, to write the
// bytes of a version or to carry an approval to it, and never one made for a person, a session or
// a workload.
func readsAsServer(who model.Actor) bool { return who.Viewer == model.ServerViewer }

// textChild is a member of a document that holds a text value and a text_rank: its address, its
// rank and its text.
type textChild struct{ rank, address, text string }

// byTextRank orders members by increasing text_rank, compared byte for byte, a tie, which no pass
// writes, by the lower address.
func byTextRank(a, b textChild) int {
	return cmp.Or(strings.Compare(a.rank, b.rank), strings.Compare(a.address, b.address))
}

// joinTexts is the rendering of a document whose text children are children, in that order: their
// texts joined by one blank line and the last line ended, and no bytes at all for none.
func joinTexts(children []textChild) string {
	if len(children) == 0 {
		return ""
	}
	length := 2*len(children) - 1
	for _, child := range children {
		length += len(child.text)
	}
	var rendered strings.Builder
	rendered.Grow(length)
	for index, child := range children {
		if index > 0 {
			rendered.WriteString("\n\n")
		}
		rendered.WriteString(child.text)
	}
	rendered.WriteByte('\n')
	return rendered.String()
}

// hiddenNodesStatement is the position of each node whose kind is in $1 and whose id is in $2, as
// unnest numbers them from 1, that the acting credential $3 (refs.VisibilityArg) may not see: the
// registry's one predicate, which holds a node the store has no row for visible.
var hiddenNodesStatement = `
	select node.position
	from unnest($1::text[], $2::text[]) with ordinality as node (kind, id, position)
	where not ` + refs.VisibleNode(`node.kind`, `node.id`, `$3`)

// hiddenNodes is those of nodes that who may not see, in one read, and nil where who is the
// server's own reader or none is hidden.
func hiddenNodes(ctx context.Context, q Queryer, who model.Actor, nodes []refs.Target) (map[refs.Target]struct{}, error) {
	if len(nodes) == 0 || readsAsServer(who) {
		return nil, nil
	}
	kinds, ids := make([]string, len(nodes)), make([]string, len(nodes))
	for index, node := range nodes {
		kinds[index], ids[index] = node.Kind, node.ID
	}
	rows, err := q.Query(ctx, hiddenNodesStatement, kinds, ids, refs.VisibilityArg(who))
	if err != nil {
		return nil, fmt.Errorf("read which of %d nodes the reader may not see: %w", len(nodes), err)
	}
	positions, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return nil, fmt.Errorf("read which of %d nodes the reader may not see: %w", len(nodes), err)
	}
	var hidden map[refs.Target]struct{}
	for _, position := range positions {
		if hidden == nil {
			hidden = make(map[refs.Target]struct{}, len(positions))
		}
		hidden[nodes[position-1]] = struct{}{}
	}
	return hidden, nil
}

// hides says whether the block whose address is address is one of hidden.
func hides(hidden map[refs.Target]struct{}, address string) bool {
	_, hide := hidden[refs.Target{Kind: refs.BlockNodeKind, ID: address}]
	return hide
}

// ErrHiddenNotPlaced refuses a read whose text holds a block its reader may not see that the read
// cannot place: a block it finds at no offset of the text that holds it, or at one another block
// of the same words could stand at, or a version whose record says nothing of the blocks it held.
// Such a read answers no bytes rather than bytes that may hold the hidden block's. The version
// routes answer it 404 NOT_FOUND, as a node the caller may not see answers (api's
// writeHandlerError).
var ErrHiddenNotPlaced = errors.New("docs: a block the reader may not see cannot be placed in the text that holds it, so its bytes cannot be left out")

// memberTree is a document's members at a render's cut as the render reads them: the document's
// text children (top) and each member's text children (under), each a member that holds a text
// value and a text_rank and no state gone at the cut, by text_rank; and the text parent of every
// member whose text_parent names a block (parentOf), printed or not, which says in whose text a
// member's bytes lie.
type memberTree struct {
	top      []textChild
	under    map[string][]textChild
	parentOf map[string]string
}

// readMemberTree is the member tree of the document refKey from its members and what each states
// at the render's cut (refs.TreeFactsOf). Without nested it reads the document's text children
// alone, which is all a render that leaves nothing out prints.
func readMemberTree(refKey string, members []refs.Target, facts map[refs.Target]refs.TreeFacts, nested bool) memberTree {
	tree := memberTree{top: make([]textChild, 0, len(members))}
	if nested {
		tree.under, tree.parentOf = make(map[string][]textChild), make(map[string]string)
	}
	for _, member := range members {
		held := facts[member]
		var parent refs.Target
		// A node's relations come by kind, then by the far end's kind, so a text parent that is
		// the document's node (an artifact) comes before one that is a block.
		for _, relation := range held.Relations {
			if relation.Kind == refs.TupleTextParent {
				parent = relation.To
				break
			}
		}
		if nested && parent.Kind == refs.BlockNodeKind {
			tree.parentOf[member.ID] = parent.ID
		}
		text, written := held.Values[graphstore.AttributeText]
		rank, ranked := held.Values[refs.AttributeTextRank]
		if !written || !ranked || held.Values[graphstore.AttributeState] == graphstore.StateGone {
			continue
		}
		child := textChild{rank: rank, address: member.ID, text: text}
		switch {
		case parent.Kind == graphstore.KindArtifact && parent.ID == refKey:
			tree.top = append(tree.top, child)
		case nested && parent.Kind == refs.BlockNodeKind:
			tree.under[parent.ID] = append(tree.under[parent.ID], child)
		}
	}
	slices.SortFunc(tree.top, byTextRank)
	for _, kids := range tree.under {
		slices.SortFunc(kids, byTextRank)
	}
	return tree
}

// printed is each member the tree prints, at the top or inside another member's text.
func (m memberTree) printed() []refs.Target {
	targets := make([]refs.Target, 0, len(m.top)+len(m.parentOf))
	for _, child := range m.top {
		targets = append(targets, refs.Target{Kind: refs.BlockNodeKind, ID: child.address})
	}
	for _, kids := range m.under {
		for _, kid := range kids {
			targets = append(targets, refs.Target{Kind: refs.BlockNodeKind, ID: kid.address})
		}
	}
	return targets
}

// holding is each member that holds a member of hidden in its text, at any depth.
func (m memberTree) holding(hidden map[refs.Target]struct{}) map[string]struct{} {
	dirty := make(map[string]struct{})
	for node := range hidden {
		for up, held := m.parentOf[node.ID]; held; up, held = m.parentOf[up] {
			if _, seen := dirty[up]; seen {
				break
			}
			dirty[up] = struct{}{}
		}
	}
	return dirty
}

// leaveOut is the tree's text children as if each block of hidden did not exist. A hidden child is
// dropped, with the text children inside its bytes. A child that holds a hidden member keeps its
// text with the hidden member's bytes cut out at that member's own offsets: the document's
// rendering, the children joined, is read back into its blocks (readBackRendering), the child is
// its block, and each member inside it is placed at its block (cutsUnder). Every other byte stays.
// A hidden member it cannot place, or whose bytes would stay in a printed child, refuses the
// render (ErrHiddenNotPlaced).
func (m memberTree) leaveOut(hidden map[refs.Target]struct{}) ([]textChild, error) {
	dirty := m.holding(hidden)
	cut := make(map[string]struct{})
	kept := make([]textChild, 0, len(m.top))
	var back readBack
	read := false
	start := 0
	for _, child := range m.top {
		from := start
		start += len(child.text) + len("\n\n")
		if hides(hidden, child.address) {
			cut[child.address] = struct{}{}
			continue
		}
		if _, holds := dirty[child.address]; !holds {
			kept = append(kept, child)
			continue
		}
		if !read {
			var err error
			if back, err = readBackRendering(joinTexts(m.top)); err != nil {
				return nil, err
			}
			read = true
		}
		root := back.spanning(from, from+len(child.text))
		if root < 0 {
			return nil, fmt.Errorf("%w: no block of the document's rendering is %s", ErrHiddenNotPlaced, child.address)
		}
		spans, err := m.cutsUnder(back, root, child.address, hidden, dirty, cut)
		if err != nil {
			return nil, err
		}
		child.text = cutSpans(child.text, from, spans)
		kept = append(kept, child)
	}
	if err := m.leftIn(hidden, cut, ""); err != nil {
		return nil, err
	}
	return kept, nil
}

// withoutHiddenIn is words, the text of the member address of the document whose rendering read
// back is back, with each member of hidden inside it cut out at its own offsets (cutsUnder): the
// member is the typed block of its id, a decision or a reading, whose bytes are words. A hidden
// member it cannot place, or whose bytes would stay in words, refuses (ErrHiddenNotPlaced).
func (m memberTree) withoutHiddenIn(back readBack, address, words string, hidden map[refs.Target]struct{}) (string, error) {
	root := back.typed(blockIDOf(address))
	if root < 0 || back.markdown[back.blocks[root].From:back.blocks[root].To] != words {
		return "", fmt.Errorf("%w: the rendering of its document holds no block %s of its words", ErrHiddenNotPlaced, address)
	}
	cut := make(map[string]struct{})
	spans, err := m.cutsUnder(back, root, address, hidden, m.holding(hidden), cut)
	if err != nil {
		return "", err
	}
	if err := m.leftIn(hidden, cut, address); err != nil {
		return "", err
	}
	return cutSpans(words, back.blocks[root].From, spans), nil
}

// cutsUnder is the spans of back that leave out each member of hidden inside the member address,
// whose block in back is root, and records in cut each hidden member it leaves out. Each text child
// of the member (under), in text_rank order, stands at the first block inside root, at or after
// the end of the child placed before it, that holds its text, a typed child at the block of its
// own id: so a child's words in the member's opening line, or inside a block that is no member,
// are never taken for it. A hidden child leaves out its block; a child that holds a hidden member
// (dirty) is cut the same way inside its own block. A hidden or holding child that stands at no
// block, a typed one at a block that is not the first of its id (the one the block index makes a
// node of), or an untyped one where another untyped block of its words inside root could be it
// too - a block no child stands at, and inside no child's block - is refused (ErrHiddenNotPlaced):
// its bytes cannot be told apart.
func (m memberTree) cutsUnder(back readBack, root int, address string, hidden map[refs.Target]struct{}, dirty map[string]struct{}, cut map[string]struct{}) ([]span, error) {
	kids := m.under[address]
	at := make([]int, len(kids))
	cursor, scan := back.blocks[root].From, root+1
	for index, kid := range kids {
		at[index] = -1
		id := blockIDOf(kid.address)
		for block := scan; block < len(back.blocks) && back.inside(block, root); block++ {
			offset := back.blocks[block]
			if offset.From < cursor || back.markdown[offset.From:offset.To] != kid.text {
				continue
			}
			if pmdoc.IsTypedBlock(offset.Type) && offset.ID != id {
				continue
			}
			at[index], cursor, scan = block, offset.To, block+1
			break
		}
	}
	placed := func(block int) bool {
		for _, other := range at {
			if other >= 0 && (other == block || back.inside(block, other)) {
				return true
			}
		}
		return false
	}
	var spans []span
	for index, kid := range kids {
		hide := hides(hidden, kid.address)
		_, holds := dirty[kid.address]
		if !hide && !holds {
			continue
		}
		block := at[index]
		if block < 0 {
			return nil, fmt.Errorf("%w: the text of %s holds no block of the words of %s", ErrHiddenNotPlaced, address, kid.address)
		}
		offset := back.blocks[block]
		if pmdoc.IsTypedBlock(offset.Type) {
			if back.typed(offset.ID) != block {
				return nil, fmt.Errorf("%w: %s is not the first block of its id in its document", ErrHiddenNotPlaced, kid.address)
			}
		} else {
			for other := root + 1; other < len(back.blocks) && back.inside(other, root); other++ {
				candidate := back.blocks[other]
				if other != block && !pmdoc.IsTypedBlock(candidate.Type) && back.markdown[candidate.From:candidate.To] == kid.text && !placed(other) {
					return nil, fmt.Errorf("%w: the text of %s holds two blocks of the words of %s", ErrHiddenNotPlaced, address, kid.address)
				}
			}
		}
		if hide {
			spans = append(spans, span{from: offset.From, to: offset.To})
			cut[kid.address] = struct{}{}
			continue
		}
		inner, err := m.cutsUnder(back, block, kid.address, hidden, dirty, cut)
		if err != nil {
			return nil, err
		}
		spans = append(spans, inner...)
	}
	return spans, nil
}

// leftIn refuses (ErrHiddenNotPlaced) where the bytes of a member of hidden stay in the text of
// root, a member's address, or in the document's printed text where root is "": a hidden member
// none of whose text parents up to root was left out (cut), whose text parents reach root, or a
// printed text child of the document. A member whose text parents reach no printed text lies in no
// printed byte.
func (m memberTree) leftIn(hidden map[refs.Target]struct{}, cut map[string]struct{}, root string) error {
	printed := func(address string) bool {
		return slices.ContainsFunc(m.top, func(child textChild) bool { return child.address == address })
	}
	for node := range hidden {
		at := node.ID
		for steps := 0; steps <= len(m.parentOf); steps++ {
			if _, left := cut[at]; left {
				break
			}
			if at == root {
				return fmt.Errorf("%w: %s stays in the text of %s", ErrHiddenNotPlaced, node.ID, root)
			}
			parent, held := m.parentOf[at]
			if !held {
				if root == "" && printed(at) {
					return fmt.Errorf("%w: %s stays in the text of %s", ErrHiddenNotPlaced, node.ID, at)
				}
				break
			}
			at = parent
		}
	}
	return nil
}

// blockIDOf is the block id the address of a block node names, `<ref_key>#<block id>`.
func blockIDOf(address string) string {
	_, id, _ := strings.Cut(address, "#")
	return id
}

// readBack is a rendering read back into its blocks: the markdown, each block's range in it as the
// renderer records it (pmdoc.ParseRendering, documentMarkdownWithOffsets), in document order, each
// parent before its children, and beside each block the index of the block that holds it, -1 at
// the top, placed as refs' blockParents places a version's blocks.
type readBack struct {
	markdown string
	blocks   []pmdoc.BlockOffset
	parents  []int
}

// errNotItsOwnRendering refuses to cut a text by offsets that index another text: one the renderer
// does not read back and write again byte for byte.
var errNotItsOwnRendering = fmt.Errorf("%w: the text does not read back as its own rendering, so its blocks' offsets are not known", ErrHiddenNotPlaced)

// readBackRendering is markdown read back into its blocks, refused (errNotItsOwnRendering) where it
// does not render back as its own bytes.
func readBackRendering(markdown string) (readBack, error) {
	tree, err := pmdoc.ParseRendering(markdown)
	if err != nil {
		return readBack{}, fmt.Errorf("%w: %w", errNotItsOwnRendering, err)
	}
	rendered, blocks, err := documentMarkdownWithOffsets(tree)
	if err != nil {
		return readBack{}, fmt.Errorf("%w: %w", errNotItsOwnRendering, err)
	}
	if rendered != markdown {
		return readBack{}, errNotItsOwnRendering
	}
	parents := make([]int, len(blocks))
	stack := make([]int, 0, 8)
	for index, block := range blocks {
		for len(stack) > 0 && blocks[stack[len(stack)-1]].To <= block.From {
			stack = stack[:len(stack)-1]
		}
		parents[index] = -1
		if len(stack) > 0 {
			parents[index] = stack[len(stack)-1]
		}
		stack = append(stack, index)
	}
	return readBack{markdown: markdown, blocks: blocks, parents: parents}, nil
}

// inside reports whether block index stands inside block root.
func (r readBack) inside(index, root int) bool {
	for at := r.parents[index]; at >= 0; at = r.parents[at] {
		if at == root {
			return true
		}
	}
	return false
}

// spanning is the outermost block whose range runs from from to to, -1 where none does.
func (r readBack) spanning(from, to int) int {
	for index, block := range r.blocks {
		if block.From == from && block.To == to {
			return index
		}
	}
	return -1
}

// typed is the first typed block of the rendering whose id is id, -1 where none is: a typed block
// writes its id into its opening line, and the first block of an id is the one the block index
// makes a node of (refs.PlanBlocks).
func (r readBack) typed(id string) int {
	for index, block := range r.blocks {
		if pmdoc.IsTypedBlock(block.Type) && block.ID == id {
			return index
		}
	}
	return -1
}

// span is a range of a rendering's bytes a cut leaves out.
type span struct{ from, to int }

// cutSpans is text, the bytes of a rendering from offset at on, with the bytes of each of spans,
// ranges of that rendering, left out; a span inside another is left out with it.
func cutSpans(text string, at int, spans []span) string {
	if len(spans) == 0 {
		return text
	}
	slices.SortFunc(spans, func(a, b span) int { return cmp.Compare(a.from, b.from) })
	var out strings.Builder
	out.Grow(len(text))
	copied := 0
	for _, each := range spans {
		from, to := each.from-at, each.to-at
		if to <= copied {
			continue
		}
		from = max(from, copied)
		out.WriteString(text[copied:from])
		copied = to
	}
	out.WriteString(text[copied:])
	return out.String()
}

// entriesWithoutHidden is the words of each of entries, the blocks a decisions rendering prints by
// their text value (facts), whose text holds a block who may not see, with each such block cut
// out (memberTree.withoutHiddenIn): for each document the entries stand in (their in_document), it
// reads the document's members at cut and which of them who may not see, and only where one is
// hidden their facts and the document's rendering. It answers only the entries it cut.
func entriesWithoutHidden(ctx context.Context, q Queryer, who model.Actor, entries []TreeNode, facts map[refs.Target]refs.TreeFacts, cut refs.TreeCut) (map[refs.Target]string, error) {
	byDocument := make(map[string][]TreeNode)
	var documents []string
	for _, node := range entries {
		for _, relation := range facts[node.target()].Relations {
			if relation.Kind != refs.TupleInDocument || relation.To.Kind != graphstore.KindArtifact {
				continue
			}
			if _, seen := byDocument[relation.To.ID]; !seen {
				documents = append(documents, relation.To.ID)
			}
			byDocument[relation.To.ID] = append(byDocument[relation.To.ID], node)
			break
		}
	}
	var cutWords map[refs.Target]string
	for _, document := range documents {
		members, err := refs.TreeMembers(ctx, q, document, cut)
		if err != nil {
			return nil, err
		}
		hidden, err := hiddenNodes(ctx, q, who, members)
		if err != nil {
			return nil, err
		}
		if len(hidden) == 0 {
			continue
		}
		held, err := refs.TreeFactsOf(ctx, q, members, cut)
		if err != nil {
			return nil, fmt.Errorf("read the blocks of %s to leave out those the reader may not see: %w", document, err)
		}
		tree := readMemberTree(document, members, held, true)
		dirty := tree.holding(hidden)
		var back readBack
		read := false
		for _, node := range byDocument[document] {
			if _, holds := dirty[node.ID]; !holds {
				continue
			}
			if !read {
				if back, err = readBackRendering(joinTexts(tree.top)); err != nil {
					return nil, fmt.Errorf("read back %s: %w", document, err)
				}
				read = true
			}
			words, err := tree.withoutHiddenIn(back, node.ID, facts[node.target()].Values[graphstore.AttributeText], hidden)
			if err != nil {
				return nil, err
			}
			if cutWords == nil {
				cutWords = make(map[refs.Target]string)
			}
			cutWords[node.target()] = words
		}
	}
	return cutWords, nil
}

// hiddenVersionBlocksStatement is, of version $2 of the document $1, whether a block-aware pass
// indexed it (document_indexed_versions), and each block of the document's record of block texts
// whose node the acting credential $3 may not see, with its text at that version: the newest row
// at or before it, null where that row records the block deleted. The record is the
// document_block_texts rows under the document and, for a document of an issue room, under the
// room's tree artifact at the document's own version numbers, of the blocks the document holds
// (refs' blockTextOwners, refs.RoomBlockDocumentSQL), and a block's node is its address under the
// key its newest row stands under. A block of a version that indexed is answered only where that
// version held it; of a version no pass indexed the record says nothing, so every hidden block it
// records is answered, whatever version its rows are at. It answers one row with no block where
// none is hidden.
//
// hiddenVersionBlocksAtCutStatement is the statement of a read at a cut (asof.CutFrom), which
// reads no placement of a room's block: which document of the room held a block at the cut no
// record gives, since the room's block index (issue_room_blocks) records only where a block stands
// now. It takes every row under the document and under its room at the cut (DocumentRoomSQL), the
// rows of the room's other documents with them, so a hidden block any document of the room records
// is one this version is held to leave out, and one it does not hold cannot be placed and refuses
// the read (ErrHiddenNotPlaced): the read at a cut refuses where it cannot prove a block is not
// this version's, and never answers a hidden block's bytes.
var (
	hiddenVersionBlocksStatement = hiddenVersionBlocksReading(`
		  and (owner.id = $1::uuid or ` + refs.RoomBlockDocumentSQL(`owner.id`, `t.block_id`) + ` = $1::uuid)`)
	hiddenVersionBlocksAtCutStatement = hiddenVersionBlocksReading("")
)

// hiddenVersionBlocksReading is hiddenVersionBlocksStatement with placed, the test that a row of
// the room is of a block the document holds, in place of the present one.
func hiddenVersionBlocksReading(placed string) string {
	return `
	with version as (
		select exists (select 1 from document_indexed_versions where artifact_id = $1::uuid and version = $2) as indexed
	), held as (
		select distinct on (t.block_id) t.block_id, t.text, owner.ref_key
		from artifacts owner
		join document_block_texts t on t.artifact_id = owner.id
		cross join version
		where owner.id = any(array[$1::uuid, ` + refs.DocumentRoomSQL(`$1::uuid`) + `])` + placed + `
		  and (t.version <= $2 or not version.indexed)
		order by t.block_id, t.version desc
	)
	select version.indexed, held.block_id, held.text
	from version
	left join held on (held.text is not null or not version.indexed)
		and not ` + refs.VisibleKind(refs.BlockNodeKind, `held.ref_key || '#' || held.block_id`, `$3`)
}

// heldBlock is a block a version held, as the record of block texts has it: its id and its text at
// the version.
type heldBlock struct{ id, text string }

// withoutHiddenBlocks is stored, the stored markdown of version number of the document artifactID,
// with the bytes of each block that version held whose node who may not see left out, at that
// block's offsets in stored, and every other byte as it stands. What the version held of each
// block is the record of block texts at that version (hiddenVersionBlocksStatement), whatever the
// document's index holds now, so a block a later version changed or removed is placed by its text
// in this one (placeHeldBlocks). It is stored itself where who is the server's own reader or the
// version held no hidden block. A version no pass indexed, whose record says nothing of the blocks
// it held, while the document records a hidden block, and a hidden block it cannot place, refuse
// the read (ErrHiddenNotPlaced). A read at a cut reads the record with no placement of a room's
// block (hiddenVersionBlocksAtCutStatement).
func withoutHiddenBlocks(ctx context.Context, q Queryer, who model.Actor, artifactID string, number int, stored string) (string, error) {
	if readsAsServer(who) {
		return stored, nil
	}
	statement := hiddenVersionBlocksStatement
	if _, atCut := asof.CutFrom(ctx); atCut {
		statement = hiddenVersionBlocksAtCutStatement
	}
	rows, err := q.Query(ctx, statement, artifactID, number, refs.VisibilityArg(who))
	if err != nil {
		return "", fmt.Errorf("read the blocks of version %d of %s the reader may not see: %w", number, artifactID, err)
	}
	var indexed bool
	var hidden []heldBlock
	for rows.Next() {
		var id, text *string
		if err := rows.Scan(&indexed, &id, &text); err != nil {
			rows.Close()
			return "", fmt.Errorf("read the blocks of version %d of %s the reader may not see: %w", number, artifactID, err)
		}
		if id == nil {
			continue
		}
		block := heldBlock{id: *id}
		if text != nil {
			block.text = *text
		}
		hidden = append(hidden, block)
	}
	if err := rows.Err(); err != nil {
		return "", fmt.Errorf("read the blocks of version %d of %s the reader may not see: %w", number, artifactID, err)
	}
	if len(hidden) == 0 {
		return stored, nil
	}
	if !indexed {
		return "", fmt.Errorf("%w: no pass indexed version %d of %s, so the record says nothing of which of its blocks the reader may not see", ErrHiddenNotPlaced, number, artifactID)
	}
	back, err := readBackRendering(stored)
	if err != nil {
		return "", fmt.Errorf("version %d of %s: %w", number, artifactID, err)
	}
	spans, err := placeHeldBlocks(back, hidden)
	if err != nil {
		return "", fmt.Errorf("version %d of %s: %w", number, artifactID, err)
	}
	return cutSpans(stored, 0, spans), nil
}

// placeHeldBlocks is the spans of back, a version's stored markdown read back, that leave out each
// of held, a block the version held, with its text at that version: a typed block at the block of
// its id, which must hold that text; an untyped one at the one range of back's untyped blocks that
// holds its text. The record keeps no block's place in its version, so an untyped block whose text
// several ranges hold cannot be told from the other blocks of those words: it is placed only where
// every such range lies inside a span already left out, which takes its bytes whichever block it
// is. A block it cannot place so, and one whose text no block holds, are refused
// (ErrHiddenNotPlaced).
func placeHeldBlocks(back readBack, held []heldBlock) ([]span, error) {
	var spans []span
	var unplaced [][]span
	for _, block := range held {
		if at := back.typed(block.id); at >= 0 {
			offset := back.blocks[at]
			if back.markdown[offset.From:offset.To] != block.text {
				return nil, fmt.Errorf("%w: the block %s of the version holds other words than the record of it", ErrHiddenNotPlaced, block.id)
			}
			spans = append(spans, span{from: offset.From, to: offset.To})
			continue
		}
		var ranges []span
		for _, offset := range back.blocks {
			if pmdoc.IsTypedBlock(offset.Type) || back.markdown[offset.From:offset.To] != block.text {
				continue
			}
			if each := (span{from: offset.From, to: offset.To}); !slices.Contains(ranges, each) {
				ranges = append(ranges, each)
			}
		}
		switch len(ranges) {
		case 0:
			return nil, fmt.Errorf("%w: no block of the version holds the words the record gives the block %s", ErrHiddenNotPlaced, block.id)
		case 1:
			spans = append(spans, ranges[0])
		default:
			unplaced = append(unplaced, ranges)
		}
	}
	for _, ranges := range unplaced {
		for _, each := range ranges {
			if !slices.ContainsFunc(spans, func(left span) bool { return left.from <= each.from && each.to <= left.to }) {
				return nil, fmt.Errorf("%w: more than one block of the version holds the words of a block the reader may not see", ErrHiddenNotPlaced)
			}
		}
	}
	return spans, nil
}

// errVersionRenderCut refuses a version_renders row of a record read at a render's cut, which
// names no seq the record read.
var errVersionRenderCut = errors.New("docs: a version's record is read at a cut of the tuple log's seq, not at a render's time")

// QueueVersionRender queues on b, the write phase of the transaction that writes version number of
// the document artifactID's tree, that version's version_renders row: the digest of record, the
// record of the document's query the version was written with, which artifact_version_text_sha256
// then answers for the version and an approval of it pins; the time the version renders as of,
// the time of the record's cut, which is no earlier than any tuple the transaction dated before it
// read the cut (refs.HeadCut); the highest graph_tuples.seq the record read; and the chain of the
// issues from the version's issue up that the record's walk judged the view and the issues above
// by (view_chain, encodeChain), which a walk at the row's cut reads again (WalkIssueTree), so the
// version's record stays the one its digest was taken of. The row commits with the version or not
// at all, and owes no digest. It writes a table of its own and no tuple of the store. A version
// that holds its row with a time keeps it: the first pass that states a version records it, and a
// later pass that states the version again - a room pass stating each fragment's newest version,
// the reconciliation stating a version the drain of a query mark wrote (writeRevisions) - records
// nothing; a row that holds no time yet, and no tree_mismatch, takes it.
func QueueVersionRender(b *store.WriteBatch, artifactID string, number int, record QueryRecord) error {
	_, err := queueVersionRender(b, artifactID, number, record)
	return err
}

// queueVersionRender is QueueVersionRender, answering the statement it queued, whose command tag
// says whether the row took its time from it (firstStatedOn).
func queueVersionRender(b *store.WriteBatch, artifactID string, number int, record QueryRecord) (store.Queued, error) {
	if record.Cut.Dated || record.Cut.At.IsZero() {
		return store.Queued{}, errVersionRenderCut
	}
	chain, err := encodeChain(record.chain)
	if err != nil {
		return store.Queued{}, err
	}
	return b.Queue("write the version_renders row of version "+fmt.Sprint(number), `
		insert into version_renders (artifact_id, number, record_sha256, at, read_seq, view_chain) values ($1, $2, $3, $4, $5, $6::jsonb)
		on conflict (artifact_id, number) do update
			set record_sha256 = excluded.record_sha256, at = excluded.at, read_seq = excluded.read_seq, digest_owed = false, view_chain = excluded.view_chain
			where version_renders.at is null and not version_renders.tree_mismatch`,
		artifactID, number, record.Digest, record.Cut.At, record.Cut.ReadSeq, chain), nil
}

// versionRenderCutStatement writes the version_renders row of version $5 of the document $4 in
// the batch that writes the version (R15): the cut it takes in SQL as the statement runs - the
// database's clock and the newest seq the tuple log holds, as refs.HeadCut reads the head's cut -
// as its time and its read_seq, and $6 as digest_owed, true where a query's record covers the
// version, whose digest the fill after the COMMIT reads at that cut and records
// (fillOwedDigests), false for a version of a document no query record covers, which holds no
// digest for good. Where $6 says a query's record covers the version, it records beside the cut,
// in the same statement, the chain of the issues from the version's issue $1 up as
// viewChainStatement reads it with $2 and $3 (view_chain, viewChainJSON), which the fill's walk at
// the row's cut judges the view and the issues above by, so a fill that runs after an ancestor
// closed still reads the record the version was written with. A version no query's record covers
// records no chain (null), and the statement runs no climb for it: no walk reads at its cut, since
// every read of a recorded chain is of a query document's version (recordedChainStatement, which
// reads a row that holds a chain alone). It is queued after every step of the batch, so its cut
// holds every tuple the transaction's passes appended and its chain every row the batch wrote of
// the issue - the issue's own rows, on the create of an issue born converted. A row that holds a
// time already keeps it; one that holds none and no tree_mismatch takes the cut and the chain.
var versionRenderCutStatement = `
	insert into version_renders (artifact_id, number, at, read_seq, digest_owed, view_chain)
	values ($4, $5, clock_timestamp(), coalesce((select seq from graph_tuples order by seq desc limit 1), 0), $6,
		case when $6 then ` + viewChainJSON + ` end)
	on conflict (artifact_id, number) do update set at = excluded.at, read_seq = excluded.read_seq, digest_owed = excluded.digest_owed,
		view_chain = excluded.view_chain
		where version_renders.at is null and not version_renders.tree_mismatch`

// queueVersionRenderCut queues on b the version_renders row of version, a version of a document
// of the issue issueKey ("" for a project's), with the cut and the chain taken in SQL
// (versionRenderCutStatement), its record's digest owed where owed says a query's record covers
// it, and answers the statement, whose command tag says whether the row took its time from it
// (firstStatedOn).
func queueVersionRenderCut(b *store.WriteBatch, version statedVersion, issueKey string, owed bool) store.Queued {
	return b.Queue("write the version_renders row of version "+fmt.Sprint(version.number), versionRenderCutStatement,
		issueKey, refs.IssueDepthCap, 1, version.artifactID, version.number, owed)
}

// queryOfBand is the query whose record can cover the versions of an issue's document of each band
// (refs.DocumentBandSQL, the one statement of which document plays which part): the spec, the
// Verification document and the plan. A document of any other band - the issue room's own
// fragment, an upload, a project's document - is covered by no query's record, and the versions
// this build's writer wrote of it render from the tree with no digest (R15), but for the decisions
// query node, a document of the last band whose node is a query node (rendersFrom). Of a document
// of one of these bands, a query's record covers only a query version this build's version write
// made (madeQueryVersion); every other version answers its stored bytes.
var queryOfBand = map[string]string{
	string(refs.RankBandSpec):         graphstore.QuerySpec,
	string(refs.RankBandVerification): graphstore.QueryVerification,
	string(refs.RankBandPlan):         graphstore.QueryPlan,
}

// statedVersion is a version a pass of a transaction stated (indexRenderedVersion): its document
// and its number.
type statedVersion struct {
	artifactID string
	number     int
}

// rendersFrom reports whether a version a pass stated renders from the tree, and the issue and
// the query whose record covers it, of the document's issue, its band and the query of its node,
// "" where that node is no query node, of whether the version is a query version this build's
// version write made (madeQueryVersion), and of whether this build's writer wrote the version
// (written: the transaction queued it, or it holds the version_renders row its write left). A query
// version so made renders from the tree with its record's digest, the record of its node's query.
// A version this build's writer wrote of a document whose node is no query node, of a band no query
// covers - the issue room's own fragment, an upload, a project's document - renders from the tree
// with no digest (R15): of is its issue, if any, with no query. Every other version - one of such a
// document that a build before the cutover wrote, which keeps the bytes it holds (R15), one of a
// document of a query's band whose node is no query node, an issue's that has not converted, and
// one of a query node's document that this build's version write did not make - renders from its
// stored bytes, and takes no row.
func rendersFrom(issue, band, query string, made, written bool) (queryOf, bool) {
	switch {
	case query != "":
		return queryOf{issue: issue, query: query}, issue != "" && made
	case queryOfBand[band] == "":
		return queryOf{issue: issue}, written
	}
	return queryOf{}, false
}

// recordStatedVersions records on the ledger that runs tx's write phase each version of versions a
// pass of tx stated. That ledger writes the version_renders row of each one that renders from the
// tree (readCovered) in its write phase (Ledger.runQueue). A version a pass states in a transaction
// no ledger of ctx knows takes no row and answers its stored bytes.
func recordStatedVersions(ctx context.Context, tx pgx.Tx, versions refs.Versions) {
	ledger := writePhaseOf(ctx, tx)
	if ledger == nil {
		return
	}
	for _, artifactID := range slices.Sorted(maps.Keys(versions)) {
		if number := versions[artifactID].Number; number > 0 {
			ledger.stated = append(ledger.stated, statedVersion{artifactID: artifactID, number: number})
		}
	}
}

// writePhaseOf is the ledger of ctx that runs tx's write phase, whose writer or own transaction tx
// is, nil where ctx carries none.
func writePhaseOf(ctx context.Context, tx pgx.Tx) *Ledger {
	ledger := ledgerFrom(ctx)
	if ledger == nil || ledger.writer != tx && ledger.tx != tx {
		return nil
	}
	return ledger
}

// phaseTx is the transaction the ledger's write phase reads through: its writer, else, on a ledger
// whose writes run at once (joinAtOnce), its own transaction.
func (l *Ledger) phaseTx() pgx.Tx {
	if l.writer != nil {
		return l.writer
	}
	return l.tx
}

// statedDocumentsStatement reads, for each version the arrays $1 and $2 name pair by pair - a
// stored document and a number - what says whether it renders from the tree and which query's
// record covers it (readCovered, rendersFrom): the document's issue and band (refs.DocumentBandSQL,
// queryOfBand), and the query of the document's node where that node is a query node, "" where it
// is none; whether the store holds the version's node present, at the address graphstore.VersionID
// gives it and at any state but gone, since a node held gone is no present node (graphcensus reads
// a row at its address as a later row at a freed address), and whether that node holds
// definition_version; whether the store holds the version's row, and whether it holds the
// version's version_renders row, which only this build's writer writes (rendersFrom's written); and
// what the version's node takes of its document (graphstore.VersionOwnerColumns), as
// ReadVersionOwner reads it.
var statedDocumentsStatement = `
	select s.id::text, s.number, coalesce(d.issue_key, ''), ` + refs.DocumentBandSQL("d") + `,
	       coalesce((select q.attributes->>'` + graphstore.AttributeQuery + `' from graph_nodes q
	                 where ` + graphstore.QueryNodeSQL("q", "d") + `), ''),
	       n.id is not null, coalesce(n.attributes ? '` + graphstore.AttributeDefinitionVersion + `', false),
	       exists (select 1 from artifact_versions v where v.artifact_id = s.id and v.number = s.number),
	       exists (select 1 from version_renders r where r.artifact_id = s.id and r.number = s.number),
	       ` + graphstore.VersionOwnerColumns("s.id") + `
	from unnest($1::uuid[], $2::int[]) as s (id, number)
	join artifacts d on d.id = s.id
	left join graph_nodes n on n.kind = '` + graphstore.KindVersion + `' and n.id = d.ref_key || '@v' || s.number
		and n.state <> '` + graphstore.StateGone + `'`

// queryOf is the issue and the query whose record covers a version; a version of a document no
// query record covers is its issue's, "" for a project's document, with no query.
type queryOf struct{ issue, query string }

// madeQueryVersion reports whether a version a pass stated is a query version this build's version
// write made, whose node holds definition_version once the transaction's write phase has run: the
// one kind of version a query's record covers. Where the store holds the version's node present
// (held), that node holds definition_version (defined). Where it holds none and this transaction
// queued the version's insert (queued), the node that write queues holds it, as
// graphstore.VersionFacts writes it of the version's owner, read as ReadVersionOwner reads it: a
// query node naming a definition version, at an address inside the store's bound. A version with
// no node that this transaction did not write - one a process of the release before wrote, whose
// node no pass has written yet - is none: the pass that states it may write its node in the same
// transaction (graphcensus.PlanMissingVersionNodes), with no definition_version, and it renders
// from its stored markdown. So is a version written before its document converted, whose node
// holds no definition_version.
func madeQueryVersion(held, defined, queued bool, owner graphstore.VersionOwner, number int) bool {
	switch {
	case held:
		return defined
	case queued:
		return owner.Query && owner.DefinitionVersion != 0 && graphstore.AddressFits(graphstore.VersionID(owner.RefKey, number))
	}
	return false
}

// readCovered reads, through tx, which of versions, versions a pass of the ledger's transaction
// stated (recordStatedVersions), render from the tree and which query's record covers each
// (rendersFrom), before that transaction's write phase sends its first batch. A document the
// transaction creates, or makes its issue's document of a role, is read off the address it was
// registered under (RegisterPendingArtifact), whose row as such a document no statement reads
// before the batch writes it: each of its versions a pass states is one the transaction queued,
// the version the write that made it so writes, whose owner is a query node where the node the
// transaction writes of the document is one (pendingQuery), as ReadVersionOwner reads it. Every
// other document's versions are read in one statement (statedDocumentsStatement), which reads a
// version this transaction queued as one whose row the store does not hold yet; none runs where
// versions names no stored document. The band it reads is the one a read after the batch would:
// the columns a band is decided by - the issue, the kind, is_primary, the role and the slug - are
// written with the row, and the one write of one of them a write phase makes later, an upload's
// repair of a role left null (api's storeArtifact), writes the role the row's slug already gives it
// (refs.DocumentBandSQL). The owner it reads of a version the transaction queued is the
// one the store holds before the batch, which is the one that version's writer read in the read
// phase (ReadVersionOwner), and so the one its node takes. A version of a stored document is this
// build's writer's where the transaction queued it or it holds its version_renders row
// (rendersFrom's written); one a build before the cutover wrote holds neither.
func (l *Ledger) readCovered(ctx context.Context, tx pgx.Tx, versions []statedVersion) (map[statedVersion]queryOf, error) {
	covered := map[statedVersion]queryOf{}
	var ids []string
	var numbers []int
	for _, version := range versions {
		address, pending := l.PendingDocument(version.artifactID)
		if !pending {
			ids, numbers = append(ids, version.artifactID), append(numbers, version.number)
			continue
		}
		query := l.pendingQuery(version.artifactID)
		owner := graphstore.VersionOwner{RefKey: address.RefKey}
		if query != "" {
			owner.Query, owner.DefinitionVersion = true, graphstore.QueryDefinitionVersion
		}
		if of, renders := rendersFrom(address.IssueKey, string(address.Band), query, madeQueryVersion(false, false, true, owner, version.number), true); renders {
			covered[version] = of
		}
	}
	if len(ids) == 0 {
		return covered, nil
	}
	rows, err := tx.Query(ctx, statedDocumentsStatement, ids, numbers)
	if err != nil {
		return nil, fmt.Errorf("read which query's record covers the versions the passes stated: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var version statedVersion
		var issue, band, query string
		var held, defined, stored, rendered bool
		var owner graphstore.VersionOwner
		if err := rows.Scan(append([]any{&version.artifactID, &version.number, &issue, &band, &query, &held, &defined, &stored, &rendered}, owner.Targets()...)...); err != nil {
			return nil, fmt.Errorf("read which query's record covers the versions the passes stated: %w", err)
		}
		if of, renders := rendersFrom(issue, band, query, madeQueryVersion(held, defined, !stored, owner, version.number), !stored || rendered); renders {
			covered[version] = of
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read which query's record covers the versions the passes stated: %w", err)
	}
	return covered, nil
}

// readStatedDocuments reads which versions a pass of the ledger's transaction stated render from
// the tree, and which query's record covers each (recordStatedVersions, readCovered), into
// covered, which the write phase's rows read (queueStatedRenders, statedRenders). It runs once the
// queue is sealed and before the write phase's first batch is sent (runQueue), so the read holds
// no transaction id the batch takes, and a version the transaction queued is not stored yet. A
// transaction whose passes stated no version of a stored document runs no statement.
func (l *Ledger) readStatedDocuments(ctx context.Context) error {
	var deferred []statedVersion
	if l.owesDigests() {
		for _, artifactID := range slices.Sorted(maps.Keys(l.latest)) {
			version := statedVersion{artifactID: artifactID, number: l.latest[artifactID].Number}
			if !slices.Contains(l.stated, version) {
				deferred = append(deferred, version)
			}
		}
	}
	if len(l.stated)+len(deferred) == 0 {
		return nil
	}
	tx := l.phaseTx()
	covered, err := l.readCovered(ctx, tx, slices.Concat(l.stated, deferred))
	if err != nil {
		return err
	}
	l.covered, l.deferred = covered, nil
	for _, version := range deferred {
		if _, renders := covered[version]; renders {
			l.deferred = append(l.deferred, version)
		}
	}
	return nil
}

// cutRecords builds the records of issues' queries at one cut, walking each issue's tree once
// (WalkIssueTree) and building each query's record once (IssueTree.QueryRecord). A head's cut
// (refs.TreeCut's Head), read by the caller in its own transaction, which no version's row records
// yet, reads the chain of the issues above as it stands (readChainAt), and the fill's cut, a
// version's, reads the chain its row recorded.
type cutRecords struct {
	cut     refs.TreeCut
	trees   map[string]IssueTree
	records map[queryOf]QueryRecord
}

// record is the record of of's query of of's issue at the cut, read through q.
func (c *cutRecords) record(ctx context.Context, q Queryer, of queryOf) (QueryRecord, error) {
	if record, read := c.records[of]; read {
		return record, nil
	}
	tree, walked := c.trees[of.issue]
	if !walked {
		var err error
		if tree, err = walkIssueTree(ctx, q, of.issue, c.cut, nil, nil); err != nil {
			return QueryRecord{}, err
		}
		if c.trees == nil {
			c.trees = map[string]IssueTree{}
		}
		c.trees[of.issue] = tree
	}
	record, err := tree.QueryRecord(ctx, q, of.query)
	if err != nil {
		return QueryRecord{}, err
	}
	if c.records == nil {
		c.records = map[queryOf]QueryRecord{}
	}
	c.records[of] = record
	return record, nil
}

// queueStatedRenders queues on b, last among the write phase's steps, the version_renders row of
// each version a pass of the ledger's transaction stated that renders from the tree (covered,
// readStatedDocuments), once a version, in the order the passes stated them, each with the cut it
// takes in SQL (queueVersionRenderCut): its record's digest owed where a query's record covers it,
// and none where no query record covers its document. It records the issue of each owed digest
// for the fill that runs once the transaction has committed (fills, fillOwedDigests). So the
// write keeps main's window: no read of a record runs between its batch and its COMMIT (R15). It
// then queues the row of each version the transaction queued and no pass of it stated (deferred):
// a row with no time, no seq and no digest, which the first pass that states the version fills
// (QueueVersionRender, versionRenderCutStatement), and which the census counts as deferred until
// then (R15).
func (l *Ledger) queueStatedRenders(b *store.WriteBatch) error {
	queued := map[statedVersion]bool{}
	for _, version := range l.stated {
		of, renders := l.covered[version]
		if !renders || queued[version] {
			continue
		}
		queued[version] = true
		owed := of.query != ""
		queueVersionRenderCut(b, version, of.issue, owed)
		if owed && !slices.Contains(l.fills, of.issue) {
			l.fills = append(l.fills, of.issue)
		}
	}
	for _, version := range l.deferred {
		b.Queue("write the deferred version_renders row of version "+fmt.Sprint(version.number), `
			insert into version_renders (artifact_id, number) values ($1, $2) on conflict (artifact_id, number) do nothing`,
			version.artifactID, version.number)
	}
	return nil
}

// writeStatedRenders writes, in the ledger's transaction, the version_renders row of each version
// a pass of it stated (recordStatedVersions) that renders from the tree (readCovered, read before
// the write phase's first batch, readStatedDocuments), where the transaction records each digest
// in itself: a background pass's (queueWrites). A version a query's record covers takes the digest
// of that record, and the time and the seq of the cut it was read at, one cut for the whole
// transaction, read once its write phase has run (refs.HeadCut), so the record and the render as
// of the row's time hold every tuple the passes appended under their events; one no query record
// covers takes the cut in SQL and no digest (queueVersionRenderCut). It runs after the write
// phase's batch and before the commit (runQueue): the record is built in Go from the store as that
// batch leaves it (IssueTree.QueryRecord), which no statement of the batch can read. Where no
// stated version renders from the tree, it runs no statement, and each version answers its stored
// bytes.
//
// It notes each version whose row takes its time from this transaction (firstStatedOn), for the
// carry of R14 and the version's artifact.digest its caller runs once the rows stand
// (carryFirstStated), and marks tree_mismatch on the row of each version a pass of it found its
// tree does not render as (recordTreeMismatch, queueTreeMismatch), which takes no time, no seq and
// no digest.
func (l *Ledger) writeStatedRenders(ctx context.Context) error {
	tx := l.phaseTx()
	renders, unrecorded, err := l.statedRenders(ctx, tx)
	if err != nil {
		return err
	}
	if len(renders)+len(unrecorded)+len(l.mismatched) == 0 {
		return nil
	}
	return store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		for _, render := range renders {
			queued, err := queueVersionRender(b, render.version.artifactID, render.version.number, render.record)
			if err != nil {
				return err
			}
			l.firstStatedOn(queued, render.version, render.record.Digest)
		}
		for _, version := range unrecorded {
			l.firstStatedOn(queueVersionRenderCut(b, version, l.covered[version].issue, false), version, "")
		}
		for _, version := range l.mismatched {
			queueTreeMismatch(b, version)
		}
		return nil
	})
}

// firstStatedOn notes version among the versions whose row took its time from this transaction
// (firstStated) once queued, the statement that writes its row (queueVersionRender,
// queueVersionRenderCut), has run and written it: a row it inserted, or one that held no time and
// no tree_mismatch, which it updated. A row that held a time keeps it, and the statement writes
// nothing of it. digest is the record digest the statement writes on the row, "" for none.
func (l *Ledger) firstStatedOn(queued store.Queued, version statedVersion, digest string) {
	queued.Exec(func(tag pgconn.CommandTag) error {
		if tag.RowsAffected() == 1 {
			l.firstStated = append(l.firstStated, firstStatedVersion{version: version, digest: digest})
		}
		return nil
	})
}

// firstStatedVersion is a version whose version_renders row took its time from a transaction's
// write phase (Ledger.firstStated), with the record digest that row then holds: its record's, which
// the pass stated (queueVersionRender), or "" for a version no query's record covers, whose row
// holds none (queueVersionRenderCut, which writes no digest and takes only a row that holds no
// time, which holds no digest either). No statement of the transaction writes the digest of such a
// row again before the carry reads it (carryFirstStated): the tree_mismatch mark takes only a row
// that holds no time (queueTreeMismatch), and the fill a row that owes its digest.
type firstStatedVersion struct {
	version statedVersion
	digest  string
}

// statedRender is a version a pass of the transaction stated that a query's record covers, with
// that record as the fill read it.
type statedRender struct {
	version statedVersion
	record  QueryRecord
}

// statedRenders reads, through tx, the record of each version a pass of the ledger's transaction
// stated that a query's record covers (covered, readStatedDocuments), once a version, in the order
// the passes stated them: every record at one cut, each issue's tree walked once (cutRecords); and
// it answers beside them each stated version that renders from the tree with no record, once. It
// reads no version_renders row, and nothing where no stated version is covered by a record.
func (l *Ledger) statedRenders(ctx context.Context, tx pgx.Tx) ([]statedRender, []statedVersion, error) {
	var records *cutRecords
	var renders []statedRender
	var unrecorded []statedVersion
	written := map[statedVersion]bool{}
	for _, version := range l.stated {
		of, held := l.covered[version]
		if !held || written[version] {
			continue
		}
		written[version] = true
		if of.query == "" {
			unrecorded = append(unrecorded, version)
			continue
		}
		if records == nil {
			cut, err := refs.HeadCut(ctx, tx)
			if err != nil {
				return nil, nil, err
			}
			records = &cutRecords{cut: cut}
		}
		record, err := records.record(ctx, tx, of)
		if err != nil {
			return nil, nil, err
		}
		renders = append(renders, statedRender{version: version, record: record})
	}
	return renders, unrecorded, nil
}

// versionRenderAt renders the document artifactID as of at for the census of the rendered
// versions: RenderAt's markdown, as the server reads the store.
func versionRenderAt(ctx context.Context, q graphstore.Queryer, artifactID string, at time.Time) (string, error) {
	rendering, err := RenderAt(ctx, q, model.ServerReader, artifactID, at)
	return rendering.Markdown, err
}

// ReadVersionRenderCensus reads, through q, what the census of `census --store` prints of the
// versions version_renders holds (graphcensus.VersionRenderCensus): each one's stored markdown
// held to a fresh render of the tree as of the time its row records, which only docs renders.
func ReadVersionRenderCensus(ctx context.Context, q graphstore.Queryer) (graphcensus.VersionRenderCensus, error) {
	return graphcensus.CompareVersionRenders(ctx, q, versionRenderAt)
}
