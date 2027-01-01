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

type searchProjectCount struct {
	WantedSize      string  `json:"wanted_item_share"`
	ProductionShare float64 `json:"production_search_share"`
	CopyShare       float64 `json:"copy_item_share"`
	Mapped          bool    `json:"mapped"`
	Offered         int64   `json:"offered"`
	Sent            int64   `json:"sent"`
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
	Projects           []searchProjectCount `json:"project_sizes,omitempty"`
	Quotes             *searchQuotesRecord  `json:"quotes,omitempty"`
	Times              []searchTimes        `json:"times,omitempty"`
}

type searchLedger struct {
	mu                 sync.Mutex
	counts             map[[2]string]*searchCount
	missing            map[string]*searchMissing
	replaced           map[string]*searchReplacement
	projects           map[string]*searchProjectCount
	input              *searchProfileInput
	oneProjectKeys     int64
	keysOutsideProject int64
	quotes             *searchQuotesLedger
}

func newSearchLedger(input *searchProfileInput) *searchLedger {
	l := &searchLedger{counts: map[[2]string]*searchCount{}, missing: map[string]*searchMissing{}, replaced: map[string]*searchReplacement{}, input: input}
	l.projects = map[string]*searchProjectCount{}
	l.quotes = newSearchQuotesLedger(nil)
	if input != nil {
		p := input.Profile
		l.quotes = newSearchQuotesLedger(p.Quotes)
		if p.Quotes != nil {
			unquoted := p.Sample
			for _, row := range p.Quotes.Searches {
				unquoted -= row.Searches
				d := searchDraw{searchCell: searchCell{Scope: row.Scope, Form: searchFormQuotes}, Kinds: row.Kinds, Parts: row.Parts, Or: row.Or}
				for _, kv := range l.dimensions(&d) {
					l.row(kv).ProductionShare += float64(row.Searches) / float64(p.Sample)
				}
			}
			l.row([2]string{"quoted parts", "0"}).ProductionShare += float64(unquoted) / float64(p.Sample)
			l.row([2]string{"OR", "false"}).ProductionShare += float64(unquoted) / float64(p.Sample)
		}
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

func (l *searchLedger) dimensions(d *searchDraw) [][2]string {
	out := [][2]string{{"scope", d.Scope}, {"form", d.Form}, {"kinds", d.Kinds}}
	if d.Form != searchFormQuotes {
		out = append(out, [2]string{"words", fmt.Sprint(d.Words)}, [2]string{"class", fmt.Sprint(d.Class)})
	}
	if l.input != nil && l.input.Profile.Quotes != nil {
		out = append(out, [2]string{"quoted parts", fmt.Sprint(d.Parts)}, [2]string{"OR", fmt.Sprint(d.Or)})
	}
	return out
}

func (l *searchLedger) observe(d *searchDraw, sent bool) {
	if l == nil || d == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if d.Scope == "one" && d.ProjectSize != "" {
		key := fmt.Sprintf("%s/%g", d.ProjectSize, d.ProjectShare)
		row := l.projects[key]
		if row == nil {
			row = &searchProjectCount{WantedSize: d.ProjectSize, CopyShare: d.ProjectShare, Mapped: d.Project != ""}
			if l.input != nil {
				for _, size := range l.input.Profile.Projects {
					if string(size.Size) == d.ProjectSize {
						row.ProductionShare = size.Share
					}
				}
			}
			l.projects[key] = row
		}
		if sent {
			row.Sent++
		} else {
			row.Offered++
		}
	}
	if sent && d.Scope == "one" && d.Key != "" {
		l.oneProjectKeys++
		project, _, _ := strings.Cut(d.Key, "-")
		if project != d.Project {
			l.keysOutsideProject++
		}
	}
	l.quotes.observe(d, sent)
	for _, kv := range l.dimensions(d) {
		row := l.row(kv)
		if sent {
			row.Sent++
			if d.Replaced != "" {
				row.Replaced++
			}
		} else {
			row.Offered++
		}
	}
	if d.Replaced != "" {
		key := fmt.Sprintf("%s/%s/%d/%d/%d/%s", d.Scope, d.Form, d.Words, d.Class, d.ActualClass, d.Replaced)
		row := l.replaced[key]
		if row == nil {
			row = &searchReplacement{searchMissing: searchMissing{Scope: d.Scope, Form: d.Form, Words: d.Words, Class: d.Class, Why: d.Replaced}, ActualClass: d.ActualClass}
			row.Share = l.cellShare(d.searchCell)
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
			row.Share = l.cellShare(d.searchCell)
			l.missing[key] = row
		}
		row.Count++
	}
}

func (l *searchLedger) cellShare(cell searchCell) float64 {
	if l.input == nil {
		return 0
	}
	share := 0.0
	for _, row := range l.input.Profile.Joint {
		if row.searchCell == cell {
			share += float64(row.Searches) / float64(l.input.Profile.Sample)
		}
	}
	if q := l.input.Profile.Quotes; q != nil && cell.Form == searchFormQuotes {
		for _, row := range q.Searches {
			if row.Scope == cell.Scope && row.Outside == cell.Words && row.Class == cell.Class {
				share += float64(row.Searches) / float64(l.input.Profile.Sample)
			}
		}
	}
	return share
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
	if l.input == nil || l.input.Profile.Quotes == nil {
		out.Qualification += " The load sends no search with quotes and none with OR, since no profile of version 4 gives them."
	} else {
		out.Qualification += " A search with an OR has one between every two of its pieces, and the words outside the quotes are drawn evenly from the terms at or below their heaviest class: both are modeled."
		if !l.input.Profile.Quotes.givesPhraseClass() {
			out.Qualification += " The profile gives no phrase_class: phrases are drawn by their number of words and the rows that hold all of them, and how rare they are as phrases is the copy's, not production's."
		}
		out.Quotes = l.quotes.record(*l.input.Profile.Quotes, pools)
	}
	out.Times = l.quotes.timesRecord()
	if pools != nil {
		out.WordCounts = pools.Source
		out.Items = pools.Items
		out.PreparationS = pools.PreparationS
		out.PoolBytes = pools.Bytes
		if pools.prepared {
			out.Qualification += " Search pools were prepared before neighbour load and warm-up. The driver loads a private copy/profile-pinned file without scanning the copy."
		} else {
			out.Qualification += " The driver prepared search pools before its warm-up. No separate neighbour-load ordering is established for this invocation."
		}
		if len(pools.Projects) == 1 {
			out.Qualification += " Every size group used the only project."
		}
		out.Qualification += " Kind-filter presence follows the profile; the selected filtered kind is modeled as issue because the aggregate does not record kind identities."
	} else {
		out.WordCounts = "not prepared; this plan has not read the copy's word counts"
	}
	out.OneProjectKeys, out.KeysOutsideProject = l.oneProjectKeys, l.keysOutsideProject
	for _, key := range sortedKeys(l.projects) {
		out.Projects = append(out.Projects, *l.projects[key])
	}
	if len(out.Projects) == 0 && pools != nil && l.input != nil {
		for _, size := range l.input.Profile.Projects {
			choices := pools.projectMatch(size)
			if len(choices) == 0 {
				out.Projects = append(out.Projects, searchProjectCount{WantedSize: string(size.Size), ProductionShare: size.Share})
			}
			for _, at := range choices {
				out.Projects = append(out.Projects, searchProjectCount{WantedSize: string(size.Size), ProductionShare: size.Share, CopyShare: pools.itemShare(pools.Projects[at]), Mapped: true})
			}
		}
	}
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
	fmt.Fprintf(b, "\nWord-count source: %s; %d items; preparation %.3f s; retained pool payload %d bytes.\n", s.WordCounts, s.Items, s.PreparationS, s.PoolBytes)
	fmt.Fprintf(b, "\nOne-project searches with a key sent: %d; keys outside the filtered project: %d.\n\n", s.OneProjectKeys, s.KeysOutsideProject)
	fmt.Fprintln(b, "| dimension | wanted value | production share | offered | sent | replaced |")
	fmt.Fprintln(b, "| --- | --- | ---: | ---: | ---: | ---: |")
	for _, row := range s.Counts {
		fmt.Fprintf(b, "| %s | %s | %.4f | %d | %d | %d |\n", row.Dimension, row.Value, row.ProductionShare, row.Offered, row.Sent, row.Replaced)
	}
	renderSearchQuotesMarkdown(b, s.Quotes, s.Times)
	for _, row := range s.Missing {
		fmt.Fprintf(b, "\nUnavailable %s / %s / %d words / class %d: production share %.6f, offered %d; %s.\n", row.Scope, row.Form, row.Words, row.Class, row.Share, row.Count, row.Why)
	}
	for _, row := range s.Replacements {
		fmt.Fprintf(b, "\nReplaced %s / %s / %d words / wanted class %d: production share %.6f, offered %d, sent %d; used class %d; %s.\n", row.Scope, row.Form, row.Words, row.Class, row.Share, row.Count, row.Sent, row.ActualClass, row.Why)
	}
	for _, row := range s.Availability {
		fmt.Fprintf(b, "\nPrepared search scope %s: estimated replaced share %.6f, unsent share %.6f (%d conditional trials per profile cell).\n", row.Scope, row.ReplacedShare, row.UnsentShare, row.TrialsPerCell)
		for _, cell := range row.Shortfalls {
			fmt.Fprintf(b, "\nUnavailable in scope %s: %s / %d words / class %d: scope search share %.6f replaced, %.6f unsent. %s.\n", cell.Scope, cell.Form, cell.Words, cell.Class, cell.ReplacedShare, cell.UnsentShare, cell.Why)
		}
	}
	if len(s.Projects) > 0 {
		fmt.Fprintln(b, "\n| wanted project item share | production one-project search share | copy project item share | offered | sent |")
		fmt.Fprintln(b, "| --- | ---: | ---: | ---: | ---: |")
		for _, row := range s.Projects {
			share := "unavailable"
			if row.Mapped {
				share = fmt.Sprintf("%.6f", row.CopyShare)
			}
			fmt.Fprintf(b, "| %s | %.4f | %s | %d | %d |\n", row.WantedSize, row.ProductionShare, share, row.Offered, row.Sent)
		}
	}
}
