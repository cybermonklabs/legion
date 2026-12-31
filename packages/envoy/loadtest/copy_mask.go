package main

import (
	"context"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

const copyStepMask = "mask"

// maskSessions ends the scrub: it replaces the words of the sessions in every project's rows, which are
// their titles, their groups' names, the names of tokens and the place that each session wrote from. The
// title check then looks for a sample of them in every column. The scratch schema holds the functions and
// that sample, and it goes with the last mark, so a dump of the scrubbed copy carries neither.
//
// A multiply that began on unmasked rows has masked each table that it has shifted, and still needs its
// scratch schema.
func (mp *copyMultiplier) maskSessions(ctx context.Context, logger *log.Logger, accept []string) error {
	masked, err := mp.progress.done(ctx, copyStepMask, "", 0)
	if err != nil {
		return err
	}
	multiplying, err := mp.progress.done(ctx, copyStepMaps, "", 0)
	if err != nil {
		return err
	}
	titleCheck, err := startCopyTitleCheck(ctx, mp.db.Pool, mp.progress, mp.rec, logger)
	if err != nil {
		return err
	}
	if !masked {
		if !multiplying {
			if _, err := mp.db.Pool.Exec(ctx, "create schema if not exists "+copyScratchSchema+";"+copyMaskFunctionsSQL, pgx.QueryExecModeSimpleProtocol); err != nil {
				return fmt.Errorf("make the masking's functions: %w", err)
			}
		}
		if err := mp.maskTables(ctx, logger); err != nil {
			return err
		}
	}
	if err := titleCheck.run(ctx, mp.db.Pool, accept); err != nil || masked {
		return err
	}
	_, err = mp.runStep(ctx, copyStepMask, "", 0, func(tx pgx.Tx) error {
		if multiplying {
			return nil
		}
		// Statistics that an earlier run renewed before the masking hold the words that it replaced.
		if _, err := tx.Exec(ctx, `delete from public.loadtest_copy_progress where copy_id = $1 and step = $2`, mp.progress.copyID, copyStepScrubStatistics); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, "drop schema if exists "+copyScratchSchema+" cascade")
		return err
	})
	return err
}

func (mp *copyMultiplier) maskTables(ctx context.Context, logger *log.Logger) error {
	names, err := mp.largestFirst(ctx)
	if err != nil {
		return err
	}
	return inParallel(ctx, mp.writeWorkers, names, func(ctx context.Context, table string) error {
		began := time.Now()
		masked, err := mp.maskTable(ctx, table)
		if err != nil {
			return fmt.Errorf("mask the sessions' words in %s: %w", table, err)
		}
		if took := time.Since(began); masked && took >= time.Second {
			logger.Printf("%s: %s in %s", copyStepMask, table, took.Round(time.Millisecond))
		}
		return nil
	})
}

func (mp *copyMultiplier) maskTable(ctx context.Context, table string) (bool, error) {
	if !copyKeepsRows(table) {
		return false, nil
	}
	var sets, holds []string
	for _, c := range mp.meta[table].Columns {
		col := quoteIdent(c.Name)
		if masked, held := copyMasked(table, c, col); held != "" {
			sets, holds = append(sets, col+" = "+masked), append(holds, held)
		}
	}
	if len(sets) == 0 {
		return false, nil
	}
	if shifted, err := mp.progress.done(ctx, copyStepShift, table, 0); err != nil || shifted {
		return false, err
	}
	return mp.runStep(ctx, copyStepMask, table, 0, func(tx pgx.Tx) error {
		if table == "delivery_session_groups" {
			if err := writeCopyGroupWords(ctx, tx); err != nil {
				return err
			}
		}
		return withChecksAside(ctx, tx, table, func() error {
			return updateWithoutTriggers(ctx, tx, table, sets, strings.Join(holds, " or "))
		})
	})
}

// copyMasked gives the expression that masks a column's value expr, and the condition on which a row
// holds words to mask: none for a column that holds no session's words. A masked value masked again
// stays as it is, but for a group's name, which gets another word.
func copyMasked(table string, c copyColumn, expr string) (masked, held string) {
	switch {
	case c.Generated, c.TimeTZ:
	case table == "events" && c.Name == "payload":
		masked, held = copyOriginRewrite(expr, c.UDT)
		kind := quoteIdent("type")
		return "loadtest_copy.delivery(" + kind + ", " + masked + ")", "(" + held + ") or " + kind + " in " + copyDeliveryEventTypes
	case (c.UDT == "json" || c.UDT == "jsonb") && copyOriginColumn(table, c.Name):
		return copyOriginRewrite(expr, c.UDT)
	case copyOriginTexts[table][c.Name] != "":
		return copyOriginTexts[table][c.Name] + "(" + expr + ")", expr + " is not null"
	case table == "delivery_session_groups" && c.Name == "name":
		return "(select w.word from loadtest_group_words w where w.id = delivery_session_groups.id)", expr + " is not null"
	case c.Name == "to_id" && copyRules[table].ValueTuplesOf != "":
		return copyValueOriginRewrite(expr)
	}
	return expr, ""
}

const copyMaskFunctionsSQL = `
create or replace function loadtest_copy.xs(t text) returns text language sql immutable strict as $f$
	select array_to_string(array(select repeat('x', octet_length(l)) from unnest(string_to_array(t, E'\n')) with ordinality u(l, n) order by n), E'\n')
$f$;
create or replace function loadtest_copy.xtitle(t text) returns text language sql immutable strict as $f$
	select coalesce((select m[1] || loadtest_copy.xs(m[2]) || m[3]
		from regexp_match(t, '^(.*?session \S+ \()(.*)(\) (does not advertise |sent a delivery mode that cannot be read unambiguously).*)$') m), t)
$f$;
create or replace function loadtest_copy.delivery(kind text, p jsonb) returns jsonb language sql immutable strict as $f$
	select case when kind in ` + copyDeliveryEventTypes + ` and jsonb_typeof(p) = 'object'
		then p || jsonb_strip_nulls(jsonb_build_object('title', loadtest_copy.xs(p ->> 'title'), 'error', loadtest_copy.xtitle(p ->> 'error')))
		else p end
$f$;
create or replace function loadtest_copy.origin(o jsonb) returns jsonb language sql immutable as $f$
	select coalesce(jsonb_object_agg(k.key, case when jsonb_typeof(k.value) = 'string'
		then to_jsonb(loadtest_copy.xs(k.value #>> '{}'))
		else k.value end), '{}'::jsonb)
	from jsonb_each(o) k
$f$;
create or replace function loadtest_copy.origins(p jsonb) returns jsonb language plpgsql immutable as $f$
begin
	case jsonb_typeof(p)
	when 'object' then
		return (select coalesce(jsonb_object_agg(k.key, case
			when k.key = 'origin' and jsonb_typeof(k.value) = 'object' and jsonb_typeof(p -> 'kind') = 'string' then loadtest_copy.origin(k.value)
			when k.key = 'token_name' and jsonb_typeof(k.value) = 'string' then to_jsonb(loadtest_copy.xs(k.value #>> '{}'))
			else loadtest_copy.origins(k.value) end), '{}'::jsonb) from jsonb_each(p) k);
	when 'array' then
		return (select coalesce(jsonb_agg(loadtest_copy.origins(a.value) order by a.o), '[]'::jsonb)
			from jsonb_array_elements(p) with ordinality a(value, o));
	else
		return p;
	end case;
end
$f$;
`
