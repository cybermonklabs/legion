package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"math/rand/v2"
	"mime"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// The answer skeletons of the issue-read run (dispatch://INFRA-7290, plan task 6 step 2) hold the
// seeded copy to what production answers, for every fact a read branches on: before the clock,
// each target production's capture read is read again on the stack, and the two answers'
// skeletons must agree. A skeleton (skeletonOf) is an answer with nothing of what it names: its
// status and content type; the byte length of a download (downloadAnswer: an answer served as a
// file, whatever its content type, a JSON file's among them) and of any other answer that is no
// JSON; and, for any other JSON answer, each JSON path with its facts - each value's JSON type
// and whether it is null, each array's length, the value of each enumerated field (enumFields),
// the byte length of each text field (textFields), a list's total, and for a text read and a v2
// row with include=text which version the live text is (liveFact: the newest, an older one by
// its distance from the newest, or none, which decides the work versionOfText does). An array's
// elements share one path (name[]), each fact counted, so a skeleton's size follows the answer's
// shape and not its length. Keys, slugs, ids and times leave no trace but their type, and an
// object key that is no field name (a map keyed by ids) is read as *.
//
// loadgen issue-reads-skeleton capture reads production (the pod's own Dispatch credential, at
// most 5 reads a second) into skeletons.json, a run input of placeholders and skeletons alone;
// loadgen issue-reads-skeleton compare, and loadgen issue-reads-readback after its counts, read
// the same targets on the stack and print each difference by target and JSON path. The
// differences of a target production moved between the census and the capture (movedCensus.moved),
// at the fields its mark covers, are listed apart and fail nothing, unless more than movedCap
// percent of the targets moved (dispatch://INFRA-7290/comment/674d06ff-fa24-439f-b47c-d28fd50d6394,
// dispatch://INFRA-7290/comment/982b759f-916c-4b20-9971-9aa86add9fdf).

// answerSkeleton is one answer's skeleton.
type answerSkeleton struct {
	Status int `json:"status"`
	// ContentType is the answer's media type, its parameters but charset dropped.
	ContentType string `json:"content_type,omitempty"`
	// Length is the byte length of an answer not read as JSON: a download (downloadAnswer),
	// whatever its content type, or an answer whose content type is no JSON.
	Length *int64 `json:"length,omitempty"`
	// Nodes is each JSON path's facts, each with how many values at the path hold it.
	Nodes map[string]map[string]int `json:"nodes,omitempty"`
	// Partial marks a skeleton built from the census rather than read from an answer (the
	// session lists, which need a person's scope the capture's token holds none of): the
	// comparison reads only the paths it holds.
	Partial bool `json:"partial,omitempty"`
}

// The fields whose values a skeleton keeps: an enumerated field's value, a text field's byte
// length (the strings a seeded size sets), a count field's number (a list's total and a row's
// version count, each an array's length the answer does not spell out).
var (
	enumFields  = map[string]bool{"kind": true, "state": true, "status": true, "role": true, "mime": true, "route_status": true, "type": true, "result": true, "representation": true, "content_type": true}
	textFields  = map[string]bool{"markdown": true, "text": true, "content": true}
	countFields = map[string]bool{"total": true, "version_count": true}
)

// fieldName is an object key a skeleton keeps as itself; any other key (an id, a key, a slug a
// map is keyed by) is read as *, so the skeleton names nothing an answer named.
var fieldName = regexp.MustCompile(`^[a-z_][a-z0-9_]{0,63}$`)

// enumValue is what an enumerated value may be in a skeleton: a word, a media type, a role. A
// role's text after its first : (a key a person typed) is dropped, and a value that could name an
// object (a key, an id, an address) is read as <other>.
var enumValue = regexp.MustCompile(`^[a-z0-9][a-z0-9_.+/=; -]{0,79}$`)

func skeletonEnum(v string) string {
	if role, _, keyed := strings.Cut(v, ":"); keyed {
		v = role + ":*"
	}
	if strings.HasSuffix(v, ":*") {
		if enumValue.MatchString(strings.TrimSuffix(v, ":*")) {
			return v
		}
		return "<other>"
	}
	if !enumValue.MatchString(v) || anyUUIDPattern.MatchString(v) {
		return "<other>"
	}
	return v
}

var anyUUIDPattern = regexp.MustCompile(`(?i)[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)

// mediaType is a Content-Type's media type, lower case, with its charset where it names one.
func mediaType(contentType string) string {
	media, params, err := mime.ParseMediaType(contentType)
	if err != nil {
		return strings.ToLower(strings.TrimSpace(contentType))
	}
	if charset := params["charset"]; charset != "" {
		return media + "; charset=" + strings.ToLower(charset)
	}
	return media
}

// downloadAnswer reports whether an answer is a download: its Content-Disposition is of type
// attachment, as a version stored as bytes is served (serveFileVersion) and a Markdown version
// read with download=true. Its content type cannot tell: a JSON file is served as its stored
// type, application/json, the type of the JSON a Markdown version's read answers (WriteJSON,
// with no Content-Disposition). An inline disposition, or none, is no download; a disposition
// whose parameters do not parse (a filename) is still of its type.
func downloadAnswer(header http.Header) bool {
	disposition, _, err := mime.ParseMediaType(header.Get("Content-Disposition"))
	return (err == nil || errors.Is(err, mime.ErrInvalidMediaParameter)) && disposition == "attachment"
}

// skeletonOf is an answer's skeleton. download is whether the answer is a download
// (downloadAnswer): its skeleton is its status, content type and byte length, whatever its
// content type, since a file's content holds no answer's fields and the stack's seeded bytes
// match production's in length alone. Any other answer of a JSON media type is read as JSON, and
// any other is its byte length. newest is the newest version's number of the document a v1 text
// read answers (whose answer does not name it), 0 for any other read: a v2 row names its own
// (latest_version). An answer other than a success keeps its status and type alone.
func skeletonOf(status int, contentType string, download bool, body []byte, newest int) (answerSkeleton, error) {
	return skeletonTakingOut(status, contentType, download, body, newest, nil)
}

// skeletonTakingOut is skeletonOf of the answer with out's documents taken out of the JSON it
// decodes (addedTakeOut.apply), before its facts are taken; nothing is taken out where out is nil.
func skeletonTakingOut(status int, contentType string, download bool, body []byte, newest int, out *addedTakeOut) (answerSkeleton, error) {
	s := answerSkeleton{Status: status, ContentType: mediaType(contentType)}
	if status < 200 || status > 299 {
		return s, nil
	}
	if download || !jsonMediaType(s.ContentType) {
		n := int64(len(body))
		s.Length = &n
		return s, nil
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return s, fmt.Errorf("a %s answer that is no JSON: %w", s.ContentType, err)
	}
	if out != nil {
		v = out.apply(v)
	}
	s.Nodes = map[string]map[string]int{}
	skeletonWalk(s.Nodes, "$", "", v, newest)
	return s, nil
}

// addedList is where a route's answer lists the documents of the issue or the project it reads,
// each element an object naming its document by its id: member is the member of the answer's
// object that holds them ("" for an answer that is the list itself), and page says the answer is
// a v2 page, whose total counts every document its query keeps, on the page or off it.
type addedList struct {
	member string
	page   bool
}

// addedLists is each route of the workload whose answer lists an owner's documents, as
// internal/dispatch/api answers it: the v1 issue read's artifacts (issueDetail, []artifactRead),
// the v2 issue read's (issueReadV2, []artifactV2, none under exclude=artifacts, as the boot and
// children reads send), the summary's documents (issueSummary, each {id, slug, name, ...}), the v1
// lists of an issue and of a project ([]artifactRead) and the v2 lists' items (page[artifactV2]).
// A project's lists hold its own documents and its issues' but their specs, so a document the
// writes added to an issue is listed by its project's lists too.
var addedLists = map[string]addedList{
	"/api/v1/issues/{key}":             {member: "artifacts"},
	"/api/v2/issues/{key}":             {member: "artifacts"},
	"/api/v1/issues/{key}/summary":     {member: "documents"},
	"/api/v1/issues/{key}/artifacts":   {},
	"/api/v2/issues/{key}/artifacts":   {member: "items", page: true},
	"/api/v1/projects/{key}/artifacts": {},
	"/api/v2/projects/{key}/artifacts": {member: "items", page: true},
}

// addedTakeOut takes out of one stack answer that lists an owner's documents (list) each element
// whose id is one of ids, the documents targets.json's added records of that owner, and no other:
// an extra or a missing document the writes did not record still differs. A page's total is lowered
// by counted, the number of those documents its query keeps (every one, for a query that filters
// nothing, listQueryUnfiltered: a page lists its owner's documents oldest first, and the writes
// added theirs last, so they can stand past the page its total counts them on), or by the number
// of elements taken out where that is more.
type addedTakeOut struct {
	list    addedList
	ids     map[string]bool
	counted int
	// removed is how many elements apply took out, and lowered how much it lowered a page's total.
	removed, lowered int
}

// takeOutAdded is the take-out of the documents the writes added (byOwner, addedByOwner) from the
// stack's answer of e, nil where e's route lists no owner's documents or its owner has none.
func takeOutAdded(e skeletonEntry, byOwner map[artifactRef]map[string]bool) *addedTakeOut {
	list, lists := addedLists[e.Route]
	if !lists {
		return nil
	}
	owner := artifactRef{"issue", e.Target.Issue, ""}
	if e.TargetKind == targetOwnerList {
		owner = artifactRef{e.Target.OwnerKind, e.Target.Owner, ""}
	}
	ids := byOwner[owner]
	if len(ids) == 0 {
		return nil
	}
	out := &addedTakeOut{list: list, ids: ids}
	if list.page && listQueryUnfiltered(e.Query) {
		out.counted = len(ids)
	}
	return out
}

// addedByOwner is the ids of targets.json's added documents by each owner whose reads list them:
// an issue's by the issue, and a project's own and its issues' by the project.
func addedByOwner(added []addedArtifact) map[artifactRef]map[string]bool {
	byOwner := map[artifactRef]map[string]bool{}
	put := func(owner artifactRef, id string) {
		if byOwner[owner] == nil {
			byOwner[owner] = map[string]bool{}
		}
		byOwner[owner][id] = true
	}
	for _, a := range added {
		put(artifactRef{a.OwnerKind, a.Owner, ""}, a.ID)
		if a.OwnerKind == "issue" {
			project, _, _ := strings.Cut(a.Owner, "-")
			put(artifactRef{"project", project, ""}, a.ID)
		}
	}
	return byOwner
}

// apply takes t's documents out of v, a decoded answer, and answers what is left.
func (t *addedTakeOut) apply(v any) any {
	obj, _ := v.(map[string]any)
	var elements []any
	if t.list.member == "" {
		elements, _ = v.([]any)
	} else if obj != nil {
		elements, _ = obj[t.list.member].([]any)
	}
	if elements == nil {
		return v
	}
	kept := elements[:0]
	for _, element := range elements {
		if document, ok := element.(map[string]any); ok {
			if id, ok := document["id"].(string); ok && t.ids[id] {
				t.removed++
				continue
			}
		}
		kept = append(kept, element)
	}
	if t.list.member == "" {
		return kept
	}
	obj[t.list.member] = kept
	if total, ok := obj["total"].(json.Number); ok && t.list.page {
		if n, err := total.Int64(); err == nil {
			t.lowered = max(t.counted, t.removed)
			obj["total"] = json.Number(strconv.FormatInt(n-int64(t.lowered), 10))
		}
	}
	return v
}

// taken is how many documents t took out of its answer: those of a page its total counted, else
// its elements taken out.
func (t *addedTakeOut) taken() int { return max(t.removed, t.lowered) }

func addFact(nodes map[string]map[string]int, path, fact string) {
	if nodes[path] == nil {
		nodes[path] = map[string]int{}
	}
	nodes[path][fact]++
}

// skeletonWalk adds the facts of v, the value of field name at path, and of everything under it.
func skeletonWalk(nodes map[string]map[string]int, path, name string, v any, newest int) {
	switch x := v.(type) {
	case nil:
		addFact(nodes, path, "null")
	case bool:
		addFact(nodes, path, "bool")
	case json.Number:
		if countFields[name] {
			addFact(nodes, path, "count="+x.String())
		} else {
			addFact(nodes, path, "number")
		}
	case string:
		switch {
		case enumFields[name]:
			addFact(nodes, path, "enum="+skeletonEnum(x))
		case textFields[name]:
			addFact(nodes, path, "text["+strconv.Itoa(len(x))+"]")
		default:
			addFact(nodes, path, "string")
		}
	case []any:
		addFact(nodes, path, "array["+strconv.Itoa(len(x))+"]")
		for _, e := range x {
			skeletonWalk(nodes, path+"[]", "", e, newest)
		}
	case map[string]any:
		addFact(nodes, path, "object")
		if live, ok := liveFact(x, newest); ok {
			addFact(nodes, path+".(live)", live)
		}
		for _, k := range slices.Sorted(maps.Keys(x)) {
			seg := k
			if !fieldName.MatchString(k) {
				seg = "*"
			}
			skeletonWalk(nodes, path+"."+seg, k, x[k], newest)
		}
	}
}

// liveFact is which version a text answer's live text is, for an object that carries a text
// (markdown, and unsettled not null): live=none where it is unsettled or names no version,
// live=newest where its version is the newest, live=older:<distance> below it. The newest is the
// row's own latest_version, else the newest the caller gives (a v1 text read's document's).
func liveFact(obj map[string]any, newest int) (string, bool) {
	if _, has := obj["markdown"].(string); !has {
		return "", false
	}
	unsettled, has := obj["unsettled"].(bool)
	if !has {
		return "", false
	}
	version, numbered := obj["version"].(json.Number)
	if unsettled || !numbered {
		return "live=none", true
	}
	if latest, ok := obj["latest_version"].(json.Number); ok {
		if n, err := strconv.Atoi(latest.String()); err == nil {
			newest = n
		}
	}
	n, err := strconv.Atoi(version.String())
	if err != nil || newest <= 0 {
		return "live=unknown", true
	}
	if distance := newest - n; distance > 0 {
		return "live=older:" + strconv.Itoa(distance), true
	}
	return "live=newest", true
}

// drop takes out of s every path at or under each of paths: the part of an answer a key the
// deployed build refused leaves out (the boot read's artifacts).
func (s *answerSkeleton) drop(paths []string) {
	for p := range s.Nodes {
		for _, d := range paths {
			if p == d || strings.HasPrefix(p, d+".") || strings.HasPrefix(p, d+"[]") {
				delete(s.Nodes, p)
			}
		}
	}
}

// schemaDiffers reports whether the response schemas of the two builds differ by the member at a
// skeleton path of route's answer: one declares it and the other does not. A key only one answer
// holds is a difference unless they do.
type schemaDiffers func(route, path string) bool

// compareSkeletons is each difference of stack's skeleton from production's, by JSON path, and
// each key only one holds that the two builds' schemas differ by (listed, failing nothing). A
// key one side holds and the other lacks is named at its topmost path alone, and the elements
// of an array whose length differs are not compared further.
func compareSkeletons(route string, production, stack answerSkeleton, differs schemaDiffers) (differences, listed []string) {
	if production.Status != stack.Status {
		return []string{fmt.Sprintf("$ status: production %d, the stack %d", production.Status, stack.Status)}, nil
	}
	// A skeleton of a status alone (a recorded miss) or of the census (a session list) names no
	// content type, and none is compared.
	if production.ContentType != "" && production.ContentType != stack.ContentType {
		differences = append(differences, fmt.Sprintf("$ content type: production %q, the stack %q", production.ContentType, stack.ContentType))
	}
	if (production.Length == nil) != (stack.Length == nil) || production.Length != nil && *production.Length != *stack.Length {
		differences = append(differences, fmt.Sprintf("$ length: production %s, the stack %s", lengthText(production.Length), lengthText(stack.Length)))
	}
	paths := map[string]bool{}
	for p := range production.Nodes {
		paths[p] = true
	}
	if !production.Partial {
		for p := range stack.Nodes {
			paths[p] = true
		}
	}
	var oneSided, unexamined []string
	under := func(p string, prefixes []string) bool {
		for _, q := range prefixes {
			if strings.HasPrefix(p, q+".") || strings.HasPrefix(p, q+"[]") {
				return true
			}
		}
		return false
	}
	for _, p := range slices.Sorted(maps.Keys(paths)) {
		if under(p, oneSided) || under(p, unexamined) {
			continue
		}
		pf, inProduction := production.Nodes[p]
		sf, inStack := stack.Nodes[p]
		switch {
		case !inStack || !inProduction:
			oneSided = append(oneSided, p)
			holder := "production holds"
			if inStack {
				holder = "the stack holds"
			}
			if differs != nil && !strings.HasSuffix(p, ".(live)") && differs(route, p) {
				listed = append(listed, fmt.Sprintf("%s: a key only %s, by which the two builds' response schemas differ", p, holder))
			} else {
				differences = append(differences, fmt.Sprintf("%s: a key only %s", p, holder))
			}
		case !maps.Equal(pf, sf):
			differences = append(differences, fmt.Sprintf("%s: production %s, the stack %s", p, factsText(pf), factsText(sf)))
			if arrayFacts(pf) != arrayFacts(sf) {
				unexamined = append(unexamined, p)
			}
		}
	}
	return differences, listed
}

func lengthText(n *int64) string {
	if n == nil {
		return "none (JSON)"
	}
	return strconv.FormatInt(*n, 10) + " bytes"
}

// arrayFacts is the array lengths among facts, which decide whether an array's elements compare.
func arrayFacts(facts map[string]int) string {
	var out []string
	for _, f := range slices.Sorted(maps.Keys(facts)) {
		if strings.HasPrefix(f, "array[") {
			out = append(out, f+"×"+strconv.Itoa(facts[f]))
		}
	}
	return strings.Join(out, " ")
}

func factsText(facts map[string]int) string {
	parts := make([]string, 0, len(facts))
	for _, f := range slices.Sorted(maps.Keys(facts)) {
		if facts[f] == 1 {
			parts = append(parts, f)
		} else {
			parts = append(parts, f+"×"+strconv.Itoa(facts[f]))
		}
	}
	return "{" + strings.Join(parts, ", ") + "}"
}

// openAPISchemas are the response schemas of one build: its OpenAPI documents (the v1 and the
// v2 document), each one JSON file the run stages, as `envoy-dispatch openapi --version N --out`
// writes it. The repository commits neither as one file: it holds each as the entries of
// packages/contracts/schemas/dispatch-openapi/ and dispatch-openapi-v2/, which openapifiles.Read
// assembles.
type openAPISchemas struct {
	docs []map[string]any
}

func readOpenAPISchemas(files []string) (*openAPISchemas, error) {
	s := &openAPISchemas{}
	for _, f := range files {
		var doc map[string]any
		if err := readJSONFile(f, &doc); err != nil {
			return nil, err
		}
		if _, ok := doc["paths"].(map[string]any); !ok {
			return nil, fmt.Errorf("%s: no OpenAPI document (it holds no paths)", f)
		}
		s.docs = append(s.docs, doc)
	}
	return s, nil
}

// has reports whether the successful answer of GET route declares the member at a skeleton path;
// known is false where no document declares the route's answer.
func (s *openAPISchemas) has(route, path string) (has, known bool) {
	for _, doc := range s.docs {
		op, _ := jsonAt(doc, "paths", route, "get").(map[string]any)
		if op == nil {
			continue
		}
		schema, _ := jsonAt(op, "responses", "200", "content", "application/json", "schema").(map[string]any)
		if schema == nil {
			return false, false
		}
		return schemaHolds(doc, schema, skeletonSegments(path), 0), true
	}
	return false, false
}

func jsonAt(v any, keys ...string) any {
	for _, k := range keys {
		m, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		v = m[k]
	}
	return v
}

// skeletonSegments splits a skeleton path ($.a[].b.*) into its steps: a member's name, [] for an
// array's elements, * for a map's values.
func skeletonSegments(path string) []string {
	var out []string
	rest := strings.TrimPrefix(path, "$")
	for rest != "" {
		switch {
		case strings.HasPrefix(rest, "[]"):
			out, rest = append(out, "[]"), rest[2:]
		case strings.HasPrefix(rest, "."):
			rest = rest[1:]
			end := strings.IndexAny(rest, ".[")
			if end < 0 {
				end = len(rest)
			}
			out, rest = append(out, rest[:end]), rest[end:]
		default:
			return out
		}
	}
	return out
}

// schemaHolds reports whether schema, of doc, declares segs[at:]: each a property, an array's
// items or a map's additional properties, through $ref and every allOf, anyOf and oneOf.
func schemaHolds(doc, schema map[string]any, segs []string, depth int) bool {
	if depth > 64 {
		return false
	}
	if len(segs) == 0 {
		return true
	}
	if ref, ok := schema["$ref"].(string); ok {
		target, _ := jsonAt(doc, strings.Split(strings.TrimPrefix(ref, "#/"), "/")...).(map[string]any)
		return target != nil && schemaHolds(doc, target, segs, depth+1)
	}
	for _, combiner := range []string{"allOf", "anyOf", "oneOf"} {
		if parts, ok := schema[combiner].([]any); ok {
			for _, p := range parts {
				if sub, ok := p.(map[string]any); ok && schemaHolds(doc, sub, segs, depth+1) {
					return true
				}
			}
		}
	}
	var next map[string]any
	switch segs[0] {
	case "[]":
		next, _ = schema["items"].(map[string]any)
	case "*":
		next, _ = schema["additionalProperties"].(map[string]any)
	default:
		next, _ = jsonAt(schema, "properties", segs[0]).(map[string]any)
	}
	return next != nil && schemaHolds(doc, next, segs[1:], depth+1)
}

// schemaComparison is the two builds' schemas as a schemaDiffers: a member one declares and the
// other does not, both declaring the route's answer. With no schemas given it differs by nothing.
func schemaComparison(deployed, base *openAPISchemas) schemaDiffers {
	if deployed == nil || base == nil {
		return nil
	}
	return func(route, path string) bool {
		d, dKnown := deployed.has(route, path)
		b, bKnown := base.has(route, path)
		return dKnown && bKnown && d != b
	}
}

// skeletonsFile is skeletons.json, the capture's skeletons: placeholders and skeletons alone.
type skeletonsFile struct {
	CapturedAt string          `json:"captured_at"`
	RNGSeed    uint64          `json:"rng_seed"`
	Sample     int             `json:"sample"`
	Entries    []skeletonEntry `json:"entries"`
}

// skeletonEntry is one target of one variant read in one form, as the stack is to read it, and
// production's skeleton of it. From says where the skeleton came from: production (its answer
// of Query), production-without-key (the deployed build refused a key of Query, 400
// QUERY_KEY_UNKNOWN: its answer of ProductionQuery with Dropped taken out, the part the key
// leaves out), census (a session list, which needs a person's scope: its membership), or status
// (a recorded miss: its status alone).
type skeletonEntry struct {
	Variant         string         `json:"variant"`
	Route           string         `json:"route"`
	Path            string         `json:"path"`
	Query           string         `json:"query"`
	TargetKind      string         `json:"target_kind"`
	Credential      string         `json:"credential"`
	Target          readTarget     `json:"target"`
	ExpectedStatus  int            `json:"expected_status"`
	From            string         `json:"from"`
	ProductionQuery string         `json:"production_query,omitempty"`
	Dropped         []string       `json:"dropped,omitempty"`
	Skeleton        answerSkeleton `json:"skeleton"`
}

// readsText is whether a variant's route answers a v1 text read, whose answer names no newest.
func readsText(route string) bool { return strings.HasSuffix(route, "/text") }

// stackNewest is the newest version's number of the document a stack target reads, from
// targets.json; 0 where it names none.
func stackNewest(e skeletonEntry, targets issueReadsTargets) int {
	if !readsText(e.Route) {
		return 0
	}
	if e.Target.Artifact != "" {
		return targets.Artifacts[e.Target.Artifact].Newest
	}
	for name, a := range targets.Artifacts {
		if a.OwnerKind == e.Target.OwnerKind && a.Owner == e.Target.Owner && (name == e.Target.Ref || a.Filename == e.Target.Ref) {
			return a.Newest
		}
	}
	return 0
}

// stackGetter reads one path of the stack under a credential.
type stackGetter func(ctx context.Context, path string, as who) (int, http.Header, []byte, error)

// movedMark is what production's answer of an entry's target moved since the census
// (movedCensus.moved): none for a target production did not move between the census and the
// capture.
type movedMark func(e skeletonEntry) movement

// movement is what a movedMark finds of an entry: each live field on which production's answer
// differs from the census (reasons, none for an entry production did not move), and the JSON paths
// whose differences that movement lists apart (paths), every path's where it names none. A mark
// names paths where it moves only some fields of the answer: the others' differences still fail
// (dispatch://INFRA-7290/comment/982b759f-916c-4b20-9971-9aa86add9fdf).
type movement struct {
	reasons []string
	paths   []string
}

// lists says m lists a difference (compareSkeletons', its path first) apart: it moves the entry, and
// names no path or the difference's.
func (m movement) lists(difference string) bool {
	if len(m.reasons) == 0 {
		return false
	}
	path, _, _ := strings.Cut(difference, ": ")
	return len(m.paths) == 0 || slices.Contains(m.paths, path)
}

// movedCap is the share of the skeleton targets, in percent, that may be marked moved: more points
// to a census/capture mismatch rather than live changes between the census and the capture, and
// fails the comparison before the clock
// (dispatch://INFRA-7290/comment/674d06ff-fa24-439f-b47c-d28fd50d6394).
const movedCap = 10

// skeletonComparison is the skeleton comparison of every entry: each difference, each key listed
// by which the two builds' schemas differ, and each target marked moved (movedMark), whose
// differences at the paths its mark covers fail nothing: moved holds, for each, a line naming the
// live fields production moved and then a line for each of those differences, of which there are
// movedDifferences. added holds a line for each target whose stack answer had documents the writes
// added taken out before its skeleton was taken (addedTakeOut), addedTargets of them, and
// addedDocuments the documents taken out of them all.
type skeletonComparison struct {
	entries          int
	differences      []string
	listed           []string
	moved            []string
	movedTargets     int
	movedDifferences int
	added            []string
	addedTargets     int
	addedDocuments   int
}

// movedText is the count and share of the moved targets and the count of their differences.
func (c skeletonComparison) movedText() string {
	return fmt.Sprintf("%d targets moved since the census (%s of %d, at most %d%%), %d differences of theirs listed apart",
		c.movedTargets, c.movedShare(), c.entries, movedCap, c.movedDifferences)
}

// addedText is the count of the targets whose stack answer had documents the writes added taken
// out, and of the documents taken out.
func (c skeletonComparison) addedText() string {
	return fmt.Sprintf("%d targets' stack answers had %d documents the writes added (targets.json's added) taken out",
		c.addedTargets, c.addedDocuments)
}

func (c skeletonComparison) movedShare() string {
	if c.entries == 0 {
		return "0.0%"
	}
	return strconv.FormatFloat(100*float64(c.movedTargets)/float64(c.entries), 'f', 1, 64) + "%"
}

// movedShareError fails a comparison with more than movedCap percent of its targets moved, naming
// the share.
func (c skeletonComparison) movedShareError() error {
	if c.movedTargets*100 <= c.entries*movedCap {
		return nil
	}
	return fmt.Errorf("%d of the %d skeleton targets (%s) moved since the census, above the %d%% a run may hold: a census/capture mismatch rather than live changes (dispatch://INFRA-7290/comment/674d06ff-fa24-439f-b47c-d28fd50d6394)",
		c.movedTargets, c.entries, c.movedShare(), movedCap)
}

// compareStackSkeletons reads each entry's target on the stack and compares its skeleton with
// production's: each difference and each listed key, by variant, target and JSON path. A stack
// answer that lists its owner's documents first has the documents the writes added to that owner
// (targets.Added) taken out by their ids (addedTakeOut), each such target named in added with the
// count taken out (dispatch://INFRA-7290/comment/a6e59b82-066c-4961-91f7-7d72a64cbd45). An entry
// mark marks moved (none where mark is nil) has its skeleton's differences at the paths the mark
// covers (movement.lists) in moved instead, after a line naming what production moved; any other
// difference of it, and a read of it that fails or answers no skeleton, is a difference still.
func compareStackSkeletons(ctx context.Context, get stackGetter, entries []skeletonEntry, targets issueReadsTargets, differs schemaDiffers, mark movedMark) (skeletonComparison, error) {
	c := skeletonComparison{entries: len(entries)}
	added := addedByOwner(targets.Added)
	for _, e := range entries {
		name := e.Variant + " " + targetText(e.Target)
		if e.Query != "" {
			name += " ?" + e.Query
		}
		var moved movement
		if mark != nil {
			moved = mark(e)
		}
		if len(moved.reasons) > 0 {
			c.movedTargets++
			c.moved = append(c.moved, name+" moved since the census: "+strings.Join(moved.reasons, "; "))
		}
		path, _, ferr := fillPath(e.Path, e.TargetKind, e.Target, targets)
		if ferr != nil {
			c.differences = append(c.differences, name+": the stack cannot be read for it: "+ferr.Error())
			continue
		}
		if e.Query != "" {
			path += "?" + e.Query
		}
		as := who{}
		if e.Credential == credentialPerson {
			as.person = issueReadsPerson
		}
		status, header, body, gerr := get(ctx, path, as)
		if gerr != nil {
			if ctx.Err() != nil {
				return c, ctx.Err()
			}
			c.differences = append(c.differences, name+": the read failed: "+gerr.Error())
			continue
		}
		out := takeOutAdded(e, added)
		stack, serr := skeletonTakingOut(status, header.Get("Content-Type"), downloadAnswer(header), body, stackNewest(e, targets), out)
		if serr != nil {
			c.differences = append(c.differences, name+": "+serr.Error())
			continue
		}
		if out != nil && out.taken() > 0 {
			line := fmt.Sprintf("%s: %d documents the writes added taken out of the stack's answer by their ids", name, out.removed)
			if out.lowered > 0 {
				line += fmt.Sprintf(", its $.total lowered by %d", out.lowered)
			}
			c.added = append(c.added, line)
			c.addedTargets++
			c.addedDocuments += out.taken()
		}
		stack.drop(e.Dropped)
		d, l := compareSkeletons(e.Route, e.Skeleton, stack, differs)
		for _, x := range d {
			if moved.lists(x) {
				c.moved = append(c.moved, name+" "+x)
				c.movedDifferences++
			} else {
				c.differences = append(c.differences, name+" "+x)
			}
		}
		for _, x := range l {
			c.listed = append(c.listed, name+" "+x)
		}
	}
	return c, nil
}

// compareSkeletonsFile is the skeleton comparison of loadgen issue-reads-skeleton compare and of
// the read-back: skeletons.json's every entry read on the stack, the two builds' schemas read
// where given (both or neither), each entry mark marks moved listed apart (none where mark is nil).
func compareSkeletonsFile(ctx context.Context, get stackGetter, skeletonsPath string, targets issueReadsTargets, schemas, baseSchemas []string, mark movedMark) (skeletonComparison, error) {
	var file skeletonsFile
	if err := readJSONFile(skeletonsPath, &file); err != nil {
		return skeletonComparison{}, err
	}
	if len(file.Entries) == 0 {
		return skeletonComparison{}, fmt.Errorf("%s holds no skeleton", skeletonsPath)
	}
	if (len(schemas) == 0) != (len(baseSchemas) == 0) {
		return skeletonComparison{}, errors.New("-schemas and -base-schemas are given both or neither")
	}
	var differs schemaDiffers
	if len(schemas) > 0 {
		deployed, err := readOpenAPISchemas(schemas)
		if err != nil {
			return skeletonComparison{}, err
		}
		base, err := readOpenAPISchemas(baseSchemas)
		if err != nil {
			return skeletonComparison{}, err
		}
		differs = schemaComparison(deployed, base)
	}
	return compareStackSkeletons(ctx, get, file.Entries, targets, differs, mark)
}

// fileList is a flag given once for each file.
type fileList []string

func (c *fileList) String() string     { return strings.Join(*c, ",") }
func (c *fileList) Set(v string) error { *c = append(*c, v); return nil }

// runIssueReadsSkeleton is loadgen issue-reads-skeleton capture|compare.
func runIssueReadsSkeleton(args []string) error {
	if len(args) == 0 {
		return errors.New("give capture or compare")
	}
	switch args[0] {
	case "capture":
		return runSkeletonCapture(args[1:])
	case "compare":
		return runSkeletonCompare(args[1:])
	}
	return fmt.Errorf("unknown subcommand %q: give capture or compare", args[0])
}

// runSkeletonCompare is loadgen issue-reads-skeleton compare: on the stack in stack.json. Given
// the shapes and writes.json, it marks the targets production moved since the census as the
// read-back does (movedCensus.moved) and lists their differences apart.
func runSkeletonCompare(args []string) error {
	fs := flag.NewFlagSet("issue-reads-skeleton compare", flag.ExitOnError)
	var ep endpointFlags
	ep.register(fs)
	skeletons := fs.String("skeletons", "", "skeletons.json (loadgen issue-reads-skeleton capture)")
	targetsFile := fs.String("targets", "", "targets.json (loadgen issue-reads-writes)")
	shapesFile := fs.String("shapes", "", "the shape file the SQL seed wrote, with -writes: the census the targets production moved since are marked against")
	writesPath := fs.String("writes", "", "writes.json (loadgen issue-reads-capture-writes), with -shapes: the asks its uploads make and the text targets it saw production write past the census")
	var schemas, baseSchemas fileList
	fs.Var(&schemas, "schemas", "an OpenAPI document of the release production ran at the capture (the v1 and the v2 document: give it once for each)")
	fs.Var(&baseSchemas, "base-schemas", "an OpenAPI document of the build the stack runs (the v1 and the v2 document: give it once for each)")
	if err := parseArgs(fs, args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if *skeletons == "" || *targetsFile == "" {
		return errors.New("-skeletons and -targets are required")
	}
	if (*shapesFile == "") != (*writesPath == "") {
		return errors.New("-shapes and -writes are given both or neither")
	}
	var targets issueReadsTargets
	if err := readJSONFile(*targetsFile, &targets); err != nil {
		return err
	}
	var mark movedMark
	if *shapesFile != "" {
		var shapes []seedShape
		if err := readJSONFile(*shapesFile, &shapes); err != nil {
			return err
		}
		var writes writesFile
		if err := readJSONFile(*writesPath, &writes); err != nil {
			return err
		}
		mark = newMovedCensus(shapes, writes).moved
	}
	ctx := context.Background()
	e, err := ep.resolve()
	if err != nil {
		return err
	}
	if err := checkStack(ctx, e); err != nil {
		return err
	}
	r := &readbackRun{api: newAPI(e.dispatch, e.token, 16)}
	compared, err := compareSkeletonsFile(ctx, r.get, *skeletons, targets, schemas, baseSchemas, mark)
	if err != nil {
		return err
	}
	printSkeletonComparison(compared)
	var failures []error
	if len(compared.differences) > 0 {
		failures = append(failures, fmt.Errorf("%d skeleton differences", len(compared.differences)))
	}
	if err := compared.movedShareError(); err != nil {
		failures = append(failures, err)
	}
	return errors.Join(failures...)
}

func printSkeletonComparison(c skeletonComparison) {
	for _, l := range c.listed {
		fmt.Println("LISTED " + l)
	}
	for _, d := range c.differences {
		fmt.Println("DIFFERENCE " + d)
	}
	for _, m := range c.moved {
		fmt.Println("MOVED " + m)
	}
	for _, a := range c.added {
		fmt.Println("ADDED " + a)
	}
	fmt.Printf("skeletons: %d targets compared, %d differences, %d keys listed by which the two builds' schemas differ, %s, %s\n",
		c.entries, len(c.differences), len(c.listed), c.movedText(), c.addedText())
}

// captureRefusal is the key a 400 QUERY_KEY_UNKNOWN refuses (its answer's key, decode_v2.go's
// queryKeyUnknownBody), where the query gave it: the form the deployed build does not serve (the
// boot and children reads' exclude=, on 2026-12-02).
func captureRefusal(status int, body []byte, query string) (key string, refused bool) {
	var answer struct {
		Code string `json:"code"`
		Key  string `json:"key"`
	}
	if status != http.StatusBadRequest || json.Unmarshal(body, &answer) != nil || answer.Code != "QUERY_KEY_UNKNOWN" || answer.Key == "" {
		return "", false
	}
	values, err := url.ParseQuery(query)
	if err != nil || !values.Has(answer.Key) {
		return "", false
	}
	return answer.Key, true
}

// withoutKey is query with every value of key taken out, and the paths of the answer that key
// leaves out: exclude=<members> leaves out each member ($.<member>).
func withoutKey(query, key string) (string, []string) {
	var kept, dropped []string
	for _, part := range strings.Split(query, "&") {
		if part == "" {
			continue
		}
		k, v, _ := strings.Cut(part, "=")
		if k != key {
			kept = append(kept, part)
			continue
		}
		if k == "exclude" {
			for _, member := range strings.Split(v, ",") {
				dropped = append(dropped, "$."+member)
			}
		}
	}
	return strings.Join(kept, "&"), dropped
}

// productionSkeleton is the skeleton of a production answer the capture read, refused unless its
// status is the route's success: any other status is no skeleton. header is the answer's: its
// Content-Type, and its Content-Disposition, which says whether it is a download as the
// comparison says it of the stack's (compareStackSkeletons).
func productionSkeleton(expected, status int, header http.Header, body []byte, newest int) (answerSkeleton, error) {
	if status != expected {
		return answerSkeleton{}, fmt.Errorf("production answered %d, not its route's %d: no skeleton", status, expected)
	}
	return skeletonOf(status, header.Get("Content-Type"), downloadAnswer(header), body, newest)
}

// captureNames resolves a workload's placeholders back to production's names through the map and
// the census.
type captureNames struct {
	issues, projects, sessions map[string]string
	// artifacts is each artifact placeholder's production artifact, by its name and by its
	// filename placeholder.
	artifacts map[string]*knownArtifact
	census    *shapesCensus
	ph        *placeholders
}

func newCaptureNames(ph *placeholders, census *shapesCensus) *captureNames {
	n := &captureNames{issues: map[string]string{}, projects: map[string]string{}, sessions: map[string]string{},
		artifacts: map[string]*knownArtifact{}, census: census, ph: ph}
	for k, v := range ph.Issues {
		n.issues[v] = k
	}
	for k, v := range ph.Projects {
		n.projects[v] = k
	}
	for k, v := range ph.Sessions {
		n.sessions[v] = k
	}
	for id, a := range ph.Artifacts {
		if known := census.artifacts[id]; known != nil {
			n.artifacts[a.Name], n.artifacts[a.Filename] = known, known
		}
	}
	return n
}

func (n *captureNames) owner(kind, placeholder string) (string, bool) {
	var name string
	var ok bool
	switch kind {
	case "issue":
		name, ok = n.issues[placeholder]
	case "project":
		name, ok = n.projects[placeholder]
	case "session":
		name, ok = n.sessions[placeholder]
	}
	return name, ok
}

// path is the production path of a variant's target, each value its production name, and the
// newest version's number of the document it reads (0 where it reads none).
func (n *captureNames) path(v workloadVariant, t readTarget) (string, int, error) {
	values := map[string]string{}
	var known *knownArtifact
	switch v.TargetKind {
	case targetIssue:
		key, ok := n.issues[t.Issue]
		if !ok {
			return "", 0, errors.New("the map names no production issue for it")
		}
		values["key"] = key
	case targetOwnerList, targetOwnerRef:
		owner, ok := n.owner(t.OwnerKind, t.Owner)
		if !ok {
			return "", 0, errors.New("the map names no production owner for it")
		}
		values[map[string]string{"issue": "key", "project": "project", "session": "session"}[t.OwnerKind]] = owner
		if v.TargetKind == targetOwnerRef {
			if known = n.artifacts[t.Ref]; known == nil {
				return "", 0, errors.New("the map and the census name no production document for its reference")
			}
			values["doc"] = known.row.Slug
			if t.Spelling == "filename" {
				values["doc"] = known.row.Filename
			}
		}
	case targetArtifact:
		if known = n.artifacts[t.Artifact]; known == nil {
			return "", 0, errors.New("the map and the census name no production artifact for it")
		}
		values["id"] = known.row.ID
	default:
		return "", 0, fmt.Errorf("unknown target kind %q", v.TargetKind)
	}
	// A version route's target always names its number, 0 for a recorded miss of /versions/0
	// (fillPath).
	values["number"] = strconv.Itoa(t.Number)
	var b strings.Builder
	for rest := v.Path; rest != ""; {
		open := strings.IndexByte(rest, '{')
		if open < 0 {
			b.WriteString(rest)
			break
		}
		end := strings.IndexByte(rest[open:], '}')
		if end < 0 {
			return "", 0, fmt.Errorf("path %s: an unclosed placeholder", v.Path)
		}
		value, ok := values[rest[open+1:open+end]]
		if !ok {
			return "", 0, fmt.Errorf("the target fills no %s", rest[open:open+end+1])
		}
		b.WriteString(rest[:open] + url.PathEscape(value))
		rest = rest[open+end+1:]
	}
	newest := 0
	if known != nil && readsText(v.Route) {
		newest = known.row.Newest
	}
	return b.String(), newest, nil
}

// ownerIssue is the cohort issue a target belongs to: its issue, its owner, or its artifact's
// owner, where that is an issue.
func (n *captureNames) ownerIssue(t readTarget) string {
	switch {
	case t.Issue != "":
		return t.Issue
	case t.OwnerKind == "issue":
		return t.Owner
	case t.Artifact != "":
		if known := n.artifacts[t.Artifact]; known != nil && known.row.OwnerKind == "issue" {
			return n.ph.Issues[known.row.Owner]
		}
	}
	return ""
}

// captureQueries are the forms a variant's targets are captured in: its query, or for a
// hidden-query variant the plain form and the form that adds the text alone (include=text, a v2
// row's text read), where it has one.
func captureQueries(v workloadVariant) []string {
	if !v.HiddenQuery {
		return []string{v.Query}
	}
	queries := []string{""}
	for _, f := range v.Forms {
		values, err := url.ParseQuery(f)
		if err == nil && values.Get("include") == "text" && !strings.Contains(f, cutPlaceholder) {
			queries = append(queries, f)
			break
		}
	}
	return queries
}

// captureTargets are a variant's targets the capture reads: each of a cohort issue, then a sample
// of sample others drawn by the seed's stream of the variant.
func captureTargets(v workloadVariant, index int, cohort map[string]bool, names *captureNames, seed uint64, sample int) []readTarget {
	var mine, others []readTarget
	for _, w := range v.Weights {
		if cohort[names.ownerIssue(w.Target)] {
			mine = append(mine, w.Target)
		} else {
			others = append(others, w.Target)
		}
	}
	r := rand.New(rand.NewPCG(seed, uint64(index+1)))
	r.Shuffle(len(others), func(i, j int) { others[i], others[j] = others[j], others[i] })
	return append(mine, others[:min(sample, len(others))]...)
}

// sessionListSkeleton is the skeleton of a session's list built from the census's membership of
// the session: the v1 list answers its newest 100 (agentArtifactsListMax), each its kind where
// it holds 100 or fewer; the v2 list's first page holds 50 (defaultListLimit) and its total is
// the membership's count.
func sessionListSkeleton(route string, members []*knownArtifact) answerSkeleton {
	s := answerSkeleton{Status: http.StatusOK, Partial: true, Nodes: map[string]map[string]int{}}
	n := len(members)
	if strings.HasPrefix(route, "/api/v2/") {
		addFact(s.Nodes, "$", "object")
		addFact(s.Nodes, "$.items", "array["+strconv.Itoa(min(n, 50))+"]")
		addFact(s.Nodes, "$.total", "count="+strconv.Itoa(n))
		return s
	}
	addFact(s.Nodes, "$", "array["+strconv.Itoa(min(n, 100))+"]")
	if n <= 100 {
		for _, m := range members {
			addFact(s.Nodes, "$[].kind", "enum="+skeletonEnum(m.row.Kind))
		}
	}
	return s
}

// runSkeletonCapture is loadgen issue-reads-skeleton capture: production's answers of each
// variant of the workload for each cohort issue's targets and a seeded sample of others, at most
// -rate reads a second with the pod's own Dispatch credential (DISPATCH_URL,
// DISPATCH_TOKEN_FILE), each reduced to its skeleton under its placeholders.
func runSkeletonCapture(args []string) error {
	fs := flag.NewFlagSet("issue-reads-skeleton capture", flag.ExitOnError)
	workloadFile := fs.String("workload", "", "the workload file: its variants, their targets and the cohort")
	var census fileList
	fs.Var(&census, "census", "a census file (census.sh's JSON lines); give it once for each")
	mapFile := fs.String("map", "", "map.json: each production name and its placeholder")
	out := fs.String("out", "", "skeletons.json")
	sample := fs.Int("sample", 200, "targets of each variant read beside the cohort's")
	rngSeed := fs.Uint64("rng-seed", 20261203, "the seed of each variant's sample")
	rate := fs.Float64("rate", 5, "production reads a second at most")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if *workloadFile == "" || len(census) == 0 || *mapFile == "" || *out == "" {
		return errors.New("-workload, -census, -map and -out are required")
	}
	if *rate <= 0 || *rate > 5 {
		return errors.New("-rate is at most 5 reads a second, the pace production's capture keeps")
	}
	base, tokenFile := os.Getenv("DISPATCH_URL"), os.Getenv("DISPATCH_TOKEN_FILE")
	if base == "" || tokenFile == "" {
		return errors.New("DISPATCH_URL and DISPATCH_TOKEN_FILE must be set: the pod's own Dispatch credential")
	}
	token, err := os.ReadFile(tokenFile)
	if err != nil {
		return fmt.Errorf("read DISPATCH_TOKEN_FILE: %w", err)
	}
	var w issueReadsWorkload
	if err := readJSONFile(*workloadFile, &w); err != nil {
		return err
	}
	read, placeholderCensus, err := readShapesCensus(census)
	if err != nil {
		return err
	}
	if _, err := os.Stat(*mapFile); err != nil {
		return fmt.Errorf("-map: %w", err)
	}
	ph, err := readPlaceholders(*mapFile, placeholderCensus)
	if err != nil {
		return err
	}
	names := newCaptureNames(ph, read)
	cohort := map[string]bool{}
	for _, key := range w.Cohort {
		cohort[key] = true
	}
	c := &captureRun{base: strings.TrimRight(base, "/"), token: strings.TrimSpace(string(token)),
		client: &http.Client{Timeout: 120 * time.Second}, pace: time.NewTicker(time.Duration(float64(time.Second) / *rate)),
		ph: ph, skipped: map[string]int{}}
	defer c.pace.Stop()
	ctx := context.Background()
	file := skeletonsFile{CapturedAt: time.Now().UTC().Format(time.RFC3339), RNGSeed: *rngSeed, Sample: *sample}
	started := time.Now()
	for index, v := range w.Variants {
		entry := skeletonEntry{Variant: v.Name, Route: v.Route, Path: v.Path, TargetKind: v.TargetKind,
			Credential: v.Credential, ExpectedStatus: v.ExpectedStatus}
		targets := captureTargets(v, index, cohort, names, *rngSeed, *sample)
		for _, query := range captureQueries(v) {
			entry.Query, entry.ProductionQuery, entry.Dropped = query, query, nil
			for _, t := range targets {
				e := entry
				e.Target = t
				switch {
				case v.ExpectedStatus != http.StatusOK:
					e.From, e.Skeleton = "status", answerSkeleton{Status: v.ExpectedStatus}
				case v.Credential == credentialPerson:
					owner, ok := names.owner(t.OwnerKind, t.Owner)
					if !ok || v.TargetKind != targetOwnerList || t.OwnerKind != "session" {
						return fmt.Errorf("%s %s: a read under a person's scope the capture cannot make, and no session list the census answers", v.Name, targetText(t))
					}
					e.From, e.Skeleton = "census", sessionListSkeleton(v.Route, read.sessionMembers(owner))
				default:
					s, err := c.captureOne(ctx, v, &e, names)
					if err != nil {
						return fmt.Errorf("%s %s: %w", v.Name, targetText(t), err)
					}
					e.Skeleton = s
					// A key the deployed build refused is refused for every target of the form.
					entry.ProductionQuery, entry.Dropped = e.ProductionQuery, e.Dropped
				}
				file.Entries = append(file.Entries, e)
			}
		}
		fmt.Printf("issue-reads-skeleton capture: %-34s %4d targets\n", v.Name, len(targets))
	}
	if err := writeJSONOut(*out, file, false); err != nil {
		return err
	}
	fmt.Printf("issue-reads-skeleton capture: %d production reads in %s, %d skeletons\n", c.reads, time.Since(started).Round(time.Second), len(file.Entries))
	return nil
}

// captureOne reads one target from production in its entry's query (or the form without a key
// the deployed build refuses) and answers its skeleton.
func (c *captureRun) captureOne(ctx context.Context, v workloadVariant, e *skeletonEntry, names *captureNames) (answerSkeleton, error) {
	path, newest, err := names.path(v, e.Target)
	if err != nil {
		return answerSkeleton{}, err
	}
	for {
		full := path
		if e.ProductionQuery != "" {
			full += "?" + e.ProductionQuery
		}
		status, header, body, err := c.getRaw(ctx, full)
		if err != nil {
			return answerSkeleton{}, err
		}
		if key, refused := captureRefusal(status, body, e.ProductionQuery); refused && status != e.ExpectedStatus {
			query, dropped := withoutKey(e.ProductionQuery, key)
			e.ProductionQuery, e.Dropped = query, append(e.Dropped, dropped...)
			continue
		}
		s, err := productionSkeleton(e.ExpectedStatus, status, header, body, newest)
		if err != nil {
			return answerSkeleton{}, err
		}
		e.From = "production"
		if len(e.Dropped) > 0 || e.ProductionQuery != e.Query {
			e.From = "production-without-key"
		}
		s.drop(e.Dropped)
		return s, nil
	}
}

// getRaw reads path from production at the run's pace: its status, its header (the Content-Type
// and the Content-Disposition its skeleton reads) and its body.
func (c *captureRun) getRaw(ctx context.Context, path string) (int, http.Header, []byte, error) {
	<-c.pace.C
	c.reads++
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+path, nil)
	if err != nil {
		return 0, nil, nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("User-Agent", "loadgen-issue-reads/skeleton-capture")
	resp, err := c.client.Do(req)
	if err != nil {
		return 0, nil, nil, errors.New("the read failed")
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header, body, err
}

// sessionMembers is every file and image of a production session the census pages, newest first
// by creation, then by id.
func (c *shapesCensus) sessionMembers(session string) []*knownArtifact {
	var out []*knownArtifact
	for _, id := range c.order {
		if a := c.artifacts[id]; a.row.OwnerKind == "session" && a.row.Owner == session {
			out = append(out, a)
		}
	}
	slices.SortFunc(out, func(a, b *knownArtifact) int {
		at, bt := time.Time{}, time.Time{}
		if a.row.CreatedAt != nil {
			at = *a.row.CreatedAt
		}
		if b.row.CreatedAt != nil {
			bt = *b.row.CreatedAt
		}
		return cmp.Or(bt.Compare(at), cmp.Compare(a.row.ID, b.row.ID))
	})
	return out
}
