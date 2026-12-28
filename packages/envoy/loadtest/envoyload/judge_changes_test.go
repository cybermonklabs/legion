package envoyload

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

type jsonNode struct {
	start, end int
	kind       byte
	keys       []string
	keyStarts  []int
	kids       []*jsonNode
}

type jsonText struct {
	data []byte
	root *jsonNode
}

type jsonEdit struct {
	from, to int
	with     []byte
}

type jsonParser struct {
	data    []byte
	decoder *json.Decoder
}

func parseJSONText(data []byte) (*jsonText, error) {
	p := jsonParser{data: data, decoder: json.NewDecoder(bytes.NewReader(data))}
	p.decoder.UseNumber()
	root, err := p.value()
	if err != nil {
		return nil, err
	}
	return &jsonText{data: data, root: root}, nil
}

func (p *jsonParser) next() (json.Token, int, error) {
	from := int(p.decoder.InputOffset())
	for from < len(p.data) && strings.IndexByte(" \t\r\n,:", p.data[from]) >= 0 {
		from++
	}
	token, err := p.decoder.Token()
	return token, from, err
}

func (p *jsonParser) value() (*jsonNode, error) {
	token, from, err := p.next()
	if err != nil {
		return nil, err
	}
	n := &jsonNode{start: from}
	switch token := token.(type) {
	case json.Delim:
		n.kind = byte(token)
		for p.decoder.More() {
			if token == '{' {
				key, at, err := p.next()
				if err != nil {
					return nil, err
				}
				n.keys, n.keyStarts = append(n.keys, key.(string)), append(n.keyStarts, at)
			}
			kid, err := p.value()
			if err != nil {
				return nil, err
			}
			n.kids = append(n.kids, kid)
		}
		if _, err := p.decoder.Token(); err != nil {
			return nil, err
		}
	case string:
		n.kind = '"'
	case json.Number:
		n.kind = '0'
	case bool:
		n.kind = 't'
	default:
		n.kind = 'n'
	}
	n.end = int(p.decoder.InputOffset())
	return n, nil
}

func (n *jsonNode) member(name string) *jsonNode {
	if i := slices.Index(n.keys, name); i >= 0 {
		return n.kids[i]
	}
	return nil
}

func (n *jsonNode) entryStart(i int) int {
	if n.kind == '{' {
		return n.keyStarts[i]
	}
	return n.kids[i].start
}

func (n *jsonNode) without(i int) jsonEdit {
	switch {
	case i+1 < len(n.kids):
		return jsonEdit{from: n.entryStart(i), to: n.entryStart(i + 1)}
	case i > 0:
		return jsonEdit{from: n.kids[i-1].end, to: n.kids[i].end}
	}
	return jsonEdit{from: n.entryStart(i), to: n.kids[i].end}
}

func (t *jsonText) raw(n *jsonNode) []byte { return t.data[n.start:n.end] }

func (t *jsonText) text(n *jsonNode) string {
	var text string
	if n == nil || n.kind != '"' || json.Unmarshal(t.raw(n), &text) != nil {
		return ""
	}
	return text
}

func spliced(data []byte, from, to int, edits []jsonEdit) []byte {
	out := make([]byte, 0, to-from+64)
	at := from
	for _, e := range edits {
		if e.from < from || e.to > to {
			continue
		}
		out = append(append(out, data[at:e.from]...), e.with...)
		at = e.to
	}
	return append(out, data[at:to]...)
}

type schemaRules struct {
	document map[string]any
	below    map[string]schemaSpot
}

type schemaSpot struct {
	nodes  []map[string]any
	isData bool
}

func readSchemaRules() *schemaRules {
	var document map[string]any
	if err := json.Unmarshal(resultsSchemaFile, &document); err != nil {
		panic(err)
	}
	return &schemaRules{document: document, below: map[string]schemaSpot{}}
}

func (s *schemaRules) resolve(node map[string]any) map[string]any {
	ref, _ := node["$ref"].(string)
	if ref == "" {
		return nil
	}
	var at any = s.document
	for step := range strings.SplitSeq(strings.TrimPrefix(ref, "#/"), "/") {
		at = at.(map[string]any)[step]
	}
	return at.(map[string]any)
}

func (s *schemaRules) flat(node any) []map[string]any {
	rule, ok := node.(map[string]any)
	if !ok {
		return nil
	}
	out := []map[string]any{rule}
	if resolved := s.resolve(rule); resolved != nil {
		out = append(out, s.flat(resolved)...)
	}
	for _, word := range []string{"allOf", "anyOf", "oneOf"} {
		list, _ := rule[word].([]any)
		for _, one := range list {
			out = append(out, s.flat(one)...)
		}
	}
	for _, word := range []string{"then", "else"} {
		out = append(out, s.flat(rule[word])...)
	}
	return out
}

func (s *schemaRules) member(parent, name string) schemaSpot {
	key := parent + "\x00" + name
	if found, ok := s.below[key]; ok {
		return found
	}
	var found schemaSpot
	var data []map[string]any
	for _, rule := range s.below[parent].nodes {
		if properties, ok := rule["properties"].(map[string]any); ok && properties[name] != nil {
			found.nodes = append(found.nodes, s.flat(properties[name])...)
		}
		data = append(data, s.flat(rule["additionalProperties"])...)
	}
	if len(found.nodes) == 0 && len(data) > 0 {
		found = schemaSpot{nodes: data, isData: true}
	}
	s.below[key] = found
	return found
}

func (s *schemaRules) row(parent string) schemaSpot {
	key := parent + "\x00[]"
	if found, ok := s.below[key]; ok {
		return found
	}
	var found schemaSpot
	for _, rule := range s.below[parent].nodes {
		found.nodes = append(found.nodes, s.flat(rule["items"])...)
	}
	s.below[key] = found
	return found
}

func (s *schemaRules) sample(node any) (any, bool) {
	rule, ok := node.(map[string]any)
	if !ok {
		return nil, false
	}
	if constant, ok := rule["const"]; ok {
		return constant, true
	}
	if words, ok := rule["enum"].([]any); ok {
		for _, word := range words {
			if word != nil {
				return word, true
			}
		}
	}
	for _, word := range []string{"oneOf", "anyOf"} {
		list, _ := rule[word].([]any)
		for _, one := range list {
			if made, ok := s.sample(one); ok {
				return made, true
			}
		}
	}
	object := map[string]any{}
	isObject := false
	take := func(node any) (any, bool) {
		made, ok := s.sample(node)
		if fields, is := made.(map[string]any); ok && is {
			maps.Copy(object, fields)
			isObject = true
			return nil, false
		}
		return made, ok
	}
	if resolved := s.resolve(rule); resolved != nil {
		if made, ok := take(resolved); ok {
			return made, true
		}
	}
	if list, ok := rule["allOf"].([]any); ok {
		for _, one := range list {
			if made, ok := take(one); ok {
				return made, true
			}
		}
	}
	kinds, _ := rule["type"].([]any)
	if kind, ok := rule["type"].(string); ok {
		kinds = []any{kind}
	}
	for _, kind := range kinds {
		switch kind {
		case "string":
			return sampleText(rule), true
		case "integer", "number":
			least, _ := rule["minimum"].(float64)
			return max(least, 1), true
		case "boolean":
			return true, true
		case "array":
			made := []any{}
			if one, ok := s.sample(rule["items"]); ok {
				made = append(made, one)
			}
			return made, true
		case "object":
			isObject = true
			properties, _ := rule["properties"].(map[string]any)
			required, _ := rule["required"].([]any)
			for _, name := range required {
				if made, ok := s.sample(properties[name.(string)]); ok {
					object[name.(string)] = made
				} else if object[name.(string)] == nil {
					object[name.(string)] = nil
				}
			}
			if extra, ok := s.sample(rule["additionalProperties"]); ok && len(required) == 0 {
				object["filled"] = extra
			}
		}
	}
	if isObject {
		return object, true
	}
	return nil, false
}

func sampleText(rule map[string]any) string {
	if rule["format"] == "date-time" {
		return time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC).Format(time.RFC3339Nano)
	}
	pattern, _ := rule["pattern"].(string)
	if pattern == "" {
		return "filled"
	}
	matches := regexp.MustCompile(pattern)
	for _, text := range []string{"filled", "1", strings.Repeat("a", 40), strings.Repeat("a", 64), "2026-12-01T00:00:00Z"} {
		if matches.MatchString(text) {
			return text
		}
	}
	return "filled"
}

const (
	howRemoved  = "removed"
	howEmptied  = "emptied"
	howChanged  = "changed"
	howFilled   = "filled"
	howDropped  = "dropped"
	howRepeated = "repeated"
	howTogether = "changed with each place that repeats it"
)

type valueChange struct {
	path, how string
	tries     []func() []jsonEdit // made as they are tried: one in an event's evidence writes the whole of it again
	every     bool
}

func (c valueChange) String() string { return c.how + " " + c.path }

type valuePlace struct {
	host *jsonNode
	edit jsonEdit
}

type changeWalk struct {
	rules   *schemaRules
	seen    map[string]bool
	changes []valueChange
	repeats map[string][]repeatedValue
	leave   map[*jsonNode]bool
	ids     map[string][]string
}

var idFields = map[string]string{
	"SessionID": "session", "session_id": "session", "SenderSession": "session", "owed_to": "session", "holder": "session",
	"Role": "role", "role": "role", "ListenerInstance": "instance", "listener_instance": "instance", "instance_id": "instance",
	"ClientInstanceID": "client", "client_instance_id": "client", "DeliveryEpoch": "client", "machine_id": "machine", "server": "server",
	"StreamID": "stream", "ResumeStreamID": "stream", "durable": "durable", "phase": "phase", "EventID": "message", "event_id": "message",
	"Subject": "subject", "subject": "subject", "Topics": "topic", "topics": "topic", "filter_subjects": "filter",
}

func idKind(path string) string {
	return idFields[path[strings.LastIndexByte(strings.TrimSuffix(path, "/*"), '/')+1:len(strings.TrimSuffix(path, "/*"))]]
}

func (w *changeWalk) readIDs(text *jsonText, n *jsonNode, name string) {
	if said, kind := text.text(n), idFields[name]; said != "" && kind != "" && !slices.Contains(w.ids[kind], said) {
		w.ids[kind] = append(w.ids[kind], said)
	}
	for i, kid := range n.kids {
		if n.kind == '{' {
			name = n.keys[i]
		}
		w.readIDs(text, kid, name)
	}
}

func (w *changeWalk) otherIDs(path, said string) []string {
	all := w.ids[idKind(path)]
	if at := slices.Index(all, said); len(all) > 0 && (at < 0 || len(all) > 1) {
		return []string{all[(at+1)%len(all)]}
	}
	return nil
}

type repeatedValue struct {
	path  string
	place valuePlace
}

type walkedText struct {
	*jsonText
	outer *jsonText
	host  *jsonNode
}

func encodedJSON(value any) []byte {
	data, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	return data
}

func outerEdits(text *jsonText, places []valuePlace) []jsonEdit {
	var edits []jsonEdit
	inner := map[*jsonNode][]jsonEdit{}
	for _, p := range places {
		if p.host == nil {
			edits = append(edits, p.edit)
			continue
		}
		inner[p.host] = append(inner[p.host], p.edit)
	}
	byStart := func(a, b jsonEdit) int { return a.from - b.from }
	for host, own := range inner {
		slices.SortFunc(own, byStart)
		data := []byte(text.text(host))
		edits = append(edits, jsonEdit{from: host.start, to: host.end, with: encodedJSON(string(spliced(data, 0, len(data), own)))})
	}
	slices.SortFunc(edits, byStart)
	return edits
}

func (w *changeWalk) add(t walkedText, path, how string, every bool, tries ...jsonEdit) {
	change := valueChange{path: path, how: how, every: every}
	for _, try := range tries {
		change.tries = append(change.tries, func() []jsonEdit { return outerEdits(t.outer, []valuePlace{{t.host, try}}) })
	}
	w.changes = append(w.changes, change)
}

func (w *changeWalk) first(path, class string) bool {
	key := path + "\x00" + class
	if w.seen[key] {
		return false
	}
	w.seen[key] = true
	return true
}

func (w *changeWalk) value(t walkedText, n *jsonNode, at, path string) {
	if w.leave[n] {
		return
	}
	rules := w.rules.below[at]
	edit := func(with []byte) jsonEdit { return jsonEdit{from: n.start, to: n.end, with: with} }
	switch n.kind {
	case '{':
		if len(n.kids) == 0 {
			if w.first(path, "empty") {
				w.add(t, path, howFilled, true, w.fills(rules, edit)...)
			}
			return
		}
		data := false
		for i, name := range n.keys {
			below := w.rules.member(at, name)
			label := name
			if below.isData {
				label, data = "{}", true
			}
			kid := path + "/" + label
			if how := map[bool]string{true: howDropped, false: howRemoved}[below.isData]; n.kids[i].kind != 'n' && w.first(kid, how) {
				w.add(t, kid, how, true, n.without(i))
			}
			w.value(t, n.kids[i], at+"\x00"+name, kid)
		}
		if data && w.first(path, "map") {
			w.add(t, path, howEmptied, true, edit([]byte("{}")))
		}
	case '[':
		if len(n.kids) == 0 {
			if w.first(path, "empty") {
				w.add(t, path, howFilled, true, w.fills(schemaSpot{nodes: w.rules.row(at).nodes}, func(row []byte) jsonEdit { return edit(slices.Concat([]byte("["), row, []byte("]"))) })...)
			}
			return
		}
		if w.first(path, "list") {
			w.add(t, path, howEmptied, true, edit([]byte("[]")))
		}
		w.rules.row(at)
		middle := len(n.kids) / 2
		w.row(t, n, middle, at, path)
		for i := range n.kids {
			if i != middle {
				w.row(t, n, i, at, path)
			}
		}
	case 'n':
		if w.first(path, "null") {
			w.add(t, path, howFilled, true, w.fills(rules, edit)...)
		}
	case 't':
		flipped := []byte("true")
		if t.data[n.start] == 't' {
			flipped = []byte("false")
		}
		if w.first(path, string(flipped)) {
			w.add(t, path, howChanged, true, edit(flipped))
		}
	case '0':
		w.number(t, n, path, edit)
	case '"':
		w.text(t, n, rules, path, edit)
	}
}

func (w *changeWalk) row(t walkedText, list *jsonNode, i int, at, path string) {
	row := list.kids[i]
	kid := path + "/" + rowLabel(t, row, path)
	if w.first(kid, "row") {
		w.add(t, kid, howDropped, true, list.without(i))
		again := slices.Concat(t.raw(row), []byte(","), t.raw(row))
		w.add(t, kid, howRepeated, true, jsonEdit{from: row.start, to: row.end, with: again})
	}
	w.value(t, row, at+"\x00[]", kid)
}

func rowLabel(t walkedText, row *jsonNode, path string) string {
	if row.kind != '{' {
		return "*"
	}
	names := []string{"kind", "request", "change", "moment", "step"}
	if strings.HasPrefix(path, "/drives/") && strings.HasSuffix(path, "/reads") {
		names = []string{"name"}
	}
	for _, name := range names {
		if said := t.text(row.member(name)); said != "" {
			return said
		}
	}
	return "*"
}

func (w *changeWalk) fills(rules schemaSpot, edit func([]byte) jsonEdit) []jsonEdit {
	for _, rule := range rules.nodes {
		if made, ok := w.rules.sample(rule); ok && !bytes.Equal(encodedJSON(made), []byte("{}")) {
			return []jsonEdit{edit(encodedJSON(made))}
		}
	}
	return []jsonEdit{edit([]byte(`{"filled":{}}`)), edit([]byte(`"filled"`)), edit([]byte("1"))}
}

func (w *changeWalk) number(t walkedText, n *jsonNode, path string, edit func([]byte) jsonEdit) {
	raw := string(t.raw(n))
	value, err := strconv.ParseFloat(raw, 64)
	if err != nil {
		panic(err)
	}
	more := strconv.FormatFloat(2*value+1, 'f', -1, 64)
	if whole, err := strconv.ParseInt(raw, 10, 64); err == nil {
		more = strconv.FormatInt(2*whole+1, 10)
	}
	if strings.ContainsAny(raw, ".eE") || value >= 1000 {
		w.repeated(raw, path, valuePlace{t.host, edit([]byte(more))})
	}
	if value == 0 {
		if w.first(path, "zero") {
			w.add(t, path, howChanged, true, edit([]byte(more)))
		}
		return
	}
	if w.first(path, "number") {
		w.add(t, path, howEmptied, true, edit([]byte("0")))
		less := strconv.FormatFloat(value/2, 'f', -1, 64)
		w.add(t, path, howChanged, false, edit([]byte(more)), edit([]byte(less)))
	}
}

func (w *changeWalk) text(t walkedText, n *jsonNode, rules schemaSpot, path string, edit func([]byte) jsonEdit) {
	said := t.text(n)
	if strings.HasSuffix(path, "/detail") && t.host == nil && (strings.HasPrefix(said, "{") || strings.HasPrefix(said, "[")) {
		inner, err := parseJSONText([]byte(said))
		if err == nil {
			if w.first(path, "text") {
				w.add(t, path, howEmptied, true, edit([]byte(`""`)))
			}
			w.value(walkedText{jsonText: inner, outer: t.outer, host: n}, inner.root, "\x00none", path)
			return
		}
	}
	if said == "" {
		if w.first(path, "blank") {
			others := w.otherIDs(path, said)
			tries := make([]jsonEdit, 0, len(others)+2)
			for _, other := range append(others, "filled", sampleOf(rules)) {
				tries = append(tries, edit(encodedJSON(other)))
			}
			w.add(t, path, howFilled, len(others) > 0, tries...)
		}
		return
	}
	others := changedTexts(said, rules)
	if len(said) >= 6 {
		w.repeated(said, path, valuePlace{t.host, edit(encodedJSON(others[0]))})
	}
	if !w.first(path, "text") {
		return
	}
	empty := ""
	if _, err := time.Parse(time.RFC3339Nano, said); err == nil {
		empty = time.Time{}.Format(time.RFC3339Nano)
	}
	w.add(t, path, howEmptied, true, edit(encodedJSON(empty)))
	ids := w.otherIDs(path, said)
	tries := make([]jsonEdit, 0, len(ids)+len(others))
	for _, other := range append(ids, others...) {
		tries = append(tries, edit(encodedJSON(other)))
	}
	w.add(t, path, howChanged, len(ids) > 0, tries...)
}

func sampleOf(rules schemaSpot) string {
	for _, rule := range rules.nodes {
		if rule["type"] == "string" {
			return sampleText(rule)
		}
	}
	return "filled"
}

var hexText = regexp.MustCompile(`^[0-9a-f]{16,}$`)

func changedTexts(said string, rules schemaSpot) []string {
	if at, err := time.Parse(time.RFC3339Nano, said); err == nil {
		return []string{at.Add(time.Hour).Format(time.RFC3339Nano)}
	}
	if length, err := time.ParseDuration(said); err == nil && length > 0 {
		return []string{(2 * length).String()}
	}
	last := said[len(said)-1]
	switch {
	case hexText.MatchString(said):
		return []string{said[:len(said)-1] + map[bool]string{true: "1", false: "0"}[last == '0']}
	case strings.Trim(said, "0123456789") == "":
		return []string{said[:len(said)-1] + map[bool]string{true: "1", false: "0"}[last == '0'], said + "1"}
	}
	var others []string
	for _, rule := range rules.nodes {
		words, _ := rule["enum"].([]any)
		for _, word := range words {
			if other, ok := word.(string); ok && other != said {
				others = append(others, other)
			}
		}
	}
	return append(others, said+"-changed")
}

func (w *changeWalk) repeated(value, path string, place valuePlace) {
	w.repeats[value] = append(w.repeats[value], repeatedValue{path, place})
}

func (w *changeWalk) together(text *jsonText) {
	seen := map[string]bool{}
	for _, value := range slices.Sorted(maps.Keys(w.repeats)) {
		found := w.repeats[value]
		if len(found) < 2 {
			continue
		}
		paths := map[string]bool{}
		places := make([]valuePlace, 0, len(found))
		for _, f := range found {
			paths[f.path] = true
			places = append(places, f.place)
		}
		path := strings.Join(slices.Sorted(maps.Keys(paths)), " = ")
		if seen[path] {
			continue
		}
		seen[path] = true
		w.changes = append(w.changes, valueChange{path: path, how: howTogether, tries: []func() []jsonEdit{func() []jsonEdit { return outerEdits(text, places) }}, every: true})
	}
}

func recordChanges(text *jsonText, leave map[*jsonNode]bool) []valueChange {
	w := &changeWalk{rules: readSchemaRules(), seen: map[string]bool{}, repeats: map[string][]repeatedValue{}, leave: leave, ids: map[string][]string{}}
	w.readIDs(text, text.root, "")
	w.rules.below[""] = schemaSpot{nodes: w.rules.flat(w.rules.document)}
	w.value(walkedText{jsonText: text, outer: text}, text.root, "", "")
	w.together(text)
	return w.changes
}

func (c valueChange) changedText(text *jsonText) string {
	if len(c.tries) == 0 {
		return ""
	}
	edits := c.tries[0]()
	if len(edits) == 0 {
		return ""
	}
	e := edits[0]
	return fmt.Sprintf("%s -> %s", clipMessage(text.data[e.from:e.to]), clipMessage(e.with))
}
