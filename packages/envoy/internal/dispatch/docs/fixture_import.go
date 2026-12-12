package docs

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// A fixture import copies one artifact of another Dispatch into this one's database as its source
// recorded it, for a test runtime that reads truthful copies: api's POST
// /api/v1/artifacts/_test/import, mounted only under the test hooks, and answered ErrTestHooksOff
// by a service built without them. The copy keeps the artifact's id, slug, name, kind, creator and
// creation time, and every version's number, authors, name, summary, type, size, file hash and
// creation time. A version whose body the import selects is copied with it; one it does not keeps
// a NULL body, so every read of that body refuses it as absent rather than serving it empty.
//
// A selected body is held to the fixed digest its source answered before anything parses it
// (verifyImportedSources). The copy's Markdown is then derived on this server alone, from that
// verified source and the complete source-to-copy map of the comments, asks, messages and results
// its text cites (deriveImportedMarkdown), and written once: the latest version's text is the document's
// live text, seeded through the one write the import makes of a text (seedImportedBody), and every
// selected version's row stores the derived text itself. Nothing rewrites it afterwards.
//
// The ask blocks of that text keep the asks the map gives them. An ask the source answered or
// resolved is stored, with its answer, before the text is written (preImportBlockAsks), so the
// text's readings stand in an answered ask and the text carries the state settlement would write
// on its block; an open one is opened under its chosen id by the settlement the import runs once
// it commits (SettleImported, WithBlockAskIDs). The latest version is written at the head the
// text's write leaves, so that settlement versions nothing.

// ImportRefusal is a fixture import refused for what its request holds, before any of it is
// committed: a source whose bytes are not its fixed digest, versions out of order, a creation time
// the node store cannot order, an ask block the request names no ask for, a primary that is no
// pristine scaffold. Reason says which.
type ImportRefusal struct {
	Reason string
}

func (e *ImportRefusal) Error() string { return "fixture import refused: " + e.Reason }

func importRefusal(format string, args ...any) error {
	return &ImportRefusal{Reason: fmt.Sprintf(format, args...)}
}

// The body an imported version holds (ImportedVersionDigest.Body).
const (
	importedBodyMarkdown = "markdown"
	importedBodyContent  = "content"
	importedBodyAbsent   = "absent"
)

// importedReferenceKinds are the kinds of record a source's text cites by id that the
// source-to-copy map rewrites, replacing each UUID with its copy's UUID of the same length.
var importedReferenceKinds = map[string]bool{"comment": true, "ask": true, "message": true, "result": true}

// ImportedVersion is one version a fixture import copies: its metadata as the source recorded it,
// and, for a selected version, its source body - Markdown or bytes, nil for an unselected version
// - with SourceSHA256, the fixed digest the source answered for that body: the numbered version's
// JSON digest of its Markdown, or the stored hash of its bytes.
type ImportedVersion struct {
	Number         int
	Authors        []model.Actor
	Named          bool
	Summary        *string
	MIME           *string
	Size           *int
	SHA256         *string
	CreatedAt      time.Time
	SourceMarkdown *string
	SourceContent  []byte
	SourceSHA256   string
}

// ImportedIdentity is one entry of the source-to-copy map: a comment, ask, message or result the
// source's text may cite, by its source id, and the id its copy takes.
type ImportedIdentity struct {
	Kind   string
	Source string
	Target string
}

// ImportedBlockAsk is the ask an ask block of the imported text has: the block's id, the ask's
// chosen id, and its state as the source holds it, with the answer or resolution that decided it.
// An open ask is opened by the import's settlement, whose author is whom settlement credits - the
// writer of the seed that introduced the block, the latest version's first author, or the
// artifact's creator where it lists none (seedImportedBody) - so its Author is not read; an
// answered or resolved one is stored before the text (preImportBlockAsks) in the name of its Author.
type ImportedBlockAsk struct {
	BlockID    string
	ID         string
	State      string
	Author     model.Actor
	Answer     *model.AskAnswer
	Resolution *model.AskResolution
}

// decider is who decided the ask: its resolver for a resolved ask, its answerer for an answered
// one.
func (a ImportedBlockAsk) decider() model.Actor {
	if a.State == asks.StateResolved && a.Resolution != nil {
		return a.Resolution.Actor
	}
	if a.Answer != nil {
		return model.Actor{Kind: "user", ID: a.Answer.User}
	}
	return a.Author
}

// FixtureImport is one artifact a fixture import copies. Artifact is its row, with the id and the
// creation time the source recorded (NewArtifact.ID, CreatedAt); Primary says it is its issue's
// spec, whose pristine scaffold the issue's create left (primaryScaffold) and the import
// reconciles rather than adding to. Versions are every version the copy needs, in ascending
// number; IDs is the complete source-to-copy map of what the selected texts cite, and BlockAsks
// the ask each ask block of the latest selected text has.
type FixtureImport struct {
	Artifact  NewArtifact
	Primary   bool
	Versions  []ImportedVersion
	IDs       []ImportedIdentity
	BlockAsks []ImportedBlockAsk
}

// ImportedReference is one reference a selected version's source text makes to a comment, ask,
// message or result that the import left as the source wrote it: unresolved, where the map names no
// copy of its target, or protected, where it stands inside an ask block (Block), whose words are
// the ask's and stay unchanged. Offset is where the reference's id starts in the source's bytes.
// Version is zero for a fixture item's body, which has no document version.
type ImportedReference struct {
	Version int    `json:"version"`
	Kind    string `json:"kind"`
	Source  string `json:"source"`
	Offset  int    `json:"offset"`
	Text    string `json:"text"`
	Block   string `json:"block,omitempty"`
}

// ImportedPointer is a `block[]` pointer of the latest selected text whose target no document of
// this database holds: an unselected or out-of-scope document's block, which the import keeps as
// the source wrote it (importedText.notePointers).
type ImportedPointer struct {
	Version   int    `json:"version"`
	Block     string `json:"block"`
	Attribute string `json:"attribute"`
	Ref       string `json:"ref"`
}

// ImportedVersionDigest is what an imported version holds: its body (markdown, content or
// absent), the digest the import verified its source against, and the digest of what its row
// stores - the derived Markdown, or the bytes - each nil for an absent body. The two are kept apart:
// a derived text whose map rewrote an id differs from its source.
type ImportedVersionDigest struct {
	Number       int     `json:"number"`
	Body         string  `json:"body"`
	SourceSHA256 *string `json:"source_sha256"`
	StoredSHA256 *string `json:"stored_sha256"`
}

// ImportedBlockAskState is one ask of a block of an imported document, as its row holds it once
// the import has settled the document (SettleImported).
type ImportedBlockAskState struct {
	BlockID string `json:"block_id"`
	ID      string `json:"id"`
	State   string `json:"state"`
}

// FixtureImported is what a fixture import wrote: the artifact, each version's digests, the
// references and pointers it kept as the source wrote them, and the asks it stored before the text.
type FixtureImported struct {
	Artifact           model.Artifact
	Versions           []ImportedVersionDigest
	Unresolved         []ImportedReference
	Protected          []ImportedReference
	UnresolvedPointers []ImportedPointer
	PreImportedAsks    []string
}

// RequireTestHooks answers ErrTestHooksOff for a service built without its test hooks, and nil
// otherwise: the fixture import asks it before it reads its request.
func (s *Service) RequireTestHooks() error {
	if s.hooks == nil {
		return ErrTestHooksOff
	}
	return nil
}

type blockAskIDsKey struct{}

// WithBlockAskIDs is ctx carrying, by document id, the id each of its ask blocks' asks takes when a
// settlement made under it opens one (createAskBlock): the ids a fixture import allocated for the
// open asks of the text it wrote (SettleImported). A settlement reads it only where the service
// carries the test hooks (chosenBlockAskID), so no deployment's settlement takes an id from a
// context.
func WithBlockAskIDs(ctx context.Context, ids map[string]map[string]string) context.Context {
	return context.WithValue(ctx, blockAskIDsKey{}, ids)
}

// chosenBlockAskID is the id WithBlockAskIDs gives the ask of blockID of artifactID, "" for one
// it gives none and on a service without the test hooks, whose settlement mints every id.
func (s *Service) chosenBlockAskID(ctx context.Context, artifactID, blockID string) string {
	if s.hooks == nil {
		return ""
	}
	ids, _ := ctx.Value(blockAskIDsKey{}).(map[string]map[string]string)
	return ids[artifactID][blockID]
}

type importedTextKey struct{}

// importedText is what a fixture import asks of its one write of a document's text
// (seedImportedBody), which SeedText, ReplaceText and the live write under it read off the write's
// context, only where the service carries the test hooks (importedTextOf). settled writes on the
// tree the write parsed the attributes settlement writes on the block of each ask the import
// stored before the text, and reports whether it changed the tree; the write's check of its block
// pointers lists in unresolved, rather than refuses, each pointer whose target no document holds.
// Every other check of the write stands: the text's own, a check's recorded result, and the answer
// of the ask a reading stands in.
type importedText struct {
	settled    func(tree *pmdoc.Node) bool
	unresolved []pmdoc.BlockPointer
}

func withImportedText(ctx context.Context, imported *importedText) context.Context {
	return context.WithValue(ctx, importedTextKey{}, imported)
}

// importedTextOf is the fixture import's importedText ctx carries, nil for every other write and on
// a service without the test hooks.
func (s *Service) importedTextOf(ctx context.Context) *importedText {
	if s.hooks == nil {
		return nil
	}
	imported, _ := ctx.Value(importedTextKey{}).(*importedText)
	return imported
}

// settle is seeded, the seed's parse of the imported text, with the ask state the import stored
// before the text written on its blocks (settled), rendered again and weighed as a seed's rendering
// is where that changed the tree.
func (t *importedText) settle(seeded renderedTree) (renderedTree, error) {
	if t.settled == nil || !t.settled(seeded.tree) {
		return seeded, nil
	}
	markdown, offsets, err := renderTreeWithOffsets(seeded.tree)
	if err != nil {
		return renderedTree{}, err
	}
	if err := weighRendering("", markdown); err != nil {
		return renderedTree{}, err
	}
	return renderedTree{tree: seeded.tree, markdown: markdown, offsets: offsets}, nil
}

// notePointers lists each `block[]` pointer of tree, the imported text as its write leaves it
// (rendered as offsets), whose target no document holds, read as the pointers' rule reads targets
// (refs.BlockTargets): the one check of the text the import keeps instead of refusing, since its
// source's digest was verified and its target is a document the import does not select.
func (t *importedText) notePointers(ctx context.Context, tx pgx.Tx, artifactID string, tree *pmdoc.Node, offsets []pmdoc.BlockOffset) error {
	var pointers []pmdoc.BlockPointer
	var targets []text.Ref
	for _, pointer := range pmdoc.BlockPointers(tree) {
		if len(pointer.Targets) == 0 {
			continue
		}
		pointers = append(pointers, pointer)
		targets = append(targets, pointer.Target)
	}
	if len(pointers) == 0 {
		return nil
	}
	address, err := addressOfDocument(ctx, tx, artifactID)
	if err != nil {
		return err
	}
	_, found, err := refs.BlockTargets(ctx, tx, artifactID, address, offsetBlocks(offsets), targets)
	if err != nil {
		return err
	}
	for _, pointer := range pointers {
		if _, holds := found[text.TargetID(pointer.Target)]; !holds {
			t.unresolved = append(t.unresolved, pointer)
		}
	}
	return nil
}

// seedImportedBody is the one write of an imported document's text: the latest selected
// version's derived Markdown, written as actor, the version's first author. A new document's text
// is seeded (SeedText); a primary's pristine scaffold, which holds an empty live document, takes it
// as an upload's replacement (ReplaceText). ctx carries the import's importedText, so both are held
// to every check of an ordinary write but the one it names.
func (s *Service) seedImportedBody(ctx context.Context, artifactID, markdown string, actor model.Actor, scaffold bool) (string, error) {
	if scaffold {
		return s.ReplaceText(ctx, artifactID, markdown, actor, nil)
	}
	return s.SeedText(ctx, artifactID, markdown, actor)
}

// flushImport runs, in the import's transaction, every write it has queued so far, ahead of the
// reads that need them written - an ask block's places read the document's row, a settle plans from
// the ask's row, and the text's reading check reads the asks' answers off their nodes - and opens
// the queue again for the writes that follow. What it runs commits or rolls back with the rest of
// the transaction.
func (l *Ledger) flushImport(ctx context.Context) error {
	if err := l.runQueue(ctx, nil); err != nil {
		return err
	}
	l.sealed = false
	return nil
}

// ImportFixture writes request (FixtureImport) in the transaction ctx joined, and answers what it
// wrote; the caller holds the owner's lock and commits, then settles the document
// (SettleImported). It refuses on a service without the test hooks (ErrTestHooksOff).
//
// Every selected body is held to its fixed digest first, before anything parses it
// (verifyImportedSources). Each selected Markdown version's text is then derived from its verified
// source and the map (deriveImportedMarkdown) and held to its recorded size. The ask blocks of a
// selected latest text are read by the server's own parser, and each readable one has to have its
// ask in the request (importedAskBlocks). Only then is anything written: the artifact's row, or the
// reconciliation of a primary's scaffold (primaryScaffold); the answered and resolved asks
// (preImportBlockAsks); the latest text, once if selected (seedImportedBody); every version, in
// ascending number, the latest at the head the text's write leaves (importedVersionInsert); the
// latest text's task count and index; and the event that records the copy, artifact.created, or a
// primary's artifact.version, with what the document's node write and its index stated under it.
// Where only historical Markdown is selected, the import indexes and windows its newest stored
// text itself (indexStoredVersion, refs.WriteDocumentWindows), under that event and the owner's
// lock: the background passes cannot read a current body the import deliberately leaves absent.
func (s *Service) ImportFixture(ctx context.Context, request FixtureImport) (FixtureImported, error) {
	if s.hooks == nil {
		return FixtureImported{}, ErrTestHooksOff
	}
	tx, joined := txFromContext(ctx)
	if !joined {
		return FixtureImported{}, errUnjoined
	}
	ledger := ledgerFrom(ctx)
	if err := verifyImportedSources(request.Artifact.Kind, request.Versions); err != nil {
		return FixtureImported{}, err
	}
	identities, err := importedIdentities(request.IDs)
	if err != nil {
		return FixtureImported{}, err
	}
	var imported FixtureImported
	derived := make(map[int]string, len(request.Versions))
	var storedText *ImportedVersion
	for index, version := range request.Versions {
		if version.SourceMarkdown == nil {
			continue
		}
		markdown, unresolved, protected, err := deriveImportedMarkdown(version.Number, *version.SourceMarkdown, identities, s.origins)
		if err != nil {
			return FixtureImported{}, importRefusal("version %d: the server's parser refuses its source: %v", version.Number, err)
		}
		if len(markdown) != *version.Size {
			return FixtureImported{}, importRefusal("version %d: its derived text is %d bytes, not the %d its source records", version.Number, len(markdown), *version.Size)
		}
		derived[version.Number] = markdown
		storedText = &request.Versions[index]
		imported.Unresolved = append(imported.Unresolved, unresolved...)
		imported.Protected = append(imported.Protected, protected...)
	}
	latest := request.Versions[len(request.Versions)-1]
	latestText, seeds := derived[latest.Number]
	if request.Primary && !seeds {
		return FixtureImported{}, importRefusal("the primary's latest version %d is not selected: its scaffold holds a live empty document, which cannot stand for an absent body", latest.Number)
	}
	blocks, err := importedAskBlocks(latest.Number, latestText, seeds, request.BlockAsks)
	if err != nil {
		return FixtureImported{}, err
	}
	if len(request.BlockAsks) > 0 {
		nonAskTargets := make(map[string]bool, len(identities)+1)
		nonAskTargets[strings.ToLower(request.Artifact.ID)] = true
		for key, target := range identities {
			if !strings.HasPrefix(key, "ask/") {
				nonAskTargets[target] = true
			}
		}
		for _, ask := range request.BlockAsks {
			if nonAskTargets[strings.ToLower(ask.ID)] {
				return FixtureImported{}, importRefusal("block ask %s collides with the artifact id or a non-ask mapped target", ask.ID)
			}
		}
	}

	var artifact model.Artifact
	var documentNode graphstore.Uncaused
	if request.Primary {
		artifact, err = primaryScaffold(ctx, tx, request.Artifact)
	} else {
		artifact, documentNode, err = QueueNewArtifact(ctx, ledger, request.Artifact)
	}
	if err != nil {
		return FixtureImported{}, err
	}
	owner := artifactOwner{IssueKey: artifact.IssueKey, Project: artifact.Project, Slug: artifact.Slug, Name: artifact.Name, Primary: artifact.Primary}
	decided := make([]ImportedBlockAsk, 0, len(request.BlockAsks))
	for _, entry := range request.BlockAsks {
		if entry.State != asks.StateOpen {
			decided = append(decided, entry)
		}
	}
	writing := &importedText{}
	if len(decided) > 0 {
		if writing.settled, err = s.preImportBlockAsks(ctx, tx, ledger, artifact.ID, owner, decided, blocks); err != nil {
			return FixtureImported{}, err
		}
		for _, entry := range decided {
			imported.PreImportedAsks = append(imported.PreImportedAsks, entry.ID)
		}
	}
	seedActor := request.Artifact.CreatedBy
	if len(latest.Authors) > 0 {
		seedActor = latest.Authors[0]
	}
	if seeds {
		if _, err := s.seedImportedBody(withImportedText(ctx, writing), artifact.ID, latestText, seedActor, request.Primary); err != nil {
			return FixtureImported{}, err
		}
		for _, pointer := range writing.unresolved {
			imported.UnresolvedPointers = append(imported.UnresolvedPointers, ImportedPointer{
				Version: latest.Number, Block: pointer.Block, Attribute: pointer.Attribute, Ref: pointer.Ref,
			})
		}
	}
	// The scaffold's one empty version, which the issue's create wrote and no source holds, gives
	// way to the source's history rather than standing beneath it.
	if request.Primary {
		if err := writeExec(ctx, tx, "take the scaffold's version out of the primary's history",
			`delete from artifact_versions where artifact_id = $1 and number = 1`, artifact.ID); err != nil {
			return FixtureImported{}, err
		}
	}
	head, err := transactionHead(ctx, tx, artifact.ID)
	if err != nil {
		return FixtureImported{}, err
	}
	versions := make([]model.Version, 0, len(request.Versions))
	for index, version := range request.Versions {
		markdown, isText := derived[version.Number]
		last := index == len(request.Versions)-1
		var cursor int64
		stamp := RenderStamp{}
		if last {
			cursor = head
			if isText {
				stamp = ledger.RenderStampOf(artifact.ID, markdown)
			}
		}
		row, step, err := importedVersionInsert(artifact.ID, version, markdown, isText, cursor, stamp, last && isText)
		if err != nil {
			return FixtureImported{}, err
		}
		if err := write(ctx, tx, step); err != nil {
			return FixtureImported{}, err
		}
		versions = append(versions, row)
		switch {
		case isText && last:
			ledger.queuedVersion(artifact.ID, latestVersionRow{Version: row, markdown: markdown, docUpdateVersion: cursor, rendererVersion: stamp.Renderer})
			ledger.WroteVersion(artifact.ID, row, markdown)
		case isText:
			ledger.WroteVersionText(artifact.ID, markdown)
		}
		imported.Versions = append(imported.Versions, versionDigest(version, markdown, isText))
	}
	var changes model.ReferenceChanges
	var indexed graphstore.Uncaused
	if seeds {
		if err := RecordWrittenTaskProgress(ctx, tx, artifact.ID, ledger.ReadBackOf(artifact.ID, latestText), latestText); err != nil {
			return FixtureImported{}, err
		}
		if changes, indexed, err = s.IndexDocumentReferences(ctx, artifact.ID, latest.Number, latestText); err != nil {
			return FixtureImported{}, err
		}
	}
	artifact.Versions = versions
	event := model.Event{IssueKey: artifact.IssueKey, Type: "artifact.created", Actor: artifact.CreatedBy, Payload: ArtifactCreatedEventPayload(artifact, changes)}
	if request.Primary {
		event.Type, event.Actor = "artifact.version", seedActor
		event.Payload = ArtifactVersionEventPayload(artifact.ID, artifact.Name, versions[len(versions)-1], nil, changes)
	}
	if artifact.IssueKey == nil {
		event.ArtifactID = &artifact.ID
	}
	// The event is appended through the settlement's event writer, which stamps the document's
	// new mention edges with it and states right after it what waited for it: the block index's
	// facts and the document's node.
	if err := (&settlement{service: s, tx: tx, room: artifact.ID}).appendEvents(ctx, []model.Event{event},
		map[int][]*graphstore.Uncaused{0: {&indexed, &documentNode}}); err != nil {
		return FixtureImported{}, err
	}
	if !seeds && storedText != nil {
		// The version and its import event must be stored before the index reads their metadata
		// and cause. This flush stays in the owner's transaction; no live text is seeded.
		if err := ledger.flushImport(ctx); err != nil {
			return FixtureImported{}, err
		}
		markdown, blocks, err := VersionRenderingBlocks(derived[storedText.Number])
		if err != nil {
			return FixtureImported{}, err
		}
		published, err := s.indexStoredVersion(ctx, tx, owner, artifact.ID, storedText.Number, storedText.CreatedAt, markdown, blocks, nil, latest.Number)
		if err != nil {
			return FixtureImported{}, err
		}
		if published.ID != 0 {
			eventSink(ctx)(published)
		}
		if err := refs.WriteDocumentWindows(ctx, tx, artifact.ID, markdown, blocks); err != nil {
			return FixtureImported{}, err
		}
	}
	imported.Artifact = artifact
	return imported, nil
}

// verifyImportedSources holds versions to ascending number, and each selected body to its fixed
// digest and its recorded size, before anything parses it: Markdown, which only a document stores
// and whose metadata keeps no file hash, to the digest its numbered version answered; bytes to the
// file hash their metadata stores. An unselected version names no source digest.
func verifyImportedSources(kind string, versions []ImportedVersion) error {
	if len(versions) == 0 {
		return importRefusal("an import names at least one version")
	}
	previous := 0
	for _, version := range versions {
		if version.Number <= previous {
			return importRefusal("version %d follows version %d: versions are imported in ascending number from 1", version.Number, previous)
		}
		previous = version.Number
		switch {
		case version.SourceMarkdown != nil && version.SourceContent != nil:
			return importRefusal("version %d names both Markdown and bytes: a version stores one body", version.Number)
		case version.SourceMarkdown != nil:
			source := *version.SourceMarkdown
			if kind != "doc" {
				return importRefusal("version %d holds Markdown, which a %s stores none of", version.Number, kind)
			}
			if version.SHA256 != nil {
				return importRefusal("version %d holds Markdown, whose metadata keeps no file hash: its sha256 is null", version.Number)
			}
			if got := sha256Hex([]byte(source)); got != version.SourceSHA256 {
				return importRefusal("version %d: the source Markdown's SHA-256 is %s, not %s, the digest its numbered version answered", version.Number, got, version.SourceSHA256)
			}
			if version.Size == nil || *version.Size != len(source) {
				return importRefusal("version %d records the size %s, and its source Markdown is %d bytes", version.Number, sizeOf(version.Size), len(source))
			}
		case version.SourceContent != nil:
			if version.SHA256 == nil || *version.SHA256 != version.SourceSHA256 {
				return importRefusal("version %d: the bytes' source digest is the file hash its metadata stores, and it names %q against the hash %s", version.Number, version.SourceSHA256, hashOf(version.SHA256))
			}
			if got := sha256Hex(version.SourceContent); got != *version.SHA256 {
				return importRefusal("version %d: the source bytes' SHA-256 is %s, not %s, the file hash its metadata stores", version.Number, got, *version.SHA256)
			}
			if version.Size == nil || *version.Size != len(version.SourceContent) {
				return importRefusal("version %d records the size %s, and its source bytes are %d", version.Number, sizeOf(version.Size), len(version.SourceContent))
			}
		case version.SourceSHA256 != "":
			return importRefusal("version %d names a source digest and no body: an unselected version carries neither", version.Number)
		}
	}
	return nil
}

func sha256Hex(body []byte) string {
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:])
}

func sizeOf(size *int) string {
	if size == nil {
		return "null"
	}
	return strconv.Itoa(*size)
}

func hashOf(hash *string) string {
	if hash == nil {
		return "null"
	}
	return *hash
}

// importedIdentities is the source-to-copy map by kind and lower-cased source id, each copy id
// lower-cased: the form a store writes a uuid in. Unknown kinds, repeated sources and repeated
// targets are refused: each chosen target belongs to exactly one source identity.
func importedIdentities(entries []ImportedIdentity) (map[string]string, error) {
	identities := make(map[string]string, len(entries))
	targets := make(map[string]bool, len(entries))
	for _, entry := range entries {
		if !importedReferenceKinds[entry.Kind] {
			return nil, importRefusal("the map names a %q; it maps comments, asks, messages and results", entry.Kind)
		}
		key := entry.Kind + "/" + strings.ToLower(entry.Source)
		if _, repeated := identities[key]; repeated {
			return nil, importRefusal("the map names %s %s twice", entry.Kind, entry.Source)
		}
		target := strings.ToLower(entry.Target)
		if targets[target] {
			return nil, importRefusal("the map names target %s twice", entry.Target)
		}
		identities[key], targets[target] = target, true
	}
	return identities, nil
}

// DeriveFixtureItemBody verifies an item's original source bytes before reading references, then
// derives its body from the whole preassigned map. Item bodies admit no ask cards, so they have no
// protected ask wording; documents alone supply those spans through deriveImportedMarkdown.
func DeriveFixtureItemBody(source, digest string, entries []ImportedIdentity, origins text.Origins) (string, []ImportedReference, error) {
	if got := sha256Hex([]byte(source)); got != digest {
		return "", nil, importRefusal("the source body's SHA-256 is %s, not %s", got, digest)
	}
	identities, err := importedIdentities(entries)
	if err != nil {
		return "", nil, err
	}
	body, unresolved, _ := deriveImportedReferences(0, source, identities, origins, nil)
	return body, unresolved, nil
}

type importedAskSpan struct {
	from, to int
	block    string
}

// deriveImportedMarkdown is the copy's text of source, version number's verified Markdown: each
// reference to a comment, an ask or a message the map names (identities, importedIdentities) has
// its id replaced by the copy's, which is as long, so the text keeps its length. A reference the map
// names no copy of keeps the source's words and is listed unresolved; one inside an ask block, which
// the server's own parser finds in the source's bytes (pmdoc.VersionSource), keeps them whatever the
// map holds and is listed protected, since an ask's words are the ask's. References are read as the
// server reads text (text.ReferenceSpans, text.LocateSpan) at its own origins, unbounded, so a
// reference of any length is read.
func deriveImportedMarkdown(number int, source string, identities map[string]string, origins text.Origins) (string, []ImportedReference, []ImportedReference, error) {
	listed, err := pmdoc.VersionSource(source)
	if err != nil {
		return "", nil, nil, err
	}
	var askSpans []importedAskSpan
	for _, block := range listed {
		if block.Typed != nil && pmdoc.TypeWaitsOnPerson(block.Type) {
			askSpans = append(askSpans, importedAskSpan{from: block.Typed.From, to: block.Typed.To, block: block.SavedID})
		}
	}
	derived, unresolved, protected := deriveImportedReferences(number, source, identities, origins, askSpans)
	return derived, unresolved, protected, nil
}

// deriveImportedReferences replaces only ids at spans read from the original bytes, never text a
// previous replacement produced. Documents pass their protected ask spans; items pass none.
func deriveImportedReferences(number int, source string, identities map[string]string, origins text.Origins, askSpans []importedAskSpan) (string, []ImportedReference, []ImportedReference) {
	derived := []byte(source)
	var unresolved, protected []ImportedReference
	for _, span := range text.ReferenceSpans(source) {
		raw := text.SpanReference(source, span[0], span[1])
		if raw == "" {
			continue
		}
		ref, ok := text.LocateSpan(raw, origins, false)
		if !ok {
			continue
		}
		kind := ref.Kind
		if kind == "block" {
			kind = ref.Item
		}
		if !importedReferenceKinds[kind] || ref.ID == "" {
			continue
		}
		reference := ImportedReference{Version: number, Kind: kind, Source: ref.ID, Offset: span[0], Text: raw}
		at := strings.Index(strings.ToLower(raw), strings.ToLower(ref.ID))
		if at >= 0 {
			reference.Offset = span[0] + at
		}
		inAsk := ""
		for _, ask := range askSpans {
			if reference.Offset >= ask.from && reference.Offset < ask.to {
				inAsk = ask.block
				break
			}
		}
		if inAsk != "" {
			reference.Block = inAsk
			protected = append(protected, reference)
			continue
		}
		target, mapped := identities[kind+"/"+strings.ToLower(ref.ID)]
		if !mapped || at < 0 || len(target) != len(ref.ID) {
			unresolved = append(unresolved, reference)
			continue
		}
		copy(derived[reference.Offset:reference.Offset+len(ref.ID)], target)
	}
	return string(derived), unresolved, protected
}

// importedAskBlocks is each ask block of the latest selected text that a settlement of it would
// open an ask for - readable by the settlement's strict read - by block id, read by the server's
// own parse of the text, the one its seed makes (seedRendering). Every such block has to have its
// ask in requested, and every ask requested a block of them: an ask block with no chosen id would
// be opened under a minted one, and a chosen id with no block would be left unused. No ask is
// named where the import selects no latest text.
func importedAskBlocks(number int, latestText string, seeds bool, requested []ImportedBlockAsk) (map[string]askBlock, error) {
	if !seeds {
		if len(requested) > 0 {
			return nil, importRefusal("the import names asks of ask blocks, and selects no text of its latest version %d to hold them", number)
		}
		return nil, nil
	}
	seeded, _, err := seedRendering(latestText)
	if err != nil {
		return nil, err
	}
	collected, _, err := collectAskBlocksForSettlement(seeded.tree)
	if err != nil {
		return nil, importRefusal("version %d: %v", number, err)
	}
	blocks := make(map[string]askBlock, len(collected))
	for _, block := range collected {
		if readAskBlockStrictly(block.node) == nil {
			blocks[block.id] = block
		}
	}
	named := make(map[string]bool, len(requested))
	ids := make(map[string]bool, len(requested))
	for _, entry := range requested {
		switch entry.State {
		case asks.StateOpen, asks.StateAnswered, asks.StateResolved:
		default:
			return nil, importRefusal("the ask of block %q is %q; an ask is open, answered or resolved", entry.BlockID, entry.State)
		}
		if _, readable := blocks[entry.BlockID]; !readable {
			return nil, importRefusal("block %q is no ask block a settlement of version %d opens an ask for", entry.BlockID, number)
		}
		if named[entry.BlockID] || ids[strings.ToLower(entry.ID)] {
			return nil, importRefusal("the ask of block %q, %s, is named twice", entry.BlockID, entry.ID)
		}
		named[entry.BlockID], ids[strings.ToLower(entry.ID)] = true, true
	}
	for id := range blocks {
		if !named[id] {
			return nil, importRefusal("ask block %q of version %d has no ask in the request: its settlement would open one under an id the map did not allocate", id, number)
		}
	}
	return blocks, nil
}

// primaryScaffold is the primary the issue's create left, which a primary import reconciles: row
// names its id, slug, name, kind and the provenance its first node insertion recorded. The fixture
// issue-create hook can supply the source primary's creator and historical time at that insertion;
// an import cannot replace them later. The scaffold is pristine - one version, number 1, empty
// Markdown with no bytes or hash, at the head of its stored history, and no ask of its blocks - or
// it is refused: anything else holds something no source recorded.
func primaryScaffold(ctx context.Context, tx pgx.Tx, row NewArtifact) (model.Artifact, error) {
	artifact, err := ScanArtifact(tx.QueryRow(ctx, `select `+ArtifactColumns+` from artifacts where id = $1`, row.ID))
	if errors.Is(err, pgx.ErrNoRows) {
		return model.Artifact{}, importRefusal("no artifact %s holds a scaffold: a primary import names the id of its issue's own spec", row.ID)
	}
	if err != nil {
		return model.Artifact{}, fmt.Errorf("read the primary's scaffold: %w", err)
	}
	issue := stringOf(row.IssueKey)
	switch {
	case !artifact.Primary || artifact.IssueKey == nil || *artifact.IssueKey != issue:
		return model.Artifact{}, importRefusal("artifact %s is not the primary of %s", row.ID, issue)
	case artifact.Slug != row.Slug || artifact.Name != row.Name || artifact.Kind != row.Kind:
		return model.Artifact{}, importRefusal("the primary of %s is %s (%s, %s); the import names %s (%s, %s)",
			issue, artifact.Slug, artifact.Name, artifact.Kind, row.Slug, row.Name, row.Kind)
	case !artifact.CreatedBy.SameAs(row.CreatedBy) || !artifact.CreatedAt.Equal(row.CreatedAt):
		return model.Artifact{}, importRefusal("the primary of %s was created by %s %s at %s and keeps that provenance from its first node insertion; an import cannot replace it",
			issue, artifact.CreatedBy.Kind, artifact.CreatedBy.ID, artifact.CreatedAt.UTC().Format(time.RFC3339Nano))
	}
	var versions, number, asked int
	var empty, atHead bool
	if err := tx.QueryRow(ctx, `
		select (select count(*) from artifact_versions where artifact_id = $1),
		       coalesce((select number from artifact_versions where artifact_id = $1 order by number desc limit 1), 0),
		       coalesce((select markdown = '' and content is null and sha256 is null
		                 from artifact_versions where artifact_id = $1 order by number desc limit 1), false),
		       coalesce((select doc_update_version from artifact_versions where artifact_id = $1 order by number desc limit 1), -1)
		           = coalesce((select max(version) from doc_updates where artifact_id = $1), 0),
		       (select count(*) from asks where block_artifact_id = $1)
	`, row.ID).Scan(&versions, &number, &empty, &atHead, &asked); err != nil {
		return model.Artifact{}, fmt.Errorf("read whether the primary's scaffold is pristine: %w", err)
	}
	if versions != 1 || number != 1 || !empty || !atHead || asked != 0 {
		return model.Artifact{}, importRefusal("the primary of %s is no pristine scaffold (%d versions, the latest %d, empty %t, at its stored head %t, %d block asks): an import reconciles only the empty version its issue's create left",
			issue, versions, number, empty, atHead, asked)
	}
	return artifact, nil
}

// preImportBlockAsks stores each answered or resolved ask of decided, before the imported text is
// written, so the text's readings stand in an answered ask and settlement finds each ask's block
// already holding its ask: the ask's row and node under its chosen id with its block's own wording
// (createAskBlock, from blocks, the server's parse of the text), its references and parts, and its
// ask.opened; then its answer or resolution through the one writer of an ask's answer state
// (planSettle), its parts again and its ask.answered or ask.resolved. Each step is written in the
// transaction before the next reads it (flushImport). It answers the write that gives the text's
// blocks of those asks the attributes settlement writes on them (askReadableWrite), read as
// settlement reads the asks (shownAsks).
func (s *Service) preImportBlockAsks(ctx context.Context, tx pgx.Tx, ledger *Ledger, artifactID string, owner artifactOwner, decided []ImportedBlockAsk, blocks map[string]askBlock) (func(*pmdoc.Node) bool, error) {
	if err := ledger.flushImport(ctx); err != nil {
		return nil, err
	}
	opened, err := s.openImportedAsks(ctx, tx, artifactID, owner, decided, blocks)
	if err != nil {
		return nil, err
	}
	if err := ledger.flushImport(ctx); err != nil {
		return nil, err
	}
	settled, err := s.decideImportedAsks(ctx, tx, artifactID, owner, decided, opened)
	if err != nil {
		return nil, err
	}
	if err := ledger.flushImport(ctx); err != nil {
		return nil, err
	}
	twoBuilds, err := anotherBuildServes(ctx, tx)
	if err != nil {
		return nil, err
	}
	rows := make(map[string]model.Ask, len(settled))
	for _, ask := range settled {
		rows[*ask.BlockID] = ask
	}
	shown, err := shownAsks(ctx, tx, twoBuilds, blockAsks{rows: rows})
	if err != nil {
		return nil, err
	}
	kept := make(map[string]model.Ask, len(rows))
	for block, ask := range rows {
		kept[block] = shown(ask)
	}
	return func(tree *pmdoc.Node) bool {
		changed := false
		pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
			if !pmdoc.TypeWaitsOnPerson(node.Type) {
				return true
			}
			if ask, held := kept[node.ID()]; held && askReadableWrite(twoBuilds, ask, "")(node) {
				changed = true
			}
			return true
		})
		return changed
	}, nil
}

// openImportedAsks opens each ask of decided as settlement opens a new block's ask, under its
// chosen id: its node, its row and its author's follow (createAskBlock), its question's
// references and its parts, and its ask.opened, which causes the node's facts and the follow's.
func (s *Service) openImportedAsks(ctx context.Context, tx pgx.Tx, artifactID string, owner artifactOwner, decided []ImportedBlockAsk, blocks map[string]askBlock) ([]model.Ask, error) {
	events := make([]model.Event, 0, len(decided))
	caused := make(map[int][]*graphstore.Uncaused, len(decided))
	opened := make([]model.Ask, 0, len(decided))
	for _, entry := range decided {
		ask, opening, err := createAskBlock(ctx, tx, artifactID, owner, blocks[entry.BlockID], entry.Author, strings.ToLower(entry.ID))
		if err != nil {
			return nil, err
		}
		reader := refs.NewReaderInScope(ctx, tx, ask.Author, "ask", ask.ID, s.origins, refs.PendingAskDocument(ask))
		changes, index, err := planAskReferences(ctx, tx, reader, ask.ID, ask.Question)
		if err != nil {
			return nil, fmt.Errorf("index imported ask %s: %w", ask.ID, err)
		}
		if err := write(ctx, tx, index); err != nil {
			return nil, fmt.Errorf("index imported ask %s: %w", ask.ID, err)
		}
		changes, parts, err := planAskPartsCounted(ctx, tx, reader, ask, ask.CreatedAt, true, changes)
		if err != nil {
			return nil, fmt.Errorf("index the parts of imported ask %s: %w", ask.ID, err)
		}
		if err := write(ctx, tx, parts); err != nil {
			return nil, fmt.Errorf("index the parts of imported ask %s: %w", ask.ID, err)
		}
		caused[len(events)] = []*graphstore.Uncaused{opening.node, opening.followed}
		events = append(events, documentAskEvent(owner, artifactID, "ask.opened", entry.Author, model.NewAskEventPayload(ask, changes, artifactID)))
		opened = append(opened, ask)
	}
	return opened, (&settlement{service: s, tx: tx, room: artifactID}).appendEvents(ctx, events, caused)
}

// decideImportedAsks gives each ask of opened, which decided names in the same order, the answer or
// the resolution its source recorded, through the one writer of an ask's answer state (planSettle),
// dated now and in the name of who decided it, with the answer's own time kept in its value; its
// parts as the decision leaves them; and its ask.answered or ask.resolved, which causes what the
// decision stated on its node.
func (s *Service) decideImportedAsks(ctx context.Context, tx pgx.Tx, artifactID string, owner artifactOwner, decided []ImportedBlockAsk, opened []model.Ask) ([]model.Ask, error) {
	at, err := transactionNow(ctx, tx)
	if err != nil {
		return nil, err
	}
	held := make([]graphstore.Uncaused, len(decided))
	events := make([]model.Event, 0, len(decided))
	caused := make(map[int][]*graphstore.Uncaused, len(decided))
	settled := make([]model.Ask, len(decided))
	for index, entry := range decided {
		ask := opened[index]
		change := asks.Recorded(entry.State, entry.Answer, entry.Resolution)
		change.From = asks.StateOpen
		change.Who, change.At, change.Held = entry.decider(), at, &held[index]
		plan, err := planSettle(ctx, tx, ask.ID, change)
		if err != nil {
			return nil, fmt.Errorf("decide imported ask %s: %w", ask.ID, err)
		}
		if err := write(ctx, tx, plan.Queue); err != nil {
			return nil, fmt.Errorf("decide imported ask %s: %w", ask.ID, err)
		}
		ask.State, ask.Answer, ask.Resolution = plan.Ask.State, plan.Ask.Answer, plan.Ask.Resolution
		recordAskBlock(ctx, tx, artifactID, ask)
		changes, parts, err := planAskPartsCounted(ctx, tx, refs.NewReader(ctx, tx, ask.Author, "ask", ask.ID, s.origins),
			ask, at, false, model.ReferenceChanges{})
		if err != nil {
			return nil, fmt.Errorf("index the parts of imported ask %s: %w", ask.ID, err)
		}
		if err := write(ctx, tx, parts); err != nil {
			return nil, fmt.Errorf("index the parts of imported ask %s: %w", ask.ID, err)
		}
		eventType := "ask.answered"
		if entry.State == asks.StateResolved {
			eventType = "ask.resolved"
		}
		caused[len(events)] = []*graphstore.Uncaused{&held[index]}
		events = append(events, documentAskEvent(owner, artifactID, eventType, change.Who, model.NewAskEventPayload(ask, changes, artifactID)))
		settled[index] = ask
	}
	return settled, (&settlement{service: s, tx: tx, room: artifactID}).appendEvents(ctx, events, caused)
}

// importedVersionInsert is an imported version's row as its insert leaves it, and the step that
// inserts it: its number, authors, name, summary, type, size, file hash and creation time as the
// source recorded them; markdown, the derived text, where isText, and the source's bytes where it
// holds them, else NULL; and cursor, the head of the document's stored history it was written
// against, which the latest version takes from the import's own write of its text and every
// earlier one leaves at 0. A stamped row, the latest selected Markdown version, records the render
// stamp of the text its import wrote, read in its insert as every version write reads it
// (RenderStampHead); stamp is empty where the derived text is not that rendering.
func importedVersionInsert(artifactID string, version ImportedVersion, markdown string, isText bool, cursor int64, stamp RenderStamp, stamped bool) (model.Version, WriteStep, error) {
	authors, err := json.Marshal(version.Authors)
	if err != nil {
		return model.Version{}, nil, fmt.Errorf("encode imported version authors: %w", err)
	}
	row := model.Version{
		Number: version.Number, Named: version.Named, Summary: version.Summary, CreatedAt: version.CreatedAt.UTC(),
		Size: version.Size, MIME: version.MIME, SHA256: version.SHA256,
	}
	if err := json.Unmarshal(authors, &row.Authors); err != nil {
		return model.Version{}, nil, fmt.Errorf("decode imported version authors: %w", err)
	}
	var text *string
	if isText {
		text = &markdown
	}
	const columns = `artifact_id, number, markdown, content, mime, size, sha256, authors, named, summary, doc_update_version, created_at`
	const values = `$1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12`
	args := []any{artifactID, version.Number, text, version.SourceContent, version.MIME, version.Size, version.SHA256, authors, version.Named, version.Summary, cursor, row.CreatedAt}
	if !stamped {
		return row, execStep("write an imported version", `insert into artifact_versions (`+columns+`) values (`+values+`)`, args...), nil
	}
	return row, execStep("write an imported version", RenderStampHead+`
		insert into artifact_versions (`+columns+`, `+RenderStampColumns+`)
		values (`+values+`, `+RenderStampValues+`, $13, $14)
	`, append(args, stamp.Token, stamp.Renderer)...), nil
}

// versionDigest is what an imported version holds (ImportedVersionDigest): markdown, the derived
// text, where isText, its bytes where the source gave them, else nothing.
func versionDigest(version ImportedVersion, markdown string, isText bool) ImportedVersionDigest {
	digest := ImportedVersionDigest{Number: version.Number, Body: importedBodyAbsent}
	var stored string
	switch {
	case isText:
		digest.Body, stored = importedBodyMarkdown, sha256Hex([]byte(markdown))
	case version.SourceContent != nil:
		digest.Body, stored = importedBodyContent, sha256Hex(version.SourceContent)
	default:
		return digest
	}
	source := version.SourceSHA256
	digest.SourceSHA256, digest.StoredSHA256 = &source, &stored
	return digest
}

// SettleImported settles the document a fixture import committed, on the calling goroutine, as an
// issue's close settles its documents (SettleIssueDocuments, settleOwedNow), with blockAskIDs, the
// id each of its open asks' blocks takes (WithBlockAskIDs), and answers every block ask the
// document then holds, as its rows hold them. It refuses on a service without the test hooks
// (ErrTestHooksOff) and inside a transaction, which the settlement's own would wait behind.
func (s *Service) SettleImported(ctx context.Context, artifactID string, blockAskIDs map[string]string) ([]ImportedBlockAskState, error) {
	if s.hooks == nil {
		return nil, ErrTestHooksOff
	}
	if ledgerFrom(ctx).inTransaction() {
		return nil, errSettleJoined
	}
	settling := WithBlockAskIDs(ctx, map[string]map[string]string{artifactID: blockAskIDs})
	deadline := s.clock.Now().Add(issueSettleBudget)
	var err error
	for attempt := 1; attempt <= issueSettleAttempts; attempt++ {
		if attempt > 1 {
			if ctx.Err() != nil || s.stopping.Load() || !s.clock.Now().Before(deadline) {
				break
			}
			_ = s.clock.Sleep(ctx, min(issueSettleRetryPause, deadline.Sub(s.clock.Now())))
		}
		if err = s.settleOwedNow(settling, artifactID, deadline); err == nil {
			break
		}
	}
	if err != nil {
		return nil, fmt.Errorf("settle imported document %s: %w", artifactID, err)
	}
	rows, err := s.store.Pool.Query(ctx, `
		select block_id, id::text, state from asks
		where block_artifact_id = $1 and block_id is not null
		order by block_id
	`, artifactID)
	if err != nil {
		return nil, fmt.Errorf("read the block asks of imported document %s: %w", artifactID, err)
	}
	opened, err := pgx.CollectRows(rows, pgx.RowToStructByPos[ImportedBlockAskState])
	if err != nil {
		return nil, fmt.Errorf("read the block asks of imported document %s: %w", artifactID, err)
	}
	return opened, nil
}
