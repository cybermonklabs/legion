package texttreefill

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

// A Kind is one kind of row the fill reads, for a caller that cuts the rows into shards itself.
type Kind struct {
	Name string
	// ByUUID says that the rows' key is a uuid, stored.id.
	ByUUID bool
}

// Kinds is each kind of row the fill reads, in its order.
func Kinds() []Kind {
	kinds := make([]Kind, len(treeSources))
	for i, source := range treeSources {
		kinds[i] = Kind{Name: source.kind, ByUUID: strings.HasSuffix(source.after, "::uuid")}
	}
	return kinds
}

const (
	fillRowsTexts = 50
	fillRowsBytes = 8 << 20
)

// FillRows stores the display trees of the rows of one kind that are in the fill's window and that
// where, a condition on the row stored whose arguments start at $2, selects, and answers how many
// texts it read. It moves no
// cursor (FinishRows).
func FillRows(ctx context.Context, pool *store.Pool, kind, where string, args ...any) (int, error) {
	index, err := treeSourceAt(kind)
	if err != nil {
		return 0, err
	}
	source := treeSources[index]
	columns := strings.Join(append([]string{source.row}, source.texts...), ", ")
	rows, err := pool.Query(ctx, `select `+columns+` from `+source.from+` where `+source.walk+` and `+source.taken()+` and (`+where+`)`,
		append([]any{time.Now()}, args...)...)
	if err != nil {
		return 0, fmt.Errorf("read the stored texts of %q: %w", kind, err)
	}
	defer rows.Close()
	table, mode := texttrees.New(pool), texttrees.ModeOfKind(kind)
	var texts []texttrees.ModeText
	read, held := 0, 0
	flush := func() error {
		if err := table.StoreModes(ctx, texts); err != nil {
			return err
		}
		texts, held = texts[:0], 0
		return nil
	}
	for rows.Next() {
		_, _, found, err := source.scan(rows)
		if err != nil {
			return read, fmt.Errorf("read the stored texts of %q: %w", kind, err)
		}
		for _, text := range found {
			texts = append(texts, texttrees.ModeText{Mode: mode, Text: text})
			held += len(text)
			read++
		}
		if len(texts) >= fillRowsTexts || held >= fillRowsBytes {
			if err := flush(); err != nil {
				return read, err
			}
		}
	}
	if err := rows.Err(); err != nil {
		return read, fmt.Errorf("read the stored texts of %q: %w", kind, err)
	}
	return read, flush()
}

// PrepareRows makes the partition that FillRows stores into.
func PrepareRows(ctx context.Context, pool *store.Pool) error {
	return store.EnsureTextTreePartition(ctx, pool, pmdoc.DisplayTreeVersionNow())
}

// FinishRows records that every row stored by now has its trees, so a server of this parser
// version fills none.
func FinishRows(ctx context.Context, pool *store.Pool) (int, error) {
	version := pmdoc.DisplayTreeVersionNow()
	if _, err := pool.Exec(ctx, `insert into text_tree_rebuild (version, through, done) values ($1, now(), true)
		on conflict (version) do update set done = true`, version); err != nil {
		return version, fmt.Errorf("record the display trees of version %d as filled: %w", version, err)
	}
	return version, nil
}
