package docs

import (
	"context"
	"crypto/sha256"
	"sync"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// The re-read cache (dispatch://INFRA-7453, section 6, "The re-read cache"). Two compares a
// version write makes are made by rendering a stored version again: the latest version under
// holdsRendering (latestVersionRow.holds, readsAs) and the approved version under the carry
// (restoresApprovedText, approvedVersion). Each keeps the base's rule whole; what changes here is
// how often the render is made. A stored version never changes, so what one render of it leaves -
// the sums its compares need and the ids its cases read - is exact for as long as that version
// stands, and the room holds it: a resident room renders each such version at most once, and
// every later edit of it compares sums and renders nothing.
//
// The cache holds the latest and the approved version alone, keyed by version number, so it holds
// at most two entries, and one where a version is both: the one render the room makes of a
// version fills every field, whichever compare made it, so a latest version a person approves
// afterwards is a hit at the approval compare that follows.
//
// Where the render is made it is counted whole with its cause (wholeCauseOtherRenderer,
// wholeCauseRespelledVersion, wholeCauseApprovedVersion) and reaches the edit's log line
// (logAgentEdit). A cold edit, with no room, renders the version as the base does, counted whole
// with its cause and kept nowhere.
//
// An entry for a version this transaction queued and has not written (latestVersion answers it
// before the table, latestVersionRow.queued) stays on the transaction's ledger (Ledger.keepReread)
// and joins the room's cache in the ledger's after-commit step, where the publish already runs
// (Ledger.joinRereads); a rollback drops it with the version it was made for (Ledger.Discard),
// whose number the next transaction takes.

// wholeCauseOtherRenderer marks the whole render a version compare makes of a stored version
// another renderer version wrote, or that no renderer version stamped at all
// (pmdoc.OtherRenderer): a renderer change leaves every version stored before it in its
// renderer's spelling of its tree, and a version no renderer version stamps may hold any
// build's spelling, so only this build's render of that tree says whether the two hold one
// document. Both pay the one render, and the edit's line names this cause for it (the plan's
// section 6, raw line 217).
const wholeCauseOtherRenderer = "other renderer"

// wholeCauseRespelledVersion marks the whole render the latest-version compare makes of a version
// this renderer version wrote with no content-changing update since it, whose stored spelling
// differs from this rendering all the same (snapshotVersion's same-renderer branch): an edit that
// leaves the markdown as it was, on a version stored in another spelling of the same tree.
const wholeCauseRespelledVersion = "respelled version"

// wholeCauseApprovedVersion marks the whole render the carry makes of the approved version, for
// the text a version restores (restoresApprovedText) and for the verdict's own facts
// (approvedVersion, carryVerdictOver).
const wholeCauseApprovedVersion = "approved version"

// rereadEntry is what one whole re-render of one stored version left, exact for as long as that
// version stands:
//
//   - sum, pmdoc.RenderingSum of the version's re-rendering, which the holds compares answer from
//     (holdsRendering, readsAs): pmdoc.SameRendering compares two renderings without the line
//     feeds they end in, and the sum is over those same bytes;
//   - rendered and withoutAsks, the SHA-256 over the exact bytes of the two forms the approved
//     side of a carry verdict takes - the version's own rendering, and that rendering with the
//     server-owned attributes of its ask blocks taken off (attributeRemovalCase) - which
//     carryVerdictOver compares byte for byte, as renderSame does; tookAskAttrs says the second
//     form took anything off at all;
//   - rendersAsStored, whether the version's stored text is this build's render of its tree byte
//     for byte, which carryVerdictOver tests first;
//   - unmarked, the id of every check block of the version holding neither mark
//     (unmarkedCheckIDs), which checkMarksCase reads of the approved version;
//   - typed, the id of every typed block of the version (typedBlockIDs), which blockIDsStand
//     holds the new version to.
//
// Those two form sums are every form carryCases makes of the approved version: checkMarksCase
// takes nothing out of it. A case added that takes something out of it too holds its own form
// here (carryCase.takesFromApproved).
//
// An entry is written once, before anything shares it, and never changed, so a reader of the
// room's cache and a reader of the ledger's hold one value.
type rereadEntry struct {
	version         int
	sum             [sha256.Size]byte
	rendered        [sha256.Size]byte
	withoutAsks     [sha256.Size]byte
	tookAskAttrs    bool
	rendersAsStored bool
	unmarked        map[string]struct{}
	typed           map[string]struct{}
}

// rereadFactsOf is the entry one whole re-render of version number leaves, stored being the
// markdown that version holds and tree the tree it reads as. The render is counted whole with
// cause (wholeRenderAt), as every whole render an edit makes is, and recorded as every rendering
// of a whole document is (countDocumentRender). The tree is rendered again without the
// server-owned attributes of its ask blocks only where a block holds one, so a document holding
// none pays one render; that second rendering is of a tree derived from the document, which
// countDocumentRender does not record. Its error is the renderer's, which its caller answers as
// the base answers a version this build cannot render.
func rereadFactsOf(number int, stored string, tree *pmdoc.Node, cause string) (*rereadEntry, error) {
	defer wholeRenderAt("", cause)()
	rendering, err := pmdoc.Render(tree)
	countDocumentRender(rendering)
	if err != nil {
		return nil, err
	}
	entry := &rereadEntry{
		version:         number,
		sum:             pmdoc.RenderingSum(rendering),
		rendered:        sha256.Sum256([]byte(rendering)),
		rendersAsStored: rendering == stored,
		unmarked:        unmarkedCheckIDs(tree),
		typed:           typedBlockIDs(tree),
	}
	entry.withoutAsks = entry.rendered
	neutral, took := withoutAskServerAttributes(tree)
	if !took {
		return entry, nil
	}
	without, err := pmdoc.Render(neutral)
	if err != nil {
		return nil, err
	}
	entry.tookAskAttrs, entry.withoutAsks = true, sha256.Sum256([]byte(without))
	return entry, nil
}

// rereadCache is one room's re-read cache: the entry of its document's latest version and of its
// approved version, each nil until a compare makes one, under a lock of its own. The compares run
// on a writer's goroutine, outside the document's locks, and a room serves several writers at
// once, so the cache takes its own lock.
type rereadCache struct {
	mu       sync.Mutex
	latest   *rereadEntry
	approved *rereadEntry
}

// entry is the cache's entry for version number, from either slot: a version that is both the
// latest and the approved one is rendered once and found by both compares.
func (c *rereadCache) entry(number int) *rereadEntry {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.latest != nil && c.latest.version == number {
		return c.latest
	}
	if c.approved != nil && c.approved.version == number {
		return c.approved
	}
	return nil
}

// keep puts entry in the slot approved names, replacing what that slot held: a new latest version
// replaces the latest entry, a new approved version the approved one.
func (c *rereadCache) keep(entry *rereadEntry, approved bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if approved {
		c.approved = entry
		return
	}
	c.latest = entry
}

// rereadRoom is the re-read cache of artifactID's resident room, and nil where no room of this
// process holds the document: a cold edit renders the version it compares against as the base
// does and keeps nothing.
func (s *Service) rereadRoom(artifactID string) *rereadCache {
	if s == nil {
		return nil
	}
	_, rendering := s.residentRoom(artifactID)
	if rendering == nil {
		return nil
	}
	return &rendering.reread
}

// rereadVersion names the stored version a compare renders again: the document it is a version
// of, its number and its stored markdown, the cause the render it may make is counted with
// (wholeRenderAt), whether this transaction queued that version and has not written it, and
// which slot of the room's cache its entry belongs in (rereadCache.keep).
type rereadVersion struct {
	artifactID string
	number     int
	stored     string
	cause      string
	queued     bool
	approved   bool
}

// otherwiseBecause is the version named with cause where it carries none of its own: the
// latest-version compare learns its cause only once it knows the version's stamp
// (holdsRendering), while the approved version's compare carries `approved version` whichever
// stamp sends it to a render.
func (v rereadVersion) otherwiseBecause(cause string) rereadVersion {
	if v.cause == "" {
		v.cause = cause
	}
	return v
}

// rereadEntryOf is the entry a compare of version has made already: this transaction's own, for
// a version it has queued and not written, else the room's. Nil means this compare renders the
// version itself (rereadKeep takes what it leaves).
func rereadEntryOf(ctx context.Context, tx pgx.Tx, version rereadVersion) *rereadEntry {
	if entry := queueFor(ctx, tx).reread(version.artifactID, version.number); entry != nil {
		return entry
	}
	if cache := ledgerFrom(ctx).rereadService().rereadRoom(version.artifactID); cache != nil {
		return cache.entry(version.number)
	}
	return nil
}

// rereadKeep keeps entry, which a compare of version has just made: on this transaction's ledger
// where the version is one it queued and has not written, so that the entry joins the room only
// once that version is durable, and otherwise in the room's cache, in the slot the version
// names. A document with no resident room keeps nothing.
func rereadKeep(ctx context.Context, tx pgx.Tx, version rereadVersion, entry *rereadEntry) {
	if version.queued {
		queueFor(ctx, tx).keepReread(version.artifactID, entry, version.approved)
		return
	}
	if cache := ledgerFrom(ctx).rereadService().rereadRoom(version.artifactID); cache != nil {
		cache.keep(entry, version.approved)
	}
}

// rereadFacts is version's entry: the one a compare made already, or one this call makes by
// reading the version's stored markdown (pmdoc.ParseRendering) and rendering the tree it reads
// as whole, counted with the version's cause. A hit reads and renders nothing.
//
// Its error is that read's or that render's refusal of the version, which the caller answers as
// the base answers a version it cannot read: the holds compares take it as not held, and the
// carry reports it (skipUnreadableVersion).
func rereadFacts(ctx context.Context, tx pgx.Tx, version rereadVersion) (*rereadEntry, error) {
	if entry := rereadEntryOf(ctx, tx, version); entry != nil {
		// A compare that found its version in the other slot keeps it in its own too: the
		// approved version of a room is often the version a latest compare rendered first,
		// and the next version written takes the latest slot from it. One entry then stands
		// in both, and the approval compares after it are hits, which is what the one render
		// a room makes of a version is for.
		rereadKeep(ctx, tx, version, entry)
		return entry, nil
	}
	tree, err := pmdoc.ParseRendering(version.stored)
	if err != nil {
		return nil, err
	}
	return rereadFactsFrom(ctx, tx, version, tree)
}

// rereadFactsFrom is rereadFacts for a caller holding the version's tree already, read where its
// own refusal is reported (approvedVersion): it renders that tree whole, counted with the
// version's cause, and keeps what the render left.
func rereadFactsFrom(ctx context.Context, tx pgx.Tx, version rereadVersion, tree *pmdoc.Node) (*rereadEntry, error) {
	entry, err := rereadFactsOf(version.number, version.stored, tree, version.cause)
	if err != nil {
		return nil, err
	}
	rereadKeep(ctx, tx, version, entry)
	return entry, nil
}
