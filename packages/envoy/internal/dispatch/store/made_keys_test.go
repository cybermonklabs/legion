package store

import (
	"context"
	"fmt"
	"maps"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

type madeKeys struct {
	started bool
	prior   struct{ constraints, relations []uint32 }
	made    map[uint32]string
}

func (k *madeKeys) keys(ctx context.Context, q pgmigrate.Querier) (map[uint32]string, error) {
	if err := k.baseline(ctx, q); err != nil {
		return nil, err
	}
	return k.made, nil
}

func (k *madeKeys) held() []uint32 {
	return slices.Collect(maps.Keys(k.made))
}

func (k *madeKeys) baseline(ctx context.Context, q pgmigrate.Querier) error {
	if k.started {
		return nil
	}
	k.started = true
	rows, err := q.Query(ctx, `select oid from pg_constraint where contype in ('p', 'u') and not condeferrable`, pgx.QueryExecModeSimpleProtocol)
	if err == nil {
		var made []uint32
		if made, err = pgx.CollectRows(rows, pgx.RowTo[uint32]); err == nil {
			k.add(made, "the baseline, or the runner with its own tables")
		}
	}
	if err != nil {
		return fmt.Errorf("read the keys the baseline made: %w", err)
	}
	return nil
}

func (k *madeKeys) add(oids []uint32, statement string) {
	if k.made == nil {
		k.made = map[uint32]string{}
	}
	for _, oid := range oids {
		k.made[oid] = statement
	}
}

func (k *madeKeys) before(ctx context.Context, q pgmigrate.Querier, migration pgmigrate.Migration, piece int) error {
	if err := k.baseline(ctx, q); err != nil {
		return err
	}
	if !createsTable(migration.SQL, piece) {
		return nil
	}
	if err := q.QueryRow(ctx, `select array(select oid from pg_constraint where contype in ('p', 'u')),
			array(select oid from pg_class where relkind in ('r', 'p'))`, pgx.QueryExecModeSimpleProtocol).
		Scan(&k.prior.constraints, &k.prior.relations); err != nil {
		return fmt.Errorf("read the constraints and tables before %s's statement %d: %w", migration.Name, piece, err)
	}
	return nil
}

func (k *madeKeys) after(ctx context.Context, q pgmigrate.Querier, migration pgmigrate.Migration, piece int) error {
	if !createsTable(migration.SQL, piece) {
		return nil
	}
	rows, err := q.Query(ctx, `select oid from pg_constraint where contype in ('p', 'u') and not condeferrable
		and oid <> all($1::oid[]) and conrelid <> all($2::oid[])`, pgx.QueryExecModeSimpleProtocol, k.prior.constraints, k.prior.relations)
	if err == nil {
		var made []uint32
		if made, err = pgx.CollectRows(rows, pgx.RowTo[uint32]); err == nil {
			k.add(made, fmt.Sprintf("%s line %d", migration.Name, readLater(migration.SQL).pieces[piece].line))
		}
	}
	if err != nil {
		return fmt.Errorf("read the keys %s's statement %d made with their tables: %w", migration.Name, piece, err)
	}
	return nil
}

var createTableReadings memo[[]bool]

func createsTable(sql string, piece int) bool {
	creates := createTableReadings.get(sql, func(sql string) []bool {
		read, err := pgmigrate.ReadPieces(sql)
		if err != nil {
			return nil
		}
		creates := make([]bool, len(read.Pieces))
		for i, p := range read.Pieces {
			creates[i] = slices.ContainsFunc(p.Placed, func(placed pgmigrate.Placed) bool {
				_, ok := placed.Statement.(pgmigrate.CreateTable)
				return ok && !placed.InBody
			})
		}
		return creates
	})
	return piece < len(creates) && creates[piece]
}
