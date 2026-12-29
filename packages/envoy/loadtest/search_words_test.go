package main

import (
	"context"
	"math"
	"testing"
)

func measureOtherSearchWords(t *testing.T, c targetCopy, texts []string, limits []float64) {
	t.Helper()
	rows, err := c.database.Pool.Query(context.Background(), `with counts as materialized(select word,sum(items) n from search_word_counts group by word), total as(select sum(items)::float8 n from search_word_projects), lexemes as(
 select q.at,l.word,coalesce(c.n,0) frequency,total.n total,q.text,
  row_number()over(partition by q.at order by coalesce(c.n,0) desc,l.word) witness
 from unnest($1::text[])with ordinality q(text,at) cross join total
 cross join lateral unnest(tsvector_to_array(to_tsvector('pg_catalog.english',q.text)))l(word) left join counts c using(word)
 ), classified as(select *,1+(frequency/total >= $2)::int+(frequency/total >= $3)::int+(frequency/total >= $4)::int+(frequency/total >= $5)::int class,
 max(frequency/total)over(partition by at) maximum from lexemes)
 select class,count(*) from classified c where maximum >= $5 and witness>1 and not exists(
 select from regexp_matches(c.text,'[A-Z][A-Z0-9]+-[0-9]+','g') k(key)
 cross join lateral unnest(tsvector_to_array(to_tsvector('pg_catalog.english',k.key[1])))w(word) where w.word=c.word
 )group by class order by class`, texts, limits[0], limits[1], limits[2], limits[3])
	if err != nil {
		t.Fatal(err)
	}
	var counts [5]int
	total := 0
	for rows.Next() {
		var class, count int
		if err := rows.Scan(&class, &count); err != nil {
			t.Fatal(err)
		}
		counts[class-1] = count
		total += count
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	for i, want := range []float64{.13, .19, .21, .37, .10} {
		got := float64(counts[i]) / float64(total)
		t.Logf("maximum 5 other lexemes class %d: profile %.2f drawn %.4f (%d)", i+1, want, got, counts[i])
		if math.Abs(got-want) > .05 {
			t.Errorf("other lexeme class %d differs by more than 0.05", i+1)
		}
	}
}
