package sidebyside

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"sync"
)

// LineIDs is a source of the random bytes of a server's UUIDs. A server puts rows in the order of ids it
// made, so with ids that are random on each side, two sides of one code would answer and write in two
// orders. The first digits of an id of this source follow from the line of the stream and from how many
// ids the side made before it there; so the two sides' ids sort alike, and not as they were made: a head
// that orders by time what its base orders by id still differs. The rest of an id is random, since the
// run pairs the ids of two sides and could not tell a wrong id from the right one if both were one.
type LineIDs struct {
	mu         sync.Mutex
	line, made uint64
}

// Start starts a line: the ids the side makes until the next one are the line's.
func (s *LineIDs) Start(line int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.line, s.made = uint64(line), 0
}

func (s *LineIDs) Read(p []byte) (int, error) {
	if _, err := rand.Read(p); err != nil {
		return 0, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	alike := sha256.Sum256(binary.BigEndian.AppendUint64(binary.BigEndian.AppendUint64(nil, s.line), s.made))
	s.made++
	copy(p[:min(len(p), alikeBytes)], alike[:])
	return len(p), nil
}

// alikeBytes is how much of an id sorts it: the digits before a UUID's version.
const alikeBytes = 6

// lineIDsMost is the most ids a side's database numbers in one line.
const lineIDsMost = 1 << 20

// AlignIDs has the database of q make its UUIDs as LineIDs does. The function that makes them is
// pg_catalog's, which only a superuser can replace, so the database's search path names this one before
// it, for every connection opened from then on, and each default bound to pg_catalog's is bound to this
// one.
func AlignIDs(ctx context.Context, q Querier) error {
	if _, err := q.Exec(ctx, `
		create schema if not exists side_by_side_ids;
		create sequence if not exists side_by_side_ids.made;
		create or replace function side_by_side_ids.gen_random_uuid() returns uuid language sql volatile as $$
			select (substr(alike, 1, 12) || substr(alone, 13))::uuid
			from (select md5(nextval('side_by_side_ids.made')::text) as alike, replace(pg_catalog.gen_random_uuid()::text, '-', '') as alone) made
		$$;
		do $$
		declare held record;
		begin
			for held in
				select d.adrelid::regclass as tbl, quote_ident(a.attname) as col, pg_get_expr(d.adbin, d.adrelid) as made
				from pg_attrdef d join pg_attribute a on a.attrelid = d.adrelid and a.attnum = d.adnum join pg_class c on c.oid = d.adrelid
				where c.relnamespace = 'public'::regnamespace and pg_get_expr(d.adbin, d.adrelid) ~ '\mgen_random_uuid\(\)'
			loop
				execute format('alter table %s alter column %s set default %s', held.tbl, held.col,
					regexp_replace(held.made, '(pg_catalog\.)?\mgen_random_uuid\(\)', 'side_by_side_ids.gen_random_uuid()', 'g'));
			end loop;
			execute format('alter database %I set search_path = public, side_by_side_ids, pg_catalog', current_database());
		end $$;`); err != nil {
		return fmt.Errorf("align the ids the database makes: %w", err)
	}
	return nil
}

// StartLine starts a line in the database of q, as LineIDs.Start does in a server.
func StartLine(ctx context.Context, q Querier, line int) error {
	if _, err := q.Exec(ctx, `select setval('side_by_side_ids.made', $1::bigint)`, int64(line+1)*lineIDsMost); err != nil {
		return fmt.Errorf("start line %d in the database: %w", line, err)
	}
	return nil
}
