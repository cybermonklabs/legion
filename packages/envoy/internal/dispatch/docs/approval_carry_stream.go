package docs

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"log/slog"
	"strings"
	"sync"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

const wholeCauseApprovedVersion = "approved version"

const wholeCauseOtherRenderer = "other renderer"

const wholeCauseRespelledVersion = "respelled version"

const wholeCauseSchemaInstall = "schema install"

type approvedCarry struct {
	number          int
	storedSum       [sha256.Size]byte
	schema          pmdoc.Schema
	text            string
	layout          *pmdoc.Layout
	rendersAsStored bool
	otherRenderer   bool
	checkMarks      map[string]pmdoc.CheckMarks
	closing         map[string]bool
	asks            map[string]*pmdoc.Node
}

type approvedCarryCache struct {
	mu   sync.Mutex
	kept [2]*approvedCarry
}

func (c *approvedCarryCache) get(number int, schema pmdoc.Schema) *approvedCarry {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for i, entry := range c.kept {
		if entry != nil && entry.number == number && entry.schema == schema {
			c.kept[0], c.kept[i] = entry, c.kept[0]
			return entry
		}
	}
	return nil
}

func (c *approvedCarryCache) keep(entry *approvedCarry) {
	if c == nil || entry.schema == (pmdoc.Schema{}) {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if last := c.kept[0]; last != nil && last.number != entry.number {
		c.kept[1] = last
	}
	c.kept[0] = entry
}

func (c *approvedCarryCache) causeFor(number int, schema pmdoc.Schema, cause string) string {
	if c == nil {
		return cause
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, entry := range c.kept {
		if entry != nil && entry.number == number && entry.schema != schema {
			return wholeCauseSchemaInstall
		}
	}
	return cause
}

type stagedApprovedCarry struct {
	room  *approvedCarryCache
	entry *approvedCarry
}

func (l *Ledger) heldApprovedCarry(artifactID string, room *approvedCarryCache, number int, schema pmdoc.Schema) *approvedCarry {
	if l != nil && l.stepping {
		if staged := l.staged.approvedCarries[artifactID]; staged.entry != nil && staged.entry.number == number && staged.entry.schema == schema {
			return staged.entry
		}
	}
	return room.get(number, schema)
}

func (l *Ledger) keepApprovedCarry(artifactID string, room *approvedCarryCache, entry *approvedCarry) {
	if l != nil && l.stepping {
		if l.staged.approvedCarries == nil {
			l.staged.approvedCarries = map[string]stagedApprovedCarry{}
		}
		l.staged.approvedCarries[artifactID] = stagedApprovedCarry{room: room, entry: entry}
		return
	}
	if entry.schema != (pmdoc.Schema{}) && pmdoc.ServedSchema() == entry.schema {
		room.keep(entry)
	}
}

func (l *Ledger) approvedCarryCause(artifactID string, room *approvedCarryCache, number int, schema pmdoc.Schema, cause string) string {
	if l != nil && l.stepping && l.staged.overtakenCarries[artifactID] == number {
		return wholeCauseSchemaInstall
	}
	return room.causeFor(number, schema, cause)
}

func approvedCarryRoom(ctx context.Context, artifactID string) *approvedCarryCache {
	ledger := ledgerFrom(ctx)
	if ledger == nil || ledger.service == nil || ledger.service.srv == nil {
		return nil
	}
	live := ledger.service.srv.GetDoc(artifactID)
	if live == nil {
		return nil
	}
	if room := ledger.service.renderingOf(live); room != nil {
		return &room.approvedCarry
	}
	return nil
}

func buildApprovedCarry(write *liveWrite, cause string, schema pmdoc.Schema, number int, stored string, stamp *int) (*approvedCarry, error) {
	tree, err := pmdoc.ParseRendering(stored)
	if err != nil {
		return nil, err
	}
	defer write.wholeRenderAt("approvedCarry", cause)()
	write.countWholeRender()
	rendering, _, layout, err := pmdoc.RenderWithLayout(tree)
	countDocumentRender(rendering)
	if err != nil {
		return nil, err
	}
	if layout.Schema() != schema {
		schema = pmdoc.Schema{}
	}
	entry := &approvedCarry{
		number:          number,
		storedSum:       sha256.Sum256([]byte(stored)),
		schema:          schema,
		text:            rendering,
		layout:          layout,
		rendersAsStored: rendering == stored,
		otherRenderer:   pmdoc.OtherRenderer(stamp),
		checkMarks:      approvedCheckMarks(tree),
	}
	if entry.rendersAsStored {
		entry.text = stored
	}
	nodes, _ := layout.CarryAskNodes()
	entry.asks = nodes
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

var approvedCarryRead = `select ` + versions.IsDocument("v") + `, v.renderer_version, coalesce(` + versions.SchemaVersionOf("v") + `, 0),
		case when $3::boolean then sha256(convert_to(` + versions.TextOf("v") + `, 'UTF8')) end
	from artifact_versions v where v.artifact_id = $1 and v.number = $2`

func approvedCarryOf(ctx context.Context, logger *slog.Logger, tx pgx.Tx, artifactID string, number int, schema pmdoc.Schema) (*approvedCarry, bool, error) {
	if number < 1 {
		return nil, false, nil
	}
	ledger := ledgerFrom(ctx)
	room := approvedCarryRoom(ctx, artifactID)
	held := ledger.heldApprovedCarry(artifactID, room, number, schema)
	var document bool
	var stamp *int
	var declared int
	var sum []byte
	if err := tx.QueryRow(ctx, approvedCarryRead, artifactID, number, held != nil).Scan(&document, &stamp, &declared, &sum); err != nil {
		return nil, false, fmt.Errorf("read document version %d: %w", number, err)
	}
	if !document {
		return nil, false, nil
	}
	if held != nil && declared <= pmdoc.SchemaVersion() && bytes.Equal(sum, held.storedSum[:]) {
		return held, true, nil
	}
	stored, err := versions.Text(ctx, tx, artifactID, number)
	if err != nil {
		return nil, false, fmt.Errorf("read document version %d: %w", number, err)
	}
	if err := stored.Admit(); err != nil {
		return nil, false, skipUnreadableVersion(logger, artifactID, number, err)
	}
	cause := ledger.approvedCarryCause(artifactID, room, number, schema, wholeCauseApprovedVersion)
	entry, err := buildApprovedCarry(joinedLiveWrite(ctx, artifactID), cause, schema, number, stored.Text, stored.RendererVersion)
	if err != nil {
		return nil, false, skipUnreadableVersion(logger, artifactID, number, err)
	}
	ledger.keepApprovedCarry(artifactID, room, entry)
	return entry, true, nil
}

func storedVersionReadsAs(ctx context.Context, artifactID string, version versions.Stored, markdown, cause string, schema pmdoc.Schema) bool {
	if version.Admit() != nil {
		return false
	}
	ledger := ledgerFrom(ctx)
	room := approvedCarryRoom(ctx, artifactID)
	entry := ledger.heldApprovedCarry(artifactID, room, version.Number, schema)
	if entry == nil || entry.storedSum != sha256.Sum256([]byte(version.Text)) {
		var err error
		cause = ledger.approvedCarryCause(artifactID, room, version.Number, schema, cause)
		if entry, err = buildApprovedCarry(joinedLiveWrite(ctx, artifactID), cause, schema, version.Number, version.Text, version.RendererVersion); err != nil {
			return false
		}
		ledger.keepApprovedCarry(artifactID, room, entry)
	}
	return pmdoc.SameRendering(entry.text, markdown)
}

func carryLayoutUnder(layout *pmdoc.Layout, schema pmdoc.Schema) (carried *pmdoc.Layout, otherSchema bool) {
	if layout == nil {
		return nil, false
	}
	if layout.Schema() != schema {
		return nil, true
	}
	if _, census := layout.HoldsDecision(); !census {
		return nil, false
	}
	return layout, false
}

func answeredCarryAskBlocks(ctx context.Context, tx pgx.Tx, shown versionAsks, closing map[string]bool) (map[string]bool, error) {
	var ids []string
	for id, node := range shown.nodes {
		if closing[id] || closesWithReadings(node) {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return nil, nil
	}
	answers, err := readingAnswers(ctx, tx, ids, shown.rows, shown.sources)
	if err != nil {
		return nil, err
	}
	answered := make(map[string]bool, len(answers))
	for id, answer := range answers {
		if answer.answered {
			answered[id] = true
		}
	}
	return answered, nil
}

func carryVerdictFromBlocks(approved *approvedCarry, layout *pmdoc.Layout, markdown string, input carryInput, cases []carryCase) (string, bool, error) {
	if !approved.otherRenderer && !approved.rendersAsStored {
		return "", false, nil
	}
	compare := func(mask pmdoc.CarryMask) (pmdoc.CarryStream, pmdoc.CarryStream, error) {
		opts := pmdoc.CarryOptions{Mask: mask, ApproverAnswered: input.approverAnswered, Answered: input.answered, ApprovedMarks: approved.checkMarks}
		a, err := approved.layout.CarryStream(approved.text, opts)
		if err != nil {
			return a, pmdoc.CarryStream{}, err
		}
		opts.Version = true
		n, err := layout.CarryStream(markdown, opts)
		return a, n, err
	}
	var mask pmdoc.CarryMask
	for _, carried := range cases {
		mask |= carried.mask
	}
	a, n, err := compare(mask)
	if err != nil {
		return "", false, err
	}
	if !a.Took && !n.Took || !a.Equal(n) {
		return "", false, nil
	}
	standing := n.TypedIDs()
	for id := range a.TypedIDs() {
		if _, stands := standing[id]; !stands {
			return "", false, nil
		}
	}
	var changes []string
	for _, carried := range cases {
		if carried.mask == 0 {
			continue
		}
		a, n, err := compare(mask &^ carried.mask)
		if err != nil {
			return "", false, err
		}
		if a.Equal(n) {
			mask &^= carried.mask
		} else {
			changes = append(changes, carried.change)
		}
	}
	if len(changes) == 0 {
		return "", false, nil
	}
	if input.carriedTo > 0 {
		return strings.Join(changes, ", and ") + fmt.Sprintf(carriedChainReasonEnd, input.carriedTo), true, nil
	}
	return strings.Join(changes, ", and ") + carriedReasonEnd, true, nil
}
