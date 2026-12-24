package docs

import (
	"context"
	"crypto/sha256"
	"sync"
	"unsafe"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// The re-read cache holds one render of the latest and the approved stored version.
// A changing answer set selects pieces from that render's carry records; it does not
// parse the version again or make another whole rendering.
//
// The cache holds the latest and the approved version alone, keyed by version number, so it holds
// at most two entries, and one where a version is both: the one render the room makes of a
// version fills every field, whichever compare made it, so a latest version a person approves
// afterwards is a hit at the approval compare that follows.
//
// Where the render is made it is counted whole with its cause (wholeCauseOtherRenderer,
// wholeCauseRespelledVersion, wholeCauseApprovedVersion) and reaches the edit's log line
// (logAgentEdit). A cold edit, with no room, renders the version whole with its cause and
// retains no cache entry.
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
// document. Both pay one render, and the edit's line names this cause for it.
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
//   - version, the stored version number rereadCache.entry matches. rereadCache.keep and
//     rereadCache.advanceLatest use it to reject or release stale latest entries;
//   - sum, pmdoc.RenderingSum of the version's re-rendering, which the holds compares answer from
//     (holdsVersionRendering, versionReadsAs): pmdoc.SameRendering compares two renderings without the line
//     feeds they end in, and the sum is over those same bytes;
//   - text, offsets and layout, the exact rendering and its carry records, from which every
//     later answer/reading/attribute/check-mask comparison selects its pieces;
//   - rendersAsStored, whether the version's stored text is this build's render of its tree byte
//     for byte, which carryVerdictOver tests first;
//   - storedSum, the SHA-256 of the stored text the entry was made of, byte for byte. A compare
//     that reads only the version's row, not its text (approvedCarryVersion), takes the entry
//     only where the row's text has this sum, so the entry never answers for other bytes;
//   - checkMarks, the marks each check block of the version lacking one holds, by id
//     (approvedCheckMarks), which checkMarksCase reads of the approved version;
//   - closing, the ids of asks whose blocks admit trailing readings (closesWithReadings).
//     answeredCarryAskBlocks uses them to select which reading answers approval carry needs;
//   - typed, the id of every typed block of the version (typedBlockIDs), which blockIDsStand
//     holds the new version to.
//
// An entry is written once, before anything shares it, and never changed, so a reader of the
// room's cache and a reader of the ledger's hold one value.
type rereadEntry struct {
	version         int
	sum             [sha256.Size]byte
	text            string
	offsets         []pmdoc.BlockOffset
	layout          *pmdoc.Layout
	rendersAsStored bool
	storedSum       [sha256.Size]byte
	checkMarks      map[string]pmdoc.CheckMarks
	typed           map[string]struct{}
	closing         map[string]bool
}

// rereadFactsOf makes every carry fact during the version's one whole render.
// Equal stored and rendered text share one string. The tree is not retained: the layout
// keeps only compact agreement inputs, static variants and finite structural carry records.
func rereadFactsOf(number int, stored string, tree *pmdoc.Node, cause string) (*rereadEntry, error) {
	defer wholeRenderAt("", cause)()
	rendering, offsets, layout, err := pmdoc.RenderWithLayout(tree)
	countDocumentRender(rendering)
	if err != nil {
		return nil, err
	}
	entry := &rereadEntry{
		version:         number,
		sum:             pmdoc.RenderingSum(rendering),
		text:            rendering,
		offsets:         offsets,
		layout:          layout,
		rendersAsStored: rendering == stored,
		// Sum256 only reads its input, so the stored text is hashed in place, not copied.
		storedSum:  sha256.Sum256(unsafe.Slice(unsafe.StringData(stored), len(stored))),
		checkMarks: approvedCheckMarks(tree),
		typed:      typedBlockIDs(tree),
	}
	if entry.rendersAsStored {
		entry.text = stored
	}
	nodes, _ := layout.CarryAskNodes()
	for id, node := range nodes {
		if closesWithReadings(node) {
			if entry.closing == nil {
				entry.closing = make(map[string]bool)
			}
			entry.closing[id] = true
		}
	}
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
	// latestVersion is the newest version a committed local write has made durable. A compare
	// of an older snapshot may finish later, but must not retain that version as the latest.
	latestVersion int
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
	if entry.version >= c.latestVersion {
		c.latest = entry
	}
}

// advanceLatest releases the latest version's old rendering when a newer version commits,
// whether or not comparing the new version ever needs a re-read. The approved slot is
// independent: an approval may still name that old version.
func (c *rereadCache) advanceLatest(number int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.latestVersion = max(c.latestVersion, number)
	if c.latest != nil && c.latest.version < c.latestVersion {
		c.latest = nil
	}
}

// rereadRoom is the re-read cache of artifactID's resident room, and nil where no room of this
// process holds the document: a cold edit renders the compared version whole and keeps nothing.
// Entries belong to immutable version numbers, not to the room's current document state.
// This metadata lookup also runs after commit, when no transaction can read a deletion fence.
func (s *Service) rereadRoom(artifactID string) *rereadCache {
	if s == nil {
		return nil
	}
	live := s.srv.GetDoc(artifactID)
	if live == nil {
		return nil
	}
	rendering := s.renderingOf(live)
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
// (holdsVersionRendering), while the approved version's compare carries `approved version` whichever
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
// Its error is the read's or render's refusal of the version. The holds comparisons treat a
// refused version as not held; the carry reports it through skipUnreadableVersion.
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
	if service := ledgerFrom(ctx).rereadService(); service != nil {
		if live := service.srv.GetDoc(version.artifactID); live != nil {
			if room := service.renderingOf(live); room != nil {
				live.View(func(*crdt.ApplyView) {
					if room.rendering != nil && entry.text == room.rendering.markdown {
						entry.text = room.rendering.markdown
					}
				})
			}
		}
	}
	rereadKeep(ctx, tx, version, entry)
	return entry, nil
}
