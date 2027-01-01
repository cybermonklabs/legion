package generate

import (
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/sidebyside"
)

func (g *generator) query() {
	g.add(sidebyside.KindSession, "", setKey("session", generatedSession))
	g.addAs(sidebyside.KindSession, "another session's", sidebyside.CallerSession, setKey("session", generatedSession))
	g.add(sidebyside.KindUnknownKey, "", unknownKey)
	g.add(sidebyside.KindUnstorable, "a NUL character", setKey("session", "\x00"))
	g.add(sidebyside.KindUnstorable, "text that is no UTF-8", setKey("session", "\xff"))
	_, raw, _ := strings.Cut(g.valid.Target, "?")
	held, _ := url.ParseQuery(raw)
	optional, sorts := g.of.Session, false
	if g.of.Session {
		g.add(sidebyside.KindOptionalKey, "session empty", setKey("session", ""))
	}
	for _, key := range g.of.Query {
		switch {
		case key.Type == "sort":
			sorts = true
			for _, field := range key.Enum {
				g.add(sidebyside.KindSort, key.Name+"="+field, setKey(key.Name, field))
				g.add(sidebyside.KindSort, key.Name+"=-"+field, setKey(key.Name, "-"+field))
			}
			g.add(sidebyside.KindSort, key.Name+"=", setKey(key.Name, ""))
			continue
		case key.Required:
			continue
		}
		optional = true
		if held.Has(key.Name) {
			g.add(sidebyside.KindOptionalKey, key.Name+" absent", dropKey(key.Name))
		} else if key.Name != "as_of" || !g.of.AnswersAsOf {
			g.add(sidebyside.KindOptionalKey, key.Name+" present", setKey(key.Name, g.sample(key)))
		}
		g.add(sidebyside.KindOptionalKey, key.Name+" empty", setKey(key.Name, ""))
	}
	if !optional {
		g.cannot(sidebyside.KindOptionalKey, "", "it declares no optional query key")
	}
	if !sorts {
		g.cannot(sidebyside.KindSort, "", "it declares no sort")
	}
	g.repeatedKeys(held)
	g.noItem()
	switch {
	case !g.of.AnswersAsOf:
		g.cannot(sidebyside.KindPastTime, "", "it answers no as_of")
	default:
		g.add(sidebyside.KindPastTime, "", setKey("as_of", g.sample(QueryKey{Name: "as_of", Type: "time"})))
	}
}

func (g *generator) sample(key QueryKey) string {
	if len(key.Enum) > 0 {
		return key.Enum[0]
	}
	if value, held := g.of.Samples[key.Name]; held {
		return value
	}
	switch key.Type {
	case "integer":
		return "1"
	case "boolean":
		return "true"
	case "time":
		return timeSample
	}
	return missingName
}

func (g *generator) repeatedKeys(held url.Values) {
	g.add(sidebyside.KindRepeatedKey, "session", setKey("session", generatedSession, generatedSession))
	var one, list *QueryKey
	for k := range g.of.Query {
		key := &g.of.Query[k]
		switch {
		case key.List:
			if list == nil {
				list = key
			}
		case one == nil, held.Has(key.Name) && !held.Has(one.Name):
			one = key
		}
	}
	for _, key := range []*QueryKey{one, list} {
		if key == nil {
			continue
		}
		value := held.Get(key.Name)
		if value == "" {
			value = g.sample(*key)
		}
		g.add(sidebyside.KindRepeatedKey, key.Name, setKey(key.Name, value, value))
	}
}

var shapingKeys = map[string]bool{
	"limit": true, "offset": true, "after": true, "before": true, "cursor": true, "comments_before": true, "order": true, "by": true,
	"as_of": true, "version": true, "version_from": true, "version_to": true, "versions": true,
	"include": true, "exclude": true, "include_deleted": true, "view": true, "blocks": true, "download": true, "task-identities": true,
	"artifacts": true, "referenced_by_count": true, "wait": true, "branch": true,
}

func (g *generator) noItem() {
	if !g.reads() {
		g.cannot(sidebyside.KindNoItem, "", "a write reads no list")
		return
	}
	if g.of.NoItemReason != "" {
		g.cannot(sidebyside.KindNoItem, "", g.of.NoItemReason)
		return
	}
	for _, key := range g.of.Query {
		if value, held := g.of.NoItem[key.Name]; held && (len(key.Enum) == 0 || slices.Contains(key.Enum, value)) {
			g.add(sidebyside.KindNoItem, key.Name, setKey(key.Name, value))
			return
		}
	}
	var shaping, narrowing []string
	for _, key := range g.of.Query {
		if shapingKeys[key.Name] {
			shaping = append(shaping, key.Name)
		} else {
			narrowing = append(narrowing, key.Name)
		}
	}
	switch {
	case len(narrowing) > 0:
		g.cannot(sidebyside.KindNoItem, "", "a gap: the run holds no value that every item misses for "+strings.Join(narrowing, ", "))
	case len(shaping) > 0:
		g.cannot(sidebyside.KindNoItem, "", "none of its query keys narrows a list: "+strings.Join(shaping, ", "))
	default:
		g.cannot(sidebyside.KindNoItem, "", "it declares no query key but session")
	}
}

var (
	uuidShape  = regexp.MustCompile(`^[0-9a-fA-F]{8}(-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}$`)
	digitShape = regexp.MustCompile(`^\d+$`)
)

func atNoRecord(pattern, name string) func(Template) Template {
	return func(valid Template) Template {
		path, query, asks := strings.Cut(valid.Target, "?")
		segments, of := strings.Split(path, "/"), strings.Split(pattern, "/")
		for at, segment := range of {
			rest := segment == "{"+name+"...}"
			if at >= len(segments) || segment != "{"+name+"}" && !rest {
				continue
			}
			value, _ := url.PathUnescape(segments[at])
			segments[at] = url.PathEscape(missingValue(of[at-1], name, value))
			if rest {
				segments = segments[:at+1]
			}
		}
		valid.Target = strings.Join(segments, "/")
		if asks {
			valid.Target += "?" + query
		}
		return valid
	}
}

func missingValue(collection, name, value string) string {
	switch {
	case name == "key" && collection == "issues":
		return missingIssue
	case name == "key" && collection == "projects":
		return missingProject
	case uuidShape.MatchString(value):
		return MissingID
	case digitShape.MatchString(value):
		return "999999"
	case name == "session_id":
		return missingSession
	case strings.Contains(value, "@"):
		return "nobody@example.com"
	}
	return missingName
}

func (g *generator) path() {
	named := sidebyside.PathNames(g.of.Pattern)
	for _, name := range named {
		g.add(sidebyside.KindMissingRecord, "{"+name+"}", atNoRecord(g.of.Pattern, name))
	}
	if len(named) == 0 {
		g.cannot(sidebyside.KindMissingRecord, "", "its path names no record")
	}
}

func ofNoProject(of Declared, valid Template) (Template, bool) {
	for _, collection := range []string{"/issues/{key}", "/projects/{key}"} {
		if strings.Contains(of.Pattern, collection) {
			return atNoRecord(of.Pattern, "key")(valid), true
		}
	}
	_, raw, _ := strings.Cut(valid.Target, "?")
	if query, err := url.ParseQuery(raw); err == nil && query.Get("project") != "" {
		return setKey("project", missingProject)(valid), true
	}
	if isForm(valid) {
		return valid, false
	}
	body, err := decodeObject(valid.Body)
	if err != nil {
		return valid, false
	}
	switch body["project"].(type) {
	case string:
		body["project"] = missingProject
	case []any:
		body["project"] = []any{missingProject}
	default:
		return valid, false
	}
	valid.Body = encode(body)
	return valid, true
}
