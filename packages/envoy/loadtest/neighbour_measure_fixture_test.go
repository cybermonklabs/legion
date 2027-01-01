package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

func measureNeighbourWrites(t *testing.T, holds bool) {
	neighbourHoldsRows = holds
	ctx := context.Background()
	admin := shapeTestAdmin(t)
	name := neighbourTestNames(t)("queues")
	db := neighbourTestDatabase(name)
	conn, err := pgx.Connect(ctx, admin)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	if _, err := conn.Exec(ctx, "create database "+pgx.Identifier{db}.Sanitize()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := testdb.DropContext(t)
		defer cancel()
		c, err := pgx.Connect(ctx, admin)
		if err != nil {
			t.Error(err)
			return
		}
		defer c.Close(ctx)
		if err := testdb.Drop(ctx, c, db); err != nil {
			t.Error(err)
		}
	})
	dsn, err := neighbourDSN(admin, db)
	if err != nil {
		t.Fatal(err)
	}
	in, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close(ctx)
	if _, err := in.Exec(ctx, `create function held() returns trigger language plpgsql as $$ begin perform pg_sleep(0.012); return null; end $$;
		create table tokens (signature text primary key, request_id text not null, request jsonb not null, active boolean not null, expires_at timestamptz not null);
		create index on tokens (request_id); create index on tokens (expires_at);
		create table proofs (jti text primary key, htu text not null, expires_at timestamptz not null); create index on proofs (expires_at);
		create table jtis (jti text primary key, expires_at timestamptz not null); create index on jtis (expires_at);
		create table kept (id text primary key, note text not null);
		create table one_row (id text primary key, seq bigint not null);
		insert into tokens select case when g / 2 % 2 = 0 then 'signature-' else 'X' end || g, 'r' || g, '{}', true, now() from generate_series(1, 1870) g;
		insert into proofs select case when g / 2 % 2 = 0 then 'jti-' else 'X' end || g, 'h' || g, now() from generate_series(1, 1870) g;
		insert into jtis select case when g / 2 % 2 = 0 then 'jti-' else 'X' end || g, now() from generate_series(1, 394) g;
		insert into kept select case when g / 2 % 2 = 0 then 'id-' else 'X' end || g, 'n' || g from generate_series(1, 16720) g;
		insert into one_row values ('only', 1);
		create trigger held after delete on tokens for each statement execute function held();
		create trigger held after delete on proofs for each statement execute function held();
		create trigger held after delete on jtis for each statement execute function held();
		create trigger held after delete on kept for each statement execute function held();
		analyze`); err != nil {
		t.Fatal(err)
	}
	const minute = 3 * time.Second
	insert := map[string]float64{"tokens": 600, "proofs": 600, "jtis": 351}
	remove := map[string]float64{"tokens": 208, "proofs": 203, "jtis": 118, "kept": 208}
	op := func(operation string, calls map[string]float64, each float64) neighbourWriteOp {
		var sum float64
		for _, n := range calls {
			sum += n
		}
		out := neighbourWriteOp{Operation: operation, Statements: everyNeighbourMinute(sum), Tuples: everyNeighbourMinute(sum * each)}
		for _, table := range []string{"tokens", "proofs", "jtis", "kept"} {
			if calls[table] > 0 {
				out.Tables = append(out.Tables, neighbourTableShare{Table: table, Share: calls[table] / sum})
			}
		}
		return out
	}
	profile := neighbourProfile{Multiple: 10, Databases: []neighbourDatabase{{Name: name, Group: neighbourGroupBroker, Source: neighbourSourceOwn, Load: true,
		Distribution: neighbourDefaultDistribution, Writes: &neighbourWrites{Operations: []neighbourWriteOp{op("INSERT", insert, 1), op("DELETE", remove, 2.9)}}}}}
	var wal int64
	if err := in.QueryRow(ctx, "select pg_wal_lsn_diff(pg_current_wal_lsn(), '0/0')::bigint").Scan(&wal); err != nil {
		t.Fatal(err)
	}
	f, err := driveNeighbours(ctx, neighbourDriveOptions{dsn: admin, profile: profile, profileSHA256: "sha", warmup: 4 * minute, duration: 7 * minute, minutes: 3, minute: minute,
		conns: 16, inFlight: 64, seed: 7, logger: log.New(io.Discard, "", 0)})
	if err != nil {
		t.Fatal(err)
	}
	var after int64
	if err := in.QueryRow(ctx, "select pg_wal_lsn_diff(pg_current_wal_lsn(), '0/0')::bigint").Scan(&after); err != nil {
		t.Fatal(err)
	}
	for _, s := range f.Databases[0].Statements {
		var asked, written, sent, dropped, failed int64
		var ms float64
		for m := range 3 {
			asked, written, sent, dropped, failed = asked+s.Tuples[m], written+s.TuplesWritten[m], sent+s.Sent[m], dropped+s.Dropped[m], failed+s.Errors[m]
			ms += s.RunMeanMs[m] / 3
		}
		t.Errorf("MEASURED holds=%t %s: sent %d dropped %d failed %d (%s), asked %d wrote %d (%.1f%% missing), %.1f ms a call, %.2f in flight",
			holds, s.Hash, sent, dropped, failed, s.FirstError, asked, written, 100*(1-float64(written)/float64(asked)), ms, ms*float64(sent)/float64((3*minute).Milliseconds()))
		var got [6]float64
		const calls = 40
		for i := range calls {
			key := any("X500")
			args := []any{key, int64(3)}
			if strings.HasPrefix(s.Hash, "INSERT") {
				base := int64(5_000_000_000 + 10*i)
				args = []any{base, base + 2, int64(3)}
			}
			var plan []byte
			if err := in.QueryRow(ctx, "explain (analyze, buffers, wal, format json) "+s.Text, args...).Scan(&plan); err != nil {
				t.Fatal(err)
			}
			var read []struct {
				Plan map[string]any
				Time float64 `json:"Execution Time"`
			}
			if err := json.Unmarshal(plan, &read); err != nil {
				t.Fatal(err)
			}
			for j, k := range []string{"WAL Bytes", "WAL Records", "WAL FPI", "Shared Dirtied Blocks", "Shared Hit Blocks"} {
				if v, ok := read[0].Plan[k].(float64); ok {
					got[j] += v / calls
				}
			}
			got[5] += read[0].Time / calls
		}
		t.Errorf("MEASURED holds=%t %s alone, 3 tuples a call: %s", holds, s.Hash, fmt.Sprintf("WAL %.0f B in %.1f records, %.2f full pages, %.2f blocks dirtied, %.0f hit, %.2f ms", got[0], got[1], got[2], got[3], got[4], got[5]))
	}
	t.Errorf("MEASURED holds=%t: %.1f MB of WAL over the whole drive", holds, float64(after-wal)/1e6)
	one := &fillTable{schema: "public", name: "one_row", ident: `"public"."one_row"`, cols: []*fillColumn{{name: "id", unique: true}, {name: "seq"}}}
	text, _, err := neighbourWriteByKey("UPDATE", []*fillTable{one}, one, nil, "id", &neighbourWrite{}, func(*fillTable, []string) (neighbourPool, error) {
		return neighbourPool{columns: []string{"id"}, rows: [][]any{{"only"}}}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	tag, err := in.Exec(ctx, text, "only", int64(4))
	if err != nil {
		t.Fatal(err)
	}
	var plan []byte
	if err := in.QueryRow(ctx, "explain (analyze, buffers, wal, format json) "+text, "only", int64(4)).Scan(&plan); err != nil {
		t.Fatal(err)
	}
	wrote := ""
	for line := range strings.SplitSeq(string(plan), "\n") {
		if strings.Contains(line, "WAL") && wrote == "" {
			wrote = strings.TrimSpace(line)
		} else if strings.Contains(line, "WAL Bytes") && !strings.Contains(wrote, "Bytes") {
			wrote += " " + strings.TrimSpace(line)
		}
	}
	t.Errorf("MEASURED holds=%t UPDATE one_row: asked 4 wrote %d, %s", holds, tag.RowsAffected(), wrote)
}

func measureNeighbourDrives(t *testing.T, holds bool) {
	neighbourHoldsRows = holds
	short := map[string][]string{}
	for range 8 {
		name := neighbourTestNames(t)
		profile := neighbourTestProfile(name)
		_, admin, _ := seedNeighbourTestDatabases(t, profile, name)
		f := neighbourTestDrive(t, admin, profile, neighbourTestNoDrop, name("legion_infra"), name("ledger"))
		for _, s := range drivenDatabase(t, f, name("legion_infra")).Statements {
			if s.Tuples == nil {
				continue
			}
			var asked, written int64
			for m := range s.Tuples {
				asked, written = asked+s.Tuples[m], written+s.TuplesWritten[m]
			}
			short[s.Hash] = append(short[s.Hash], fmt.Sprintf("%d/%d", written, asked))
		}
	}
	for hash, each := range short {
		t.Errorf("MEASURED holds=%t the test's own drive, %s wrote %s", holds, hash, strings.Join(each, " "))
	}
}
