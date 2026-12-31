package changeplan

import (
	"cmp"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
)

const (
	calledRunes = 60
	namedLabels = "name title slug key"
)

type entry struct {
	id, slug, called, shownAs, about string
	names                            []string
}

type finding struct {
	noun    string
	parents []string
	read    bool
	entries []entry
}

type listRead struct {
	list   goingapi.Operation
	values map[string]string
	parent string
}

func (f *filler) listsOf(s slot) []goingapi.Operation {
	if s.member || s.list == "" {
		return nil
	}
	if lists := f.catalogue.Lists(s.list + "/{" + s.name + "}"); len(lists) != 0 {
		return lists
	}
	return f.catalogue.ListsOf(f.operation.Words[s.name])
}

func (f *filler) findListed(s slot, lists []goingapi.Operation) (*finding, error) {
	found := &finding{noun: s.noun}
	if f.found == nil {
		f.found = map[string]*finding{}
	}
	f.found[s.id] = found
	reads, err := f.listReads(lists)
	if err != nil {
		return nil, err
	}
	for _, read := range reads {
		if err := f.readList(found, read); err != nil {
			return nil, err
		}
	}
	return found, nil
}

func (f *filler) listReads(lists []goingapi.Operation) ([]listRead, error) {
	best := 3
	var reads []listRead
	for _, list := range lists {
		rank, combos, err := f.listParents(list)
		if err != nil {
			return nil, err
		}
		if len(combos) == 0 || rank > best {
			continue
		}
		if rank < best {
			best, reads = rank, nil
		}
		for _, values := range combos {
			reads = append(reads, listRead{list: list, values: values, parent: f.parentWords(list, values)})
		}
	}
	return reads, nil
}

func (f *filler) listParents(list goingapi.Operation) (int, []map[string]string, error) {
	combos := []map[string]string{{}}
	rank, scoped := 2, false
	for _, segment := range strings.Split(list.Pattern, "/") {
		name, placeholder := strings.CutPrefix(segment, "{")
		if !placeholder {
			continue
		}
		name = strings.TrimSuffix(name, "}")
		noun := f.catalogue.Noun(list.Pattern, name)
		values, level, err := f.parentValues(name, noun)
		if err != nil || len(values) == 0 {
			return 0, nil, err
		}
		if !scoped || level > rank {
			rank, scoped = level, true
		}
		var next []map[string]string
		for _, combo := range combos {
			for _, value := range values {
				grown := map[string]string{name: value}
				for held, was := range combo {
					grown[held] = was
				}
				next = append(next, grown)
			}
		}
		combos = next
	}
	return rank, combos, nil
}

func (f *filler) parentValues(name, noun string) ([]string, int, error) {
	if value := f.path[name]; value != "" && noun != "" && f.catalogue.Noun(f.operation.Pattern, name) == noun {
		return []string{value}, 0, nil
	}
	switch noun {
	case "issue":
		keys, err := f.ofKnownProjects(issueKeys(f.said))
		if err != nil {
			return nil, 0, err
		}
		if len(keys) != 0 {
			return keys, 0, nil
		}
		if f.page.Issue != "" {
			return []string{f.page.Issue}, 0, nil
		}
	case "project":
		named, err := f.named(&slot{noun: "project"})
		if err != nil {
			return nil, 0, err
		}
		for _, key := range knownKeys(issueKeys(f.said), f.projects) {
			if project, _, _ := strings.Cut(key, "-"); !slices.Contains(named, project) {
				named = append(named, project)
			}
		}
		if len(named) == 0 && f.page.Project != "" {
			named = []string{f.page.Project}
		}
		return named, 1, nil
	}
	return nil, 0, nil
}

func (f *filler) parentWords(list goingapi.Operation, values map[string]string) string {
	var words []string
	for _, segment := range strings.Split(list.Pattern, "/") {
		name, placeholder := strings.CutPrefix(segment, "{")
		if !placeholder {
			continue
		}
		name = strings.TrimSuffix(name, "}")
		switch noun := f.catalogue.Noun(list.Pattern, name); {
		case noun == "issue" || noun == "project":
			words = append(words, values[name])
		case f.shown[name] != "":
			words = append(words, f.shown[name])
		default:
			return ""
		}
	}
	return strings.Join(words, ", ")
}

func (f *filler) readList(found *finding, read listRead) error {
	escaped := make(map[string]string, len(read.values))
	for name, value := range read.values {
		escaped[name] = url.PathEscape(value)
	}
	at, err := goingapi.Path(read.list.Pattern, escaped)
	if err != nil {
		return nil
	}
	var query url.Values
	if slices.ContainsFunc(read.list.Query, func(parameter goingapi.Parameter) bool { return parameter.Name == "limit" }) {
		query = url.Values{"limit": {strconv.Itoa(recordsRead)}}
	}
	raw, held, err := f.source.Read(f.ctx, at, query)
	if err != nil || !held {
		return err
	}
	found.read = true
	if read.parent != "" && !slices.Contains(found.parents, read.parent) {
		found.parents = append(found.parents, read.parent)
	}
	idName := lastPlaceholder(read.list.Of)
	for _, item := range recordsOf(raw) {
		if deleted, marked := item["deleted_at"]; marked && deleted != nil && deleted != "" {
			continue
		}
		id := cmp.Or(firstText(item, []string{idName, "id", "key"}), firstNumber(item, []string{idName, "id", "key"}))
		if id == "" || slices.ContainsFunc(found.entries, func(held entry) bool { return held.id == id }) {
			continue
		}
		found.entries = append(found.entries, describedEntry(id, item, read.list, read.parent))
		if len(found.entries) == recordsRead {
			break
		}
	}
	return f.note("Read " + at)
}

func lastPlaceholder(pattern string) string {
	segment := pattern[strings.LastIndex(pattern, "/")+1:]
	return strings.TrimSuffix(strings.TrimPrefix(segment, "{"), "}")
}

func describedEntry(id string, item map[string]any, list goingapi.Operation, parent string) entry {
	label := firstText(item, []string{list.Label})
	slug := firstText(item, []string{"slug"})
	opening := firstText(item, []string{"body", "question", "markdown", "description", "summary"})
	e := entry{id: id, slug: slug, called: goingapi.Called(list, item, ""), shownAs: goingapi.Called(list, item, parent)}
	switch {
	case e.called == "" && opening != "":
		e.called = "“" + cut(opening, calledRunes) + "”"
	case e.called == "":
		e.called = "an untitled one"
	}
	e.shownAs = cmp.Or(e.shownAs, e.called)
	if slug != "" {
		e.names = append(e.names, strings.ReplaceAll(slug, "-", " "))
	}
	if label != "" && slices.Contains(strings.Fields(namedLabels), list.Label) {
		e.names = append(e.names, strings.TrimSuffix(label, path.Ext(label)))
	}
	about := []string{e.called}
	if label != "" && "“"+cut(label, calledRunes)+"”" != e.called {
		about = append(about, "named "+cut(label, calledRunes))
	}
	if kind := firstText(item, []string{"kind", "type"}); kind != "" {
		about = append(about, "a "+kind)
	}
	if parent != "" {
		about = append(about, "of "+parent)
	}
	if author := authorOf(item); author != "" {
		about = append(about, "by "+author)
	}
	if opening != "" && "“"+cut(opening, calledRunes)+"”" != e.called {
		about = append(about, "beginning “"+cut(opening, calledRunes)+"”")
	}
	e.about = cut(strings.Join(about, ", "), recordRunes)
	return e
}

func authorOf(item map[string]any) string {
	for _, key := range []string{"created_by", "author", "asked_by"} {
		switch by := item[key].(type) {
		case string:
			return by
		case map[string]any:
			if who := firstText(by, []string{"name", "id", "email"}); who != "" {
				return who
			}
		}
	}
	return ""
}

func cut(words string, runes int) string {
	words = strings.Join(strings.Fields(words), " ")
	if held := []rune(words); len(held) > runes {
		return strings.TrimRightFunc(string(held[:runes]), unicode.IsSpace) + "…"
	}
	return words
}

func (e entry) shown() string { return e.shownAs }

func (found *finding) named(words string) (entry, bool) {
	bare := unquoted(words)
	best, at, tied := 0, -1, false
	for index, e := range found.entries {
		length := 0
		for _, name := range e.names {
			if saysName(bare, name) {
				length = max(length, len([]rune(name)))
			}
		}
		switch {
		case length == 0:
		case length > best:
			best, at, tied = length, index, false
		case length == best:
			tied = true
		}
	}
	if at < 0 || tied {
		return entry{}, false
	}
	return found.entries[at], true
}

func (found *finding) entryOf(id string) (entry, bool) {
	if found == nil {
		return entry{}, false
	}
	at := slices.IndexFunc(found.entries, func(e entry) bool { return e.id == id })
	if at < 0 {
		return entry{}, false
	}
	return found.entries[at], true
}

func unquoted(words string) string {
	return quotePattern.ReplaceAllString(words, " ")
}

func saysName(words, name string) bool {
	tokens := func(text string) []string {
		return strings.FieldsFunc(strings.ToLower(text), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
	}
	want, held := tokens(name), tokens(words)
	if len(want) == 0 {
		return false
	}
	for at := 0; at+len(want) <= len(held); at++ {
		if slices.Equal(held[at:at+len(want)], want) {
			return true
		}
	}
	return false
}

func (f *filler) settleListed(s slot, found *finding) bool {
	chosen, sure := entry{}, false
	switch {
	case len(found.entries) == 1:
		chosen, sure = found.entries[0], true
	case len(found.entries) > 1:
		chosen, sure = found.named(f.said)
	}
	if !sure {
		chosen, sure = found.onPage(f.page.Path)
	}
	if !sure {
		return false
	}
	f.path[s.name] = chosen.id
	f.showAs(s.name, chosen.shown())
	return true
}

func (found *finding) onPage(page string) (entry, bool) {
	last := page[strings.LastIndex(page, "/")+1:]
	for _, e := range found.entries {
		if last != "" && e.slug == last {
			return e, true
		}
	}
	return entry{}, false
}

func (f *filler) ofKnownProjects(keys []string) ([]string, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	if err := f.loadProjects(); err != nil {
		return nil, err
	}
	return knownKeys(keys, f.projects), nil
}

func (f *filler) showAs(name, words string) {
	if f.shown == nil {
		f.shown = map[string]string{}
	}
	f.shown[name] = words
}

func (found *finding) options() map[string]string {
	options := make(map[string]string, len(found.entries))
	for _, e := range found.entries {
		options[e.id] = e.about
	}
	return options
}
