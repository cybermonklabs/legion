package decisionread

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

type Node struct{ Kind, ID string }

func TextSum(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

func Decisions(ctx context.Context, q store.Queryer, who model.Actor, nodes []Node) ([]displaymodel.Decision, error) {
	decisions := []displaymodel.Decision{}
	if len(nodes) == 0 {
		return decisions, nil
	}
	kinds, ids := make([]string, len(nodes)), make([]string, len(nodes))
	for index, node := range nodes {
		kinds[index], ids[index] = node.Kind, node.ID
	}
	held, err := readNodes(ctx, q, who, kinds, ids)
	if err != nil {
		return nil, err
	}
	facts, err := readFacts(ctx, q, kinds, ids)
	if err != nil {
		return nil, err
	}
	links, err := readLinks(ctx, q, who, kinds, ids)
	if err != nil {
		return nil, err
	}
	versions := &walker{q: q, versions: map[versionKey]versionRead{}}
	var stood []staleBasis
	for index := range nodes {
		node, found := held[index]
		if !found || !node.isDecision() {
			continue
		}
		decision, basis, err := node.decision(ctx, versions, facts[index], links[index])
		if versions.err != nil {
			return nil, versions.err
		}
		if err != nil {
			slog.Warn("dispatch: a decision whose stored value does not parse is left out of the read",
				"kind", node.kind, "node", node.id, "err", err)
			continue
		}
		decisions = append(decisions, decision)
		stood = append(stood, basis)
	}
	if err := markStale(ctx, q, versions, decisions, stood); err != nil {
		return nil, err
	}
	return decisions, nil
}

type staleBasis struct {
	artifactID, blockID string
	isType              func(blockType string) bool
	words               string
	held                bool
}

func markStale(ctx context.Context, q store.Queryer, versions *walker, decisions []displaymodel.Decision, stood []staleBasis) error {
	type waiting struct{ decision, link int }
	var asked []waiting
	var documents []string
	var times []time.Time
	for index := range decisions {
		if !stood[index].held {
			continue
		}
		for at, link := range decisions[index].Links {
			if link.TextChangedAt == nil || link.CreatedVersion <= 0 {
				continue
			}
			if same, read := versions.sameWords(ctx, stood[index], link.CreatedVersion); !read || same {
				continue
			}
			asked = append(asked, waiting{index, at})
			documents, times = append(documents, stood[index].artifactID), append(times, *link.TextChangedAt)
		}
	}
	if versions.err != nil {
		return versions.err
	}
	if len(asked) == 0 {
		return nil
	}
	rows, err := q.Query(ctx, `
		select w.n, (select max(v.number) from artifact_versions v
		             where v.artifact_id = w.artifact_id::uuid and v.created_at <= w.at)
		from unnest($1::text[], $2::timestamptz[]) with ordinality as w (artifact_id, at, n)
	`, documents, times)
	if err != nil {
		return fmt.Errorf("read the versions of the decisions' documents when their links' targets changed: %w", err)
	}
	defer rows.Close()
	standing := make([]int, len(asked))
	for rows.Next() {
		var n int64
		var number *int
		if err := rows.Scan(&n, &number); err != nil {
			return fmt.Errorf("read the version a decision's document stood at: %w", err)
		}
		if number != nil {
			standing[n-1] = *number
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read the versions of the decisions' documents when their links' targets changed: %w", err)
	}
	for at, pending := range asked {
		stale := &decisions[pending.decision].Links[pending.link].Stale
		if standing[at] == 0 {
			*stale = true
			continue
		}
		same, read := versions.sameWords(ctx, stood[pending.decision], standing[at])
		*stale = read && !same
	}
	return versions.err
}

type heldNode struct {
	kind, id, supertag, state string

	document                               bool
	artifactID, refKey, slug, artifactKind string
	issueKey, project, session             *string
	primary                                bool
	question, askIssue                     *string
	blockID                                string
	rowVersion                             *int
	texts                                  []storedText
	indexed                                []int32
	latest                                 int
	owed                                   bool
	keptVersion                            *int
}

var nodesRead = `
	select w.n, g.kind, g.id, g.supertag, g.state,
	       doc.id is not null, coalesce(doc.id::text, ''), coalesce(doc.ref_key, ''), coalesce(doc.slug, ''),
	       coalesce(doc.kind, ''), doc.issue_key, doc.project_key, doc.session_id, coalesce(doc.is_primary, false),
	       q.question, q.issue_key, coalesce(place.block_id, ''),
	       row.changed_version,
	       (select json_agg(json_build_object('version', x.version, 'text', x.text, 'at', v.created_at) order by x.version desc)
	        from document_block_history x
	        left join artifact_versions v on v.artifact_id = x.artifact_id and v.number = x.version
	        where x.artifact_id = doc.id and x.block_id = place.block_id),
	       (select array_agg(i.version order by i.version desc) from document_indexed_versions i where i.artifact_id = doc.id),
	       coalesce((select max(v.number) from artifact_versions v where v.artifact_id = doc.id), 0),
	       doc.id is not null and not exists (
	         select 1 from document_block_versions b where b.artifact_id = doc.id and b.version is not null),
	       (select k.changed_version from decision_keeps k
	        where g.kind = '` + refs.BlockNodeKind + `' and k.artifact_id = doc.id and k.block_id = place.block_id)
	from unnest($1::text[], $2::text[]) with ordinality as w (kind, id, n)
	join graph_nodes g on g.kind = w.kind and g.id = w.id and ` + refs.VisibleRow("g", "$3") + `
	left join ` + askrows.Judged(askrows.ID, askrows.Question, askrows.IssueKey, askrows.BlockID, askrows.BlockArtifactID) + ` q on g.kind = '` + graphstore.KindAsk + `'
		and q.id = case when g.id ~* '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then g.id::uuid end
	left join lateral (
		select a.* from artifacts a where g.kind = '` + graphstore.KindAsk + `' and a.id = q.block_artifact_id
		union all
		select a.* from artifacts a where g.kind = '` + refs.BlockNodeKind + `' and a.ref_key = split_part(g.id, '#', 1)
	) doc on true
	left join lateral (
		select b.artifact_id, b.block_id, b.changed_version from document_blocks b
		where g.kind = '` + refs.BlockNodeKind + `' and b.node_kind = '` + refs.BlockNodeKind + `' and b.node_address = g.id
		union all
		select b.artifact_id, b.block_id, b.changed_version from document_blocks b
		where g.kind = '` + graphstore.KindAsk + `' and b.artifact_id = q.block_artifact_id and b.block_id = q.block_id and b.type = any($4::text[])
	) row on true
	left join lateral (
		select coalesce(row.block_id, case when g.kind = '` + graphstore.KindAsk + `' then q.block_id
		                                   else substr(g.id, length(doc.ref_key) + 2) end) as block_id
	) place on doc.id is not null
	order by w.n`

type storedText struct {
	Version int        `json:"version"`
	Text    *string    `json:"text"`
	At      *time.Time `json:"at"`
}

func readNodes(ctx context.Context, q store.Queryer, who model.Actor, kinds, ids []string) (map[int]heldNode, error) {
	rows, err := q.Query(ctx, nodesRead, kinds, ids, refs.VisibilityArg(who), pmdoc.WaitingTypes())
	if err != nil {
		return nil, fmt.Errorf("read the decision nodes: %w", err)
	}
	defer rows.Close()
	held := map[int]heldNode{}
	for rows.Next() {
		var n int64
		var node heldNode
		var texts []byte
		if err := rows.Scan(&n, &node.kind, &node.id, &node.supertag, &node.state,
			&node.document, &node.artifactID, &node.refKey, &node.slug, &node.artifactKind,
			&node.issueKey, &node.project, &node.session, &node.primary,
			&node.question, &node.askIssue, &node.blockID, &node.rowVersion, &texts,
			&node.indexed, &node.latest, &node.owed, &node.keptVersion); err != nil {
			return nil, fmt.Errorf("read a decision node: %w", err)
		}
		if texts != nil {
			if err := json.Unmarshal(texts, &node.texts); err != nil {
				return nil, fmt.Errorf("read the recorded texts of %s %s: %w", node.kind, node.id, err)
			}
		}
		held[int(n)-1] = node
	}
	return held, rows.Err()
}

type fact struct {
	kind, toKind, toID string
	at                 time.Time
	seq                int64
}

var factKinds = []string{graphstore.TupleDecidedBy, graphstore.TupleFromAsk, graphstore.TupleKeptBy, refs.ValueKeptTextSum, refs.ValueReplaced, refs.ValueUncertainty}

func readFacts(ctx context.Context, q store.Queryer, kinds, ids []string) (map[int][]fact, error) {
	rows, err := q.Query(ctx, `
		select w.n, f.kind, f.to_kind, f.to_id, f.at, f.seq
		from unnest($1::text[], $2::text[]) with ordinality as w (kind, id, n)
		cross join lateral (`+graphstore.CurrentTupleRead(
		`t.kind, t.to_kind, case when t.to_kind = '`+graphstore.KindValue+`' then '' else t.to_id end`,
		`t.kind, t.to_kind, t.to_id, t.at, t.seq, t.asserted`,
		`t.from_kind = w.kind and t.from_id = w.id and t.kind = any($3::text[])`)+`
		) f
		where f.asserted
		order by w.n, f.kind, f.seq
	`, kinds, ids, factKinds)
	if err != nil {
		return nil, fmt.Errorf("read the decision nodes' values: %w", err)
	}
	defer rows.Close()
	facts := map[int][]fact{}
	for rows.Next() {
		var n int64
		var held fact
		if err := rows.Scan(&n, &held.kind, &held.toKind, &held.toID, &held.at, &held.seq); err != nil {
			return nil, fmt.Errorf("read a decision node's value: %w", err)
		}
		facts[int(n)-1] = append(facts[int(n)-1], held)
	}
	return facts, rows.Err()
}

func readLinks(ctx context.Context, q store.Queryer, who model.Actor, kinds, ids []string) (map[int][]displaymodel.DecisionLink, error) {
	rows, err := q.Query(ctx, `
		select w.n, s.to_id, s.at, s.source_event,
		       coalesce(target.block_id, ''), coalesce(target.excerpt, ''), target.changed_version, target_version.created_at,
		       `+versionEventRead("doc", "target.changed_version")+`,
		       doc.id::text, coalesce(doc.ref_key, ''), coalesce(doc.slug, ''), coalesce(doc.kind, ''),
		       doc.issue_key, doc.project_key, doc.session_id, coalesce(doc.is_primary, false),
		       coalesce((select r.created_version from block_refs r
		                 where r.node_kind = w.kind and r.node_address = w.id and r.kind = '`+graphstore.TupleShaped+`'
		                   and r.to_kind = '`+refs.BlockNodeKind+`' and r.to_id = s.to_id
		                 order by r.created_version limit 1), 0)
		from unnest($1::text[], $2::text[]) with ordinality as w (kind, id, n)
		cross join lateral (`+graphstore.CurrentTupleRead(`t.to_kind, t.to_id`,
		`t.to_kind, t.to_id, t.at, t.source_event, t.asserted`,
		`t.from_kind = w.kind and t.from_id = w.id and t.kind = '`+graphstore.TupleShaped+`' and t.to_kind <> '`+graphstore.KindValue+`'`)+`
		) s
		left join artifacts doc on doc.ref_key = split_part(s.to_id, '#', 1)
		left join document_blocks target on target.node_kind = '`+refs.BlockNodeKind+`' and target.node_address = s.to_id
		left join artifact_versions target_version on target_version.artifact_id = target.artifact_id
			and target_version.number = target.changed_version
		where s.asserted and s.to_kind = '`+refs.BlockNodeKind+`' and `+refs.VisibleKind(refs.BlockNodeKind, "s.to_id", "$3")+`
		  and not exists (select 1 from artifact_deletions doc_deletion where doc_deletion.artifact_id = doc.id and doc_deletion.deleted_at is not null)
		order by w.n, s.to_id
	`, kinds, ids, refs.VisibilityArg(who))
	if err != nil {
		return nil, fmt.Errorf("read the decision nodes' shaped links: %w", err)
	}
	defer rows.Close()
	links := map[int][]displaymodel.DecisionLink{}
	for rows.Next() {
		var n int64
		var address string
		var event int64
		var link displaymodel.DecisionLink
		var changedVersion *int
		var changedEvent *int64
		var document *string
		var refKey, slug, artifactKind string
		var issueKey, project, session *string
		var primary bool
		if err := rows.Scan(&n, &address, &link.CreatedAt, &event,
			&link.To.BlockID, &link.To.Text, &changedVersion, &link.TextChangedAt, &changedEvent,
			&document, &refKey, &slug, &artifactKind, &issueKey, &project, &session, &primary,
			&link.CreatedVersion); err != nil {
			return nil, fmt.Errorf("read a decision node's shaped link: %w", err)
		}
		link.To.Kind, link.To.ID = refs.BlockNodeKind, address
		if link.To.BlockID == "" && document != nil {
			link.To.BlockID = strings.TrimPrefix(address, refKey+"#")
		}
		if document != nil {
			link.ToArtifactID = *document
			link.To.Document = refs.ArtifactRef(issueKey, stringOf(project), session, slug, artifactKind, primary)
			link.To.Ref = refs.BlockRef(link.To.Document, link.To.BlockID)
		}
		if changedVersion != nil {
			link.To.ChangedVersion = *changedVersion
		}
		if event != graphstore.NoEvent {
			link.Event = &event
		}
		if changedEvent != nil && *changedEvent != graphstore.NoEvent {
			link.TextChangedEvent = changedEvent
		}
		link.ChangedSinceTie = textChangedAfterTie(link)
		links[int(n)-1] = append(links[int(n)-1], link)
	}
	return links, rows.Err()
}

const RequirementType = "no-requirement"

func Citations(ctx context.Context, q store.Queryer, who model.Actor, asks []string) (map[string][]displaymodel.DecisionLink, error) {
	cited := map[string][]displaymodel.DecisionLink{}
	if len(asks) == 0 {
		return cited, nil
	}
	rows, err := q.Query(ctx, `
		select r.to_id, r.node_address, r.block_id, r.created_version, r.created_at,
		       coalesce(target.excerpt, ''), target.changed_version,
		       doc.id::text, coalesce(doc.ref_key, ''), coalesce(doc.slug, ''), coalesce(doc.kind, ''),
		       doc.issue_key, doc.project_key, doc.session_id, coalesce(doc.is_primary, false)
		from unnest($1::text[]) as w (id)
		join block_refs r on r.to_kind = '`+graphstore.KindAsk+`' and r.to_id = w.id
			and r.kind = '`+graphstore.LinkMentions.String()+`' and r.node_kind = '`+refs.BlockNodeKind+`'
		join document_blocks target on target.node_kind = r.node_kind and target.node_address = r.node_address
			and target.type = '`+RequirementType+`'
		join artifacts doc on doc.id = r.artifact_id
		where `+refs.VisibleKind(refs.BlockNodeKind, "r.node_address", "$2")+`
		  and not exists (select 1 from artifact_deletions doc_deletion where doc_deletion.artifact_id = doc.id and doc_deletion.deleted_at is not null)
		order by r.to_id, doc.ref_key, r.block_id
	`, asks, refs.VisibilityArg(who))
	if err != nil {
		return nil, fmt.Errorf("read the requirement blocks that cite the asks: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var ask, address string
		var link displaymodel.DecisionLink
		var changedVersion *int
		var refKey, slug, artifactKind string
		var issueKey, project, session *string
		var primary bool
		if err := rows.Scan(&ask, &address, &link.To.BlockID, &link.CreatedVersion, &link.CreatedAt,
			&link.To.Text, &changedVersion,
			&link.ToArtifactID, &refKey, &slug, &artifactKind, &issueKey, &project, &session, &primary); err != nil {
			return nil, fmt.Errorf("read a requirement block that cites an ask: %w", err)
		}
		link.To.Kind, link.To.ID = refs.BlockNodeKind, address
		link.To.Document = refs.ArtifactRef(issueKey, stringOf(project), session, slug, artifactKind, primary)
		link.To.Ref = refs.BlockRef(link.To.Document, link.To.BlockID)
		if changedVersion != nil {
			link.To.ChangedVersion = *changedVersion
		}
		cited[ask] = append(cited[ask], link)
	}
	return cited, rows.Err()
}

func versionEventRead(doc, number string) string {
	return `(select e.id from events e
		        where (e.issue_key = ` + doc + `.issue_key or e.artifact_id = ` + doc + `.id)
		          and (e.type = 'artifact.version' and e.payload->>'artifact_id' = ` + doc + `.id::text
		               and e.payload->'version'->>'number' = ` + number + `::text
		               or ` + number + ` = 1 and e.type = 'artifact.created' and e.payload->'artifact'->>'id' = ` + doc + `.id::text
		               or ` + number + ` = 1 and e.type = 'issue.created' and e.issue_key = ` + doc + `.issue_key and ` + doc + `.is_primary)
		        order by e.id desc limit 1)`
}

func textChangedAfterTie(link displaymodel.DecisionLink) bool {
	if link.TextChangedAt == nil {
		return false
	}
	if link.Event != nil && link.TextChangedEvent != nil {
		return *link.TextChangedEvent > *link.Event
	}
	return link.TextChangedAt.After(link.CreatedAt)
}

func (node heldNode) isDecision() bool {
	return node.kind == graphstore.KindAsk && node.question != nil ||
		node.kind == refs.BlockNodeKind && node.supertag == refs.DecisionSupertag && node.state != graphstore.StateGone
}

func (node heldNode) decision(ctx context.Context, versions *walker, facts []fact, links []displaymodel.DecisionLink) (displaymodel.Decision, staleBasis, error) {
	decision := displaymodel.Decision{
		NodeKind: node.kind, NodeID: node.id,
		BlockID: node.blockID, Asks: []string{}, Links: links,
	}
	basis := staleBasis{artifactID: node.artifactID, blockID: node.blockID}
	if decision.Links == nil {
		decision.Links = []displaymodel.DecisionLink{}
	}
	for index := range decision.Links {
		decision.Links[index].FromBlock = node.blockID
	}
	documentRef := ""
	if node.document {
		documentRef = refs.ArtifactRef(node.issueKey, stringOf(node.project), node.session, node.slug, node.artifactKind, node.primary)
	}
	if node.kind == graphstore.KindAsk {
		decision.Kind = "person"
		decision.Text, decision.Heading = *node.question, *node.question
		decision.Asks = []string{node.id}
		switch {
		case node.askIssue != nil:
			decision.Ref = "dispatch://" + *node.askIssue + "/ask/" + node.id
		case documentRef != "":
			decision.Ref = documentRef + "/ask/" + node.id
		}
		basis.isType = pmdoc.TypeWaitsOnPerson
		changed, err := versions.changed(ctx, node, pmdoc.TypeWaitsOnPerson)
		switch {
		case err != nil && !errors.Is(err, errUnreadable):
			return displaymodel.Decision{}, staleBasis{}, err
		case err != nil && node.rowVersion != nil:
			decision.ChangedVersion = *node.rowVersion
		case err == nil:
			decision.ChangedVersion, decision.ChangedAt = changed.version, changed.at
			basis.words, basis.held = changed.words, changed.block != nil
		}
	} else {
		decision.Kind = "agent"
		decision.Ref = refs.BlockRef(documentRef, node.blockID)
		basis.isType = isDecisionType
		changed, err := versions.changed(ctx, node, isDecisionType)
		if err != nil {
			return displaymodel.Decision{}, staleBasis{}, err
		}
		if changed.block != nil {
			decision.Text = changed.words
			content, _ := pmdoc.TypedContent(changed.block)
			for _, child := range content {
				if heading := plainText(child); heading != "" {
					decision.Heading = heading
					break
				}
			}
		}
		decision.ChangedVersion, decision.ChangedAt = changed.version, changed.at
		basis.words, basis.held = changed.words, changed.block != nil
	}
	decision.TextSHA256 = TextSum(decision.Text)
	var kept, decider *fact
	keptSum, keptSumHeld := "", false
	for index, held := range facts {
		switch held.kind {
		case graphstore.TupleFromAsk:
			if held.toKind == graphstore.KindAsk {
				decision.Asks = append(decision.Asks, held.toID)
			}
		case graphstore.TupleDecidedBy:
			if decider == nil || held.seq > decider.seq {
				decider = &facts[index]
			}
		case graphstore.TupleKeptBy:
			if kept == nil || held.seq > kept.seq {
				kept = &facts[index]
			}
		case refs.ValueKeptTextSum:
			keptSum, keptSumHeld = held.toID, true
		case refs.ValueReplaced:
			switch held.toID {
			case "true":
				decision.Replaced = true
			case "false":
			default:
				return displaymodel.Decision{}, staleBasis{}, fmt.Errorf("replaced holds %q, which is no bool", held.toID)
			}
		case refs.ValueUncertainty:
			switch held.toID {
			case "low", "medium":
			case "high":
				decision.Unsure = true
			default:
				return displaymodel.Decision{}, staleBasis{}, fmt.Errorf("uncertainty holds %q, which is none of low, medium and high", held.toID)
			}
		}
	}
	if decision.Kind == "agent" && kept != nil && keptSumHeld {
		decision.Kept = &model.DecisionKeep{
			ArtifactID: node.artifactID, BlockID: node.blockID, KeptBy: kept.toID, KeptAt: kept.at, TextSHA256: keptSum,
		}
		if node.keptVersion != nil {
			decision.Kept.ChangedVersion = *node.keptVersion
		}
	}
	decidedByPerson := decider != nil && decider.toKind == graphstore.KindPerson
	decision.WaitingReview = decision.Kind == "agent" && !decidedByPerson && !decision.Replaced &&
		(decision.Kept == nil || decision.Kept.TextSHA256 != decision.TextSHA256)
	return decision, basis, nil
}

func isDecisionType(blockType string) bool { return blockType == refs.DecisionSupertag }

var errUnreadable = errors.New("the text does not read back")

type walker struct {
	q        store.Queryer
	versions map[versionKey]versionRead
	err      error
}

type versionKey struct {
	artifactID string
	number     int
}

type versionRead struct {
	tree       *pmdoc.Node
	at         *time.Time
	unreadable bool
}

func (w *walker) version(ctx context.Context, artifactID string, number int) versionRead {
	key := versionKey{artifactID: artifactID, number: number}
	if read, held := w.versions[key]; held || w.err != nil {
		return read
	}
	read := versionRead{}
	metadata, stored, err := versions.Version(ctx, w.q, artifactID, number)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
	case err != nil:
		w.err = fmt.Errorf("read version %d of %s: %w", number, artifactID, err)
		return read
	default:
		read.at = &metadata.CreatedAt
		if !stored.File {
			if tree, err := stored.Tree(); err == nil {
				read.tree = tree
			} else {
				read.unreadable = true
			}
		}
	}
	w.versions[key] = read
	return read
}

func (w *walker) sameWords(ctx context.Context, basis staleBasis, number int) (same, read bool) {
	version := w.version(ctx, basis.artifactID, number)
	if version.tree == nil {
		return false, false
	}
	words, _, held := blockWords(version.tree, basis.isType, basis.blockID)
	return held && words == basis.words, true
}

type changedWords struct {
	words   string
	block   *pmdoc.Node
	version int
	at      *time.Time
}

func (w *walker) changed(ctx context.Context, node heldNode, isType func(blockType string) bool) (changedWords, error) {
	var answer changedWords
	if !node.document || node.latest == 0 {
		return answer, nil
	}
	lastRecorded := 0
	if len(node.indexed) > 0 {
		lastRecorded = int(node.indexed[0])
	}
	rowAt := func(n int) int {
		for index, text := range node.texts {
			if text.Version <= n {
				return index
			}
		}
		return -1
	}
	fromMarkdown := func(n int) (string, *pmdoc.Node, bool, *time.Time, bool) {
		read := w.version(ctx, node.artifactID, n)
		if read.tree == nil {
			return "", nil, false, read.at, read.unreadable
		}
		words, block, held := blockWords(read.tree, isType, node.blockID)
		return words, block, held, read.at, false
	}
	fromRow := func(row int) (string, *pmdoc.Node, bool, bool) {
		text := node.texts[row].Text
		if text == nil {
			return "", nil, false, false
		}
		tree, err := pmdoc.ParseRendering(pmdoc.PieceMarkdown(*text))
		if err != nil {
			return "", nil, false, true
		}
		words, block, held := blockWords(tree, isType, node.blockID)
		return words, block, held, false
	}
	back := func(version, below int) bool {
		for n := version - 1; n > below; n-- {
			words, _, held, at, _ := fromMarkdown(n)
			if w.err != nil || !held || words != answer.words {
				return false
			}
			answer.version, answer.at = n, at
		}
		return true
	}
	var row int
	if node.owed {
		words, block, held, at, unreadable := fromMarkdown(node.latest)
		if unreadable {
			return answer, fmt.Errorf("version %d of block %q: %w", node.latest, node.blockID, errUnreadable)
		}
		if w.err != nil || !held {
			return answer, w.err
		}
		answer = changedWords{words: words, block: block, version: node.latest, at: at}
		if !back(node.latest, lastRecorded) || lastRecorded == 0 {
			return answer, w.err
		}
		if row = rowAt(lastRecorded); row < 0 {
			return answer, nil
		}
		if words, _, held, _ := fromRow(row); !held || words != answer.words {
			return answer, nil
		}
		answer.version, answer.at = node.texts[row].Version, node.texts[row].At
	} else {
		if len(node.texts) == 0 {
			return answer, nil
		}
		row = 0
		words, block, held, unreadable := fromRow(row)
		if unreadable {
			return answer, fmt.Errorf("the recorded text of block %q: %w", node.blockID, errUnreadable)
		}
		if !held {
			return answer, nil
		}
		answer = changedWords{words: words, block: block, version: node.texts[row].Version, at: node.texts[row].At}
	}
	for {
		version := node.texts[row].Version
		below := 0
		for _, recordedVersion := range node.indexed {
			if int(recordedVersion) < version {
				below = int(recordedVersion)
				break
			}
		}
		if !back(version, below) || below == 0 {
			return answer, w.err
		}
		next := rowAt(below)
		if next < 0 {
			return answer, nil
		}
		if words, _, held, _ := fromRow(next); !held || words != answer.words {
			return answer, nil
		}
		answer.version, answer.at = node.texts[next].Version, node.texts[next].At
		row = next
	}
}

func blockWords(tree *pmdoc.Node, isType func(blockType string) bool, blockID string) (string, *pmdoc.Node, bool) {
	var found *pmdoc.Node
	pmdoc.Walk(tree, func(block *pmdoc.Node) bool {
		if isType(block.Type) && refs.TypedBlockID(block) == blockID {
			found = block
		}
		return found == nil
	})
	if found == nil {
		return "", nil, false
	}
	words, err := ownWords(found)
	if err != nil {
		return "", nil, false
	}
	return words, found, true
}

func ownWords(block *pmdoc.Node) (string, error) {
	if pmdoc.TypeWaitsOnPerson(block.Type) {
		content, _ := pmdoc.TypedContent(block)
		return pmdoc.Render(&pmdoc.Node{Type: "doc", Children: content})
	}
	attributes, _ := pmdoc.BlockTypeAttributes(block.Type)
	own := *block
	own.Attrs.Block = make(pmdoc.BlockValues, len(block.Attrs.Block))
	for name, value := range block.Attrs.Block {
		if attribute := attributes.Get(name); attribute.Server && attribute.InMarkdown() {
			continue
		}
		own.Attrs.Block[name] = value
	}
	return refs.DecisionWords(&own)
}

func plainText(node *pmdoc.Node) string {
	var words []string
	pmdoc.Walk(node, func(child *pmdoc.Node) bool {
		if child.Text != "" {
			words = append(words, child.Text)
		}
		return true
	})
	return strings.Join(strings.Fields(strings.Join(words, " ")), " ")
}

func stringOf(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}
