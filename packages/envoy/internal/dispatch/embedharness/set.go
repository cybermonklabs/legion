// Package embedharness is the embedding harness of dispatch://INFRA-5538 (RC3, RC7): the code that
// compares the candidate embedding models on a sample of a copy of the corpus, and fits the
// similarity floor of the chosen one.
//
// packages/envoy/scripts/embed-harness.sh runs it as a named script in a copy run of
// dispatch://INFRA-5535. The script writes the frozen query set through score_set.py's own set
// reader (ReadSet reads what it writes), and the harness's tests then embed the sample and the
// queries through each candidate's client (Client, Candidate), rank each query's meaning list by
// cosine with one row an item (Ranking), fuse it with main's keyword-only answers by the fusion
// the head's search runs (Fuse), and write each ranked list as a saved run of
// scripts/search-measure/score_set.py (SavedRun), which scores it. FitFloor chooses the floor from
// those scores as RC7 says.
//
// This package's own files read no database and no setting: the statements the harness runs on
// the copy, and the variables that configure a run, are in its tests, which are what a run runs.
// No server process imports it.
package embedharness

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"regexp"
	"slices"
	"strings"
)

// The kinds an item of a search answer has (GET /api/v1/search/results' kind), in the order the
// meaning arms of search list them. A pool key names a document as "doc".
const (
	KindIssue    = "issue"
	KindDocument = "document"
	KindComment  = "comment"
	KindAsk      = "ask"
	KindMessage  = "message"
)

// Kinds is every kind of item, in the order of the constants above.
var Kinds = [...]string{KindIssue, KindDocument, KindComment, KindAsk, KindMessage}

// Item names one searchable item: its kind, and its id as a search answer gives it (an issue's
// key, and the uuid of a document's artifact, a comment, an ask or a message).
type Item struct {
	Kind string
	ID   string
}

// PoolKey is the item's key in a query's pool, as scripts/search-measure/quality_set.py's item_key
// writes it: the kind, with a document as "doc", a colon and the id.
func (i Item) PoolKey() string {
	if i.Kind == KindDocument {
		return "doc:" + i.ID
	}
	return i.Kind + ":" + i.ID
}

// poolKey matches a pool key: an issue's key, or the uuid of a document, a comment, a message or
// an ask (quality_set.py's _ITEM_KEY).
var poolKey = regexp.MustCompile(`^(?:(issue):([A-Za-z][A-Za-z0-9]*-[0-9]+)|(doc|comment|message|ask):([0-9a-fA-F]{8}(?:-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}))$`)

// PoolItem is the item a pool key names.
func PoolItem(key string) (Item, error) {
	match := poolKey.FindStringSubmatch(key)
	switch {
	case match == nil:
		return Item{}, fmt.Errorf("pool key %q names no item", key)
	case match[1] != "":
		return Item{Kind: KindIssue, ID: match[2]}, nil
	case match[3] == "doc":
		return Item{Kind: KindDocument, ID: strings.ToLower(match[4])}, nil
	}
	return Item{Kind: match[3], ID: strings.ToLower(match[4])}, nil
}

// Query is one query of the frozen set, as the set reader read it.
type Query struct {
	ID   string
	Text string
	// Part is the part of the set the query belongs to: "a" for an agent's query, "b" and "c" for
	// the people's.
	Part string
	// Class is the query's class by the set's class rule.
	Class string
	// HeldOut is whether the query is of the held-out half. The harness measures the other half,
	// the tuning half, alone.
	HeldOut bool
	// Project is the project the query's search is narrowed to (the set's filters.project), ""
	// for a search of every project.
	Project string
	// Pool is the grade of each pooled item, by its pool key.
	Pool map[string]int
}

// Set is the frozen query set, as embed-harness.sh's dump-set mode writes it.
type Set struct {
	Version int
	Queries []Query
}

// Tuning is the queries of the tuning half, in the set's order.
func (s Set) Tuning() []Query {
	tuning := make([]Query, 0, len(s.Queries))
	for _, query := range s.Queries {
		if !query.HeldOut {
			tuning = append(tuning, query)
		}
	}
	return tuning
}

// setLine is the first line of a set dump, and queryLine each line after it. Every member is a
// pointer or a raw value so that a line that leaves one out is refused rather than read as empty.
type setLine struct {
	Set *struct {
		Version *int `json:"version"`
		Queries *int `json:"queries"`
	} `json:"set"`
}

type queryLine struct {
	ID      *string                     `json:"id"`
	Text    *string                     `json:"text"`
	Part    *string                     `json:"part"`
	Class   *string                     `json:"class"`
	HeldOut *bool                       `json:"held_out"`
	Filters *map[string]json.RawMessage `json:"filters"`
	Pool    *map[string]int             `json:"pool"`
}

// strict decodes one line into value, refusing a member value does not name and any byte past
// the value. The end of the input is what it asks for, rather than Decoder.More: More reports
// another element of the array or the object being read, and is false for a stray ] or } after a
// top-level value, which would let such a line through.
func strict(line []byte, value any) error {
	decoder := json.NewDecoder(bytes.NewReader(line))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(value); err != nil {
		return err
	}
	if err := decoder.Decode(new(json.RawMessage)); !errors.Is(err, io.EOF) {
		return errors.New("more than one value")
	}
	return nil
}

// ReadSet reads the set dump at path: the JSON Lines embed-harness.sh's dump-set mode writes with
// score_set.py's own set reader (quality_set.read_set), so this package parses no format of the
// set but that one. The first line names the set's version and how many queries follow; each
// line after it is one query, with its id, text, part, class, held-out mark, filters and pool.
//
// It refuses a line with a member missing or unknown, a filter other than the project, which is
// the one filter the runner sends (quality_run.py's _run_input), an id that repeats, a pool key
// that names no item, and a count of queries other than the first line's. No error names a
// query's text.
func ReadSet(path string) (Set, error) {
	file, err := os.Open(path)
	if err != nil {
		return Set{}, fmt.Errorf("read the set dump: %w", err)
	}
	defer file.Close()
	lines := bufio.NewScanner(file)
	// A query's text and pool are one line: far under this bound, which only keeps a file that
	// is no set dump from being read without end.
	lines.Buffer(make([]byte, 0, 1<<16), 16<<20)
	if !lines.Scan() {
		if err := lines.Err(); err != nil {
			return Set{}, fmt.Errorf("read the set dump %s: %w", path, err)
		}
		return Set{}, fmt.Errorf("read the set dump %s: it is empty", path)
	}
	var first setLine
	if err := strict(lines.Bytes(), &first); err != nil || first.Set == nil || first.Set.Version == nil || first.Set.Queries == nil {
		return Set{}, fmt.Errorf("read the set dump %s: line 1 is not the line that names the set's version and its queries", path)
	}
	set := Set{Version: *first.Set.Version, Queries: make([]Query, 0, max(*first.Set.Queries, 0))}
	if set.Version < 1 {
		return Set{}, fmt.Errorf("read the set dump %s: set version %d", path, set.Version)
	}
	seen := map[string]bool{}
	for number := 2; lines.Scan(); number++ {
		var read queryLine
		if err := strict(lines.Bytes(), &read); err != nil {
			return Set{}, fmt.Errorf("read the set dump %s: line %d is not a query", path, number)
		}
		if read.ID == nil || read.Text == nil || read.Part == nil || read.Class == nil || read.HeldOut == nil || read.Filters == nil || read.Pool == nil {
			return Set{}, fmt.Errorf("read the set dump %s: line %d leaves out a member of a query", path, number)
		}
		query := Query{ID: *read.ID, Text: *read.Text, Part: *read.Part, Class: *read.Class, HeldOut: *read.HeldOut, Pool: *read.Pool}
		if query.ID == "" || seen[query.ID] {
			return Set{}, fmt.Errorf("read the set dump %s: line %d: expected a unique query id", path, number)
		}
		seen[query.ID] = true
		for name, value := range *read.Filters {
			if name != "project" {
				return Set{}, fmt.Errorf("read the set dump %s: query %s: unknown filter %s", path, query.ID, name)
			}
			var project *string
			if err := json.Unmarshal(value, &project); err != nil {
				return Set{}, fmt.Errorf("read the set dump %s: query %s: the project filter is no text", path, query.ID)
			}
			if project != nil {
				query.Project = *project
			}
		}
		for _, key := range slices.Sorted(maps.Keys(query.Pool)) {
			if _, err := PoolItem(key); err != nil {
				return Set{}, fmt.Errorf("read the set dump %s: query %s: %w", path, query.ID, err)
			}
		}
		set.Queries = append(set.Queries, query)
	}
	if err := lines.Err(); err != nil {
		return Set{}, fmt.Errorf("read the set dump %s: %w", path, err)
	}
	if len(set.Queries) != *first.Set.Queries {
		return Set{}, fmt.Errorf("read the set dump %s: it holds %d queries, and its first line says %d", path, len(set.Queries), *first.Set.Queries)
	}
	return set, nil
}
