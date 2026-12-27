package upkeeptest

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/indexupkeep"
)

// caseQ: a roll that names a table. A server whose setting names q_kept makes the passes; a second
// server whose setting also names q_new, whose option is already off, starts beside it, as a roll
// starts a pod of the new setting beside one of the old, and makes no pass
// (DISPATCH_TEST_INDEX_UPKEEP_NO_PASSES), as a pod whose ticks never come first in a pass's period:
// only its stamp records q_new. A failing gauge refuses every rebuild, so only the option changes
// and the record move. While both servers run, q_new keeps its option off, the first server writes
// no option line for it, and the record keeps it, first seen with its option off. Once the second
// server has stopped, the record dates q_new's last stamp 9 minutes back, inside the settle, and the
// first server's passes still keep it; then 11 minutes back, past the settle, and the first server's
// passes reset q_new's option and forget it.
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
	next, err := h.start("q-new", qualified(kept.name)+","+name, map[string]string{"DISPATCH_TEST_INDEX_UPKEEP_NO_PASSES": "1"})
	if err != nil {
		return err
	}
	defer stopped(&err, next)
	// A build whose server stamps only in its own passes never records q_new; the judgement below
	// then reads no record.
	recordCtx, cancelRecord := bounded(ctx, time.Minute)
	defer cancelRecord()
	recordErr := h.wait(recordCtx, "the second server's stamp of "+name, func() (bool, error) {
		record, err := h.tableRecord(ctx, name)
		return record != nil, err
	})
	mark := from(old)
	if err = h.waitPasses(ctx, old, mark, 3); err != nil {
		return fmt.Errorf("the server that does not name %s made no three passes beside the one that does: %w", name, err)
	}
	option, record, err := h.optionAndRecord(ctx, name)
	if err != nil {
		return err
	}
	if err = judgeNamedElsewhereKept(option, record, after(old, 0, indexupkeep.LineOption, name)); err != nil {
		return errors.Join(err, recordErr)
	}
	beside, firstSeenOff := passes(old, mark), record.FirstSeenOptionOff
	if err = next.Stop(); err != nil {
		return err
	}
	// No server stamps q_new now. Inside the settle, the first server's passes keep it.
	if err = h.stampedAgo(ctx, name, 9*time.Minute); err != nil {
		return err
	}
	mark = from(old)
	if err = h.waitPasses(ctx, old, mark, 3); err != nil {
		return err
	}
	if option, record, err = h.optionAndRecord(ctx, name); err != nil {
		return err
	}
	if err = judgeInsideSettleKept(option, record, after(old, mark, indexupkeep.LineOption, name)); err != nil {
		return err
	}
	inside := passes(old, mark)
	// Past the settle, they reset its option and forget it.
	if err = h.stampedAgo(ctx, name, 11*time.Minute); err != nil {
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
	return h.record("q", map[string]any{"passes_beside": beside, "passes_inside_settle": inside,
		"first_seen_option_off": firstSeenOff, "reset_lines": after(old, mark, indexupkeep.LineOption, name)})
}

// optionAndRecord reads name's vacuum_index_cleanup and its row of index_upkeep_tables.
func (h Harness) optionAndRecord(ctx context.Context, name string) (string, *TableRecord, error) {
	option, err := h.Option(ctx, name)
	if err != nil {
		return "", nil, err
	}
	record, err := h.tableRecord(ctx, name)
	return option, record, err
}

// stampedAgo dates the last time a server stamped the recorded table name (named_at) ago back, as
// that long with no server naming it would leave the record; past the settle
// (indexupkeep.NamedSettle) a pass takes the table as named by no server.
func (h Harness) stampedAgo(ctx context.Context, name string, ago time.Duration) error {
	if _, err := h.DB.Pool.Exec(ctx, `update public.index_upkeep_tables set named_at = now() - $2::float8 * interval '1 second'
		where table_name = $1`, name, ago.Seconds()); err != nil {
		return fmt.Errorf("fixture SQL date the last stamp of %s %s back: %w", name, ago, err)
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
