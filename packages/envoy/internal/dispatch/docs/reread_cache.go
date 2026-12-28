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

const wholeCauseOtherRenderer = "other renderer"

const wholeCauseRespelledVersion = "respelled version"

const wholeCauseApprovedVersion = "approved version"

type rereadEntry struct {
	version         int
	sum             [sha256.Size]byte
	text            string
	offsets         []pmdoc.BlockOffset
	layout          *pmdoc.Layout
	schema          pmdoc.SchemaContext
	rendersAsStored bool
	storedSum       [sha256.Size]byte
	checkMarks      map[string]pmdoc.CheckMarks
	typed           map[string]struct{}
	closing         map[string]bool
}

func rereadFactsOf(write *liveWrite, number int, stored, cause string, schema pmdoc.SchemaContext) (*rereadEntry, error) {
	tree, err := schema.ParseRendering(stored)
	if err != nil {
		return nil, err
	}
	return rereadFactsOfTree(write, number, stored, tree, cause, schema)
}

func rereadFactsOfTree(write *liveWrite, number int, stored string, tree *pmdoc.Node, cause string, schema pmdoc.SchemaContext) (*rereadEntry, error) {
	defer write.wholeRenderAt("", cause)()
	write.countWholeRender()
	rendering, offsets, layout, err := schema.RenderWithLayout(tree)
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
		schema:          schema,
		rendersAsStored: rendering == stored,
		storedSum:       sha256.Sum256(unsafe.Slice(unsafe.StringData(stored), len(stored))),
		checkMarks:      approvedCheckMarks(tree),
		typed:           schema.CarryTypedIDs(offsets),
	}
	if entry.rendersAsStored {
		entry.text = stored
	}
	nodes, _ := layout.CarryAskNodes()
	for id, node := range nodes {
		if closesWithReadingsForSchema(schema, node) {
			if entry.closing == nil {
				entry.closing = make(map[string]bool)
			}
			entry.closing[id] = true
		}
	}
	return entry, nil
}

type rereadCache struct {
	mu            sync.Mutex
	latest        *rereadEntry
	approved      *rereadEntry
	latestVersion int
}

func (c *rereadCache) entry(number int, schema pmdoc.SchemaContext) (held *rereadEntry, dropped bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, kept := range [...]*rereadEntry{c.latest, c.approved} {
		if kept == nil || kept.version != number {
			continue
		}
		if kept.schema.EqualEffective(schema) {
			return kept, false
		}
		dropped = true
	}
	return nil, dropped
}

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

func (c *rereadCache) advanceLatest(number int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.latestVersion = max(c.latestVersion, number)
	if c.latest != nil && c.latest.version < c.latestVersion {
		c.latest = nil
	}
}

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

type rereadVersion struct {
	artifactID string
	number     int
	stored     string
	cause      string
	queued     bool
	approved   bool
}

func (v rereadVersion) otherwiseBecause(cause string) rereadVersion {
	if v.cause == "" {
		v.cause = cause
	}
	return v
}

func rereadEntryOf(ctx context.Context, tx pgx.Tx, version rereadVersion, schema pmdoc.SchemaContext) (held *rereadEntry, dropped bool) {
	if entry := queueFor(ctx, tx).reread(version.artifactID, version.number); entry != nil {
		if entry.schema.EqualEffective(schema) {
			return entry, false
		}
		return nil, true
	}
	if cache := ledgerFrom(ctx).rereadService().rereadRoom(version.artifactID); cache != nil {
		return cache.entry(version.number, schema)
	}
	return nil, false
}

func rereadKeep(ctx context.Context, tx pgx.Tx, version rereadVersion, entry *rereadEntry) {
	if version.queued {
		queueFor(ctx, tx).keepReread(version.artifactID, entry, version.approved)
		return
	}
	if cache := ledgerFrom(ctx).rereadService().rereadRoom(version.artifactID); cache != nil {
		cache.keep(entry, version.approved)
	}
}

func rereadFacts(ctx context.Context, tx pgx.Tx, version rereadVersion, schema pmdoc.SchemaContext) (*rereadEntry, error) {
	entry, dropped := rereadEntryOf(ctx, tx, version, schema)
	if entry != nil {
		rereadKeep(ctx, tx, version, entry)
		return entry, nil
	}
	if dropped {
		version.cause = wholeCauseSchemaInstall
	}
	return rereadFactsFrom(ctx, tx, version, schema)
}

func rereadFactsFrom(ctx context.Context, tx pgx.Tx, version rereadVersion, schema pmdoc.SchemaContext) (*rereadEntry, error) {
	entry, err := rereadFactsOf(joinedLiveWrite(ctx, version.artifactID), version.number, version.stored, version.cause, schema)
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
