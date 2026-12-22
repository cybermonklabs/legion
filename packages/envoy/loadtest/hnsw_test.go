package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

// counted is a meaning graph of a count, an index on a partition of meaning_vectors, with its bytes
// and distinct values; countedEmbeddings is an index of embeddings.
func counted(name string, bytes, distinct int64) hnswIndexCount {
	return hnswIndexCount{Name: name, Meaning: true, Bytes: bytes, Distinct: distinct}
}

func countedEmbeddings(name string, bytes, distinct int64) hnswIndexCount {
	return hnswIndexCount{Name: name, Bytes: bytes, Distinct: distinct}
}

// comparedOf is the comparison of name on basis in c, failing the test where c holds none.
func comparedOf(t *testing.T, c hnswCompare, name, basis string) hnswComparedIndex {
	t.Helper()
	for _, ix := range c.Indexes {
		if ix.Name == name && ix.Basis == basis {
			return ix
		}
	}
	t.Fatalf("the comparison %+v holds no %s on its %s", c, name, basis)
	return hnswComparedIndex{}
}

// TestHNSWCompareHoldsBothValuesToNineTenthsOfTheMultiple: each meaning graph's bytes and distinct
// values are each held to nine tenths of the multiples' ratio times their own at multiple 1,
// recorded and named: at multiple 7 the factor is 6.3, a value exactly at it passes and one below is
// refused, naming the graph, the value and its basis; at multiple 10 it is 9; a graph the earlier
// count held and this one does not is refused on both, and one new in this count is not compared.
func TestHNSWCompareHoldsBothValuesToNineTenthsOfTheMultiple(t *testing.T) {
	m1 := hnswCountOut{Multiple: 1, Indexes: []hnswIndexCount{
		counted("public.meaning_vectors_p_infra_hnsw", 10000, 1000),
		counted("public.meaning_vectors_p_legion_hnsw", 10000, 1000),
		counted("public.meaning_vectors_p_issue_hnsw", 10000, 1000),
		counted("public.meaning_vectors_p_msg_hnsw", 5000, 2000),
	}}
	m7 := hnswCountOut{Multiple: 7, Indexes: []hnswIndexCount{
		counted("public.meaning_vectors_p_infra_hnsw", 63000, 6300),
		counted("public.meaning_vectors_p_legion_hnsw", 63000, 6200),
		counted("public.meaning_vectors_p_issue_hnsw", 62000, 6300),
		counted("public.meaning_vectors_p_new_hnsw", 5, 5),
	}}
	c, err := compareHNSWCounts(m1, m7, "hnsw-m1.json")
	if math.Abs(c.Factor-6.3) > 1e-9 {
		t.Errorf("the factor at multiple 7 against 1 is %g, want 6.3", c.Factor)
	}
	for _, want := range []struct {
		name, basis string
		passed      bool
	}{
		{"public.meaning_vectors_p_infra_hnsw", hnswBasisBytes, true},
		{"public.meaning_vectors_p_infra_hnsw", hnswBasisDistinct, true},
		{"public.meaning_vectors_p_legion_hnsw", hnswBasisBytes, true},
		{"public.meaning_vectors_p_legion_hnsw", hnswBasisDistinct, false},
		{"public.meaning_vectors_p_issue_hnsw", hnswBasisBytes, false},
		{"public.meaning_vectors_p_issue_hnsw", hnswBasisDistinct, true},
		{"public.meaning_vectors_p_msg_hnsw", hnswBasisBytes, false},
		{"public.meaning_vectors_p_msg_hnsw", hnswBasisDistinct, false},
	} {
		if got := comparedOf(t, c, want.name, want.basis); got.Passed != want.passed || !got.Gated {
			t.Errorf("%s on its %s is %+v (now %v), want passed %t, gated", want.name, want.basis, got, shown(got.Now), want.passed)
		}
	}
	if got := comparedOf(t, c, "public.meaning_vectors_p_msg_hnsw", hnswBasisDistinct); got.Now != nil || got.Earlier != 2000 {
		t.Errorf("the lost graph's comparison is %+v, want its 2000 then and nothing now", got)
	}
	if err == nil {
		t.Fatal("two values below 6.3 times their own and a lost graph were not refused")
	}
	for _, want := range []string{
		"public.meaning_vectors_p_legion_hnsw holds 6200 distinct", "below 6.3 times its 1000",
		"public.meaning_vectors_p_issue_hnsw holds 62000 bytes", "public.meaning_vectors_p_msg_hnsw",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal %q does not say %q", err, want)
		}
	}
	for _, passed := range []string{"public.meaning_vectors_p_infra_hnsw holds", "public.meaning_vectors_p_new_hnsw"} {
		if strings.Contains(err.Error(), passed) {
			t.Errorf("the refusal %q names %s", err, passed)
		}
	}

	m10 := hnswCountOut{Multiple: 10, Indexes: []hnswIndexCount{
		counted("public.meaning_vectors_p_infra_hnsw", 90000, 9000),
		counted("public.meaning_vectors_p_legion_hnsw", 90000, 8999),
	}}
	c, _ = compareHNSWCounts(hnswCountOut{Multiple: 1, Indexes: m1.Indexes[:2]}, m10, "hnsw-m1.json")
	if c.Factor != 9 || !comparedOf(t, c, "public.meaning_vectors_p_infra_hnsw", hnswBasisDistinct).Passed ||
		comparedOf(t, c, "public.meaning_vectors_p_legion_hnsw", hnswBasisDistinct).Passed {
		t.Errorf("at multiple 10 the comparison is %+v, want factor 9, 9000 passed and 8999 refused", c)
	}
}

// TestHNSWCompareGatesOnlyAnIndexOfAThousandDistinctValues: a meaning graph of fewer than 1,000
// distinct values at multiple 1 is compared and recorded, with its factor and both values, ungated
// and with why, and refuses nothing, grown or lost; one of 1,000 is gated, and the same copy, which
// left it at its size, is refused.
func TestHNSWCompareGatesOnlyAnIndexOfAThousandDistinctValues(t *testing.T) {
	small := hnswCountOut{Multiple: 1, Indexes: []hnswIndexCount{
		counted("public.meaning_vectors_p_doc_hnsw", 50000, 999),
		counted("public.meaning_vectors_p_comment_hnsw", 30000, 999),
	}}
	same := hnswCountOut{Multiple: 10, Indexes: []hnswIndexCount{counted("public.meaning_vectors_p_doc_hnsw", 50000, 999)}}
	c, err := compareHNSWCounts(small, same, "hnsw-m1.json")
	if err != nil {
		t.Errorf("graphs of 999 distinct values at multiple 1, one unchanged and one gone, were refused: %v", err)
	}
	for _, basis := range []string{hnswBasisBytes, hnswBasisDistinct} {
		got := comparedOf(t, c, "public.meaning_vectors_p_doc_hnsw", basis)
		if got.Gated || got.Passed || got.Now == nil || !strings.Contains(got.Ungated, "fewer than 1000 distinct values at multiple 1") {
			t.Errorf("the unchanged graph of 999 on its %s is %+v, want it compared, not passed, ungated with why", basis, got)
		}
	}
	if c.Factor != 9 || comparedOf(t, c, "public.meaning_vectors_p_comment_hnsw", hnswBasisDistinct).Gated {
		t.Errorf("the comparison is %+v, want factor 9 and the lost graph of 999 ungated", c)
	}

	big := hnswCountOut{Multiple: 1, Indexes: []hnswIndexCount{counted("public.meaning_vectors_p_doc_hnsw", 50000, 1000)}}
	c, err = compareHNSWCounts(big, hnswCountOut{Multiple: 10, Indexes: []hnswIndexCount{counted("public.meaning_vectors_p_doc_hnsw", 50000, 1000)}}, "hnsw-m1.json")
	if err == nil || !strings.Contains(err.Error(), "public.meaning_vectors_p_doc_hnsw holds 1000 distinct") {
		t.Errorf("a graph of 1000 distinct values that did not grow was not refused: %v", err)
	}
	if got := comparedOf(t, c, "public.meaning_vectors_p_doc_hnsw", hnswBasisDistinct); !got.Gated || got.Ungated != "" {
		t.Errorf("the graph of 1000 is %+v, want gated", got)
	}
}

// TestHNSWCompareGatesNoIndexOfEmbeddings: an index of embeddings is no meaning graph, so however
// many distinct values it held at multiple 1, it is compared and recorded, ungated with why, and
// refuses nothing, short of the factor or lost; a meaning graph of the same counts beside it is
// refused.
func TestHNSWCompareGatesNoIndexOfEmbeddings(t *testing.T) {
	m1 := hnswCountOut{Multiple: 1, Indexes: []hnswIndexCount{
		countedEmbeddings("public.embeddings_cosine_issue", 50000, 5000),
		countedEmbeddings("public.embeddings_cosine_comment", 50000, 5000),
		counted("public.meaning_vectors_p_issue_hnsw", 50000, 5000),
	}}
	m10 := hnswCountOut{Multiple: 10, Indexes: []hnswIndexCount{
		countedEmbeddings("public.embeddings_cosine_issue", 50000, 5000),
		counted("public.meaning_vectors_p_issue_hnsw", 50000, 5000),
	}}
	c, err := compareHNSWCounts(m1, m10, "hnsw-m1.json")
	for _, name := range []string{"public.embeddings_cosine_issue", "public.embeddings_cosine_comment"} {
		for _, basis := range []string{hnswBasisBytes, hnswBasisDistinct} {
			if got := comparedOf(t, c, name, basis); got.Gated || got.Passed || !strings.Contains(got.Ungated, "not a meaning graph") {
				t.Errorf("%s on its %s is %+v, want it compared, not passed, ungated as no meaning graph", name, basis, got)
			}
		}
	}
	if err == nil || !strings.Contains(err.Error(), "public.meaning_vectors_p_issue_hnsw holds 5000 distinct") {
		t.Fatalf("the meaning graph that did not grow was not refused: %v", err)
	}
	if strings.Contains(err.Error(), "embeddings_cosine") {
		t.Errorf("the refusal %q names an index of embeddings", err)
	}
}

// TestHNSWCountRefusesBadFlags: the flags, and the file -compare names, are judged before any
// connection.
func TestHNSWCountRefusesBadFlags(t *testing.T) {
	dir := t.TempDir()
	pgFile := credentialFileAt(t, "pg-url", "postgres://u:p@127.0.0.1:5432/dispatch\n")
	out := filepath.Join(dir, "hnsw-m10.json")
	notCount := filepath.Join(dir, "not-a-count.json")
	if err := os.WriteFile(notCount, []byte("[1, 2]"), 0o600); err != nil {
		t.Fatal(err)
	}
	noMultiple := filepath.Join(dir, "no-multiple.json")
	if err := os.WriteFile(noMultiple, []byte(`{"indexes": []}`), 0o600); err != nil {
		t.Fatal(err)
	}
	absent := filepath.Join(dir, "absent.json")
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"-multiple", "10", "-out", out}, "-pg-file is required"},
		{[]string{"-pg-file", pgFile, "-out", out}, "-multiple must be at least 1"},
		{[]string{"-pg-file", pgFile, "-multiple", "10"}, "-out is required"},
		{[]string{"-pg-file", pgFile, "-multiple", "10", "-out", out, "extra"}, `unexpected argument "extra"`},
		{[]string{"-pg-file", credentialFileAt(t, "not-pg", "mysql://x/y\n"), "-multiple", "10", "-out", out}, "is not a Postgres URL"},
		{[]string{"-pg-file", pgFile, "-multiple", "10", "-out", out, "-compare", absent}, absent},
		{[]string{"-pg-file", pgFile, "-multiple", "10", "-out", out, "-compare", notCount}, notCount},
		{[]string{"-pg-file", pgFile, "-multiple", "10", "-out", out, "-compare", noMultiple}, "holds multiple 0"},
	} {
		if err := runHNSWCount(tc.args); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("runHNSWCount(%v): want an error naming %q, got %v", tc.args, tc.want, err)
		}
	}
	if _, err := os.Stat(out); err == nil {
		t.Errorf("a refused count wrote %s", out)
	}
}

// TestHNSWCountCountsEachIndexsDistinctValuesOnARealServer: on a real Postgres with pgvector, the
// HNSW indexes of embeddings and of each partition of meaning_vectors are read, and no other index:
// each with its bytes and the distinct values of its own key under its own predicate, casts
// included and l2-normalized for a cosine class, with the statement it was counted with. The
// fixture's rows make each of those matter:
//
//   - embeddings: issue rows [1,10,1] (four times), [2,10,1], [4,20,2] (parallel to it), [3,10,1],
//     [4,10,1] and [5,10,1]; ask_part rows [1,1,10] to [4,1,10]. The cosine index of the issue
//     rows holds 5 values (6 counted raw, 9 with the ask_part rows); the L2 index of every row 10.
//   - meaning_vectors, partitioned by kind: its issue partition [1.0001,5,5] and [1.0002,5,5], one
//     halfvec, and [3,1,4] twice: 2 values of its (embedding::halfvec(3)) halfvec_cosine_ops index (3
//     counted without the cast); its ask partition [7,7,1] and [14,14,2], parallel: 1 value.
//
// Copying every row nine times over adds rows and no value: each index is compared on its distinct
// values and falls short, but each holds fewer than 1,000 values at multiple 1, so each is ungated
// and the copy is not refused. The test skips where the server offers no pgvector or its login
// cannot create it.
func TestHNSWCountCountsEachIndexsDistinctValuesOnARealServer(t *testing.T) {
	admin, _ := restoreTestServer(t)
	ctx := context.Background()
	var vector bool
	adminConn, err := pgx.Connect(ctx, admin)
	if err != nil {
		t.Fatal(err)
	}
	err = adminConn.QueryRow(ctx, `select exists (select from pg_available_extensions where name = 'vector')`).Scan(&vector)
	_ = adminConn.Close(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !vector {
		t.Skip("the test's server offers no pgvector")
	}
	dsn := testdb.DatabaseOn(t, admin, "", "hnsw_test")
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()
	if _, err := conn.Exec(ctx, `create extension if not exists vector`); err != nil {
		t.Skipf("the test's login cannot create pgvector in its database: %v", err)
	}
	for _, sql := range []string{
		`create table embeddings (id bigserial primary key, kind text not null, embedding vector(3))`,
		`insert into embeddings (kind, embedding) values
			('issue', '[1,10,1]'), ('issue', '[1,10,1]'), ('issue', '[1,10,1]'), ('issue', '[1,10,1]'),
			('issue', '[2,10,1]'), ('issue', '[4,20,2]'), ('issue', '[3,10,1]'), ('issue', '[4,10,1]'), ('issue', '[5,10,1]'),
			('ask_part', '[1,1,10]'), ('ask_part', '[2,1,10]'), ('ask_part', '[3,1,10]'), ('ask_part', '[4,1,10]'), ('issue', null)`,
		`create index embeddings_cosine_issue on embeddings using hnsw (embedding vector_cosine_ops) where kind = 'issue' and embedding is not null`,
		`create index embeddings_l2 on embeddings using hnsw (embedding vector_l2_ops)`,
		`create index embeddings_kind on embeddings (kind)`,
		`create table other (embedding vector(3))`,
		`insert into other select embedding from embeddings`,
		`create index other_l2 on other using hnsw (embedding vector_l2_ops)`,
		`create table meaning_vectors (id bigint, kind text not null, embedding vector(3)) partition by list (kind)`,
		`create table meaning_vectors_p_issue partition of meaning_vectors for values in ('issue')`,
		`create table meaning_vectors_p_ask partition of meaning_vectors for values in ('ask')`,
		`insert into meaning_vectors values (1, 'issue', '[1.0001,5,5]'), (2, 'issue', '[1.0002,5,5]'), (3, 'issue', '[3,1,4]'), (4, 'issue', '[3,1,4]'),
			(5, 'ask', '[7,7,1]'), (6, 'ask', '[14,14,2]')`,
		`create index meaning_vectors_p_issue_hnsw on meaning_vectors_p_issue using hnsw ((embedding::halfvec(3)) halfvec_cosine_ops)`,
		`create index meaning_vectors_p_ask_hnsw on meaning_vectors_p_ask using hnsw ((embedding::halfvec(3)) halfvec_cosine_ops)`,
	} {
		if _, err := conn.Exec(ctx, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}

	dir := t.TempDir()
	pgFile := filepath.Join(dir, "pg-url")
	if err := os.WriteFile(pgFile, []byte(dsn+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	count := func(name string, multiple int, compare string) (hnswCountOut, error) {
		t.Helper()
		out := filepath.Join(dir, name)
		args := []string{"-pg-file", pgFile, "-multiple", fmt.Sprint(multiple), "-out", out}
		if compare != "" {
			args = append(args, "-compare", filepath.Join(dir, compare))
		}
		runErr := runHNSWCount(args)
		b, err := os.ReadFile(out)
		if err != nil {
			t.Fatalf("hnsw-count wrote no %s (its error: %v): %v", out, runErr, err)
		}
		var f hnswCountOut
		if err := json.Unmarshal(b, &f); err != nil {
			t.Fatalf("%s is not a count: %v", out, err)
		}
		return f, runErr
	}

	m1, err := count("hnsw-m1.json", 1, "")
	if err != nil {
		t.Fatalf("hnsw-count at multiple 1: %v", err)
	}
	want := []struct {
		name, table string
		distinct    int64
		normalized  bool
		sqlHolds    []string
	}{
		{"public.embeddings_cosine_issue", "public.embeddings", 5, true, []string{"l2_normalize(embedding)", "where kind = 'issue'"}},
		{"public.embeddings_l2", "public.embeddings", 10, false, []string{"count(distinct embedding)"}},
		{"public.meaning_vectors_p_ask_hnsw", "public.meaning_vectors_p_ask", 1, true, []string{"l2_normalize((embedding::halfvec(3)))"}},
		{"public.meaning_vectors_p_issue_hnsw", "public.meaning_vectors_p_issue", 2, true, []string{"l2_normalize((embedding::halfvec(3)))", "from only public.meaning_vectors_p_issue"}},
	}
	if len(m1.Indexes) != len(want) {
		t.Fatalf("the count holds %+v, want the four HNSW indexes of embeddings and the partitions and no other index", m1.Indexes)
	}
	for i, w := range want {
		ix := m1.Indexes[i]
		meaning := strings.HasPrefix(w.table, "public.meaning_vectors_p_")
		if ix.Name != w.name || ix.Table != w.table || ix.Distinct != w.distinct || ix.Normalized != w.normalized || ix.Meaning != meaning || ix.Bytes < 2*8192 {
			t.Errorf("index %d is %+v, want %s on %s with %d distinct values, normalized %t, meaning %t, and its bytes", i, ix, w.name, w.table, w.distinct, w.normalized, meaning)
		}
		for _, s := range w.sqlHolds {
			if !strings.Contains(ix.SQL, s) {
				t.Errorf("%s was counted with %q, which holds no %q", ix.Name, ix.SQL, s)
			}
		}
		t.Logf("%s: %d distinct values with %s", ix.Name, ix.Distinct, ix.SQL)
	}

	// Each row copied nine times over: ten times the rows, the same values.
	for _, sql := range []string{
		`insert into embeddings (kind, embedding) select kind, embedding from embeddings, generate_series(1, 9)`,
		`insert into meaning_vectors select id, kind, embedding from meaning_vectors, generate_series(1, 9)`,
	} {
		if _, err := conn.Exec(ctx, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	dup, err := count("hnsw-m10.json", 10, "hnsw-m1.json")
	if err != nil {
		t.Errorf("-compare refused a copy whose every index held under 1000 distinct values at multiple 1: %v", err)
	}
	for _, w := range want {
		got := comparedOf(t, *dup.Compare, w.name, hnswBasisDistinct)
		if got.Passed || got.Gated || got.Ungated == "" || got.Now == nil || *got.Now != w.distinct || got.Earlier != w.distinct {
			t.Errorf("%s on its distinct values is %+v (now %v), want its %d again, short of the factor, ungated with why", w.name, got, shown(got.Now), w.distinct)
		}
	}
}
