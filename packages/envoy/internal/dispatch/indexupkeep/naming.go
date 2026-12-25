package indexupkeep

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
)

// stampEvery stamps the tables this process's setting names (stamp) at once and then every every,
// until ctx ends, whether or not this process holds the lease. A process whose setting names no
// table stamps nothing.
func (u *Upkeep) stampEvery(ctx context.Context, every time.Duration) {
	if len(u.config.Tables) == 0 {
		return
	}
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	for {
		if err := u.stamp(ctx); err != nil && ctx.Err() == nil {
			u.log().Error(LinePass, "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// stamp sets named_at to now on each table of the record that this process's setting names, and
// records each named table with an HNSW graph that the record does not hold yet, as recordCycles
// first sees one, with whether its option is off. It starts no statement. A pass takes a recorded
// table as named by no server only once its stamp is older than NamedSettle (unnamed), so a server
// whose setting does not name a table yet, or no longer, leaves the table alone while a server whose
// setting names it runs, as during a roll that changes the setting.
func (u *Upkeep) stamp(ctx context.Context) error {
	rows, err := u.store.Pool.Query(ctx, `select table_name from public.index_upkeep_tables`)
	if err != nil {
		return fmt.Errorf("read the upkeep's tables: %w", err)
	}
	recorded, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("read the upkeep's tables: %w", err)
	}
	catalog, err := u.readCatalog(ctx, u.store.Pool, recorded)
	if err != nil {
		return err
	}
	for _, name := range sortedKeys(catalog) {
		t := catalog[name]
		if !u.named(t.schema, t.name) || len(t.graphs) == 0 && !slices.Contains(recorded, name) {
			continue
		}
		if err := u.exec(ctx, "record that this process names "+name, `insert into public.index_upkeep_tables (table_name, first_seen_option_off)
			values ($1, $2) on conflict (table_name) do update set named_at = now()`, name, optionIsOff(t.option)); err != nil {
			return err
		}
	}
	return nil
}

// unnamed reports whether a pass takes row's table as named by no server at now: this process's
// setting does not name it, and no process has stamped it for NamedSettle.
func (u *Upkeep) unnamed(row *tableRow, now time.Time) bool {
	return !u.namedQualified(row.name) && now.Sub(row.namedAt) >= NamedSettle
}
