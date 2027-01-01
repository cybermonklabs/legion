package changeplan

import (
	"encoding/json"
	"maps"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
)

const (
	sessionPrefix = "session:"
	worksOn       = "works_on"
	worksRead     = 200
)

type placing struct {
	onIssue, alone goingapi.Operation
	member, id     string
	session        string
}

func (f *filler) place() error {
	p, placed := f.placing()
	if !placed || len(f.more) != 0 {
		return nil
	}
	issues, more, known, err := f.worksOf(p)
	if err != nil || !known {
		return err
	}
	switch {
	case len(issues) == 0 && !more:
		f.switchTo(p.alone, map[string]string{p.id: p.session})
		return nil
	case len(issues) == 1 && !more:
		f.putOn(p, issues[0])
		return nil
	}
	if key, named := f.namedIssue(p, issues, more); named {
		f.putOn(p, key)
		return nil
	}
	return ask("Which of the issues %s works on should it go on: %s?", p.session, either(issues))
}

func (f *filler) placing() (placing, bool) {
	if alone, held := f.catalogue.Named(f.operation.Alone); held {
		p := placing{onIssue: f.operation, alone: alone, member: sessionMember(f.operation), id: finalPlaceholder(alone.Pattern)}
		target, _ := f.body[p.member].(string)
		session, cut := strings.CutPrefix(target, sessionPrefix)
		p.session = session
		return p, cut && session != ""
	}
	at := slices.IndexFunc(f.catalogue.Operations(), func(operation goingapi.Operation) bool { return operation.Alone == f.operation.Name })
	if at < 0 {
		return placing{}, false
	}
	onIssue := f.catalogue.Operations()[at]
	p := placing{onIssue: onIssue, alone: f.operation, member: sessionMember(onIssue), id: finalPlaceholder(f.operation.Pattern)}
	p.session = f.path[p.id]
	return p, p.session != ""
}

func sessionMember(operation goingapi.Operation) string {
	for _, member := range slices.Sorted(maps.Keys(operation.Prefix)) {
		if operation.Prefix[member] == sessionPrefix {
			return member
		}
	}
	return ""
}

func finalPlaceholder(pattern string) string {
	names := goingapi.Placeholders(pattern)
	if len(names) == 0 {
		return ""
	}
	return names[len(names)-1]
}

func (f *filler) worksOf(p placing) ([]string, bool, bool, error) {
	list, held := f.catalogue.Named(p.onIssue.Records[p.member])
	if !held || !slices.ContainsFunc(list.Query, func(parameter goingapi.Parameter) bool { return parameter.Name == "include" }) {
		return nil, false, false, nil
	}
	path, err := goingapi.Path(list.Pattern, nil)
	if err != nil {
		return nil, false, false, nil
	}
	for offset := 0; ; offset += worksRead {
		raw, found, err := f.source.Read(f.ctx, path, url.Values{"include": {worksOn}, "limit": {strconv.Itoa(worksRead)}, "offset": {strconv.Itoa(offset)}})
		if err != nil || !found {
			return nil, false, false, err
		}
		items := recordsOf(raw)
		for _, item := range items {
			if id, _ := item[p.id].(string); id != p.session {
				continue
			}
			var work *struct {
				Issues []string `json:"issues"`
				More   bool     `json:"more"`
			}
			whole, err := json.Marshal(item[worksOn])
			if err != nil || json.Unmarshal(whole, &work) != nil || work == nil {
				return nil, false, false, nil
			}
			return work.Issues, work.More, true, f.note("Read " + path)
		}
		if len(items) < worksRead {
			return nil, false, false, nil
		}
	}
}

func (f *filler) namedIssue(p placing, issues []string, more bool) (string, bool) {
	works := func(key string) bool { return more || slices.Contains(issues, key) }
	said := slices.DeleteFunc(slices.Compact(slices.Sorted(slices.Values(issueKeys(f.said)))), func(key string) bool { return !works(key) })
	if len(said) != 0 {
		return said[0], len(said) == 1
	}
	chosen := ""
	if f.operation.Name == p.onIssue.Name {
		chosen = f.path[finalPlaceholder(p.onIssue.Pattern)]
	}
	for _, key := range []string{chosen, f.page.Issue} {
		if key != "" && works(key) {
			return key, true
		}
	}
	return "", false
}

func (f *filler) putOn(p placing, key string) {
	path := map[string]string{finalPlaceholder(p.onIssue.Pattern): key}
	if f.operation.Name != p.onIssue.Name {
		f.switchTo(p.onIssue, path)
	}
	if !maps.Equal(f.path, path) {
		f.path = path
		for name := range f.body {
			if strings.Contains(f.operation.Records[name], "{") {
				delete(f.body, name)
			}
		}
	}
	f.body[p.member] = sessionPrefix + p.session
}

func (f *filler) switchTo(next goingapi.Operation, path map[string]string) {
	from := f.operation
	f.operation, f.path = next, path
	kept := map[string]bool{}
	for _, field := range f.fields() {
		kept[field.name] = !field.query
	}
	for name := range f.body {
		if !kept[name] || from.Records[name] != next.Records[name] {
			delete(f.body, name)
		}
	}
	for name := range f.query {
		if !slices.ContainsFunc(next.Query, func(parameter goingapi.Parameter) bool { return parameter.Name == name }) {
			delete(f.query, name)
		}
	}
}
