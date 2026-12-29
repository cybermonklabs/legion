package main

import (
 "context"
 "encoding/json"
 "math"
 "math/rand/v2"
 "net/url"
 "os"
 "strings"
 "testing"

 "github.com/jackc/pgx/v5"
)

func TestSearchTextFormsFollowTheProfile(t *testing.T) {
 c := writeTargetCopy(t)
 b, err := os.ReadFile("testdata/mix/search-mix-v2.json")
 if err != nil { t.Fatal(err) }
 var profile struct { Mix []struct { Scope, Form string; Searches int } }
 if err := json.Unmarshal(b, &profile); err != nil { t.Fatal(err) }
 s := &mixSetup{pools: mixPools{words: []string{"queue", "pool", "lane"}}, projects: []string{"ED"}, spans: map[string]int{"ED":3}, spanCum: []int{3}}
 e := &mixEntry{source: &mixRoute{SearchShapes: map[string]float64{"keyword":1}}, searchKeys: []string{"keyword"}}
 r := rand.New(rand.NewPCG(19, 23))
 counts := map[string]int{}
 const draws = 40000
 for range draws {
  q, err := url.ParseQuery(s.searchQuery(r, e)); if err != nil { t.Fatal(err) }
  text := q.Get("q")
  form := "words"
  if strings.Contains(text, "ED-") { form = "key among words"; if len(strings.Fields(text)) == 1 { form = "key alone" } } else if len(strings.Fields(text)) == 1 { form = "one other word" }
  counts[form]++
 }
 expected, total := map[string]int{}, 0
 for _, row := range profile.Mix { if row.Scope == "every" { expected[row.Form] += row.Searches; total += row.Searches } }
 for _, form := range []string{"words", "key among words", "key alone", "one other word"} {
  want, got := float64(expected[form])/float64(total), float64(counts[form])/draws
  t.Logf("form %s: profile %.4f drawn %.4f (%d)", form, want, got, counts[form])
  if math.Abs(want-got) > .05 || counts[form] == 0 { t.Errorf("search form %s: profile %.4f, drawn %.4f; want within 0.05 and at least one", form, want, got) }
 }
 var lexemes []string
 conn, err := pgx.Connect(context.Background(), c.url); if err != nil { t.Fatal(err) }; defer func(){ _ = conn.Close(context.Background()) }()
 if err := conn.QueryRow(context.Background(), `select tsvector_to_array(to_tsvector('pg_catalog.english', 'ED-1'))`).Scan(&lexemes); err != nil { t.Fatal(err) }
 if len(lexemes) != 2 { t.Fatalf("key tokenization = %v, want two server lexemes", lexemes) }
}
