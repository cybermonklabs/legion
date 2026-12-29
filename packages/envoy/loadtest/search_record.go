package main

import (
	"fmt"
	"strings"
	"sync"
)

type searchCount struct {
	Dimension       string  `json:"dimension"`
	Value           string  `json:"value"`
	ProductionShare float64 `json:"production_share"`
	Intended        int64   `json:"intended"`
	Offered         int64   `json:"offered"`
	Sent            int64   `json:"sent"`
	Replaced        int64   `json:"replaced"`
}

type searchMissing struct {
	Scope string  `json:"scope"`
	Form  string  `json:"form"`
	Words int     `json:"words"`
	Class int     `json:"heaviest_word_class"`
	Share float64 `json:"production_share"`
	Why   string  `json:"why"`
	Count int64   `json:"offered"`
}

type searchReplacement struct {
	searchMissing
	ActualClass int   `json:"actual_class"`
	Sent        int64 `json:"sent"`
}

type searchRecord struct {
	Input              *searchProfileInput  `json:"input,omitempty"`
	Qualification      string               `json:"qualification"`
	WordCounts         string               `json:"word_counts"`
	Availability       []searchAvailability `json:"availability,omitempty"`
	OneProjectKeys     int64                `json:"one_project_keys"`
	KeysOutsideProject int64                `json:"keys_outside_project"`
	Items              int64                `json:"items"`
	PreparationS       float64              `json:"preparation_s"`
	PoolBytes          int64                `json:"pool_bytes"`
	Counts             []searchCount        `json:"counts"`
	Missing            []searchMissing      `json:"missing"`
	Replacements       []searchReplacement  `json:"replacements,omitempty"`
}

type searchLedger struct {
	mu                 sync.Mutex
	counts             map[[2]string]*searchCount
	missing            map[string]*searchMissing
	replaced           map[string]*searchReplacement
	input              *searchProfileInput
	oneProjectKeys     int64
	keysOutsideProject int64
}

func newSearchLedger(input *searchProfileInput) *searchLedger {
	l := &searchLedger{counts: map[[2]string]*searchCount{}, missing: map[string]*searchMissing{}, replaced: map[string]*searchReplacement{}, input: input}
	if input != nil {
		p := input.Profile
		for _, row := range p.Mix {
			share := float64(row.Searches) / float64(p.Sample)
			for _, kv := range [][2]string{{"scope", row.Scope}, {"form", row.Form}, {"kinds", row.Kinds}, {"class", fmt.Sprint(row.Class)}} {
				l.row(kv).ProductionShare += share
			}
		}
		for _, row := range p.Words {
			l.row([2]string{"words", fmt.Sprint(row.Words)}).ProductionShare += float64(row.Searches) / float64(p.Sample)
		}
	}
	return l
}

func (l *searchLedger) row(key [2]string) *searchCount {
	row := l.counts[key]
	if row == nil {
		row = &searchCount{Dimension: key[0], Value: key[1]}
		l.counts[key] = row
	}
	return row
}

func (l *searchLedger) observe(d *searchDraw, sent bool) {
	if l == nil {
		return
	}
	if d == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if sent && d.Scope == "one" && d.Key != "" {
		l.oneProjectKeys++
		project, _, _ := strings.Cut(d.Key, "-")
		if project != d.Project {
			l.keysOutsideProject++
		}
	}
	for _, kv := range [][2]string{{"scope", d.Scope}, {"form", d.Form}, {"kinds", d.Kinds}, {"words", fmt.Sprint(d.Words)}, {"class", fmt.Sprint(d.Class)}} {
		row := l.row(kv)
		if sent {
			row.Sent++
			if d.Replaced != "" {
				row.Replaced++
			}
		} else {
			row.Intended++
			row.Offered++
		}
	}
	if d.Replaced != "" {
		key := fmt.Sprintf("%s/%s/%d/%d/%d/%s", d.Scope, d.Form, d.Words, d.Class, d.ActualClass, d.Replaced)
		row := l.replaced[key]
		if row == nil {
			row = &searchReplacement{searchMissing: searchMissing{Scope: d.Scope, Form: d.Form, Words: d.Words, Class: d.Class, Why: d.Replaced}, ActualClass: d.ActualClass}
			if l.input != nil {
				for _, j := range l.input.Profile.Joint {
					if j.searchCell == d.searchCell {
						row.Share += float64(j.Searches) / float64(l.input.Profile.Sample)
					}
				}
			}
			l.replaced[key] = row
		}
		if sent {
			row.Sent++
		} else {
			row.Count++
		}
	}
	if d.Missing != "" && !sent {
		key := fmt.Sprintf("%s/%s/%d/%d/%s", d.Scope, d.Form, d.Words, d.Class, d.Missing)
		row := l.missing[key]
		if row == nil {
			row = &searchMissing{Scope: d.Scope, Form: d.Form, Words: d.Words, Class: d.Class, Why: d.Missing}
			if l.input != nil {
				for _, j := range l.input.Profile.Joint {
					if j.searchCell == d.searchCell {
						row.Share += float64(j.Searches) / float64(l.input.Profile.Sample)
					}
				}
			}
			l.missing[key] = row
		}
		row.Count++
	}
}

func (l *searchLedger) record(pools *searchPools) *searchRecord {
	if l == nil {
		return newSearchLedger(nil).record(pools)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	out := &searchRecord{Input: l.input, Qualification: "Search text is not production's: no -search-profile was supplied; two uniform title words remain a diagnostic model, not evidence of production search work."}
	if l.input != nil {
		out.Qualification = "The search-text profile is newer than the replayed day and models what that day's mix does not record; the named day's routes, rate multiple and recorded search scopes stay unchanged."
		out.Qualification += " Project filters and issue keys are drawn independently because the profile records their distributions separately; a key can name another copy project."
		if len(l.input.Profile.Other) == 0 {
			out.Qualification += " Other words are uniformly drawn from eligible terms at or below the maximum class; their weights are modeled."
		} else {
			out.Qualification += " Other-word classes use scoped word counts plus rare pooled classes split by the cell's scoped word totals, evenly when both are empty."
			out.Qualification += " Other-word counts exclude key lexemes and the whole query's most frequent lexeme, ordered by frequency descending then lexeme; a maximum witness inside the key is removed only once."
		}
	}
	if pools != nil {
		out.WordCounts = pools.source
		out.Items = pools.total
		out.PreparationS = pools.duration.Seconds()
		out.PoolBytes = pools.bytes
		out.Qualification += " Search pools were prepared before neighbour load and warm-up; the driver loads the copy/profile-pinned private file without scanning during warm-up or the measured window."
		out.Qualification += " Kind-filter presence follows the profile; the selected filtered kind is modeled as issue because the aggregate does not record kind identities."
	} else {
		out.WordCounts = "not prepared; this plan has not read the copy's word counts"
	}
	out.OneProjectKeys, out.KeysOutsideProject = l.oneProjectKeys, l.keysOutsideProject
	keys := l.countKeys()
	for _, key := range sortedKeys(keys) {
		out.Counts = append(out.Counts, *l.counts[keys[key]])
	}
	for _, key := range sortedKeys(l.missing) {
		out.Missing = append(out.Missing, *l.missing[key])
	}
	for _, key := range sortedKeys(l.replaced) {
		out.Replacements = append(out.Replacements, *l.replaced[key])
	}
	if pools != nil {
		out.Availability = pools.availability
	}
	if len(out.Replacements) > 0 {
		out.Qualification += " Missing search classes or project groups were explicitly replaced for this diagnostic run; replacement rows retain the wanted class and never enter the class used instead."
	}
	return out
}

func (l *searchLedger) countKeys() map[string][2]string {
	out := map[string][2]string{}
	for key := range l.counts {
		out[key[0]+"/"+key[1]] = key
	}
	return out
}

func renderSearchMarkdown(b *strings.Builder, s *searchRecord) {
	if s == nil {
		return
	}
	fmt.Fprint(b, "\n## Search text workload\n\n")
	fmt.Fprintln(b, s.Qualification)
	if s.Input != nil {
		fmt.Fprintf(b, "\nProfile `%s`, version %d, SHA-256 `%s`; interval %s; population %s; exclusions %s.\n", s.Input.Name, s.Input.Profile.Version, s.Input.SHA256, s.Input.Profile.Definitions["day"], s.Input.Profile.Definitions["population"], s.Input.Profile.Definitions["not_in_it"])
	}
	fmt.Fprintf(b, "\nWord-count source: %s; %d items; preparation %.3f s; retained pool payload %d bytes.\n\n", s.WordCounts, s.Items, s.PreparationS, s.PoolBytes)
	fmt.Fprintf(b, "\nOne-project searches with a key sent: %d; keys outside the filtered project: %d.\n", s.OneProjectKeys, s.KeysOutsideProject)
	fmt.Fprintln(b, "| dimension | wanted value | production share | intended | offered | sent | replaced |")
	fmt.Fprintln(b, "| --- | --- | ---: | ---: | ---: | ---: | ---: |")
	for _, row := range s.Counts {
		fmt.Fprintf(b, "| %s | %s | %.4f | %d | %d | %d | %d |\n", row.Dimension, row.Value, row.ProductionShare, row.Intended, row.Offered, row.Sent, row.Replaced)
	}
	for _, row := range s.Missing {
		fmt.Fprintf(b, "\nUnavailable %s / %s / %d words / class %d: production share %.6f, offered %d; %s.\n", row.Scope, row.Form, row.Words, row.Class, row.Share, row.Count, row.Why)
	}
	for _, row := range s.Replacements {
		fmt.Fprintf(b, "\nReplaced %s / %s / %d words / wanted class %d: production share %.6f, offered %d, sent %d; used class %d; %s.\n", row.Scope, row.Form, row.Words, row.Class, row.Share, row.Count, row.Sent, row.ActualClass, row.Why)
	}
	for _, row := range s.Availability {
		fmt.Fprintf(b, "\nPrepared search scope %s: estimated replaced share %.6f, unsent share %.6f (%d conditional trials per profile cell).\n", row.Scope, row.ReplacedShare, row.UnsentShare, row.TrialsPerCell)
	}
	if len(s.Replacements) > 0 {
		fmt.Fprintln(b, "\n[INFERENCE] A one-project copy with keys only in class 5 replaces about 7% of every-project searches: 21.53% key-alone times 13.98% below class 5 plus 24.72% key-among-words times 16.71% below class 5 = 7.14%; one-project searches replace about 3%: 0.81% times 23.08% plus 10.86% times 13.43% plus 1.45% absent project groups, before overlap.")
	}
}
