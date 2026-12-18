package upkeeptest

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/indexupkeep"
)

// caseQ: a roll that names a table. A server whose setting names q_kept passes alone; a second
// server whose setting also names q_new, whose option is already off, starts beside it, as a roll
// starts a pod of the new setting beside one of the old. The second passes every 2 s, the first
// every second: a server serves each period of its own interval that no pass has served, so both
// make passes, as pods whose ticks fall at different moments take turns. A failing gauge refuses
// every rebuild, so only the option changes and the record move. While both servers pass, q_new
// keeps its option off, the first server writes no option line for it, and the record keeps it,
// first seen with its option off. Once the second server has stopped and the record dates the last
// time a server named q_new an hour back, past the settle, the first server's passes reset q_new's
// option and forget it.
func (h Harness) caseQ(ctx context.Context) (err error) {
	kept := table{name: "q_kept", hnsw: 1, rows: 200}
	added := table{name: "q_new", hnsw: 2, rows: 200, optionOff: true}
	for _, t := range []table{kept, added} {
		if err = h.makeTable(ctx, t); err != nil {
			return err
		}
	}
	failing := Passing()
	failing.Error = "the fixed gauge answers an error"
	if err = WriteGauge(h.GaugeFile, failing); err != nil {
		return err
	}
	name := qualified(added.name)
	old, err := h.start("q-old", qualified(kept.name), nil)
	if err != nil {
		return err
	}
	defer stopped(&err, old)
	if err = h.waitPasses(ctx, old, 0, 2); err != nil {
		return err
	}
	next, err := h.start("q-new", qualified(kept.name)+","+name, map[string]string{"DISPATCH_TEST_INDEX_UPKEEP_INTERVAL": "2s"})
	if err != nil {
		return err
	}
	defer stopped(&err, next)
	recordCtx, cancelRecord := bounded(ctx, 2*time.Minute)
	defer cancelRecord()
	if err = h.wait(recordCtx, "the record of "+name, func() (bool, error) {
		record, err := h.tableRecord(ctx, name)
		return record != nil, err
	}); err != nil {
		return err
	}
	// Each pass of the first server from here reads q_new from the record.
	mark := from(old)
	if err = h.waitPasses(ctx, old, mark, 3); err != nil {
		return fmt.Errorf("the server that does not name %s made no three passes beside the one that does: %w", name, err)
	}
	option, err := h.Option(ctx, name)
	if err != nil {
		return err
	}
	record, err := h.tableRecord(ctx, name)
	if err != nil {
		return err
	}
	if err = judgeNamedElsewhereKept(option, record, after(old, 0, indexupkeep.LineOption, name)); err != nil {
		return err
	}
	beside := passes(old, mark)
	if err = next.Stop(); err != nil {
		return err
	}
	// No server names q_new now; the record dates its last naming past the settle.
	if err = h.unname(ctx, name); err != nil {
		return err
	}
	mark = from(old)
	var tableRows, indexRows int
	settleCtx, cancel := bounded(ctx, 2*time.Minute)
	defer cancel()
	waitErr := h.wait(settleCtx, name+"'s reset and its record forgotten", func() (bool, error) {
		var err error
		tableRows, indexRows, err = h.recordRows(ctx, name)
		if err != nil {
			return false, err
		}
		option, err = h.Option(ctx, name)
		return option == "" && tableRows == 0 && indexRows == 0, err
	})
	if err = judgeSettledReset(option, tableRows, indexRows, after(old, mark, indexupkeep.LineOption, name)); err != nil {
		return errors.Join(err, waitErr)
	}
	return h.record("q", map[string]any{"passes_beside": beside, "first_seen_option_off": record.FirstSeenOptionOff,
		"reset_lines": after(old, mark, indexupkeep.LineOption, name)})
}

// unname dates the last time a server named the recorded table name an hour back, past the settle
// (indexupkeep.NamedSettle), as an hour in which no server named it would leave the record.
func (h Harness) unname(ctx context.Context, name string) error {
	if _, err := h.DB.Pool.Exec(ctx, `update public.index_upkeep_tables set named_at = now() - interval '1 hour'
		where table_name = $1`, name); err != nil {
		return fmt.Errorf("fixture SQL date the last naming of %s: %w", name, err)
	}
	return nil
}

// tableRecord is name's row of index_upkeep_tables, nil where the record holds none.
func (h Harness) tableRecord(ctx context.Context, name string) (*TableRecord, error) {
	records, err := h.TableRecords(ctx)
	if err != nil {
		return nil, err
	}
	for i := range records {
		if records[i].Table == name {
			return &records[i], nil
		}
	}
	return nil, nil
}

// recordRows counts name's rows in index_upkeep_tables and index_upkeep.
func (h Harness) recordRows(ctx context.Context, name string) (tables, indexes int, err error) {
	err = h.DB.Pool.QueryRow(ctx, `select (select count(*) from public.index_upkeep_tables where table_name = $1),
		(select count(*) from public.index_upkeep where table_name = $1)`, name).Scan(&tables, &indexes)
	return tables, indexes, err
}
