package goingplan

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/reponame"
)

// Source is where a row's value came from: the record the planner read, the text of it the value
// was read from, and the words themselves. Field is empty where the planner knows the record and
// the words but not which text held them.
type Source struct {
	Record string `json:"record"`
	Field  string `json:"field,omitempty"`
	Words  string `json:"words"`
}

// IsCall says whether a row or a change is a call of the dispatch tool, which the catalogue
// describes, rather than one of the issue writes this package binds by name.
func IsCall(tool string) bool { return tool == agentwire.ToolDispatch }

func parseCall(raw json.RawMessage) (goingapi.Call, error) {
	call, err := goingapi.ParseCall(raw)
	if err != nil {
		return goingapi.Call{}, refusal("%s", err.Error())
	}
	return call, nil
}

func callRefs(call goingapi.Call, needs []int) []int {
	var refs []int
	for segment := range strings.SplitSeq(call.Path, "/") {
		if index, symbolic := issueRef(segment); symbolic {
			refs = append(refs, index)
		}
	}
	for name, value := range call.Body {
		refs = append(refs, valueRefs(value, goingapi.NeedsOf(name, needs))...)
	}
	return refs
}

func valueRefs(value any, needs []int) []int {
	if list, isList := value.([]any); isList {
		var refs []int
		for _, item := range list {
			refs = append(refs, valueRefs(item, needs)...)
		}
		return refs
	}
	if index, bound := valueRef(value, needs); bound {
		return []int{index}
	}
	return nil
}

func valueRef(value any, needs []int) (int, bool) {
	text, _ := value.(string)
	index, symbolic := issueRef(text)
	return index, symbolic && slices.Contains(needs, index)
}

func checkCallInput(raw json.RawMessage, needs []int, earlier []agentwire.PlanChange) (goingapi.Call, error) {
	call, err := parseCall(raw)
	if err != nil {
		return call, err
	}
	if call.Method == http.MethodGet {
		return call, refusal("a read is no change: the bar runs %s as it plans", call.Path)
	}
	for _, index := range callRefs(call, needs) {
		switch {
		case index < 0 || index >= len(earlier):
			return call, refusal("$%d is not an earlier change", index)
		case !slices.Contains(needs, index):
			return call, refusal("$%d names change %d; list that change in needs", index, index)
		case !createsRecord(earlier[index]):
			return call, refusal("$%d names change %d, which creates nothing", index, index)
		}
	}
	return call, nil
}

func createsRecord(change agentwire.PlanChange) bool {
	if !IsCall(change.Tool) {
		return false
	}
	call, err := goingapi.ParseCall(change.Arguments)
	return err == nil && call.Method == http.MethodPost
}

func callOperation(lookups Lookups, call goingapi.Call) (goingapi.Operation, map[string]string, error) {
	if lookups.Catalogue == nil || lookups.Get == nil {
		return goingapi.Operation{}, nil, refusal("a dispatch call needs the server's catalogue and the person's reads")
	}
	operation, values, err := lookups.Catalogue.Resolve(call)
	if err != nil {
		return goingapi.Operation{}, nil, refusal("%s", err.Error())
	}
	if !operation.Writes() {
		return goingapi.Operation{}, nil, refusal("a read is no change: the bar runs %s as it plans", operation.Name)
	}
	return operation, values, nil
}

func observeCall(ctx context.Context, lookups Lookups, row Row) (Observation, error) {
	if call, operation, values, kept := keptCall(lookups, row); kept {
		return observeKept(ctx, lookups, call, operation, values, row.Needs)
	}
	if lookups.Sights != nil {
		sight, err := lookups.Sights.of(row)
		if err != nil {
			return Observation{}, err
		}
		return sight.Observation, sight.Shown
	}
	call, err := parseCall(row.Arguments)
	if err != nil {
		return Observation{}, err
	}
	operation, values, err := callOperation(lookups, call)
	if err != nil {
		return Observation{}, err
	}
	shown := Observation{
		Item: call.Path, Issue: issueOf(operation, values), Fields: callFields(operation, call),
		Undoable: operation.Undo.Made(), Leaves: leavesOf(operation),
	}
	showValues(&shown, lookups, operation, call, values, row.Needs)
	if shown.After, err = json.Marshal(call.Body); err != nil {
		return Observation{}, err
	}
	shown.Before = json.RawMessage("null")
	if len(callRefs(call, row.Needs)) != 0 {
		nameMembers(ctx, &shown, lookups, operation, values, row.Needs, "")
		return shown, nil
	}
	if operation.Since.Kept() {
		var tag string
		var record json.RawMessage
		shown.Before, tag, record, err = sinceRead(ctx, lookups, operation, values)
		if operation.Since.Match {
			shown.Tag = tag
		}
		_, pattern, _ := strings.Cut(operation.Since.Read, " ")
		if len(operation.Since.Sends) != 0 {
			shown.Values = append(shown.Values, lookups.Catalogue.Sent(operation, shown.Before)...)
			shown.Says = goingapi.Said(operation, shown.Values)
		}
		nameValues(&shown, lookups, operation, pattern, record)
		nameMembers(ctx, &shown, lookups, operation, values, row.Needs, pattern)
		return shown, err
	}
	pattern, record, err := callTarget(ctx, lookups, operation, values)
	if errors.Is(err, errPastPages) {
		shown.Also, err = pastPagesWords, nil
	}
	nameValues(&shown, lookups, operation, pattern, record)
	nameMembers(ctx, &shown, lookups, operation, values, row.Needs, pattern)
	if changes := operation.Method != http.MethodPost; err == nil && (changes || record != nil && pattern == operation.Pattern) {
		if changes {
			pattern, record, err = changedRecord(ctx, lookups, operation, values, pattern, record)
			if errors.Is(err, errPastPages) {
				shown.Also, err = pastPagesWords, nil
			}
		}
		if err == nil && record != nil {
			shown.Before, err = shownMembers(lookups, operation, pattern, call, record)
		}
	}
	if err == nil && lookups.Was != nil {
		shown.Was = lookups.Was(ctx, call)
	}
	if err == nil {
		shown.Document, err = documentAt(ctx, lookups, documentReads(operation, call, values, record))
	}
	return shown, err
}

// DocumentAt is where a document stood when a row that writes it read it: the version its text
// stands at, its count of deletes, the token of the document with its marks, and the sha256 of its
// markdown. A change of its text after the row showed it makes the row wait for approval again; a
// mark, such as the suggestion of an earlier row, does not. The write of the row is refused where
// the document changed after the row's own read.
type DocumentAt struct {
	Version     int    `json:"version"`
	DeleteCount int64  `json:"delete_count"`
	Token       string `json:"token"`
	Text        string `json:"text"`
}

// documentReads are the reads, in order, of the document whose text a call edits or whose quote a
// suggestion replaces: the one its path names for a batch edit of its text or a suggestion on it, the
// one the suggestion's anchor names, by id or by its slug in the issue of the path, or, for a call
// that accepts the suggestion its record holds, the one that suggestion's anchor names. Any other
// call has none.
func documentReads(operation goingapi.Operation, call goingapi.Call, values map[string]string, record json.RawMessage) []string {
	if call.Body["state"] == "accepted" {
		var suggestion struct {
			Anchor *struct {
				ArtifactID string `json:"artifact_id"`
			} `json:"anchor"`
			Suggestion json.RawMessage `json:"suggestion"`
		}
		if json.Unmarshal(record, &suggestion) == nil && suggestion.Anchor != nil && suggestion.Anchor.ArtifactID != "" && len(suggestion.Suggestion) != 0 && string(suggestion.Suggestion) != "null" {
			return []string{"/api/v2/artifacts/" + url.PathEscape(suggestion.Anchor.ArtifactID) + "?include=text"}
		}
	}
	anchor, _ := call.Body["anchor"].(map[string]any)
	if call.Body["suggestion"] == nil {
		anchor = nil
	}
	if strings.HasPrefix(strings.TrimPrefix(operation.Pattern, "/api/v2"), "/artifacts/{id}/") && (anchor != nil || operation.Edits != "") {
		return []string{"/api/v2/artifacts/" + url.PathEscape(values["id"]) + "?include=text"}
	}
	named, _ := anchor["artifact"].(string)
	if named == "" {
		return nil
	}
	reads := []string{"/api/v2/artifacts/" + url.PathEscape(named) + "?include=text"}
	if key := values["key"]; key != "" {
		reads = append(reads, "/api/v2/issues/"+url.PathEscape(key)+"/artifacts?"+url.Values{"slug": {named}, "include": {"text"}}.Encode())
	}
	return reads
}

// documentAt is where the document stands as the person reads it now, from the first of reads that
// finds it, or nil for no document.
func documentAt(ctx context.Context, lookups Lookups, reads []string) (*DocumentAt, error) {
	if lookups.Get == nil {
		return nil, nil
	}
	for _, path := range reads {
		status, body, _, err := lookups.Get(ctx, path)
		if err != nil {
			return nil, err
		}
		var page struct {
			Items []json.RawMessage `json:"items"`
		}
		if status == http.StatusOK && json.Unmarshal(body, &page) == nil && len(page.Items) == 1 {
			body = page.Items[0]
		}
		var read struct {
			Version       *int    `json:"version"`
			LatestVersion int     `json:"latest_version"`
			DeleteCount   int64   `json:"delete_count"`
			Token         string  `json:"token"`
			Markdown      *string `json:"markdown"`
		}
		if status != http.StatusOK || json.Unmarshal(body, &read) != nil || read.Token == "" || read.Markdown == nil {
			continue
		}
		at := DocumentAt{Version: read.LatestVersion, DeleteCount: read.DeleteCount, Token: read.Token, Text: documentText(*read.Markdown)}
		if read.Version != nil {
			at.Version = *read.Version
		}
		return &at, nil
	}
	return nil, nil
}

// DocumentWritten is where the write of a row that read its document as read left it, as the write
// handed it over: the sha256 of the markdown it stored, the version it made, else the one read
// shows, and the count of deletes read shows. The landing of the row keeps it (Effect.Document).
func DocumentWritten(read *DocumentAt, markdown string, version int) *DocumentAt {
	if read == nil {
		return nil
	}
	return &DocumentAt{Version: cmp.Or(version, read.Version), DeleteCount: read.DeleteCount, Text: documentText(markdown)}
}

func documentText(markdown string) string {
	text := sha256.Sum256([]byte(markdown))
	return hex.EncodeToString(text[:])
}

// sameDocument says whether a document's text reads as it did when a row showed it. A row shown
// with no document compares none.
func sameDocument(shown, now *DocumentAt) bool {
	return shown == nil || now != nil && shown.Text == now.Text
}

// changedRecord is the record whose members the row of a change to a record (a PUT, a PATCH or a
// DELETE) shows where the record callTarget read is not at the change's own path: the read of its
// own path, where nothing there yet is no record, else, for a record that two or more path values
// name after the path of a read (a project's spec source by {owner}/{repo}), the item of that read
// whose member of the last placeholder, else its id, its key or its address, holds those values as
// the path joins them, a repository that {owner}/{repo} name as its route reads it, where nothing
// there yet is no record, else the record of the longest path above it that a list names, else, for
// a change to a member of the record of the placeholder before its last segment, that record in the
// read its Records declares for the placeholder, else the record callTarget read.
func changedRecord(ctx context.Context, lookups Lookups, operation goingapi.Operation, values map[string]string, pattern string, record json.RawMessage) (string, json.RawMessage, error) {
	if pattern == operation.Pattern {
		return pattern, record, nil
	}
	if read, held := lookups.Catalogue.Named(http.MethodGet + " " + operation.Pattern); held {
		path, err := goingapi.Path(read.Pattern, values)
		if err != nil {
			return "", nil, nil
		}
		record, _, err := readTarget(ctx, lookups, path)
		if errors.As(err, new(Refusal)) {
			return "", nil, nil
		}
		return read.Pattern, record, err
	}
	segments := strings.Split(operation.Pattern, "/")
	last := len(segments)
	for strings.HasPrefix(segments[last-1], "{") {
		last--
	}
	if list, held := lookups.Catalogue.Named(http.MethodGet + " " + strings.Join(segments[:last], "/")); held && len(segments)-last > 1 {
		path, err := goingapi.Path(list.Pattern, values)
		id, idErr := goingapi.Path(strings.Join(segments[last:], "/"), values)
		if err != nil || idErr != nil {
			return pattern, record, nil
		}
		if unescaped, err := url.PathUnescape(id); err == nil {
			id = unescaped
		}
		if owner, repo, _ := strings.Cut(id, "/"); strings.Join(segments[last:], "/") == "{owner}/{repo}" {
			if owner, name, err := reponame.Path(owner, repo); err == nil {
				id = owner + "/" + name
			}
		}
		records, _, whole, err := listedRecords(ctx, lookups, list, path, nil, id)
		item, found := goingapi.RecordOf(goingapi.Operation{Of: operation.Pattern}, records, id)
		switch {
		case errors.As(err, new(Refusal)):
			return "", nil, nil
		case err != nil:
			return "", nil, err
		case found:
			shown, err := json.Marshal(item)
			return operation.Pattern, shown, err
		case whole:
			return "", nil, nil
		}
		return "", nil, errPastPages
	}
	for above := operation.Pattern; len(above) > len(pattern); {
		above = above[:strings.LastIndex(above, "/")]
		if lists := lookups.Catalogue.Lists(above); len(lists) != 0 && len(above) > len(pattern) {
			at, listed, err := listedTarget(ctx, lookups, lists[0], above, values)
			if errors.As(err, new(Refusal)) {
				return "", nil, nil
			}
			return at, listed, err
		}
	}
	name, placeholder := strings.CutPrefix(strings.TrimSuffix(segments[len(segments)-2], "}"), "{")
	named, sent := goingapi.RecordRead(operation.Records[name])
	list, declared := lookups.Catalogue.Named(named)
	query, known := goingapi.FillQuery(sent, values)
	path, err := goingapi.Path(list.Pattern, values)
	if !placeholder || strings.HasSuffix(operation.Pattern, "}") || !declared || !known || err != nil {
		return pattern, record, nil
	}
	id, err := url.PathUnescape(values[name])
	if err != nil {
		id = values[name]
	}
	records, _, whole, err := listedRecords(ctx, lookups, list, path, query, id)
	listed, held := goingapi.RecordOf(list, records, id)
	switch {
	case errors.As(err, new(Refusal)):
		return "", nil, nil
	case err != nil:
		return "", nil, err
	case held:
		shown, err := json.Marshal(listed)
		return strings.Join(segments[:len(segments)-1], "/"), shown, err
	case whole:
		return "", nil, nil
	}
	return "", nil, errPastPages
}

// shownMembers is what a call row shows of the record it changes, as the record holds them: each
// member its call writes, other than one the write copies from the record, and where the record
// holds no member of that name and Same names another write that makes the change, the member of
// that write whose values hold the one written, shown by the name the call writes, so a landing of
// an earlier row of the plan that wrote it moves it; each member its list names as the record's own
// words (Content), and each its route names so for a record that a plan lookup reads (Lookup); the
// label the record is called by, where a call that is no PUT or PATCH names the record by its own
// path; and for a DELETE of a record that no label calls, each member the PUT or PATCH of its path
// sets. An approval and the write compare it with the record again.
func shownMembers(lookups Lookups, operation goingapi.Operation, pattern string, call goingapi.Call, record json.RawMessage) (json.RawMessage, error) {
	var members map[string]json.RawMessage
	var item map[string]any
	if json.Unmarshal(record, &members) != nil || json.Unmarshal(record, &item) != nil {
		return json.RawMessage("null"), nil
	}
	names, reads := make([]string, 0, len(call.Body)+1), map[string]string{}
	for name, value := range call.Body {
		if _, copied := operation.Copied.Members[name]; copied {
			continue
		}
		if _, held := members[name]; !held {
			if same := sameMember(lookups.Catalogue, operation, value); same != "" {
				reads[name] = same
			}
		}
		names = append(names, name)
	}
	names = append(names, operation.Content...)
	own, label := pattern == operation.Pattern, ""
	if lists := lookups.Catalogue.Lists(pattern); len(lists) != 0 {
		label, _, _ = strings.Cut(goingapi.LabelOf(lists[0], item), ".")
		names = append(names, lists[0].Content...)
		if own && operation.Method != http.MethodPut && operation.Method != http.MethodPatch {
			names = append(names, label)
		}
	}
	if own && operation.Method == http.MethodDelete && label == "" {
		for _, method := range []string{http.MethodPut, http.MethodPatch} {
			names = append(names, slices.Collect(maps.Keys(writeProperties(lookups.Catalogue, method+" "+operation.Pattern)))...)
		}
	}
	shown := make(map[string]json.RawMessage, len(names))
	for _, name := range names {
		if value, held := members[cmp.Or(reads[name], name)]; held {
			shown[name] = value
		}
	}
	if len(shown) == 0 {
		return json.RawMessage("null"), nil
	}
	return json.Marshal(shown)
}

func writeProperties(catalogue *goingapi.Catalogue, name string) map[string]any {
	var schema map[string]any
	if write, held := catalogue.Named(name); held && json.Unmarshal(write.Body, &schema) == nil {
		held, _ := catalogue.Schema(schema)["properties"].(map[string]any)
		return held
	}
	return nil
}

// sameMember is the member of the write that operation's Same names whose values hold value, where
// one alone does: the name by which a record holds what operation writes under another name (an
// issue's status, which its state write sets); "" where there is none.
func sameMember(catalogue *goingapi.Catalogue, operation goingapi.Operation, value any) string {
	if operation.Same == "" || catalogue == nil {
		return ""
	}
	var takes []string
	for other, inner := range writeProperties(catalogue, operation.Same) {
		schema, _ := inner.(map[string]any)
		options := []any{schema}
		for _, key := range []string{"anyOf", "oneOf"} {
			listed, _ := catalogue.Schema(schema)[key].([]any)
			options = append(options, listed...)
		}
		if slices.ContainsFunc(options, func(option any) bool {
			schema, _ := option.(map[string]any)
			values, _ := catalogue.Schema(schema)["enum"].([]any)
			return slices.Contains(values, value)
		}) {
			takes = append(takes, other)
		}
	}
	if len(takes) != 1 {
		return ""
	}
	return takes[0]
}

func nameValues(shown *Observation, lookups Lookups, operation goingapi.Operation, pattern string, record json.RawMessage) {
	var item map[string]any
	if record == nil || !segmentPrefix(pattern, operation.Pattern) || json.Unmarshal(record, &item) != nil {
		return
	}
	segment := pattern[strings.LastIndex(pattern, "/")+1:]
	name, placeholder := strings.CutPrefix(segment, "{")
	called := lookups.Catalogue.CalledAt(pattern, item)
	if operation.Own == goingapi.OwnAnswer {
		called = lookups.Catalogue.QuotedAt(pattern, item)
	}
	if called == "" {
		called = lookedCalled(operation.Lookup[strings.TrimSuffix(name, "}")], item)
	}
	if !placeholder || called == "" {
		return
	}
	for at := range shown.Values {
		if shown.Values[at].In == "path" && shown.Values[at].Name == strings.TrimSuffix(name, "}") {
			shown.Values[at].Shown = called
		}
	}
	shown.Says = goingapi.Said(operation, shown.Values)
}

func nameMembers(ctx context.Context, shown *Observation, lookups Lookups, operation goingapi.Operation, path map[string]string, needs []int, read string) {
	named := false
	for at, value := range shown.Values {
		var id string
		if value.In == "query" || value.Shown != "" || json.Unmarshal(value.Value, &id) != nil || id == "" || goingapi.Refers(id, needs) {
			continue
		}
		if value.In == "path" && strings.HasSuffix(read, "/{"+value.Name+"}") {
			continue
		}
		if unescaped, err := url.PathUnescape(id); value.In == "path" && err == nil {
			id = unescaped
		}
		bare := strings.TrimPrefix(id, operation.Prefix[value.Name])
		if called := calledMember(ctx, lookups, operation, value, path, bare); called != "" {
			shown.Values[at].Shown, named = called, true
		} else if bare != id && bare != "" {
			shown.Values[at].Shown, named = bare, true
		}
	}
	if named {
		shown.Says = goingapi.Said(operation, shown.Values)
	}
}

func calledMember(ctx context.Context, lookups Lookups, operation goingapi.Operation, value goingapi.Value, path map[string]string, id string) string {
	if kind := operation.Lookup[value.Name]; kind != "" {
		var item map[string]any
		if record, err := lookedUp(ctx, lookups, kind, id); err != nil || json.Unmarshal(record, &item) != nil {
			return ""
		}
		return lookedCalled(kind, item)
	}
	if lookups.Get == nil {
		return ""
	}
	named, sent := goingapi.RecordRead(operation.Records[value.Name])
	var lists []goingapi.Operation
	if list, declared := lookups.Catalogue.Named(named); declared {
		lists = []goingapi.Operation{list}
	} else if segments := strings.Split(operation.Pattern, "/"); value.In == "path" {
		lists = slices.SortedStableFunc(slices.Values(lookups.Catalogue.ListsOf(operation.Words[value.Name])), func(a, b goingapi.Operation) int {
			return strings.Count(a.Pattern, "{") - strings.Count(b.Pattern, "{")
		})
		if at := slices.Index(segments, "{"+value.Name+"}"); at > 0 && len(lookups.Catalogue.Lists(strings.Join(segments[:at+1], "/"))) != 0 {
			lists = lookups.Catalogue.Lists(strings.Join(segments[:at+1], "/"))
		}
	}
	raw := map[string]string{}
	maps.Copy(raw, path)
	for _, list := range lists {
		if one, readable := lookups.Catalogue.Named(http.MethodGet + " " + list.Of); list.Of != "" && readable {
			raw[strings.Trim(list.Of[strings.LastIndex(list.Of, "/")+1:], "{}")] = url.PathEscape(id)
			at, err := goingapi.Path(one.Pattern, raw)
			var item map[string]any
			if err != nil {
				continue
			}
			if status, record, _, err := lookups.Get(ctx, at); err != nil || status != http.StatusOK || json.Unmarshal(record, &item) != nil {
				return ""
			}
			return cmp.Or(lookups.Catalogue.CalledAt(list.Of, item), goingapi.RecordCalledBy(list, item, id))
		}
		query, known := goingapi.FillQuery(sent, path)
		at, err := goingapi.Path(list.Pattern, raw)
		if !known || err != nil {
			continue
		}
		records, places, _, _ := listedRecords(ctx, lookups, list, at, query, id)
		if called := goingapi.RecordNamed(list, records, places, id, issueOf(operation, path)); called != "" {
			return called
		}
	}
	return ""
}

const recordsFound = 2

func listedRecords(ctx context.Context, lookups Lookups, list goingapi.Operation, path string, query url.Values, id string) ([]map[string]any, map[string]goingapi.RecordPlace, bool, error) {
	key := path + "?" + query.Encode()
	if list.After != "" && id != "" {
		key += "#" + id
	}
	if kept, held := lookups.Lists.kept(key); held {
		return kept.records, kept.places, kept.whole, nil
	}
	records, places, whole, err := readListed(ctx, lookups, list, path, query, id)
	if err == nil {
		lookups.Lists.keep(key, listRead{records: records, places: places, whole: whole})
	}
	return records, places, whole, err
}

func readListed(ctx context.Context, lookups Lookups, list goingapi.Operation, path string, query url.Values, id string) ([]map[string]any, map[string]goingapi.RecordPlace, bool, error) {
	read := func(ctx context.Context, at string, into any) (bool, error) {
		body, _, err := readTarget(ctx, lookups, at)
		if err != nil {
			return false, err
		}
		return true, json.Unmarshal(body, into)
	}
	paged := lookups.ListOf(list, path, query)
	if list.After != "" && id != "" {
		paged.Limit = recordsFound
		record, held, whole, err := lookups.FindListed(ctx, read, paged, id)
		if !held {
			return nil, nil, whole, err
		}
		return []map[string]any{record}, nil, whole, err
	}
	takes := func(name string) bool {
		return slices.ContainsFunc(list.Query, func(parameter goingapi.Parameter) bool { return parameter.Name == name })
	}
	if list.After != "" || takes("limit") && takes("offset") {
		records, whole, err := lookups.ReadList(ctx, read, paged)
		return records, nil, whole, err
	}
	if len(query) != 0 {
		path += "?" + query.Encode()
	}
	var raw json.RawMessage
	if _, err := read(ctx, path, &raw); err != nil {
		return nil, nil, false, err
	}
	records, places := goingapi.RecordsOf(raw)
	return records, places, true, nil
}

func issueOf(operation goingapi.Operation, values map[string]string) string {
	if strings.HasPrefix(operation.Pattern, "/api/v2/issues/{key}") {
		return values["key"]
	}
	return ""
}

func callFields(operation goingapi.Operation, call goingapi.Call) []string {
	fields := make([]string, 0, len(call.Body))
	for name := range call.Body {
		if _, picked := operation.Picks[name]; !picked {
			fields = append(fields, name)
		}
	}
	slices.Sort(fields)
	return fields
}

func sinceRead(ctx context.Context, lookups Lookups, operation goingapi.Operation, values map[string]string) (json.RawMessage, string, json.RawMessage, error) {
	_, pattern, _ := strings.Cut(operation.Since.Read, " ")
	path, err := goingapi.Path(pattern, values)
	if err != nil {
		return nil, "", nil, err
	}
	record, tag, err := readTarget(ctx, lookups, path)
	if err != nil {
		return nil, "", nil, err
	}
	var members map[string]json.RawMessage
	if err := json.Unmarshal(record, &members); err != nil {
		return nil, "", nil, fmt.Errorf("the read %s is no JSON object", operation.Since.Read)
	}
	kept := make(map[string]json.RawMessage, len(operation.Since.Members))
	for _, member := range operation.Since.Members {
		value := memberRaw(members, member)
		if value == nil {
			value = json.RawMessage("null")
		}
		kept[member] = value
	}
	shown, err := json.Marshal(kept)
	return shown, tag, record, err
}

func memberRaw(members map[string]json.RawMessage, name string) json.RawMessage {
	held, rest, nested := strings.Cut(name, ".")
	if !nested {
		return members[name]
	}
	var inner map[string]json.RawMessage
	if json.Unmarshal(members[held], &inner) != nil {
		return nil
	}
	return memberRaw(inner, rest)
}

func readTarget(ctx context.Context, lookups Lookups, path string) (json.RawMessage, string, error) {
	status, body, tag, err := lookups.Get(ctx, path)
	switch {
	case err != nil:
		return nil, "", err
	case status == http.StatusOK:
		return body, tag, nil
	case status == http.StatusNotFound || status == http.StatusForbidden || status == http.StatusGone:
		return nil, "", refusal("the target does not exist or is not available to this person")
	}
	return nil, "", fmt.Errorf("%w: the read of a change's target answered %d", ErrUnread, status)
}

// ErrUnread is a read of a change's record that answered neither the record nor a refusal of it,
// so the record could not be checked.
var ErrUnread = errors.New("the record could not be read")

func callTargetVisible(ctx context.Context, lookups Lookups, operation goingapi.Operation, values map[string]string) error {
	if _, _, err := callTarget(ctx, lookups, operation, values); !errors.Is(err, errPastPages) {
		return err
	}
	return nil
}

func callTarget(ctx context.Context, lookups Lookups, operation goingapi.Operation, values map[string]string) (string, json.RawMessage, error) {
	read, found := nearestRead(lookups.Catalogue, operation.Pattern)
	if lists := lookups.Catalogue.Lists(operation.Pattern); len(lists) != 0 && (!found || read.Pattern != operation.Pattern) {
		return listedTarget(ctx, lookups, lists[0], operation.Pattern, values)
	}
	if !found {
		return lookedTarget(ctx, lookups, operation, values)
	}
	path, err := goingapi.Path(read.Pattern, values)
	if err != nil {
		return "", nil, nil
	}
	record, _, err := readTarget(ctx, lookups, path)
	return read.Pattern, record, err
}

func lookedTarget(ctx context.Context, lookups Lookups, operation goingapi.Operation, values map[string]string) (string, json.RawMessage, error) {
	segments := strings.Split(operation.Pattern, "/")
	for at := len(segments) - 1; at > 0; at-- {
		name, placeholder := strings.CutPrefix(strings.TrimSuffix(segments[at], "}"), "{")
		if kind := operation.Lookup[name]; placeholder && kind != "" {
			id, err := url.PathUnescape(values[name])
			if err != nil {
				id = values[name]
			}
			record, err := lookedUp(ctx, lookups, kind, id)
			return strings.Join(segments[:at+1], "/"), record, err
		}
	}
	return "", nil, nil
}

func lookedUp(ctx context.Context, lookups Lookups, kind, id string) (json.RawMessage, error) {
	if lookups.Read == nil {
		return nil, nil
	}
	record, err := lookups.Read(ctx, kind, id)
	if errors.As(err, new(Refusal)) {
		return nil, refusal("the target does not exist or is not available to this person")
	}
	return record, err
}

func lookedCalled(kind string, item map[string]any) string {
	verdict, _ := item["verdict"].(string)
	check, _ := item["check_block_id"].(string)
	issue, _ := item["issue_key"].(string)
	if kind != "result" || verdict == "" || check == "" || issue == "" {
		return ""
	}
	called := verdict + " of check “" + check + "”"
	if of, _ := item["check_issue_key"].(string); of != "" && of != issue {
		called += " of " + of
	}
	return called + " on " + issue
}

// listedTarget is the record at pattern whose only read is list, which names its records by that
// pattern: the item of the list, read page by page (listedRecords), whose member named by the
// pattern's last placeholder holds that placeholder's value. A record in no page of the whole list
// is refused as a record its read does not answer. A record past the pages read is unknown
// (errPastPages): the row shows nothing of it, says so (pastPagesWords), and its write alone
// judges it.
func listedTarget(ctx context.Context, lookups Lookups, list goingapi.Operation, pattern string, values map[string]string) (string, json.RawMessage, error) {
	path, err := goingapi.Path(list.Pattern, values)
	if err != nil {
		return "", nil, nil
	}
	name := strings.Trim(pattern[strings.LastIndex(pattern, "/")+1:], "{}")
	id, err := url.PathUnescape(values[name])
	if err != nil {
		id = values[name]
	}
	records, _, whole, err := listedRecords(ctx, lookups, list, path, nil, id)
	if err != nil {
		return pattern, nil, err
	}
	record, held := goingapi.RecordOf(list, records, id)
	switch {
	case held:
		shown, err := json.Marshal(record)
		return pattern, shown, err
	case whole:
		return pattern, nil, refusal("the target does not exist or is not available to this person")
	}
	return pattern, nil, errPastPages
}

var errPastPages = errors.New("the record lies past the pages of its list that were read")

const pastPagesWords = "Dispatch could not read what this changes: the list is longer than it reads."

func nearestRead(catalogue *goingapi.Catalogue, pattern string) (goingapi.Operation, bool) {
	var best goingapi.Operation
	found := false
	for _, operation := range catalogue.Operations() {
		if operation.Writes() || !strings.HasSuffix(operation.Pattern, "}") || !segmentPrefix(operation.Pattern, pattern) {
			continue
		}
		if !found || len(operation.Pattern) > len(best.Pattern) {
			best, found = operation, true
		}
	}
	return best, found
}

func segmentPrefix(prefix, pattern string) bool {
	return pattern == prefix || strings.HasPrefix(pattern, prefix+"/")
}

func translateCall(lookups Lookups, row Row) (Call, error) {
	call, err := parseCall(row.Arguments)
	if err != nil {
		return Call{}, err
	}
	if len(callRefs(call, row.Needs)) != 0 {
		return Call{}, refusal("the change names a record an earlier change has not made")
	}
	operation, _, err := callOperation(lookups, call)
	if err != nil {
		return Call{}, err
	}
	translated := Call{Method: call.Method, Path: call.Target(operation), Keyed: operation.Keyed, Outside: operation.Outside}
	if operation.Edits == goingapi.EditBlocks && row.Document != nil && call.Body != nil {
		call.Body["version"], call.Body["delete_count"] = row.Document.Version, row.Document.DeleteCount
	}
	if call.Body != nil || operation.BodyRequired || len(operation.Since.Sends) != 0 {
		body := maps.Clone(call.Body)
		if body == nil {
			body = map[string]any{}
		}
		for _, value := range lookups.Catalogue.Sending(operation, row.Before) {
			if string(value.Value) == "null" {
				return Call{}, ErrNothingShown
			}
			body[value.Name] = value.Value
		}
		if translated.Body, err = json.Marshal(body); err != nil {
			return Call{}, err
		}
	}
	return translated, nil
}

// ErrNothingShown is a write that sends a value its row showed (Since.Sends) where the row showed
// none, so its person approved none: the row waits for them again.
var ErrNothingShown = errors.New("the row shows no value that its write sends")

func checkCallVisibility(ctx context.Context, lookups Lookups, row Row) error {
	if call, operation, values, kept := keptCall(lookups, row); kept {
		return keptVisible(ctx, lookups, row, call, operation, values)
	}
	if lookups.Sights != nil {
		sight, err := lookups.Sights.of(row)
		if err != nil {
			return err
		}
		return sight.Visible
	}
	call, err := parseCall(row.Arguments)
	if err != nil {
		return err
	}
	operation, values, err := callOperation(lookups, call)
	if err != nil {
		return err
	}
	if operation.Since.Kept() {
		_, _, _, err = sinceRead(ctx, lookups, operation, values)
		return err
	}
	return callTargetVisible(ctx, lookups, operation, values)
}

func resolveCallCreates(row Row, created map[int]string) (Row, error) {
	return rewriteCallRefs(row, func(index int) (string, error) {
		if key := created[index]; key != "" {
			return key, nil
		}
		return "", refusal("required change %d made no record", index)
	})
}

func rewriteCallRefs(row Row, to func(int) (string, error)) (Row, error) {
	arguments, err := RewriteRefs(row.Arguments, row.Needs, to)
	if err != nil {
		return Row{}, err
	}
	row.Arguments = arguments
	return row, nil
}

// RewriteRefs returns arguments, a call of the dispatch tool, with each reference to an earlier
// change of its plan replaced by what to gives for that change's number: a "$n" segment of its
// path, and a body value "$n", alone or in a list, whose n is in needs and whose member may name
// that change's result (goingapi.NeedsOf). Any other "$n" is text.
func RewriteRefs(arguments json.RawMessage, needs []int, to func(int) (string, error)) (json.RawMessage, error) {
	call, err := parseCall(arguments)
	if err != nil {
		return nil, err
	}
	resolve := func(value any, member string) (any, error) {
		if index, bound := valueRef(value, goingapi.NeedsOf(member, needs)); bound {
			return to(index)
		}
		return value, nil
	}
	segments := strings.Split(call.Path, "/")
	for at, segment := range segments {
		if index, symbolic := issueRef(segment); symbolic {
			if segments[at], err = to(index); err != nil {
				return nil, err
			}
		}
	}
	call.Path = strings.Join(segments, "/")
	for name, value := range call.Body {
		if list, isList := value.([]any); isList {
			for at, item := range list {
				if list[at], err = resolve(item, name); err != nil {
					return nil, err
				}
			}
			continue
		}
		if call.Body[name], err = resolve(value, name); err != nil {
			return nil, err
		}
	}
	return call.Raw()
}

func editCall(row Row, values map[string]json.RawMessage) (Row, error) {
	call, err := parseCall(row.Arguments)
	if err != nil {
		return Row{}, err
	}
	for member, raw := range values {
		if !slices.Contains(row.Editable, member) {
			return Row{}, refusal("%q cannot be changed in a review", member)
		}
		current, _ := json.Marshal(call.Body[member])
		if SameValue(current, raw) {
			continue
		}
		row.CallKey = ""
		if len(valueRefs(call.Body[member], goingapi.NeedsOf(member, row.Needs))) != 0 {
			return Row{}, refusal("%q is bound to a change of this plan", member)
		}
		value, err := decodeValue(raw)
		if err != nil || len(valueRefs(value, goingapi.NeedsOf(member, row.Needs))) != 0 {
			return Row{}, refusal("%q takes a value of its own, not one of this plan's changes", member)
		}
		if queried(row, member) {
			if call.Query, err = editQuery(call.Query, member, value); err != nil {
				return Row{}, err
			}
			continue
		}
		if call.Body == nil {
			call.Body = map[string]any{}
		}
		call.Body[member] = value
	}
	row.Arguments, err = call.Raw()
	return row, err
}

func decodeValue(raw json.RawMessage) (any, error) {
	wrapped, err := decodeArguments(append(append([]byte(`{"value":`), raw...), '}'))
	if err != nil {
		return nil, err
	}
	var value any
	decoder := json.NewDecoder(bytes.NewReader(wrapped["value"]))
	decoder.UseNumber()
	err = decoder.Decode(&value)
	return value, err
}

func queried(row Row, member string) bool {
	return slices.ContainsFunc(row.Values, func(value goingapi.Value) bool {
		return value.In == "query" && value.Name == member && value.Editable
	})
}

func editQuery(query map[string]goingapi.QueryValues, member string, value any) (map[string]goingapi.QueryValues, error) {
	var sent string
	switch typed := value.(type) {
	case string:
		sent = typed
	case json.Number, float64, bool:
		raw, _ := json.Marshal(typed)
		sent = string(raw)
	default:
		return nil, refusal("%q takes a string, a number or a boolean", member)
	}
	edited := maps.Clone(query)
	if edited == nil {
		edited = map[string]goingapi.QueryValues{}
	}
	edited[member] = goingapi.QueryValues{sent}
	return edited, nil
}

func sameCallSinceShown(catalogue *goingapi.Catalogue, row Row, now Observation, plan Plan, landings []Landing) bool {
	shown := row.Observation
	shown.Document = DocumentLeft(row, plan, landings)
	if SameBefore(shown, now) {
		return true
	}
	var expected, live map[string]json.RawMessage
	call, err := parseCall(row.Arguments)
	if err != nil || json.Unmarshal(row.Before, &expected) != nil || json.Unmarshal(now.Before, &live) != nil || expected == nil {
		return false
	}
	wrote := wroteBefore(catalogue, row, plan, landings)
	for member := range expected {
		for _, name := range calledAs(catalogue, call, member) {
			if value, written := wrote[name]; written {
				expected[member] = value
			}
		}
	}
	for member, value := range expected {
		if !SameValue(value, live[member]) {
			return false
		}
	}
	return row.Item == now.Item && !now.Deleted && sameDocument(shown.Document, now.Document)
}

// DocumentLeft is the document that row's write finds where an earlier row of plan wrote it: as the
// last earlier row shown with the document as row shows it left it, where that row's write landed
// and its landing kept the document as the write left it (Effect.Document), else as row shows it.
// A later accept or batch edit of one document is compared with the text the plan's own write left,
// so a change that anybody else made after that write makes it wait, and a batch edit is sent at the
// version and the count of deletes that write left.
func DocumentLeft(row Row, plan Plan, landings []Landing) *DocumentAt {
	left := row.Document
	for _, landing := range landings {
		if row.Document == nil || landing.Plan != plan.Number || landing.Row >= row.Number || landing.Row >= len(plan.Rows) ||
			landing.Effect == nil || landing.Effect.Document == nil {
			continue
		}
		if earlier := plan.Rows[landing.Row].Document; earlier != nil && *earlier == *row.Document {
			left = landing.Effect.Document
		}
	}
	return left
}

// wroteBefore is what the rows of plan before row wrote, where their write landed, to the record
// row changes, by its own path or by another (changedPath): each member an earlier row's call sent,
// the one an arm of its route fixes too, under each name the record holds it by (calledAs), and the
// later row's value where two wrote it.
func wroteBefore(catalogue *goingapi.Catalogue, row Row, plan Plan, landings []Landing) map[string]json.RawMessage {
	wrote := map[string]json.RawMessage{}
	record := changedPath(catalogue, row)
	for _, landing := range landings {
		effect := landing.Effect
		if landing.Plan != plan.Number || landing.Row >= row.Number || landing.Row >= len(plan.Rows) || effect == nil || effect.Kind == "made" {
			continue
		}
		earlier := plan.Rows[landing.Row]
		call, err := parseCall(earlier.Arguments)
		if err != nil || !segmentPrefix(row.Item, effect.Item) && (record == "" || changedPath(catalogue, earlier) != record) {
			continue
		}
		for member, value := range call.Body {
			raw, err := json.Marshal(value)
			if err != nil {
				continue
			}
			for _, name := range calledAs(catalogue, call, member) {
				wrote[name] = raw
			}
		}
	}
	return wrote
}

// changedPath is the path of the record whose members the row of a call shows, as callTarget finds
// it: the path of its call where a list names such records and no read of that path holds one,
// else the nearest read at or above it; "" for a row that calls no route of catalogue.
func changedPath(catalogue *goingapi.Catalogue, row Row) string {
	call, err := parseCall(row.Arguments)
	if err != nil || catalogue == nil {
		return ""
	}
	operation, values, err := catalogue.Resolve(call)
	if err != nil {
		return ""
	}
	read, found := nearestRead(catalogue, operation.Pattern)
	if lists := catalogue.Lists(operation.Pattern); len(lists) != 0 && (!found || read.Pattern != operation.Pattern) || !found {
		read.Pattern = operation.Pattern
	}
	path, err := goingapi.Path(read.Pattern, values)
	if err != nil {
		return ""
	}
	return path
}

// calledAs is each name by which the record that call changes holds its member name: that name, the
// issue field that a kept word names (IssueField), and the member of the write that its route's Same
// names whose values hold what call gives it (sameMember).
func calledAs(catalogue *goingapi.Catalogue, call goingapi.Call, name string) []string {
	names := []string{name}
	if field := IssueField(name); field != name {
		names = append(names, field)
	}
	if catalogue == nil {
		return names
	}
	if operation, _, err := catalogue.Resolve(call); err == nil {
		if same := sameMember(catalogue, operation, call.Body[name]); same != "" && same != name {
			names = append(names, same)
		}
	}
	return names
}

// CallChangedNothing says whether a call row's 2xx answer shows that its write changed nothing:
// the route declares that each change it makes appends an event, the call did not only try its
// change, and the answer's write_recipients is a complete record that names no event.
func CallChangedNothing(lookups Lookups, row Row, answer json.RawMessage) bool {
	call, err := parseCall(row.Arguments)
	if err != nil {
		return false
	}
	operation, _, err := callOperation(lookups, call)
	if err != nil || !operation.Evented || call.Body[goingapi.TrialMember] == true {
		return false
	}
	var written struct {
		Recipients *struct {
			Known    bool              `json:"known"`
			EventIDs []json.RawMessage `json:"event_ids"`
		} `json:"write_recipients"`
	}
	if json.Unmarshal(answer, &written) != nil || written.Recipients == nil {
		return false
	}
	return written.Recipients.Known && written.Recipients.EventIDs != nil && len(written.Recipients.EventIDs) == 0
}

// CallEffect is what a call row's landing records: the record it made where it made one, the
// members it wrote with their values before and after, and the call that takes it back where the
// route's declaration states one: the one it names for a member the row's body holds, or else its
// own. A record the row made is named, in that call and in the read Undo checks, by the id or key
// its answer gives, over a member of the row's own path that shares the name. Undo writes the
// earlier values back only into a record that still holds what the row wrote, and takes back a
// record the row made only while the record's own read still answers what the row's answer held
// of the members that Undo compares.
func CallEffect(lookups Lookups, row Row, status int, answer json.RawMessage) (*Effect, error) {
	call, err := parseCall(row.Arguments)
	if err != nil {
		return nil, err
	}
	operation, values, err := callOperation(lookups, call)
	if err != nil {
		return nil, err
	}
	effect := &Effect{Kind: "call", Item: row.Item, Fields: slices.Clone(row.Fields),
		Before: map[string]json.RawMessage{}, After: map[string]json.RawMessage{}}
	var before map[string]json.RawMessage
	_ = json.Unmarshal(row.Before, &before)
	for _, field := range effect.Fields {
		effect.After[field], _ = json.Marshal(call.Body[field])
		if value, held := before[field]; held {
			effect.Before[field] = value
		}
	}
	record := maps.Clone(values)
	if call.Method == http.MethodPost && status == http.StatusCreated {
		var made struct {
			Key string `json:"key"`
			ID  string `json:"id"`
		}
		_ = json.Unmarshal(answer, &made)
		for member, value := range map[string]string{"key": made.Key, "id": made.ID} {
			if value == "" {
				continue
			}
			record[member] = value
			if _, named := values[member]; !named {
				values[member] = value
			}
		}
		if made.Key != "" || made.ID != "" {
			effect.Kind, effect.Item = "made", cmp.Or(made.Key, made.ID)
		}
	}
	if !operation.Undo.Made() {
		effect.Leaves = operation.Leaves
		return effect, nil
	}
	declared := operation.Undo.Of(call.Body)
	undo, err := undoCall(declared, operation.Name, record, before, answer)
	if err != nil {
		return nil, err
	}
	effect.Undo = &undo
	if operation.Since.Kept() && effect.Kind == "call" {
		_, pattern, _ := strings.Cut(operation.Since.Read, " ")
		effect.Read, err = goingapi.Path(pattern, values)
		for _, member := range operation.Since.Members {
			if slices.Contains(effect.Fields, member) {
				effect.Compare = append(effect.Compare, member)
			}
		}
	} else if effect.Kind == "made" {
		effect.Read, err = madeRecordRead(lookups.Catalogue, operation, declared, values, record, answer, effect)
	} else if read, found := nearestRead(lookups.Catalogue, operation.Pattern); found {
		effect.Read, err = goingapi.Path(read.Pattern, values)
	}
	return effect, err
}

func leavesOf(operation goingapi.Operation) goingapi.Leaves {
	if operation.Undo.Made() {
		return goingapi.LeavesNothing
	}
	return operation.Leaves
}

func madeRecordRead(catalogue *goingapi.Catalogue, operation goingapi.Operation, declared goingapi.Undo, values, record map[string]string, answer json.RawMessage, effect *Effect) (string, error) {
	read, found := nearestRead(catalogue, declared.Pattern)
	if !found {
		if read, found = nearestRead(catalogue, operation.Pattern); !found {
			return "", nil
		}
		return goingapi.Path(read.Pattern, values)
	}
	var made map[string]json.RawMessage
	_ = json.Unmarshal(answer, &made)
	for _, member := range declared.Compare {
		if value, held := made[member]; held && !slices.Contains(effect.Compare, member) {
			effect.Compare = append(effect.Compare, member)
			effect.After[member] = value
		}
	}
	return goingapi.Path(read.Pattern, record)
}

// UndoRead is what ReadUndo read: whether the row's Undo may still be sent, the ETag the read
// answered, and the record's members where the route compares any, so a kept row can say who
// changed the record since.
type UndoRead struct {
	Stands bool
	Tag    string
	Record map[string]json.RawMessage
}

// ReadUndo reads, as the person, the record a call row's landing changed, and says whether the
// row's Undo may still be sent: the record is there, and each member the route compares still
// holds what the row wrote. It also answers the ETag that read answered, which the Undo sends as
// If-Match where its route takes one, and the record it read. It refuses a record the person can
// no longer read.
func ReadUndo(ctx context.Context, lookups Lookups, effect *Effect) (UndoRead, error) {
	if effect.Undo == nil {
		return UndoRead{}, nil
	}
	if effect.Read == "" {
		return UndoRead{Stands: true}, nil
	}
	record, tag, err := readTarget(ctx, lookups, effect.Read)
	if err != nil || len(effect.Compare) == 0 {
		return UndoRead{Stands: err == nil, Tag: tag}, err
	}
	var live map[string]json.RawMessage
	if err := json.Unmarshal(record, &live); err != nil {
		return UndoRead{}, fmt.Errorf("the read %s is no JSON object", effect.Read)
	}
	for _, member := range effect.Compare {
		if !SameValue(effect.After[member], live[member]) {
			return UndoRead{Record: live}, nil
		}
	}
	return UndoRead{Stands: true, Tag: tag, Record: live}, nil
}

func undoCall(declared goingapi.Undo, name string, values map[string]string, before map[string]json.RawMessage, answer json.RawMessage) (goingapi.Call, error) {
	path, err := goingapi.Path(declared.Pattern, values)
	if err != nil {
		return goingapi.Call{}, err
	}
	undo := goingapi.Call{Method: declared.Method, Path: path, Body: map[string]any{}}
	if member := declared.Answer; member != "" {
		var answered map[string]json.RawMessage
		var body map[string]any
		_ = json.Unmarshal(answer, &answered)
		if err := json.Unmarshal(answered[member], &body); err != nil || len(body) == 0 {
			return goingapi.Call{}, fmt.Errorf("the answer of %s holds no %q object to undo it with", name, member)
		}
		undo.Body = body
	}
	for member, value := range declared.Body {
		undo.Body[member] = value
	}
	for _, member := range declared.Earlier {
		var value any
		if raw, held := before[member]; held {
			if err := json.Unmarshal(raw, &value); err != nil {
				return goingapi.Call{}, err
			}
		}
		undo.Body[member] = value
	}
	if len(undo.Body) == 0 {
		undo.Body = nil
	}
	return undo, nil
}

// ErrUnseen is a check of a call row whose record was not read before the transaction it runs in
// opened. The row moved since: the plan is read and the check made again.
var ErrUnseen = errors.New("the record this change names was not read before its check")

// Sight is what the person's reads of a call row's record answered before a transaction opened:
// whether the record may be seen, and the row as it shows it. A read runs through the router, which
// takes a pooled connection of its own, so a review reads each call row's record before it holds
// one, and an approved row reads it while it holds only its run's write lock, whose connection
// stays held for the whole row: at most the planner's 16 call slots (GoingCallSlots) hold such a
// connection of the shared pool of 48 (42 in a worker process), and each reads with one more at a
// time. Inside its transaction a row is answered from its sight.
type Sight struct {
	Visible     error
	Observation Observation
	Shown       error
}

// Sights are the sights of call rows by the rows' arguments. Lookups that hold them answer each
// call row from them and read nothing.
type Sights map[string]Sight

// See reads, as the person, the record of each call row given, and not its Was, through lookups
// that hold no sights.
func (s Sights) See(ctx context.Context, lookups Lookups, rows ...Row) {
	lookups.Sights, lookups.Was = nil, nil
	for _, row := range rows {
		if _, _, _, kept := keptCall(lookups, row); kept || !IsCall(row.Tool) {
			continue
		}
		key := sightKey(row.Arguments)
		if _, seen := s[key]; seen {
			continue
		}
		sight := Sight{Visible: checkCallVisibility(ctx, lookups, row)}
		sight.Observation, sight.Shown = observeCall(ctx, lookups, row)
		s[key] = sight
	}
}

// SeeReview reads the record of each call row of the plan, and of each row as the ticks edit it,
// so that the review runs on these sights.
func (s Sights) SeeReview(ctx context.Context, lookups Lookups, plan Plan, ticks []Tick) {
	s.See(ctx, lookups, plan.Rows...)
	for _, tick := range ticks {
		if tick.Row < 0 || tick.Row >= len(plan.Rows) || len(tick.Values) == 0 || !IsCall(plan.Rows[tick.Row].Tool) {
			continue
		}
		if edited, err := editCall(plan.Rows[tick.Row], tick.Values); err == nil {
			s.See(ctx, lookups, edited)
		}
	}
}

func (s Sights) of(row Row) (Sight, error) {
	sight, seen := s[sightKey(row.Arguments)]
	if !seen {
		return Sight{}, ErrUnseen
	}
	return sight, nil
}

func sightKey(arguments json.RawMessage) string {
	decoder := json.NewDecoder(bytes.NewReader(arguments))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return string(arguments)
	}
	canonical, err := json.Marshal(value)
	if err != nil {
		return string(arguments)
	}
	return string(canonical)
}

func showValues(shown *Observation, lookups Lookups, operation goingapi.Operation, call goingapi.Call, path map[string]string, needs []int) {
	shown.Values = lookups.Catalogue.Values(operation, call, path, needs)
	shown.Says = goingapi.Said(operation, shown.Values)
	shown.Editable = nil
	for _, value := range shown.Values {
		if value.Editable {
			shown.Editable = append(shown.Editable, value.Name)
		}
	}
}
