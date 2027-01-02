# links42.py: run in packages/envoy. Row 5b keeps its case of links alone, in batches of 2,000, and gets a second one of 12 links a
# paragraph. Each pass prints the parts of its long holds and of its last ones, and what they wrote to the log of the database.
D='internal/dispatch/docs/'
def ed(f,*pairs):
    s=open(D+f).read()
    for a,b in pairs:
        assert s.count(a)==1,(f,s.count(a),a); s=s.replace(a,b)
    open(D+f,'w').write(s)
ed('block_index_timed_test.go',
('	sizes, all := lockBatches.sizes(t)\n','	sizes, all := []int{2000}, true\n'),
('	ctx, cancel := context.WithTimeout(context.Background(), within)\n	defer cancel()\n	stop, stopped := make(chan struct{}), make(chan []madeEdit, 1)\n',
 '	watched := h.watchLog(t, strings.HasPrefix(made.what, "the pass"))\n	ctx, cancel := context.WithTimeout(context.Background(), within)\n	defer cancel()\n	stop, stopped := make(chan struct{}), make(chan []madeEdit, 1)\n'),
('	made.print()\n','	made.print()\n	h.saysHolds(t, &made, watched())\n'),
)
ed('block_index_timed_edit_test.go',
('			h.mostIndexOfAWrite(t, run)\n',''),
('	few := paragraphs(paragraphsOfSmallDocument, citing("New"))\n',''),
('		{"tasks", planTasksCounted()','		// {"tasks", planTasksCounted()'),
('		{"citing", "blocks that each','		// {"citing", "blocks that each'),
('		{"breaks", "the most blocks"','		// {"breaks", "the most blocks"'),
('		{"links", "1,900 paragraphs full of links"','		{"twelve", "1,900 paragraphs of 12 links", paragraphsOfTwelveLinks("Old"), paragraphsOfTwelveLinks("New")},\n		{"links", "1,900 paragraphs full of links"'),
('		h.passAlone(t, h.service, lockMeasurement{row: "5b", run: run, what: "the pass" + of','		h.saysLinks(t, document, "before the pass")\n		h.passAlone(t, h.service, lockMeasurement{row: "5b", run: run, what: "the pass" + of'),
)
s=open(D+'block_index_timed_edit_test.go').read()
i=s.index('what: "the pass" + of'); j=s.index('\n',i); s=s[:j+1]+'		h.saysLinks(t, document, "after the pass")\n'+s[j+1:]
open(D+'block_index_timed_edit_test.go','w').write(s)
open(D+'links42_test.go','w').write('''package docs

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func paragraphsOfTwelveLinks(word string) string {
	return paragraphs(paragraphsOfSmallDocument, func(index int) string {
		text := fmt.Sprintf("%s-%05d", word, index)
		for link := range 12 {
			text += fmt.Sprintf(" CORE-%d", firstCitedIssue+(index*12+link)%mostCitingBlocks)
		}
		return text
	})
}

func (h *lockHolds) saysLinks(t *testing.T, document, when string) {
	t.Helper()
	var links, blocks, targets int
	if err := h.database.Pool.QueryRow(context.Background(), `select count(*), count(distinct block_id), count(distinct (to_kind, to_id)) from block_refs where artifact_id = $1::uuid`, document).Scan(&links, &blocks, &targets); err != nil {
		t.Fatal(err)
	}
	say("LINKS %s: %d links of %d blocks to %d targets", when, links, blocks, targets)
}

type logSample struct {
	at       time.Time
	position string
	bytes    int64
	busy     []string
}

func (h *lockHolds) watchLog(t *testing.T, on bool) func() []logSample {
	t.Helper()
	if !on {
		return func() []logSample { return nil }
	}
	ctx, cancel := context.WithCancel(context.Background())
	conn, err := pgx.ConnectConfig(ctx, h.database.Pool.Config().ConnConfig.Copy())
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	for _, statement := range []string{`alter system set wal_keep_size = '16GB'`, `select pg_reload_conf()`, `create extension if not exists pg_walinspect`} {
		if _, err := conn.Exec(ctx, statement); err != nil {
			say("WAL %s: %v", statement, err)
		}
	}
	var samples []logSample
	done := make(chan struct{})
	go func() {
		defer close(done)
		for ctx.Err() == nil {
			var sample logSample
			err := conn.QueryRow(ctx, `
				select pg_current_wal_insert_lsn()::text, (pg_current_wal_insert_lsn() - '0/0'::pg_lsn)::bigint,
				       coalesce((select array_agg(backend_type || ' ' || coalesce(wait_event_type || ':' || wait_event, 'at work') ||
				                                  case when query = '' then '' else ' in ' || left(regexp_replace(query, '\\s+', ' ', 'g'), 60) end)
				                 from pg_stat_activity
				                 where pid <> pg_backend_pid() and wait_event_type is distinct from 'Activity'
				                   and (state = 'active' or backend_type in ('checkpointer', 'background writer', 'walwriter', 'autovacuum worker'))
				                   and query not like '%pg_locks l join pg_stat_activity%'), '{}')
			`).Scan(&sample.position, &sample.bytes, &sample.busy)
			sample.at = time.Now()
			if ctx.Err() != nil {
				return
			}
			if err != nil {
				say("WAL sample: %v", err)
				return
			}
			samples = append(samples, sample)
			time.Sleep(25 * time.Millisecond)
		}
	}()
	return func() []logSample {
		cancel()
		<-done
		_ = conn.Close(context.Background())
		return samples
	}
}

// saysHolds prints each hold over 1.5 s, the longest and the last three: its parts, who else was busy, and the log that it wrote.
func (h *lockHolds) saysHolds(t *testing.T, m *lockMeasurement, samples []logSample) {
	t.Helper()
	if samples == nil {
		return
	}
	longest := m.longest().First
	for index, hold := range m.holds {
		if hold.Held() < 1500*time.Millisecond && index < len(m.holds)-3 && !hold.First.Equal(longest) {
			continue
		}
		name := fmt.Sprintf("%s, hold %d of %d, held %s", m.name(), index+1, len(m.holds), rounded(hold.Held()))
		for _, part := range hold.LargestParts(60) {
			say("SPENT %s: %s between=%t %.260q", name, rounded(hold.Took(part)), part.Between, squeeze(part.Statement))
		}
		var first, last logSample
		busy := map[string]int{}
		within := 0
		for _, sample := range samples {
			if sample.at.Before(hold.First) {
				first = sample
				continue
			}
			last = sample
			within++
			for _, who := range sample.busy {
				busy[who]++
			}
			if sample.at.After(hold.Last) {
				break
			}
		}
		if first.position == "" || last.position == "" {
			say("WAL %s: no sample on both sides", name)
			continue
		}
		say("WAL %s: %d KiB from %s to %s, %d samples", name, (last.bytes-first.bytes)>>10, first.position, last.position, within)
		for _, who := range slices.SortedFunc(maps.Keys(busy), func(a, b string) int { return cmp.Or(cmp.Compare(busy[b], busy[a]), cmp.Compare(a, b)) })[:min(12, len(busy))] {
			say("BUSY %s: %d samples of %s", name, busy[who], who)
		}
		if err := storetest.WithoutStatementTimeout(context.Background(), h.database.Pool, func(tx pgx.Tx) error {
			rows, err := tx.Query(context.Background(), `
				select coalesce(c.relname, 'relfilenode ' || b.relfilenode), b.resource_manager || '/' || b.record_type, count(*),
				       coalesce(sum(b.block_data_length), 0)::bigint, coalesce(sum(b.block_fpi_length), 0)::bigint
				from pg_get_wal_block_info($1::pg_lsn, $2::pg_lsn, false) b
				left join pg_class c on pg_relation_filenode(c.oid) = b.relfilenode
				group by 1, 2 order by sum(coalesce(b.block_data_length, 0) + coalesce(b.block_fpi_length, 0)) desc limit 14
			`, first.position, last.position)
			if err != nil {
				return err
			}
			var relation, record string
			var count, data, pages int64
			_, err = pgx.ForEachRow(rows, []any{&relation, &record, &count, &data, &pages}, func() error {
				say("WROTE %s: %s %s, %d blocks, %d KiB of data, %d KiB of whole pages", name, relation, record, count, data>>10, pages>>10)
				return nil
			})
			return err
		}); err != nil {
			say("WROTE %s: %v", name, err)
		}
	}
}
''')
