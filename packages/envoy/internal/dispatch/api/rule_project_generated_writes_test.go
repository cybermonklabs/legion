package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type ruleProjectWriteFields map[string]map[string]map[string]json.RawMessage

type ruleProjectDocumentState struct {
	Tree     json.RawMessage `json:"tree"`
	Markdown string          `json:"markdown"`
	Marks    map[string]any  `json:"marks"`
	tree     *pmdoc.Node
	token    string
}

type ruleProjectUpdateRow struct {
	Artifact string `json:"artifact_id"`
	Version  int64  `json:"version"`
	Update   string `json:"update"`
	raw      json.RawMessage
}

func ruleProjectWriteJSON(value any) json.RawMessage {
	encoded, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	return encoded
}

func (g *ruleProjectGenerated) primeBlockIDs(raw json.RawMessage) {
	var value any
	if json.Unmarshal(raw, &value) != nil {
		return
	}
	var keepTree func(*pmdoc.Node)
	keepTree = func(node *pmdoc.Node) {
		if id := node.ID(); id != "" {
			g.ids[id] = id
		}
		for _, child := range node.Children {
			keepTree(child)
		}
	}
	var walk func(any)
	walk = func(value any) {
		switch value := value.(type) {
		case map[string]any:
			for key, child := range value {
				if text, ok := child.(string); ok {
					switch key {
					case "block_id", "blockId", "source_block_id":
						if text != "" {
							g.ids[text] = text
						}
					case "markdown", "spec":
						keepTree(pmdoc.ReadForDisplay(text, pmdoc.DisplayVersion))
					case "doc_update_row":
						if g.xids == nil {
							g.xids = map[string]string{}
						}
						encoded := string(ruleProjectWriteJSON(text))
						g.xids[encoded] = encoded
					}
				}
				walk(child)
			}
		case []any:
			for _, child := range value {
				walk(child)
			}
		}
	}
	walk(value)
}

func (g *ruleProjectGenerated) writeField(table string, row json.RawMessage, column string, value json.RawMessage) {
	if g.writes == nil {
		g.writes = ruleProjectWriteFields{}
	}
	if g.writes[table] == nil {
		g.writes[table] = map[string]map[string]json.RawMessage{}
	}
	if g.writes[table][string(row)] == nil {
		g.writes[table][string(row)] = map[string]json.RawMessage{}
	}
	g.writes[table][string(row)][column] = value
}

func ruleProjectUpdateKey(row ruleProjectUpdateRow) string {
	return row.Artifact + "/" + strconv.FormatInt(row.Version, 10)
}

func ruleProjectUpdateRows(rows []json.RawMessage) ([]ruleProjectUpdateRow, error) {
	updates := make([]ruleProjectUpdateRow, 0, len(rows))
	seen := map[string]bool{}
	for _, raw := range rows {
		var row ruleProjectUpdateRow
		if err := json.Unmarshal(raw, &row); err != nil {
			return nil, err
		}
		key := ruleProjectUpdateKey(row)
		if row.Artifact == "" || row.Version <= 0 || seen[key] {
			return nil, fmt.Errorf("invalid or repeated document update key %q", key)
		}
		seen[key], row.raw = true, raw
		updates = append(updates, row)
	}
	slices.SortFunc(updates, func(a, b ruleProjectUpdateRow) int {
		if order := strings.Compare(a.Artifact, b.Artifact); order != 0 {
			return order
		}
		if a.Version < b.Version {
			return -1
		}
		if a.Version > b.Version {
			return 1
		}
		return 0
	})
	return updates, nil
}

func ruleProjectBytea(encoded json.RawMessage) ([]byte, error) {
	var text string
	if err := json.Unmarshal(encoded, &text); err != nil {
		return nil, err
	}
	if !strings.HasPrefix(text, `\x`) {
		return nil, fmt.Errorf("bytea has no hex prefix")
	}
	return hex.DecodeString(text[2:])
}

func ruleProjectReadDocument(doc *crdt.Doc) (ruleProjectDocumentState, error) {
	tree, err := pmdoc.Read(doc.GetXmlFragment("prosemirror"))
	if err != nil {
		return ruleProjectDocumentState{}, err
	}
	encoded, err := tree.JSON()
	if err != nil {
		return ruleProjectDocumentState{}, err
	}
	markdown, err := pmdoc.Render(tree)
	if err != nil {
		return ruleProjectDocumentState{}, err
	}
	token, err := tree.TokenJSON()
	if err != nil {
		return ruleProjectDocumentState{}, err
	}
	sum := sha256.Sum256(token)
	return ruleProjectDocumentState{
		Tree: encoded, Markdown: markdown, Marks: doc.GetMap("marks").Entries(),
		tree: tree, token: "sha256:" + hex.EncodeToString(sum[:]),
	}, nil
}

func (g *ruleProjectGenerated) documentBlocks(tree *pmdoc.Node) error {
	if repairs := pmdoc.BlockIDRepairCount(tree); repairs != 0 {
		return fmt.Errorf("new document state needs %d block identity repairs", repairs)
	}
	seen := map[string]bool{}
	var walk func(*pmdoc.Node) error
	walk = func(node *pmdoc.Node) error {
		if id := node.ID(); id != "" {
			if seen[id] {
				return fmt.Errorf("document repeats block identity %q", id)
			}
			seen[id] = true
			if _, known := g.ids[id]; !known {
				g.blocks++
				g.ids[id] = fmt.Sprintf("<block:%d>", g.blocks)
			}
		}
		for _, child := range node.Children {
			if err := walk(child); err != nil {
				return err
			}
		}
		return nil
	}
	return walk(tree)
}

func (g *ruleProjectGenerated) documentToken(tree *pmdoc.Node) (string, error) {
	encoded, err := tree.TokenJSON()
	if err != nil {
		return "", err
	}
	actual := sha256.Sum256(encoded)
	canonical := sha256.Sum256([]byte(g.text(string(encoded))))
	token := "sha256:" + hex.EncodeToString(actual[:])
	value := "sha256:" + hex.EncodeToString(canonical[:])
	if g.tokens == nil {
		g.tokens = map[string]string{}
	}
	g.tokens[token] = value
	return value, nil
}

func (g *ruleProjectGenerated) responseTokens(response []byte, states map[string]ruleProjectDocumentState) error {
	if len(states) == 0 {
		return nil
	}
	blocks := map[string]bool{}
	for _, key := range slices.Sorted(maps.Keys(states)) {
		var walk func(*pmdoc.Node) error
		walk = func(node *pmdoc.Node) error {
			if id := node.ID(); id != "" {
				blocks[id] = true
			}
			if _, err := g.documentToken(node); err != nil {
				return err
			}
			for _, child := range node.Children {
				if err := walk(child); err != nil {
					return err
				}
			}
			return nil
		}
		if err := walk(states[key].tree); err != nil {
			return err
		}
	}
	var value any
	if len(response) == 0 {
		return nil
	}
	if err := json.Unmarshal(response, &value); err != nil {
		return err
	}
	if object, ok := value.(map[string]any); ok {
		if _, edit := object["applied"]; edit {
			if token, held := object["token"].(string); !held || token == "" {
				return fmt.Errorf("HTTP edit response has no document token")
			}
		}
	}
	var walk func(any) error
	walk = func(value any) error {
		switch value := value.(type) {
		case map[string]any:
			for _, key := range slices.Sorted(maps.Keys(value)) {
				if key == "block_id" || key == "blockId" || key == "source_block_id" {
					if id, ok := value[key].(string); ok && id != "" && !blocks[id] && g.ids[id] != id {
						return fmt.Errorf("HTTP block identity does not occur in decoded history")
					}
				}
				if key == "document_token" || key == "token" {
					if value[key] == nil {
						continue
					}
					token, ok := value[key].(string)
					if !ok {
						return fmt.Errorf("HTTP document/block token is not text")
					}
					canonical, verified := g.tokens[token]
					if !verified {
						return fmt.Errorf("HTTP document/block token does not hash a decoded Proof tree")
					}
					if g.opaque == nil {
						g.opaque = map[string]string{}
					}
					g.opaque[key+"="+token] = canonical
				}
				if err := walk(value[key]); err != nil {
					return err
				}
			}
		case []any:
			for _, child := range value {
				if err := walk(child); err != nil {
					return err
				}
			}
		}
		return nil
	}
	return walk(value)
}

func (g *ruleProjectGenerated) documentWrites(seed, after map[string][]json.RawMessage) (map[string]ruleProjectDocumentState, error) {
	g.prime(seed)
	oldRows, err := ruleProjectUpdateRows(seed["doc_updates"])
	if err != nil {
		return nil, err
	}
	old := map[string]ruleProjectUpdateRow{}
	for _, row := range oldRows {
		old[ruleProjectUpdateKey(row)] = row
	}
	updates, err := ruleProjectUpdateRows(after["doc_updates"])
	if err != nil {
		return nil, err
	}
	documentOrder := map[string]string{}
	for _, raw := range after["artifacts"] {
		var row struct {
			ID  string `json:"id"`
			Ref string `json:"ref_key"`
		}
		if err := json.Unmarshal(raw, &row); err != nil {
			return nil, err
		}
		if row.Ref != "" {
			documentOrder[row.ID] = g.text(row.Ref)
		}
	}
	slices.SortStableFunc(updates, func(a, b ruleProjectUpdateRow) int {
		left, right := documentOrder[a.Artifact], documentOrder[b.Artifact]
		if left == "" {
			left = g.ids[a.Artifact]
			if left == "" {
				left = a.Artifact
			}
		}
		if right == "" {
			right = g.ids[b.Artifact]
			if right == "" {
				right = b.Artifact
			}
		}
		return strings.Compare(left, right)
	})
	touched := map[string]bool{}
	for _, row := range updates {
		if previous, exists := old[ruleProjectUpdateKey(row)]; exists {
			if row.Update != previous.Update {
				return nil, fmt.Errorf("seed doc_updates.update changed at %s", ruleProjectUpdateKey(row))
			}
		} else {
			touched[row.Artifact] = true
		}
	}
	states := map[string]ruleProjectDocumentState{}
	var doc *crdt.Doc
	artifact := ""
	for _, row := range updates {
		if !touched[row.Artifact] {
			continue
		}
		if artifact != row.Artifact {
			artifact = row.Artifact
			// A replay must not invent format-cleanup commits that are absent from the stored log.
			doc = crdt.New(crdt.WithMaxPendingItems(docs.MaxUpdateItems()), crdt.WithFormatCleanup(false))
		}
		update, err := ruleProjectBytea(ruleProjectWriteJSON(row.Update))
		if err != nil {
			return nil, fmt.Errorf("decode %s bytea: %w", ruleProjectUpdateKey(row), err)
		}
		if err := crdt.ApplyUpdateV1(doc, update, nil); err != nil {
			return nil, fmt.Errorf("decode %s CRDT update: %w", ruleProjectUpdateKey(row), err)
		}
		state, err := ruleProjectReadDocument(doc)
		if err != nil {
			return nil, fmt.Errorf("read %s Proof tree: %w", ruleProjectUpdateKey(row), err)
		}
		states[ruleProjectUpdateKey(row)] = state
		if _, existed := old[ruleProjectUpdateKey(row)]; existed {
			g.prime(map[string][]json.RawMessage{"document_history": {ruleProjectWriteJSON(state)}})
			continue
		}
		if pending := doc.PendingStats(); pending.Items != 0 || pending.DeleteRanges != 0 {
			return nil, fmt.Errorf("new update %s leaves pending CRDT content: %+v", ruleProjectUpdateKey(row), pending)
		}
		if err := g.documentBlocks(state.tree); err != nil {
			return nil, fmt.Errorf("%s: %w", ruleProjectUpdateKey(row), err)
		}
		if _, err := g.documentToken(state.tree); err != nil {
			return nil, err
		}
		g.writeField("doc_updates", row.raw, "update", ruleProjectWriteJSON(state))
	}
	return states, nil
}

func (g *ruleProjectGenerated) verifiedXID(xid string) json.RawMessage {
	if g.xids == nil {
		g.xids = map[string]string{}
	}
	value := string(ruleProjectWriteJSON(xid))
	if _, known := g.xids[value]; !known {
		g.xids[value] = string(ruleProjectWriteJSON(fmt.Sprintf("<xid:%d>", len(g.xids)+1)))
	}
	return json.RawMessage(g.xids[value])
}

func (g *ruleProjectGenerated) documentRowStamp(stored json.RawMessage, actual string) (json.RawMessage, error) {
	if bytes.Equal(stored, []byte("null")) {
		return stored, nil
	}
	var xid string
	if err := json.Unmarshal(stored, &xid); err != nil {
		return nil, err
	}
	if _, err := strconv.ParseUint(xid, 10, 32); err != nil {
		return nil, fmt.Errorf("doc_update_row is not a PostgreSQL xid: %w", err)
	}
	if actual == "" || xid != actual {
		return nil, fmt.Errorf("doc_update_row %q does not name the local head row xmin %q", xid, actual)
	}
	return g.verifiedXID(xid), nil
}

func ruleProjectFields(raw json.RawMessage) map[string]json.RawMessage {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		panic(err)
	}
	return fields
}

func ruleProjectSeedRows(rows []json.RawMessage) map[string]bool {
	kept := make(map[string]bool, len(rows))
	for _, raw := range rows {
		kept[string(raw)] = true
	}
	return kept
}

func ruleProjectSeedIDs(rows []json.RawMessage) map[string]bool {
	kept := make(map[string]bool, len(rows))
	for _, raw := range rows {
		if id := ruleProjectFields(raw)["id"]; len(id) != 0 {
			kept[string(id)] = true
		}
	}
	return kept
}

func (g *ruleProjectGenerated) versionWrites(ctx context.Context, database *store.Store, seed, after map[string][]json.RawMessage, states map[string]ruleProjectDocumentState) error {
	kept := ruleProjectSeedIDs(seed["artifact_versions"])
	for _, raw := range after["artifact_versions"] {
		if kept[string(ruleProjectFields(raw)["id"])] {
			continue
		}
		var row struct {
			Artifact string  `json:"artifact_id"`
			Head     *int64  `json:"head_version"`
			Token    *string `json:"document_token"`
		}
		if err := json.Unmarshal(raw, &row); err != nil {
			return err
		}
		fields := ruleProjectFields(raw)
		var actual string
		if row.Head != nil {
			if err := database.Pool.QueryRow(ctx, `select coalesce((select xmin::text from doc_updates where artifact_id=$1 and version=$2), '')`, row.Artifact, *row.Head).Scan(&actual); err != nil {
				return fmt.Errorf("read local document row stamp: %w", err)
			}
		}
		stamp, err := g.documentRowStamp(fields["doc_update_row"], actual)
		if err != nil {
			return err
		}
		g.writeField("artifact_versions", raw, "doc_update_row", stamp)
		if row.Token == nil {
			continue
		}
		if row.Head == nil {
			return fmt.Errorf("a document token has no head version")
		}
		key := row.Artifact + "/" + strconv.FormatInt(*row.Head, 10)
		state, known := states[key]
		if !known {
			loaded, err := docs.NewPgVersioned(database).MaterializeAt(ctx, row.Artifact, persistence.Version(*row.Head))
			if err != nil {
				return fmt.Errorf("fold version %s: %w", key, err)
			}
			doc := crdt.New(crdt.WithMaxPendingItems(docs.MaxUpdateItems()), crdt.WithFormatCleanup(false))
			if err := crdt.ApplyUpdateV1(doc, loaded, nil); err != nil {
				return err
			}
			state, err = ruleProjectReadDocument(doc)
			if err != nil {
				return err
			}
			states[key] = state
		}
		if *row.Token != state.token {
			return fmt.Errorf("document token at %s does not hash its Proof tree", key)
		}
		var markdown *string
		if err := json.Unmarshal(fields["markdown"], &markdown); err != nil {
			return err
		}
		if markdown == nil || *markdown != state.Markdown {
			return fmt.Errorf("version %s markdown differs from its stamped Proof tree", key)
		}
		canonical, err := g.documentToken(state.tree)
		if err != nil {
			return err
		}
		g.writeField("artifact_versions", raw, "document_token", ruleProjectWriteJSON(canonical))
	}
	return nil
}

type ruleProjectCoverageProof struct {
	Inputs           string                     `json:"inputs"`
	Epoch            string                     `json:"epoch"`
	CreatedAt        string                     `json:"created_at"`
	EmbeddingID      string                     `json:"embedding_id"`
	EmbeddingXID     string                     `json:"embedding_xid"`
	EmbeddingPresent bool                       `json:"embedding_present"`
	EmbeddingVector  bool                       `json:"embedding_vector"`
	Source           string                     `json:"source"`
	VersionID        string                     `json:"version_id"`
	VersionXID       string                     `json:"version_xid"`
	ContentHash      string                     `json:"content_hash"`
	Title            string                     `json:"title"`
	Expected         map[string]json.RawMessage `json:"expected"`
	PrimaryID        string                     `json:"primary_id"`
	VersionArtifact  string                     `json:"version_artifact"`
	VersionNumber    int                        `json:"version_number"`
	VersionRow       json.RawMessage            `json:"version_row"`
}

const ruleProjectCoverageProofSQL = `select jsonb_build_object(
 'inputs', search_coverage_issue_inputs(src.source, i.created_at, e.id, e.xmin),
 'epoch', extract(epoch from i.created_at)::text, 'created_at', i.created_at,
 'embedding_id', coalesce(e.id, '-'), 'embedding_xid', coalesce(e.xmin::text, '-'),
 'embedding_present', e.id is not null, 'embedding_vector', e.embedding is not null,
 'source', src.source,
 'version_id', coalesce(spec.id::text, '-'), 'version_xid', coalesce(spec.xmin::text, '-'),
 'primary_id', coalesce((select a.id::text from artifacts a where a.issue_key=i.key and a.is_primary), '-'),
 'version_artifact', coalesce(spec.artifact_id::text, '-'), 'version_number', spec.number,
 'version_row', to_jsonb(spec) - 'xmin',
 'content_hash', coalesce(e.content_hash, '-'), 'title', i.title,
 'expected', jsonb_build_object(
   'has_text', (ascii(i.title) between 33 and 126 or issue_embedding_text(i.title, issue_embedding_spec(i.key)) ~ '[^[:space:]]'),
   'matched', coalesce(e.embedding is not null and e.embedded_hash = case when r.source = src.source then e.content_hash
      else encode(sha256(convert_to(issue_embedding_text(i.title, issue_embedding_spec(i.key)), 'UTF8')), 'hex') end, false),
   'model', case when coalesce(e.embedding is not null and e.embedded_hash = case when r.source = src.source then e.content_hash
      else encode(sha256(convert_to(issue_embedding_text(i.title, issue_embedding_spec(i.key)), 'UTF8')), 'hex') end, false) then coalesce(e.model, '') else '' end,
   'dead', coalesce(e.dead, false), 'waited_since', greatest(e.pending_since, i.created_at)))
 from issues i
 left join lateral (select v.*, v.xmin from artifact_versions v
   where v.artifact_id=(select a.id from artifacts a where a.issue_key=i.key and a.is_primary)
   order by v.number desc limit 1) spec on true
 left join embeddings e on e.kind='issue' and e.id=i.key
 left join embedding_issue_sources r on r.key=i.key
 cross join lateral (select coalesce(spec.id::text, '-') || ':' || coalesce(spec.xmin::text, '-') || ':' || coalesce(e.content_hash, '-') || ':' || i.title as source) src
 where i.key=$1`

func (g *ruleProjectGenerated) coverageStamp(stored string, proof ruleProjectCoverageProof) (string, error) {
	if stored != proof.Inputs || stored != proof.Epoch+":"+proof.EmbeddingID+":"+proof.EmbeddingXID+":"+proof.Source {
		return "", fmt.Errorf("search coverage inputs do not equal the local search_coverage_issue_inputs result")
	}
	if proof.Source != proof.VersionID+":"+proof.VersionXID+":"+proof.ContentHash+":"+proof.Title {
		return "", fmt.Errorf("issueSource does not name the local latest-primary version, content hash and title")
	}
	if (proof.VersionID == "-") != (proof.VersionXID == "-") {
		return "", fmt.Errorf("issueSource has an incomplete latest-primary version")
	}
	if proof.VersionXID != "-" {
		if _, err := strconv.ParseUint(proof.VersionXID, 10, 32); err != nil {
			return "", fmt.Errorf("issueSource latest-primary xmin is not a PostgreSQL xid: %w", err)
		}
	}
	return g.coverageValue(proof, proof.VersionID)
}

func (g *ruleProjectGenerated) coverageValue(proof ruleProjectCoverageProof, versionID string) (string, error) {
	epoch := proof.Epoch
	canonicalTime := g.text(proof.CreatedAt)
	if canonicalTime != proof.CreatedAt {
		epoch = canonicalTime
	}
	xid := proof.EmbeddingXID
	if xid != "-" {
		if err := json.Unmarshal(g.verifiedXID(xid), &xid); err != nil {
			return "", err
		}
	}
	versionXID := proof.VersionXID
	if versionXID != "-" {
		if err := json.Unmarshal(g.verifiedXID(versionXID), &versionXID); err != nil {
			return "", err
		}
	}
	return epoch + ":" + proof.EmbeddingID + ":" + xid + ":" + versionID + ":" + versionXID + ":" + proof.ContentHash + ":" + proof.Title, nil
}

func (g *ruleProjectGenerated) coverageWrite(raw json.RawMessage, proof ruleProjectCoverageProof) error {
	fields := ruleProjectFields(raw)
	for column, expected := range proof.Expected {
		if !bytes.Equal(fields[column], expected) {
			return fmt.Errorf("search coverage %s does not match local inputs", column)
		}
	}
	var inputs string
	if err := json.Unmarshal(fields["inputs"], &inputs); err != nil {
		return err
	}
	stamp, err := g.coverageStamp(inputs, proof)
	if err != nil {
		return err
	}
	g.writeField("search_coverage_issues", raw, "inputs", ruleProjectWriteJSON(map[string]any{
		"value": stamp, "embedding_present": proof.EmbeddingPresent, "embedding_vector": proof.EmbeddingVector,
	}))
	return nil
}

type ruleProjectCoverageVersion struct {
	proof ruleProjectCoverageProof
	row   json.RawMessage
}

type ruleProjectOrdinaryVersion struct {
	row, normalized json.RawMessage
}

func (g *ruleProjectGenerated) deferCoverageVersion(raw json.RawMessage, proof ruleProjectCoverageProof, seed, after map[string][]json.RawMessage) error {
	if proof.VersionNumber != 2 || proof.VersionID == "-" || ruleProjectSeedIDs(seed["artifact_versions"])[string(ruleProjectWriteJSON(proof.VersionID))] {
		return nil
	}
	if label, anchored := g.ids[proof.VersionID]; anchored && label == proof.VersionID {
		return nil
	}
	live := ruleProjectFields(proof.VersionRow)
	var matched json.RawMessage
	for _, row := range after["artifact_versions"] {
		fields := ruleProjectFields(row)
		if !bytes.Equal(fields["id"], ruleProjectWriteJSON(proof.VersionID)) {
			continue
		}
		if matched != nil {
			return fmt.Errorf("latest-primary version has duplicate captured rows")
		}
		if proof.PrimaryID == "" || proof.PrimaryID != proof.VersionArtifact ||
			!bytes.Equal(fields["artifact_id"], ruleProjectWriteJSON(proof.PrimaryID)) ||
			!bytes.Equal(fields["number"], ruleProjectWriteJSON(proof.VersionNumber)) {
			return fmt.Errorf("latest-primary version does not match its captured parent and number")
		}
		projected := make(map[string]json.RawMessage, len(fields))
		for column := range fields {
			value, exists := live[column]
			if !exists {
				return fmt.Errorf("latest-primary live version has no captured column %s", column)
			}
			projected[column] = value
		}
		if !bytes.Equal(ruleProjectWriteJSON(projected), ruleProjectWriteJSON(fields)) {
			return fmt.Errorf("latest-primary live version differs from its complete captured row")
		}
		matched = row
	}
	if matched == nil {
		return fmt.Errorf("latest-primary version has no complete captured row")
	}
	if g.coverageVersions == nil {
		g.coverageVersions = map[string]ruleProjectCoverageVersion{}
	}
	for _, previous := range g.coverageVersions {
		if previous.proof.VersionID != proof.VersionID {
			return fmt.Errorf("more than one new latest-primary version requires identity reuse")
		}
	}
	g.coverageVersions[string(raw)] = ruleProjectCoverageVersion{proof: proof, row: matched}
	return nil
}

func (g *ruleProjectGenerated) coverageVersionValue(raw json.RawMessage, value json.RawMessage) (json.RawMessage, error) {
	version, deferred := g.coverageVersions[string(raw)]
	if !deferred {
		return value, nil
	}
	ordinary, exists := g.ordinaryVersions[version.proof.VersionID]
	label, mapped := g.ids[version.proof.VersionID]
	if !exists || !mapped || label == version.proof.VersionID || !bytes.Equal(ordinary.row, version.row) {
		return nil, fmt.Errorf("latest-primary version has no matching ordinary-row identity")
	}
	var identity struct {
		ID       string `json:"id"`
		Artifact string `json:"artifact_id"`
		Number   int    `json:"number"`
	}
	if err := json.Unmarshal(ordinary.normalized, &identity); err != nil {
		return nil, fmt.Errorf("read ordinary latest-primary version identity: %w", err)
	}
	parent, known := g.ids[version.proof.PrimaryID]
	if !known || identity.ID != label || identity.Artifact != parent || identity.Number != version.proof.VersionNumber {
		return nil, fmt.Errorf("ordinary latest-primary version changed its parent, number or identity")
	}
	stamp, err := g.coverageValue(version.proof, label)
	if err != nil {
		return nil, err
	}
	inputs := ruleProjectFields(value)
	inputs["value"] = ruleProjectWriteJSON(stamp)
	return ruleProjectWriteJSON(inputs), nil
}

func (g *ruleProjectGenerated) coverageWrites(ctx context.Context, database *store.Store, seed, after map[string][]json.RawMessage) error {
	kept := ruleProjectSeedRows(seed["search_coverage_issues"])
	for _, raw := range after["search_coverage_issues"] {
		if kept[string(raw)] {
			continue
		}
		var row struct{ Key string }
		if err := json.Unmarshal(raw, &row); err != nil {
			return err
		}
		var proof ruleProjectCoverageProof
		if err := database.Pool.QueryRow(ctx, ruleProjectCoverageProofSQL, row.Key).Scan(&proof); err != nil {
			return fmt.Errorf("read %s's local coverage inputs: %w", row.Key, err)
		}
		if err := g.coverageWrite(raw, proof); err != nil {
			return fmt.Errorf("search coverage %s: %w", row.Key, err)
		}
		if err := g.deferCoverageVersion(raw, proof, seed, after); err != nil {
			return fmt.Errorf("search coverage %s: %w", row.Key, err)
		}
	}
	return nil
}

func ruleProjectElapsed(raw json.RawMessage) (json.RawMessage, error) {
	if bytes.Equal(raw, []byte("null")) {
		return raw, nil
	}
	value, err := strconv.ParseInt(string(raw), 10, 32)
	if err != nil || value < 0 {
		return nil, fmt.Errorf("elapsed time is not a non-negative SQL integer: %s", raw)
	}
	return json.RawMessage("0"), nil
}

type ruleProjectScoredCandidate struct {
	Identity string
	Score    float64
	Tie      string
	Value    json.RawMessage
}

func ruleProjectCandidateOrder(candidates []ruleProjectScoredCandidate, generated func(string) bool) ([]ruleProjectScoredCandidate, error) {
	ordered := slices.Clone(candidates)
	clocks := map[string]time.Time{}
	fresh := map[string]bool{}
	for index, candidate := range ordered {
		if math.IsNaN(candidate.Score) || math.IsInf(candidate.Score, 0) {
			return nil, fmt.Errorf("candidate rank %d has an invalid score", index)
		}
		at, err := time.Parse(time.RFC3339Nano, candidate.Tie)
		if err != nil {
			return nil, err
		}
		clocks[candidate.Tie], fresh[candidate.Tie] = at, generated(candidate.Tie)
		for earlier := range index {
			left := ordered[earlier]
			if left.Score < candidate.Score {
				return nil, fmt.Errorf("candidate scores increase at rank %d", index)
			}
			if left.Score == candidate.Score && !fresh[left.Tie] && !fresh[candidate.Tie] &&
				clocks[left.Tie].Before(at) {
				return nil, fmt.Errorf("deterministic candidate updated_at order changes at rank %d", index)
			}
		}
	}
	for start := 0; start < len(ordered); {
		end := start + 1
		for end < len(ordered) && ordered[start].Score == ordered[end].Score {
			end++
		}
		slices.SortFunc(ordered[start:end], func(a, b ruleProjectScoredCandidate) int {
			if fresh[a.Tie] != fresh[b.Tie] {
				if fresh[a.Tie] {
					return -1
				}
				return 1
			}
			if !fresh[a.Tie] {
				if clocks[a.Tie].After(clocks[b.Tie]) {
					return -1
				}
				if clocks[a.Tie].Before(clocks[b.Tie]) {
					return 1
				}
			}
			return strings.Compare(a.Identity, b.Identity)
		})
		start = end
	}
	return ordered, nil
}

func (g *ruleProjectGenerated) checkWrites(seed, after map[string][]json.RawMessage) error {
	elapsedColumns := map[string][]string{"related_checks": {"keyword_ms", "meaning_ms", "total_ms"}, "near_copy_checks": {"read_ms"}}
	for _, table := range []string{"related_checks", "near_copy_checks"} {
		columns := elapsedColumns[table]
		kept := ruleProjectSeedIDs(seed[table])
		for _, raw := range after[table] {
			if kept[string(ruleProjectFields(raw)["id"])] {
				continue
			}
			fields := ruleProjectFields(raw)
			for _, column := range columns {
				elapsed, err := ruleProjectElapsed(fields[column])
				if err != nil {
					return fmt.Errorf("%s.%s: %w", table, column, err)
				}
				g.writeField(table, raw, column, elapsed)
			}
			if table != "near_copy_checks" {
				continue
			}
			var candidates []json.RawMessage
			if err := json.Unmarshal(fields["candidates"], &candidates); err != nil || bytes.Equal(fields["candidates"], []byte("null")) {
				return fmt.Errorf("near-copy candidates are not an array")
			}
			var scored []ruleProjectScoredCandidate
			seen := map[string]bool{}
			if len(candidates) > duplicateCandidateLimit {
				return fmt.Errorf("near-copy check stores too many candidates")
			}
			for _, candidate := range candidates {
				var item struct {
					Key   string
					Title *string
					Score *float64
				}
				if err := json.Unmarshal(candidate, &item); err != nil {
					return err
				}
				if item.Score == nil || item.Title == nil {
					return fmt.Errorf("near-copy candidate has no score or title")
				}
				if seen[item.Key] {
					return fmt.Errorf("near-copy check repeats candidate %q", item.Key)
				}
				seen[item.Key] = true
				updated := ""
				for _, issue := range after["issues"] {
					var value struct {
						Key     string
						Title   string
						Updated string `json:"updated_at"`
					}
					if err := json.Unmarshal(issue, &value); err != nil {
						return err
					}
					if value.Key == item.Key {
						if value.Title != *item.Title {
							return fmt.Errorf("near-copy candidate title differs from its local issue")
						}
						updated = value.Updated
						break
					}
				}
				if item.Key == "" || updated == "" {
					return fmt.Errorf("near-copy candidate has no local issue/tie-breaker")
				}
				scored = append(scored, ruleProjectScoredCandidate{Identity: g.text(item.Key), Score: *item.Score, Tie: updated, Value: candidate})
			}
			ordered, err := ruleProjectCandidateOrder(scored, func(value string) bool { return g.text(value) != value })
			if err != nil {
				return err
			}
			g.nearCopy = append(g.nearCopy, scored)
			values := make([]json.RawMessage, 0, len(ordered))
			for _, item := range ordered {
				values = append(values, item.Value)
			}
			g.writeField(table, raw, "candidates", ruleProjectWriteJSON(values))
		}
	}
	return nil
}

func ruleProjectCacheTree(sum, tree []byte, text string, mode, version int) (json.RawMessage, error) {
	if !json.Valid(tree) {
		return nil, fmt.Errorf("cache tree is not one complete JSON value")
	}
	actual := pmdoc.TextSum(text)
	if !bytes.Equal(sum, actual[:]) {
		return nil, fmt.Errorf("cache sum does not hash its concrete text")
	}
	if version != pmdoc.DisplayTreeVersionNow() || mode < int(pmdoc.DisplayLatest) || mode > int(pmdoc.DisplayBody) {
		return nil, fmt.Errorf("new cache entry has an unsupported mode/version")
	}
	var decoded, expected any
	read := json.NewDecoder(bytes.NewReader(tree))
	read.UseNumber()
	if err := read.Decode(&decoded); err != nil {
		return nil, err
	}
	read = json.NewDecoder(bytes.NewReader(pmdoc.DisplayTreeToStore(text, pmdoc.DisplayMode(mode))))
	read.UseNumber()
	if err := read.Decode(&expected); err != nil {
		return nil, err
	}
	if !reflect.DeepEqual(decoded, expected) {
		return nil, fmt.Errorf("cache tree differs from the real display reading")
	}
	return ruleProjectWriteJSON(decoded), nil
}

func ruleProjectStrings(raw json.RawMessage, visit func(string)) {
	var value any
	if json.Unmarshal(raw, &value) != nil {
		return
	}
	var walk func(any)
	walk = func(value any) {
		switch value := value.(type) {
		case string:
			visit(value)
		case []any:
			for _, child := range value {
				walk(child)
			}
		case map[string]any:
			for _, key := range slices.Sorted(maps.Keys(value)) {
				walk(value[key])
			}
		}
	}
	walk(value)
}

func (g *ruleProjectGenerated) cacheWrites(seed, after map[string][]json.RawMessage, response []byte, documents map[string]ruleProjectDocumentState) error {
	texts := map[[32]byte]string{}
	remember := func(text string) {
		if text != "" {
			texts[pmdoc.TextSum(text)] = text
		}
	}
	for table, rows := range after {
		if table == "text_trees" || table == "doc_updates" {
			continue
		}
		for _, raw := range rows {
			ruleProjectStrings(raw, remember)
		}
	}
	ruleProjectStrings(response, remember)
	for _, state := range documents {
		remember(state.Markdown)
	}
	kept := ruleProjectSeedRows(seed["text_trees"])
	type cacheRow struct {
		raw           json.RawMessage
		sum           [32]byte
		mode, version int
	}
	var verified []cacheRow
	for _, raw := range after["text_trees"] {
		if kept[string(raw)] {
			continue
		}
		fields := ruleProjectFields(raw)
		sum, err := ruleProjectBytea(fields["sum"])
		if err != nil || len(sum) != sha256.Size {
			return fmt.Errorf("invalid cache sum: %v", err)
		}
		var key [32]byte
		copy(key[:], sum)
		text, known := texts[key]
		if !known {
			return fmt.Errorf("new cache sum has no concrete stored/response text")
		}
		tree, err := ruleProjectBytea(fields["tree"])
		if err != nil {
			return err
		}
		var row struct{ Mode, Version int }
		if err := json.Unmarshal(raw, &row); err != nil {
			return err
		}
		decoded, err := ruleProjectCacheTree(sum, tree, text, row.Mode, row.Version)
		if err != nil {
			return err
		}
		canonical := g.text(text)
		canonicalSum := pmdoc.TextSum(canonical)
		verified = append(verified, cacheRow{raw: raw, sum: canonicalSum, mode: row.Mode, version: row.Version})
		if canonical == text {
			continue
		}
		g.writeField("text_trees", raw, "sum", ruleProjectWriteJSON(`\x`+hex.EncodeToString(canonicalSum[:])))
		g.writeField("text_trees", raw, "tree", json.RawMessage(g.text(string(decoded))))
	}
	slices.SortFunc(verified, func(a, b cacheRow) int {
		if order := bytes.Compare(a.sum[:], b.sum[:]); order != 0 {
			return order
		}
		if a.mode != b.mode {
			return a.mode - b.mode
		}
		return a.version - b.version
	})
	for _, row := range verified {
		g.text(string(ruleProjectFields(row.raw)["created_at"]))
	}
	return nil
}

func (g *ruleProjectGenerated) prepareWrites(ctx context.Context, database *store.Store, seed, after map[string][]json.RawMessage, response []byte) error {
	g.prime(seed)
	artifacts := map[string]bool{}
	for _, raw := range after["artifacts"] {
		var row struct{ ID string }
		if err := json.Unmarshal(raw, &row); err != nil {
			return err
		}
		artifacts[row.ID] = true
	}
	ruleProjectStrings(response, func(value string) {
		for _, id := range ruleProjectUUID.FindAllString(value, -1) {
			if artifacts[id] {
				g.text(id)
			}
		}
	})
	states, err := g.documentWrites(seed, after)
	if err != nil {
		return err
	}
	if err := g.versionWrites(ctx, database, seed, after, states); err != nil {
		return err
	}
	if err := ruleProjectVerifyBlockIndex(seed, after, states); err != nil {
		return err
	}
	if err := g.responseTokens(response, states); err != nil {
		return err
	}
	if err := g.coverageWrites(ctx, database, seed, after); err != nil {
		return err
	}
	if err := g.checkWrites(seed, after); err != nil {
		return err
	}
	return g.cacheWrites(seed, after, response, states)
}

func (g *ruleProjectGenerated) writeResponse(response []byte) ([]byte, error) {
	if len(g.nearCopy) == 0 || len(response) == 0 {
		return []byte(g.text(string(response))), nil
	}
	var walk func(json.RawMessage) (json.RawMessage, error)
	walk = func(raw json.RawMessage) (json.RawMessage, error) {
		raw = bytes.TrimSpace(raw)
		if len(raw) == 0 {
			return raw, nil
		}
		switch raw[0] {
		case '{':
			var object map[string]json.RawMessage
			if err := json.Unmarshal(raw, &object); err != nil {
				return nil, err
			}
			for _, key := range slices.Sorted(maps.Keys(object)) {
				if key == "candidates" || key == "title_matches" {
					var values []json.RawMessage
					if err := json.Unmarshal(object[key], &values); err != nil {
						return nil, err
					}
					if len(values) != 0 {
						matched := false
						for _, proof := range g.nearCopy {
							byKey := map[string]ruleProjectScoredCandidate{}
							for _, candidate := range proof {
								var value struct{ Key string }
								if err := json.Unmarshal(candidate.Value, &value); err != nil {
									return nil, err
								}
								byKey[value.Key] = candidate
							}
							candidates := make([]ruleProjectScoredCandidate, 0, len(values))
							seen := map[string]bool{}
							for _, value := range values {
								var item struct{ Key string }
								if err := json.Unmarshal(value, &item); err != nil {
									return nil, err
								}
								candidate, known := byKey[item.Key]
								if !known {
									break
								}
								if seen[item.Key] {
									return nil, fmt.Errorf("HTTP near-copy candidates repeat an issue")
								}
								seen[item.Key] = true
								if !bytes.Equal(ruleProjectFields(value)["title"], ruleProjectFields(candidate.Value)["title"]) {
									return nil, fmt.Errorf("HTTP near-copy candidate title differs from its stored candidate")
								}
								candidate.Value = value
								candidates = append(candidates, candidate)
							}
							if len(candidates) != len(values) {
								continue
							}
							ordered, err := ruleProjectCandidateOrder(candidates, func(value string) bool { return g.text(value) != value })
							if err != nil {
								return nil, err
							}
							for index, candidate := range ordered {
								values[index] = candidate.Value
							}
							object[key], matched = ruleProjectWriteJSON(values), true
							break
						}
						if !matched {
							return nil, fmt.Errorf("HTTP near-copy candidates have no stored score/tie proof")
						}
					}
				}
				value, err := walk(object[key])
				if err != nil {
					return nil, err
				}
				object[key] = value
			}
			return ruleProjectWriteJSON(object), nil
		case '[':
			var values []json.RawMessage
			if err := json.Unmarshal(raw, &values); err != nil {
				return nil, err
			}
			for index := range values {
				value, err := walk(values[index])
				if err != nil {
					return nil, err
				}
				values[index] = value
			}
			return ruleProjectWriteJSON(values), nil
		default:
			return raw, nil
		}
	}
	canonical, err := walk(response)
	if err != nil {
		return nil, err
	}
	return []byte(g.text(string(canonical))), nil
}

func ruleProjectVerifyBlockIndex(seed, after map[string][]json.RawMessage, states map[string]ruleProjectDocumentState) error {
	indexed := map[string]map[string]map[string]bool{}
	for key, state := range states {
		artifact, _, found := strings.Cut(key, "/")
		if !found {
			return fmt.Errorf("document state has no artifact/version identity")
		}
		if indexed[artifact] == nil {
			indexed[artifact] = map[string]map[string]bool{}
		}
		var walk func(*pmdoc.Node)
		walk = func(node *pmdoc.Node) {
			if id := node.ID(); id != "" {
				if indexed[artifact][id] == nil {
					indexed[artifact][id] = map[string]bool{}
				}
				indexed[artifact][id][node.Type] = true
			}
			for _, child := range node.Children {
				walk(child)
			}
		}
		walk(state.tree)
	}
	kept := ruleProjectSeedRows(seed["document_blocks"])
	for _, raw := range after["document_blocks"] {
		if kept[string(raw)] {
			continue
		}
		var row struct {
			Artifact string `json:"artifact_id"`
			Block    string `json:"block_id"`
			Type     string `json:"type"`
		}
		if err := json.Unmarshal(raw, &row); err != nil {
			return err
		}
		if held, touched := indexed[row.Artifact]; touched && !held[row.Block][row.Type] {
			return fmt.Errorf("document_blocks identity/type does not occur in its artifact's decoded history")
		}
	}
	return nil
}
