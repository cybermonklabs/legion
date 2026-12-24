package texttrees

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/poolguard"
)

type Table struct {
	pool *store.Pool
}

func New(pool *store.Pool) Table { return Table{pool: pool} }

func For(st *store.Store) Table {
	if st == nil {
		return Table{}
	}
	return New(st.Pool)
}

var errNoPool = errors.New("texttrees: no database pool")

type Key struct {
	Sum  [32]byte
	Mode pmdoc.DisplayMode
}

type ModeTree struct {
	Key
	Tree json.RawMessage
}

type ModeText struct {
	Mode pmdoc.DisplayMode
	Text string
}

func ModeOfKind(kind string) pmdoc.DisplayMode {
	switch kind {
	case "comment", "message", "broadcast":
		return pmdoc.DisplayBody
	}
	return pmdoc.DisplayLatest
}

func StoreFor(ctx context.Context, st *store.Store, mode pmdoc.DisplayMode, texts ...string) error {
	if len(texts) == 0 || poolguard.HoldsPooledConnection(ctx) {
		return nil
	}
	return For(st).Store(ctx, mode, texts...)
}

func (t Table) Store(ctx context.Context, mode pmdoc.DisplayMode, texts ...string) error {
	if t.pool == nil {
		return errNoPool
	}
	trees := make([]ModeTree, 0, len(texts))
	for _, text := range texts {
		trees = appendStoredTree(trees, text, mode)
	}
	return t.StoreModeTrees(ctx, trees)
}

func (t Table) StoreModes(ctx context.Context, texts []ModeText) error {
	if t.pool == nil {
		return errNoPool
	}
	trees := make([]ModeTree, 0, len(texts))
	for _, text := range texts {
		trees = appendStoredTree(trees, text.Text, text.Mode)
	}
	return t.StoreModeTrees(ctx, trees)
}

func appendStoredTree(trees []ModeTree, text string, mode pmdoc.DisplayMode) []ModeTree {
	tree := pmdoc.DisplayTreeToStore(text, mode)
	if tree == nil {
		return trees
	}
	return append(trees, ModeTree{Key: Key{Sum: pmdoc.TextSum(text), Mode: mode}, Tree: tree})
}

func (t Table) StoreModeTrees(ctx context.Context, trees []ModeTree) error {
	if t.pool == nil {
		return errNoPool
	}
	sums := make([][]byte, 0, len(trees))
	modes := make([]int16, 0, len(trees))
	encoded := make([][]byte, 0, len(trees))
	seen := make(map[Key]struct{}, len(trees))
	for _, tree := range trees {
		if len(tree.Tree) == 0 {
			continue
		}
		if _, repeated := seen[tree.Key]; repeated {
			continue
		}
		seen[tree.Key] = struct{}{}
		sum := tree.Sum
		sums = append(sums, sum[:])
		modes = append(modes, int16(tree.Mode))
		encoded = append(encoded, tree.Tree)
	}
	if len(sums) == 0 {
		return nil
	}
	version := pmdoc.DisplayTreeVersionNow()
	if err := store.InsertTextTrees(ctx, t.pool, version, func(ctx context.Context) error {
		return t.storeTrees(ctx, version, sums, modes, encoded)
	}); err != nil {
		return fmt.Errorf("store %d display trees: %w", len(sums), err)
	}
	return nil
}

func (t Table) storeTrees(ctx context.Context, version int, sums [][]byte, modes []int16, encoded [][]byte) error {
	_, err := t.pool.Exec(ctx, storeTreesQuery, version, sums, modes, encoded)
	return err
}

const storeTreesQuery = `
	insert into text_trees (sum, mode, version, tree)
	select stored.sum, stored.mode, $1, stored.tree
	from unnest($2::bytea[], $3::smallint[], $4::bytea[]) as stored (sum, mode, tree)
	order by stored.sum, stored.mode
	on conflict do nothing`

const ReadStatement = `
	select candidate.sum, candidate.mode, candidate.tree
	from (
		select sum, mode, tree
		from text_trees
		where version = $1 and mode = any($3::smallint[]) and sum = any($2::bytea[])
		offset 0
	) as candidate
	where exists (
		select 1
		from unnest($2::bytea[], $3::smallint[]) as requested (sum, mode)
		where requested.sum = candidate.sum and requested.mode = candidate.mode
	)`

func (t Table) ReadKeys(ctx context.Context, keys []Key) (map[Key]json.RawMessage, error) {
	if t.pool == nil {
		return nil, errNoPool
	}
	if len(keys) == 0 {
		return nil, nil
	}
	sums := make([][]byte, 0, len(keys))
	modes := make([]int16, 0, len(keys))
	seen := make(map[Key]struct{}, len(keys))
	for index := range keys {
		key := &keys[index]
		mode := int16(key.Mode)
		if pmdoc.DisplayMode(mode) != key.Mode {
			continue
		}
		if _, repeated := seen[*key]; repeated {
			continue
		}
		seen[*key] = struct{}{}
		sums = append(sums, key.Sum[:])
		modes = append(modes, mode)
	}
	rows, err := t.pool.Query(ctx, ReadStatement, pmdoc.DisplayTreeVersionNow(), sums, modes)
	if err != nil {
		return nil, fmt.Errorf("read %d display trees: %w", len(keys), err)
	}
	defer rows.Close()
	stored := make(map[Key]json.RawMessage, len(seen))
	for rows.Next() {
		var sum pgtype.DriverBytes
		var mode int16
		var tree pgtype.DriverBytes
		if err := rows.Scan(&sum, &mode, &tree); err != nil {
			return nil, fmt.Errorf("read a stored display tree: %w", err)
		}
		key := Key{Sum: [32]byte(sum), Mode: pmdoc.DisplayMode(mode)}
		stored[key] = append(json.RawMessage(nil), tree...)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read %d display trees: %w", len(keys), err)
	}
	return stored, nil
}
