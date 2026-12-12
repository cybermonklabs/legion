package docs

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The pauses before a write's commit (PauseBeforeOwnRead, PauseBeforeCommit) let a test prove that
// a write's own transaction states a version's typed blocks: the test parks the write once its
// statements have run, releases it to read those blocks' rows inside its own transaction and log
// what it read, keeps it parked before its commit while it reads the same rows on a connection of
// its own, and then lets it commit. A transaction at read committed also sees rows other
// transactions committed, so only the test's own read, made after the write's read and before the
// write's commit, tells the write's rows from another transaction's.

// BeforeCommitReadMessage is the message of the line a live write released from
// PauseBeforeOwnRead logs once it has read, inside its own transaction and before that
// transaction commits, the store's rows of the requirements, checks and plan tasks of the version
// it wrote and of the version before it, and of each block their placement climbs through
// (Ledger.readBeforeCommit). `room` names the document, `transaction` the id of the write's
// transaction, and `rows` holds what it read, a StoreRowsForTest as JSON; a read that failed logs
// `error` in its place.
const BeforeCommitReadMessage = "dispatch: test hook read a parked write's typed blocks in its own transaction"

// StoreNodeKey is one node of the node and tuple store, named as the store keys it.
type StoreNodeKey struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

// StoreRowsForTest is what ReadStoreRowsForTest read of some nodes of one document: the nodes it
// was asked for, in that order (Read); the graph_nodes row of each the store holds (Nodes); every
// graph_tuples row out of each of them, and every prevented_by row into one, retractions and
// values among them, in log order (Tuples); and the document_blocks rows (Blocks), the
// document_block_texts rows (Texts) and the block_refs rows (Refs) of the document's blocks among
// them. Each row is the whole row as JSON, every column it holds, each time in UTC
// (normalizedRowForTest), so two reads of one row compare equal byte for byte whichever process
// read it, and a row a later write added, dropped or changed compares unequal. Transaction is the
// id of the transaction a write released from PauseBeforeOwnRead read them in, and empty for every
// other read.
type StoreRowsForTest struct {
	Transaction  string            `json:"transaction,omitempty"`
	Read         []StoreNodeKey    `json:"read"`
	Nodes        []json.RawMessage `json:"nodes"`
	Tuples       []json.RawMessage `json:"tuples"`
	Blocks       []json.RawMessage `json:"blocks"`
	Texts        []json.RawMessage `json:"texts"`
	Refs         []json.RawMessage `json:"refs"`
	FactsVersion *int              `json:"facts_version"`
}

// Count is how many rows the read found, of every table it read.
func (r StoreRowsForTest) Count() int {
	return len(r.Nodes) + len(r.Tuples) + len(r.Blocks) + len(r.Texts) + len(r.Refs)
}

// ReadStoreRowsForTest reads through q the rows StoreRowsForTest holds of nodes, blocks of the
// document artifactID whose ref_key is refKey among them: the same statements whether a write
// released from PauseBeforeOwnRead runs them in its own transaction or cmd/dispatch runs them on a
// connection of the test's own, so both reads answer one form.
func ReadStoreRowsForTest(ctx context.Context, q store.Queryer, artifactID, refKey string, nodes []StoreNodeKey) (StoreRowsForTest, error) {
	rows := StoreRowsForTest{Read: slices.Clone(nodes)}
	kinds := make([]string, len(nodes))
	ids := make([]string, len(nodes))
	var blocks []string
	for index, node := range nodes {
		kinds[index], ids[index] = node.Kind, node.ID
		if block, own := strings.CutPrefix(node.ID, refKey+"#"); own && node.Kind == refs.BlockNodeKind {
			blocks = append(blocks, block)
		}
	}
	if err := q.QueryRow(ctx, `select (select facts_version from document_block_versions where artifact_id = $1::uuid)`, artifactID).Scan(&rows.FactsVersion); err != nil {
		return StoreRowsForTest{}, fmt.Errorf("read the complete facts version of %s: %w", artifactID, err)
	}
	reads := []struct {
		what string
		into *[]json.RawMessage
		sql  string
		args []any
	}{{
		what: "the nodes", into: &rows.Nodes, args: []any{kinds, ids},
		sql: `select to_jsonb(n) from unnest($1::text[], $2::text[]) with ordinality as k (kind, id, at)
			join graph_nodes n on n.kind = k.kind and n.id = k.id order by k.at`,
	}, {
		what: "the tuples", into: &rows.Tuples, args: []any{kinds, ids, graphstore.TuplePreventedBy},
		sql: `select to_jsonb(t) from (
				select t.* from unnest($1::text[], $2::text[]) as k (kind, id)
				join graph_tuples t on t.from_kind = k.kind and t.from_id = k.id
				union
				select t.* from unnest($1::text[], $2::text[]) as k (kind, id)
				join graph_tuples t on t.to_kind = k.kind and t.to_id = k.id and t.kind = $3
			) t order by t.seq`,
	}, {
		what: "the block rows", into: &rows.Blocks, args: []any{artifactID, blocks},
		sql: `select to_jsonb(d) from document_blocks d
			where d.artifact_id = $1::uuid and d.block_id = any($2::text[]) order by d.block_id`,
	}, {
		what: "the block texts", into: &rows.Texts, args: []any{artifactID, blocks},
		sql: `select to_jsonb(t) from document_block_texts t
			where t.artifact_id = $1::uuid and t.block_id = any($2::text[]) order by t.block_id, t.version`,
	}, {
		what: "the block links", into: &rows.Refs, args: []any{artifactID, blocks},
		sql: `select to_jsonb(r) from block_refs r
			where r.artifact_id = $1::uuid and r.block_id = any($2::text[]) order by r.block_id, r.kind, r.to_kind, r.to_id`,
	}}
	for _, read := range reads {
		found, err := q.Query(ctx, read.sql, read.args...)
		if err != nil {
			return StoreRowsForTest{}, fmt.Errorf("read %s of %s: %w", read.what, artifactID, err)
		}
		for found.Next() {
			var row []byte
			if err := found.Scan(&row); err != nil {
				found.Close()
				return StoreRowsForTest{}, fmt.Errorf("scan %s of %s: %w", read.what, artifactID, err)
			}
			normalized, err := normalizedRowForTest(row)
			if err != nil {
				found.Close()
				return StoreRowsForTest{}, fmt.Errorf("read %s of %s: %w", read.what, artifactID, err)
			}
			*read.into = append(*read.into, normalized)
		}
		found.Close()
		if err := found.Err(); err != nil {
			return StoreRowsForTest{}, fmt.Errorf("read %s of %s: %w", read.what, artifactID, err)
		}
	}
	return rows, nil
}

// normalizedRowForTest is row, one row as Postgres's to_jsonb writes it, written again with its
// members in name order and each time it holds in UTC to the nanosecond: to_jsonb writes a
// timestamptz at the offset of the session's time zone, which two connections may not share.
func normalizedRowForTest(row []byte) (json.RawMessage, error) {
	decoder := json.NewDecoder(bytes.NewReader(row))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, err
	}
	return json.Marshal(utcTimesForTest(value))
}

// utcTimesForTest is value with each string in it that reads as an RFC 3339 time written again in
// UTC (normalizedRowForTest).
func utcTimesForTest(value any) any {
	switch held := value.(type) {
	case map[string]any:
		for name, member := range held {
			held[name] = utcTimesForTest(member)
		}
	case []any:
		for index, member := range held {
			held[index] = utcTimesForTest(member)
		}
	case string:
		if at, err := time.Parse(time.RFC3339Nano, held); err == nil {
			return at.UTC().Format(time.RFC3339Nano)
		}
	}
	return value
}

// typedBlockNodesForTest is the node of each requirement, check and plan task of blocks, the
// rendered blocks of one version of the document whose ref_key is refKey, and of each block
// their placement climbs through up to the document's top (refs.PlaceBlocks,
// refs.ParentPositions), in document order, each once: the blocks the write that accepts that
// version states whatever its size.
func typedBlockNodesForTest(refKey string, blocks []model.ArtifactBlock) []StoreNodeKey {
	nodes, placed, parents := refs.PlaceBlocks(refKey, blocks)
	parentAt := refs.ParentPositions(len(nodes), placed, parents)
	wanted := make([]bool, len(nodes))
	for _, position := range placed {
		if !slices.Contains(refs.AcceptedBlockTypes, nodes[position].Type) {
			continue
		}
		for at := position; at >= 0 && !wanted[at]; at = parentAt[at] {
			wanted[at] = true
		}
	}
	var keys []StoreNodeKey
	for position, node := range nodes {
		if wanted[position] {
			keys = append(keys, StoreNodeKey{Kind: refs.BlockNodeKind, ID: refs.BlockAddress(refKey, node.ID)})
		}
	}
	return keys
}

// parkBeforeCommit parks this transaction, for each document it writes live that a test armed a
// pause for (ArmLiveWritePause), at PauseBeforeOwnRead and then at PauseBeforeCommit: commitReading
// calls it once the write phase, the steps after it and the caller's read have run, and before the
// commit. Once the test releases the first, the transaction reads in itself the rows of the
// document's typed blocks (readBeforeCommit), before it parks at the second. On a service built
// without Deps.TestHooks it is a nil check.
func (l *Ledger) parkBeforeCommit(ctx context.Context) {
	if l.service == nil || l.service.hooks == nil {
		return
	}
	hooks, logger := l.service.hooks, l.service.logger
	for _, artifactID := range l.order {
		if hooks.parkLiveWrite(logger, artifactID, PauseBeforeOwnRead) {
			l.readBeforeCommit(ctx, artifactID)
		}
		hooks.parkLiveWrite(logger, artifactID, PauseBeforeCommit)
	}
}

// readBeforeCommit reads, in this transaction, the rows of the typed blocks of the tree the
// transaction wrote to artifactID (writtenRendering), each with the blocks its placement climbs
// through (typedBlockNodesForTest), and of the typed blocks of the version of the document before
// the one it wrote, at the addresses the store keys them by over the document's ref_key as this
// transaction reads it, with the id of the transaction, and logs them on one
// BeforeCommitReadMessage line. The version before's typed blocks are what a version that removes
// them states gone. They are its typed blocks alone, without the blocks they climb through
// (VersionBlocks): a read of a stored version mints a new id for each untyped block, a list among
// them, so only a typed block names the node the store holds under the same id.
func (l *Ledger) readBeforeCommit(ctx context.Context, artifactID string) {
	logger := l.service.log()
	var refKey string
	var transaction *string
	var before *string
	if err := l.tx.QueryRow(ctx, `
		select a.ref_key, pg_current_xact_id_if_assigned()::text,
		       (select v.markdown from artifact_versions v where v.artifact_id = a.id and v.markdown is not null
		        order by v.number desc offset 1 limit 1)
		from artifacts a where a.id = $1::uuid
	`, artifactID).Scan(&refKey, &transaction, &before); err != nil {
		logger.Error(BeforeCommitReadMessage, "room", artifactID, "error", fmt.Errorf("read the document's ref_key, the transaction's id and the version before: %w", err))
		return
	}
	nodes := typedBlockNodesForTest(refKey, offsetBlocks(l.writtenRendering(artifactID).offsets))
	if before != nil {
		_, blocks, err := VersionBlocks(*before)
		if err != nil {
			logger.Error(BeforeCommitReadMessage, "room", artifactID, "error", fmt.Errorf("read the version before: %w", err))
			return
		}
		for _, block := range blocks {
			key := StoreNodeKey{Kind: refs.BlockNodeKind, ID: refs.BlockAddress(refKey, block.ID)}
			if slices.Contains(refs.AcceptedBlockTypes, block.Type) && !slices.Contains(nodes, key) {
				nodes = append(nodes, key)
			}
		}
	}
	rows, err := ReadStoreRowsForTest(ctx, l.tx, artifactID, refKey, nodes)
	if err == nil && transaction != nil {
		rows.Transaction = *transaction
	}
	var encoded []byte
	if err == nil {
		encoded, err = json.Marshal(rows)
	}
	if err != nil {
		logger.Error(BeforeCommitReadMessage, "room", artifactID, "error", err)
		return
	}
	logger.Info(BeforeCommitReadMessage, "room", artifactID, "transaction", rows.Transaction, "rows", string(encoded))
}
