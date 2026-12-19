package graphcensus

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// SweepActor is who states an orphaned document's node gone, and every stale lens: the
// block-index tick of this build, while it owes the object pass (docs'
// writeObjectNodesAnotherBuildWrote). The removal it completes was a person's, and the event that
// removal appended names them.
var SweepActor = model.Actor{Kind: "system", ID: "dispatch-block-index"}

// orphanSliceNodes is how many document nodes one statement of OrphanedDocumentNodes reads. The
// statement reads the heap row of each node it reads, to test its state, which graph_nodes_pkey
// does not hold: on a cold heap that is about one page a node, so a slice reads about a thousand
// pages, near 0.7 s at production's 0.687 ms a block read.
const orphanSliceNodes = 1000

// OrphanedDocumentNodes answers, in address order, at most limit of the document nodes the
// project census reads as orphaned at an issue's address: a node at any state but gone at an
// address no artifacts row holds, whose address names an issue. It reads the document nodes in
// slices of orphanSliceNodes in address order, each in a statement of its own that starts after
// the last address the slice before it read (orphanedDocumentSlice), until it holds limit nodes or
// has read every document node. A read with nothing to find reads every document node's heap row,
// which in one statement would hold its snapshot for as long as a cold heap takes to read: minutes
// for a hundred thousand documents. Each statement reads its slice's rows through the artifacts
// table's unique index on ref_key and the issues table's key.
// See docs/site/src/content/docs/dispatch/server/store-census.md ("Node and tuple store census")
// for how the census reports orphaned nodes.
//
// A document is the one kind of the four whose row a build deletes: no build deletes an issue, an
// ask or a message, and none of the four tables cascades a delete from another. Only an issue's
// document is removable, by the removal of an untouched document (api's removeArtifact), and this
// build's removal states the node gone in the transaction that deletes the row, as every release
// whose removal writes nodes does. A build of the marked delete deletes no document's row: it keeps
// the row, marks it and states nothing of the node. A build that writes no node states none gone,
// so a document it removes after a later build wrote the node leaves the node standing behind no
// row, which is all this read can find. No writer of this build commits a node before its row:
// each writes it in the transaction that writes its row.
func OrphanedDocumentNodes(ctx context.Context, q store.Queryer, limit int) ([]string, error) {
	return orphanedDocumentNodes(ctx, q, limit, orphanSliceNodes)
}

// orphanedDocumentSlice reads at most $2 document nodes in address order after the address $1,
// and answers how many it read, the last address it read (null where it read none) and, in address
// order, at most $3 of them that stand orphaned.
var orphanedDocumentSlice = `
	with slice as materialized (
		select n.id, n.state from graph_nodes n
		where n.kind = '` + graphstore.KindArtifact + `' and n.id > $1
		order by n.id
		limit $2
	)
	select (select count(*) from slice), (select max(id) from slice),
	       array(select n.id from slice n where ` + orphanedDocumentNode("n") + ` order by n.id limit $3)`

func orphanedDocumentNodes(ctx context.Context, q store.Queryer, limit, slice int) ([]string, error) {
	var orphaned []string
	after := ""
	for len(orphaned) < limit {
		var read int
		var last *string
		var found []string
		if err := q.QueryRow(ctx, orphanedDocumentSlice, after, slice, limit-len(orphaned)).Scan(&read, &last, &found); err != nil {
			return nil, fmt.Errorf("read the orphaned document nodes after %q: %w", after, err)
		}
		orphaned = append(orphaned, found...)
		if read < slice {
			break
		}
		after = *last
	}
	return orphaned, nil
}

func orphanedDocumentNode(n string) string {
	return n + `.state <> '` + graphstore.StateGone + `'
		  and not exists (select 1 from artifacts a where a.ref_key = ` + n + `.id)
		  and exists (select 1 from issues i where i.key = split_part(` + n + `.id, '/', 1))`
}

// ErrNotOrphaned is StateOrphanedGone's answer for a node it may not state gone, which it leaves
// as it is: the store holds no such node, or holds it gone already, or a row stands at its address
// by the time the call reads under its lock of the node, or its address is no issue's document.
var ErrNotOrphaned = errors.New("the node is not an orphaned document's")

// StateOrphanedGone states the orphaned document node at ref gone, as a release whose removal
// states the node gone would have stated it: the node as it stands, its state gone, at the time
// the store dates the address's next statement (graphstore.StatementTime), caused by the
// artifact.removed event the build that removed the row appended for the removal, the newest one
// of its issue naming the address, and at the sentinel where there is none. Only who states it
// differs, the block-index tick (SweepActor), since the person who removed it is the event's.
//
// It states nothing beneath the node gone. A document any release removes holds one empty
// version, whose index holds no block, so what stands under its node is the lenses invoked on it
// and what stands under each. Each such lens is stale already, since the row it recorded no longer
// stands at the address (refs.StaleSQL), so no read answers one, and StateStaleLensesGone, which
// the tick runs after this, takes each one gone with its whole subtree. A node a write moved under
// the document's node, which is no stale lens and stands under none, belongs to the document its
// own address names and stays as it is.
//
// It takes the store's lock order: the issue's owner lock first (events.LockOwnerRows), as the
// removal and every create of a document of that issue take it, held before the transaction
// begins since the address names the issue (holding), then the node's row `for update`, and only
// under that lock reads whether a row stands at the address. A create of this build writes the
// node and then the row in one transaction under that owner lock, so a create that got there first
// has committed its row when the read runs, and the node is left: the answer is ErrNotOrphaned, as
// it is for every node it leaves. An address that names no issue is no removable document's, which
// only an issue's are, and is left too.
//
// It stays for good: a rollback to any earlier release, and a write an older build makes in any
// later roll, still reach it.
func StateOrphanedGone(ctx context.Context, database *store.Store, ref string) error {
	_, err := store.RetryHeld(ctx, database.Pool, func() (struct{}, error) {
		return struct{}{}, stateOrphanedGoneOnce(ctx, database, ref)
	})
	return err
}

// stateOrphanedGoneOnce releases its whole transaction before RetryHeld waits for a legacy row.
func stateOrphanedGoneOnce(ctx context.Context, database *store.Store, ref string) error {
	issue, _, found := strings.Cut(ref, "/")
	if !found {
		return fmt.Errorf("%w: %s holds no issue key", ErrNotOrphaned, ref)
	}
	owners := events.OwnerRows{}
	owners.Add(issue, "")
	return pgx.BeginFunc(ctx, holding{database.Pool, owners.Hold()}, func(tx pgx.Tx) error {
		var isIssue bool
		if err := tx.QueryRow(ctx, `select exists (select 1 from issues where key = $1)`, issue).Scan(&isIssue); err != nil {
			return fmt.Errorf("read the issue of %s: %w", ref, err)
		}
		if !isIssue {
			return fmt.Errorf("%w: %s is no issue's document", ErrNotOrphaned, ref)
		}
		if err := events.LockOwnerRows(ctx, tx, owners); err != nil {
			return err
		}
		var state string
		switch err := tx.QueryRow(ctx, `select state from graph_nodes where kind = $1 and id = $2 for update`,
			graphstore.KindArtifact, ref).Scan(&state); {
		case errors.Is(err, pgx.ErrNoRows):
			return fmt.Errorf("%w: the store holds no node %s", ErrNotOrphaned, ref)
		case err != nil:
			return fmt.Errorf("lock the node of %s: %w", ref, err)
		case state == graphstore.StateGone:
			return fmt.Errorf("%w: the node of %s is gone", ErrNotOrphaned, ref)
		}
		if stands, err := ObjectRowStands(ctx, tx, graphstore.KindArtifact, ref); err != nil {
			return err
		} else if stands {
			return fmt.Errorf("%w: a row stands at %s", ErrNotOrphaned, ref)
		}
		node, _, err := graphstore.ReadNode[graphstore.NoAttributes](ctx, tx, graphstore.KindArtifact, ref)
		if err != nil {
			return err
		}
		removal := graphstore.NoEvent
		if err := tx.QueryRow(ctx, `
			select coalesce(max(id), $3) from events
			where issue_key = $1 and type = 'artifact.removed' and payload->'artifact'->>'ref_key' = $2
		`, issue, ref, graphstore.NoEvent).Scan(&removal); err != nil {
			return fmt.Errorf("read the removal event of %s: %w", ref, err)
		}
		removedAt, err := graphstore.StatementTime(ctx, tx, graphstore.KindArtifact, ref)
		if err != nil {
			return err
		}
		gone := graphstore.ArtifactNode(ref, node.Project, sessionParty(node.Parties), SweepActor, removedAt)
		gone.State = graphstore.StateGone
		uncaused := graphstore.PlanUncaused([]graphstore.Node{gone}, nil)
		if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
			graphstore.QueueNodes(b, uncaused)
			return nil
		}); err != nil {
			return fmt.Errorf("state the orphaned node of %s gone: %w", ref, err)
		}
		return graphstore.Caused(ctx, tx, uncaused, removal)
	})
}

// staleLenses reads the row of each stale lens that is not gone (refs.StaleSQL), as
// graphstore.ScanNode reads a node row: each lens that records a document's row
// (graphstore.AttributeArtifactID) whose row no longer stands at the address of the document it
// stands on, with the key of the issue that address names, `<issue key>/<slug>`, whose owner lock
// every writer under the lens takes (api's lockIssueOwner). Only a lens that records a row can be
// stale itself, so the read keeps those before it walks; every node under one is stale with it and
// is taken with it as graphstore.WriteState takes what stands beneath a node it takes gone. It
// reads the lenses of the store, through the primary key of graph_nodes.
var staleLenses = `
	select ` + graphstore.NodeColumnsOf(`stale`) + `, split_part(split_part(placed.to_id, '#', 1), '/', 1)
	from graph_nodes stale
	cross join lateral (
		` + refs.CurrentFarEndSQL(`'`+graphstore.KindLens+`'`, `stale.id`, graphstore.TuplePartOf) + `
	) placed
	where stale.kind = '` + graphstore.KindLens + `' and stale.state <> '` + graphstore.StateGone + `'
	  and stale.attributes->>'` + graphstore.AttributeArtifactID + `' is not null
	  and ` + refs.StaleSQL(`'`+graphstore.KindLens+`'`, `stale.id`) + `
	order by stale.id`

// readStaleLenses answers the row of each stale lens staleLenses reads, each with the issue its
// document's address names.
func readStaleLenses(ctx context.Context, q store.Queryer) (lenses []graphstore.Node, issues []string, err error) {
	rows, err := q.Query(ctx, staleLenses)
	if err != nil {
		return nil, nil, fmt.Errorf("read the stale lenses: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var issue string
		lens, err := graphstore.ScanNode[graphstore.LensAttributes](rows, &issue)
		if err != nil {
			return nil, nil, fmt.Errorf("read the stale lenses: %w", err)
		}
		lenses, issues = append(lenses, lens), append(issues, issue)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("read the stale lenses: %w", err)
	}
	return lenses, issues, nil
}

// StateStaleLensesGone states gone every stale lens the store holds that is not gone
// (refs.StaleSQL): a lens on a document, or on a block of one, whose recorded row
// (graphstore.AttributeArtifactID) no longer stands at the document's address, because the row is
// gone or another row stands there. Each goes with its whole part_of subtree, at every depth, its
// findings, its risks and the lenses on those, whoever may see each node, each written again as
// the store holds it but for its state, keeping its cause, with one state tuple at the sentinel
// signed by the block-index tick (SweepActor) at the database's clock, all in one write
// (graphstore.WriteState). It reads a lens stale whatever the state of the node at its document's
// address - live behind no row, gone behind no row, or live for the row a later create made
// there - since the recorded row, and not the node, is what tells which document the lens was
// written on. The block-index tick runs it after its orphan sweep (docs'
// writeObjectNodesAnotherBuildWrote), so a lens a removal by an earlier build left stale does not
// stay live in the store. It answers how many nodes it stated gone.
//
// It runs in a transaction of its own, as StateOrphanedGone does, and takes the store's lock order.
// It reads the stale lenses with no lock, and where there are none it takes no lock and writes
// nothing. Otherwise it takes the owner lock of each issue those lenses' documents name
// (events.LockOwnerRows), held before its transaction begins from the same read on the pool
// (beginHeldBatch), so it waits for no writer of those issues inside it. The api's reasoning and
// node-state writes take the same lock first (lockIssueOwner, or lockReasoningOwners for a write
// that asserts a prevented_by and for the pre-mortem conversion). The sweep reads the stale lenses
// again under those locks, keeping those of an issue it locked. Each read answers the row of each
// stale lens, so no lens is read again. It then reads the database's clock, reads what stands
// beneath each lens it kept, and writes the nodes, in ascending (kind, id), and their state
// tuples, in one graphstore.Write.
func StateStaleLensesGone(ctx context.Context, database *store.Store) (int, error) {
	var stated int
	// locked is the issues of the stale lenses the transaction's own read before its locks named,
	// the owners it locked: each read of the lenses' issues leaves its own here, and the
	// transaction's comes last (beginHeldBatch runs read on the pool, then lock in the transaction).
	var locked map[string]bool
	read := func(ctx context.Context, q store.Queryer) (events.OwnerRows, error) {
		_, issues, err := readStaleLenses(ctx, q)
		if err != nil {
			return nil, err
		}
		owners := events.OwnerRows{}
		locked = make(map[string]bool, len(issues))
		for _, issue := range issues {
			owners.Add(issue, "")
			locked[issue] = true
		}
		return owners, nil
	}
	lock := func(ctx context.Context, tx pgx.Tx, held events.OwnerRows) error {
		owners, err := read(ctx, tx)
		if err != nil {
			return err
		}
		return lockHeld(ctx, tx, held, owners)
	}
	err := inHeldBatch(ctx, database, read, lock, func(tx pgx.Tx) error {
		if len(locked) == 0 {
			return nil
		}
		lenses, issues, err := readStaleLenses(ctx, tx)
		if err != nil {
			return err
		}
		var at time.Time
		if err := tx.QueryRow(ctx, `select clock_timestamp()`).Scan(&at); err != nil {
			return fmt.Errorf("read the time of the stale lenses' gone: %w", err)
		}
		kept := lenses[:0]
		for index, lens := range lenses {
			if locked[issues[index]] {
				kept = append(kept, lens)
			}
		}
		gone, err := graphstore.WriteState(ctx, tx, kept, graphstore.StateGone, at.UTC(), SweepActor)
		if err != nil {
			return fmt.Errorf("state the nodes of %d stale lenses gone: %w", len(kept), err)
		}
		stated = len(gone)
		return nil
	})
	if err != nil {
		return 0, err
	}
	return stated, nil
}

// sessionParty is the session a document node's parties name, the empty string for a node of a
// project: graphstore.ArtifactNode takes the session and writes its party.
func sessionParty(parties []string) string {
	for _, party := range parties {
		if session, ok := strings.CutPrefix(party, "session:"); ok {
			return session
		}
	}
	return ""
}
