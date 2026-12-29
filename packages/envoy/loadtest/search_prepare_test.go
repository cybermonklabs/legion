package main

import (
	"context"
	"os"
	"runtime"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

func TestSearchPoolsPreparationGrowth(t *testing.T) {
	input, err := readSearchProfile("testdata/mix/search-profile.json")
	if err != nil {
		t.Fatal(err)
	}
	admin := os.Getenv("DISPATCH_TEST_DATABASE_URL")
	if admin == "" {
		t.Fatal("PostgreSQL fixture is required")
	}
	for _, n := range []int{3864, 100000} {
		dsn := testdb.DatabaseOn(t, admin, "", "search_growth")
		conn, err := pgx.Connect(context.Background(), dsn)
		if err != nil {
			t.Fatal(err)
		}
		_, err = conn.Exec(t.Context(), `create table projects(key text primary key);
   create table issues(key text primary key,project_key text,number int);
   create index on issues(project_key,number);
   create table search_items(kind text,id text,project_key text,search tsvector);
   create table search_word_projects(project_key text,items bigint,listed boolean);
   create table search_word_counts(project_key text,word text,items bigint);
   insert into projects values('GROWTHA'),('GROWTHB'),('GROWTHC'),('GROWTHD'),('GROWTHE'),('GROWTHF')`)
		if err != nil {
			t.Fatal(err)
		}
		_, err = conn.Exec(t.Context(), `insert into issues select project||'-'||n,project,n from (
   select n,case when n <= $1*.48 then 'GROWTHA' when n <= $1*.67 then 'GROWTHB' when n <= $1*.79 then 'GROWTHC' when n <= $1*.88 then 'GROWTHD' when n <= $1*.94 then 'GROWTHE' else 'GROWTHF' end project from generate_series(1,$1::int)n)q`, n)
		if err != nil {
			t.Fatal(err)
		}
		_, err = conn.Exec(t.Context(), `insert into search_items select 'issue',key,project_key,to_tsvector('pg_catalog.english',key||' queue '||case when number%2=0 then 'common' else 'shared' end||' token'||number) from issues;
   insert into search_word_projects select project_key,count(*),false from search_items group by project_key;
   insert into search_word_counts select project_key,word,count(*) from search_items cross join lateral unnest(tsvector_to_array(search))w(word) group by project_key,word;
   create index on search_word_counts(word); analyze`)
		if err != nil {
			t.Fatal(err)
		}
		runtime.GC()
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		started := time.Now()
		pools, err := loadSearchPools(t.Context(), conn, input.Profile)
		elapsed := time.Since(started)
		runtime.ReadMemStats(&after)
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("pool growth items=%d duration_s=%.6f retained_payload_bytes=%d allocated_bytes=%d heap_growth_bytes=%d", pools.total, elapsed.Seconds(), pools.bytes, after.TotalAlloc-before.TotalAlloc, int64(after.HeapAlloc)-int64(before.HeapAlloc))
		if pools.total != int64(n) || pools.bytes == 0 {
			t.Fatalf("preparation dropped items: %+v", pools)
		}
		if n == 3864 {
			if _, err := conn.Exec(t.Context(), `drop table search_word_counts;drop table search_word_projects`); err != nil {
				t.Fatal(err)
			}
			fallback, err := loadSearchPools(t.Context(), conn, input.Profile)
			if err != nil {
				t.Fatal(err)
			}
			if fallback.source == pools.source || fallback.total != pools.total {
				t.Fatalf("missing kept table did not use one bounded vector count: %s", fallback.source)
			}
		}
		if err := conn.Close(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
}
