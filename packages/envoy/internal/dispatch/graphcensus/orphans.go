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

// OrphanedDocumentNodes answers, in address order, at most limit of the addresses
// document_nodes_owed holds (migration 20261207024210) whose node the project census reads as
// orphaned at an issue's address: a node at any state but gone at an address no artifacts row
// holds, whose address names an issue (orphanedDocumentNode). It reads every row of the queue,
// which holds only what is owed, probes each address's node through graph_nodes' primary key and
// each such node through the artifacts table's unique index on ref_key and the issues table's key,
// and applies limit to the orphans it finds, so an answer of limit addresses says that at least
// that many are owed (docs' writeObjectNodesAnotherBuildWrote reads limit+1 to tell whether it
// leaves any). So a read with nothing owed reads one empty table and no row or index of graph_nodes
// (TestTheObjectPassOrphanSweepReadsTheQueueAlone). The row of an address it answers stays until
// StateOrphanedGone states that node gone, or leaves it, in a transaction of its own.
//
// In the same statement it deletes each queue row it read whose address is no orphan - the store
// holds no node there, or holds it gone, or a row stands at the address - where the row still holds
// the enqueued_at the read saw. A removal that owes the address again while the read runs, as the
// release before removes a document made again at an owed address, moves enqueued_at and holds the
// row's lock until it commits (the trigger's `do update`): the delete waits for that lock, and once
// the removal commits, its recheck of the row finds enqueued_at moved and leaves the row, so the
// next read finds the orphan the removal left. A removal that committed before the read began is
// read as it stands, an orphan (TestTheOrphanSweepLosesNoAddressARemovalOwesAgainWhileItReads).
//
// The queue holds every orphan there is. A trigger on artifacts owes it the address of each row a
// delete removes that names an issue, whichever build sends the delete (migration
// 20261207024210), and migration 20261207024211 owed it the orphans that stood before that
// trigger. This build's removal deletes, in its own transaction, the row its own delete owed (api's
// removeArtifact), so only the removals of builds that state nothing leave rows for this read.
//
// A document is the one kind of the four whose row any build deletes: no build deletes an issue,
// an ask or a message, and none of the four tables cascades a delete from another. Only an issue's
// document is removable, by this build's removal and by the ones before it. This build's removal
// states the node gone in the transaction that deletes the row (api's removeArtifact); the release
// before this one writes no node and states none gone, so a document it removes after this build
// wrote the node leaves the node standing behind no row, which is all this read can find. No
// writer of this build commits a node before its row: each writes it in the transaction that
// writes its row.
func OrphanedDocumentNodes(ctx context.Context, q graphstore.Queryer, limit int) ([]string, error) {
	rows, err := q.Query(ctx, `
		with owed as (
			select o.ref_key, o.enqueued_at, exists (
				select 1 from graph_nodes n
				where n.kind = '`+graphstore.KindArtifact+`' and n.id = o.ref_key and `+orphanedDocumentNode("n")+`
			) as orphaned
			from document_nodes_owed o
		), settled as (
			delete from document_nodes_owed o using owed
			where o.ref_key = owed.ref_key and o.enqueued_at = owed.enqueued_at and not owed.orphaned
		)
		select ref_key from owed where orphaned order by ref_key limit $1
	`, limit)
	if err != nil {
		return nil, fmt.Errorf("read the orphaned document nodes: %w", err)
	}
	orphaned, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the orphaned document nodes: %w", err)
	}
	return orphaned, nil
}

// settleOwedDocumentNode deletes the row of one address ($1) from document_nodes_owed, which
// StateOrphanedGone sends in the transaction that decides the address's node.
const settleOwedDocumentNode = `delete from document_nodes_owed where ref_key = $1`

func orphanedDocumentNode(n string) string {
	return n + `.state <> '` + graphstore.StateGone + `'
		  and not exists (select 1 from artifacts a where a.ref_key = ` + n + `.id)
		  and exists (select 1 from issues i where i.key = split_part(` + n + `.id, '/', 1))`
}

// ErrNotOrphaned is StateOrphanedGone's answer for a node it may not state gone, which it leaves
// as it is: the store holds no such node, or holds it gone already, or a row stands at its address
// by the time the call reads under its lock of the node, or its address is no issue's document.
var ErrNotOrphaned = errors.New("the node is not an orphaned document's")

// StateOrphanedGone states the orphaned document node at ref gone, as this build's removal of the
// document would have stated it (api's removeArtifact): the node as it stands, its state gone, at
// the time the store dates the address's next statement (graphstore.StatementTime), caused by the
// artifact.removed event the release before this one appended for the removal, the newest one of
// its issue naming the address, and at the sentinel where there is none. Only who states it
// differs, the block-index tick (SweepActor), since the person who removed it is the event's.
//
// It states nothing beneath the node gone. A document any release removes holds one empty version
// (api's artifactIsUntouched), whose index holds no block, so what stands under its node is the
// lenses invoked on it and what stands under each. Each such lens is stale already, since the row
// it recorded no longer stands at the address (refs.StaleSQL), so no read answers one, and
// StateStaleLensesGone, which the tick runs after this, takes each one gone with its whole subtree.
// A node a write moved under the document's node, which is no stale lens and stands under none,
// belongs to the document its own address names and stays as it is.
//
// It takes the store's lock order: the issue's owner lock first (events.LockOwnerRows), as the
// removal and every create of a document of that issue take it, then the node's row `for
// update`, and only under that lock reads whether a row stands at the address. A create of this
// build writes the node and then the row in one transaction under that owner lock, so a create
// that got there first has committed its row when the read runs, and the node is left: the answer
// is ErrNotOrphaned, as it is for every node it leaves. An address that names no issue is no
// removable document's, which only an issue's are, and is left too.
//
// In the transaction that decides the node it deletes the address's row of document_nodes_owed,
// the queue OrphanedDocumentNodes reads, after the locks and the read it decided by, whether it
// states the node gone or leaves it: either way the address owes the sweep nothing more, and a
// removal at the address after this transaction owes it again through the queue's trigger
// (migration 20261207024210). So the answer for a node it leaves comes once that delete has
// committed. An address that holds no issue key is left with no transaction, since the trigger
// owes no such address.
//
// It stays for good: a rollback to any earlier release, and a write an older build makes in any
// later roll, still reach it.
func StateOrphanedGone(ctx context.Context, database *store.Store, ref string) error {
	issue, _, found := strings.Cut(ref, "/")
	if !found {
		return fmt.Errorf("%w: %s holds no issue key", ErrNotOrphaned, ref)
	}
	var left error
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		var err error
		if left, err = lockOrphanedNode(ctx, tx, issue, ref); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, settleOwedDocumentNode, ref); err != nil {
			return fmt.Errorf("delete the queue row of %s: %w", ref, err)
		}
		if left != nil {
			return nil
		}
		node, _, err := graphstore.ReadNode(ctx, tx, graphstore.KindArtifact, ref)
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
	}); err != nil {
		return err
	}
	return left
}

// lockOrphanedNode takes in tx the locks StateOrphanedGone decides the node at ref under, in the
// store's lock order - the owner lock of issue, the issue ref names, then the node's row - and
// answers why it leaves the node (an ErrNotOrphaned), or nil for an orphan it states gone: issue is
// no issue, the store holds no node at ref or holds it gone, or, read under the node's lock, a row
// stands at ref. Its error is a read or a lock that failed.
func lockOrphanedNode(ctx context.Context, tx pgx.Tx, issue, ref string) (left, err error) {
	var isIssue bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from issues where key = $1)`, issue).Scan(&isIssue); err != nil {
		return nil, fmt.Errorf("read the issue of %s: %w", ref, err)
	}
	if !isIssue {
		return fmt.Errorf("%w: %s is no issue's document", ErrNotOrphaned, ref), nil
	}
	owners := events.OwnerRows{}
	owners.Add(issue, "")
	if err := events.LockOwnerRows(ctx, tx, owners); err != nil {
		return nil, err
	}
	var state string
	switch err := tx.QueryRow(ctx, `select state from graph_nodes where kind = $1 and id = $2 for update`,
		graphstore.KindArtifact, ref).Scan(&state); {
	case errors.Is(err, pgx.ErrNoRows):
		return fmt.Errorf("%w: the store holds no node %s", ErrNotOrphaned, ref), nil
	case err != nil:
		return nil, fmt.Errorf("lock the node of %s: %w", ref, err)
	case state == graphstore.StateGone:
		return fmt.Errorf("%w: the node of %s is gone", ErrNotOrphaned, ref), nil
	}
	switch stands, err := ObjectRowStands(ctx, tx, graphstore.KindArtifact, ref); {
	case err != nil:
		return nil, err
	case stands:
		return fmt.Errorf("%w: a row stands at %s", ErrNotOrphaned, ref), nil
	}
	return nil, nil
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
func readStaleLenses(ctx context.Context, tx pgx.Tx) (lenses []graphstore.Node, issues []string, err error) {
	rows, err := tx.Query(ctx, staleLenses)
	if err != nil {
		return nil, nil, fmt.Errorf("read the stale lenses: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var issue string
		lens, err := graphstore.ScanNode(rows, &issue)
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
// (events.LockOwnerRows). The api's reasoning and node-state writes take the same lock first
// (lockIssueOwner, or lockReasoningOwners for a write that asserts a prevented_by and for
// the pre-mortem conversion). The sweep reads the stale lenses again under those locks,
// keeping those of an issue it locked. Each read answers the row of each stale lens, so no lens is
// read again. It then reads the database's clock, reads what stands beneath each lens it kept, and
// writes the nodes, in ascending (kind, id), and their state tuples, in one graphstore.Write.
func StateStaleLensesGone(ctx context.Context, database *store.Store) (int, error) {
	var stated int
	err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		_, issues, err := readStaleLenses(ctx, tx)
		if err != nil || len(issues) == 0 {
			return err
		}
		owners, locked := events.OwnerRows{}, map[string]bool{}
		for _, issue := range issues {
			owners.Add(issue, "")
			locked[issue] = true
		}
		if err := events.LockOwnerRows(ctx, tx, owners); err != nil {
			return err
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
