// Package requiredmembers derives request mutations from a served OpenAPI document.
package requiredmembers

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"regexp/syntax"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

type schema = map[string]any

// Sample supplies record identities and domain values from an admitted fixture request.
type Sample struct {
	Target string
	Header http.Header
	Type   string
	Body   json.RawMessage
	// Members are values for members that Body leaves out, by name. Kinds is a record's id by its kind, for the
	// forms that name another kind of record than Body does.
	Members map[string]any
	Kinds   map[string]string
}

// Operation is one served v2 operation that has a request body or a required parameter.
type Operation struct {
	ID, Method, Path string
	Parameters       []Parameter
	Body             schema
	MediaType        string
	BodyRequired     bool
	document         schema
	validator        *validator
}

// Name is the operation's method and path, and its media type where that is not JSON: each media type of an operation
// has rows of its own in the mismatch file.
func (op Operation) Name() string {
	name := op.Method + " " + op.Path
	if op.MediaType != "" && op.MediaType != "application/json" {
		name += " " + op.MediaType
	}
	return name
}

// Parameter preserves requiredness independently of the parameter's value schema.
type Parameter struct {
	Name, In     string
	Required     bool
	Schema       schema
	Style        string
	Explode      bool
	encodedNames []string
}

// Kind is the obligation of a mutated request.
type Kind string

const (
	Missing Kind = "missing"
	Unknown Kind = "unknown"
)

// Mutation changes exactly one member or parameter of its form.
type Mutation struct {
	Kind    Kind
	Pointer string
	Sample  Sample
}

// OmittedMember holds a single optional member left out of a form and the sample with it restored,
// so a refused minimal request can isolate which untagged member the handler requires.
type OmittedMember struct {
	Pointer string
	Sample  Sample
}

// Form is a smallest request with one reachable structural form present.
type Form struct {
	Name      string
	Sample    Sample
	Mutations []Mutation
	Omitted   []OmittedMember
	left      []omittedCandidate
	restore   func(...omittedCandidate) (Sample, error)
}

// Pairs holds each two optional members of one object that the form leaves out, with the sample with both restored:
// a handler can require two untagged members together, and refuse the request that restores only one of them.
func (form Form) Pairs() ([]OmittedMember, error) {
	var pairs []OmittedMember
	for at, first := range form.left {
		for _, second := range form.left[at+1:] {
			if !slices.Equal(first.parent, second.parent) {
				continue
			}
			restored, err := form.restore(first, second)
			if err != nil {
				return nil, err
			}
			pairs = append(pairs, OmittedMember{Pointer: first.pointer + " " + second.pointer, Sample: restored})
		}
	}
	return pairs, nil
}

// Read reads request schemas and parameter overrides from the served document.
func Read(data []byte) ([]Operation, error) {
	var document schema
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if err := decoder.Decode(&document); err != nil {
		return nil, err
	}
	var operations []Operation
	const location = "served"
	validation := &validator{compiled: map[string]*jsonschema.Schema{}}
	paths, ok := document["paths"].(map[string]any)
	if !ok {
		return nil, fmt.Errorf("served document has no paths object")
	}
	for _, path := range slices.Sorted(maps.Keys(paths)) {
		if !strings.HasPrefix(path, "/api/v2/") && path != "/api/v2" {
			continue
		}
		item, err := resolve(document, paths[path])
		if err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		for _, method := range []string{"get", "put", "post", "delete", "patch", "head", "options", "trace"} {
			entry, present := item[method]
			if !present {
				continue
			}
			stated, err := resolve(document, entry)
			if err != nil {
				return nil, err
			}
			op := Operation{
				ID:        text(stated["operationId"]),
				Method:    strings.ToUpper(method),
				Path:      path,
				document:  document,
				validator: validation,
			}
			if op.ID == "" {
				op.ID = op.Method + " " + path
			}
			parameters := map[string]Parameter{}
			for _, source := range []struct {
				value    any
				location string
			}{
				{item["parameters"], location + "#/paths" + step(path) + "/parameters"},
				{stated["parameters"], location + "#/paths" + step(path) + "/" + method + "/parameters"},
			} {
				for index, raw := range array(source.value) {
					parameter, err := resolve(document, raw)
					if err != nil {
						return nil, err
					}
					p := Parameter{
						Name:     text(parameter["name"]),
						In:       text(parameter["in"]),
						Required: parameter["required"] == true,
						Schema:   object(parameter["schema"]),
						Style:    text(parameter["style"]),
					}
					p.Explode = p.In == "query" && (p.Style == "" || p.Style == "form")
					if explode, stated := parameter["explode"].(bool); stated {
						p.Explode = explode
					}
					if p.Name == "" || p.In == "" || p.Schema == nil {
						return nil, fmt.Errorf("%s: malformed parameter at %s/%d", op.ID, source.location, index)
					}
					parameters[p.In+"\x00"+p.Name] = p
				}
			}
			for _, key := range slices.Sorted(maps.Keys(parameters)) {
				op.Parameters = append(op.Parameters, parameters[key])
			}
			if raw, present := stated["requestBody"]; present {
				body, err := resolve(document, raw)
				if err != nil {
					return nil, err
				}
				op.BodyRequired = body["required"] == true
				content := object(body["content"])
				media := slices.Sorted(maps.Keys(content))
				if slices.Contains(media, "application/json") {
					media = append([]string{"application/json"}, slices.DeleteFunc(media, func(s string) bool { return s == "application/json" })...)
				}
				if len(media) == 0 {
					return nil, fmt.Errorf("%s: requestBody states no media type", op.ID)
				}
				for _, kind := range media {
					copy := op
					copy.MediaType, copy.Body = kind, object(object(content[kind])["schema"])
					if copy.Body == nil {
						return nil, fmt.Errorf("%s: %s states no request schema", op.ID, kind)
					}
					operations = append(operations, copy)
				}
			} else if slices.ContainsFunc(op.Parameters, func(p Parameter) bool { return p.Required }) {
				operations = append(operations, op)
			}
		}
	}
	return operations, nil
}

// addressed is op with the wire names of its required parameters, and seed with their values. Only a whole request
// keeps the parameters that a request may leave out.
func (op Operation) addressed(seed Sample, whole bool) (Operation, Sample, error) {
	base := cloneSample(seed)
	parsed, err := url.Parse(base.Target)
	if err != nil {
		return op, Sample{}, err
	}
	query := url.Values{}
	if whole {
		query = parsed.Query()
	}
	header := base.Header.Clone()
	if header == nil {
		header = http.Header{}
	}
	op.Parameters = slices.Clone(op.Parameters)
	for index, p := range op.Parameters {
		if !p.Required || p.In == "path" {
			if p.In == "header" && !whole {
				header.Del(p.Name)
			}
			continue
		}
		var sample any
		switch p.In {
		case "query":
			sample = wireParameterSample(p, parsed.Query())
		case "header":
			sample = parameterSample(p, header.Values(p.Name))
		default:
			return op, Sample{}, fmt.Errorf("%s: required %s parameter %s has no wire serializer", op.ID, p.In, p.Name)
		}
		// An array parameter of no item is not on the wire, so the smallest request names one.
		w := walk{document: op.document, active: map[string]int{}, whole: whole || schemaType(p.Schema) == "array", valid: op.validSchema}
		values, err := w.build(p.Schema, sample, []string{p.In, p.Name})
		if err != nil {
			return op, Sample{}, fmt.Errorf("%s /%s/%s: %w", op.ID, p.In, p.Name, err)
		}
		if err := op.validSchema(p.Schema, values[0].value); err != nil {
			return op, Sample{}, fmt.Errorf("%s /%s/%s: generated parameter: %w", op.ID, p.In, p.Name, err)
		}
		encoded, err := parameterValues(p, values[0].value)
		if err != nil {
			return op, Sample{}, fmt.Errorf("%s: %w", op.ID, err)
		}
		p.encodedNames = slices.Sorted(maps.Keys(encoded))
		op.Parameters[index] = p
		for name, words := range encoded {
			if p.In == "query" {
				query[name] = words
			} else {
				header[name] = words
			}
		}
	}
	parsed.RawQuery = query.Encode()
	base.Target, base.Header = parsed.String(), header
	return op, base, nil
}

// Forms returns the minimal request and a smallest witness of each object, item and union arm.
func (op Operation) Forms(seed Sample) ([]Form, error) {
	exemplar, wire, err := decodeBody(seed, op.MediaType)
	if err != nil {
		return nil, fmt.Errorf("%s: decode admitted fixture: %w", op.ID, err)
	}
	if stated, held := exemplar.(map[string]any); held || exemplar == nil {
		whole := map[string]any{}
		maps.Copy(whole, seed.Members)
		maps.Copy(whole, stated)
		exemplar = whole
	}
	if op.Body != nil {
		wire.populateBinaryFiles(op.document, op.Body)
	}
	op, base, err := op.addressed(seed, false)
	if err != nil {
		return nil, err
	}
	if op.Body == nil {
		base.Body, base.Type = nil, ""
		form, err := op.form("minimal", base, shape{}, bodyWire{})
		return []Form{form}, err
	}
	seedPath := pathValues(op.Path, base.Target)
	var shapes []shape
	for _, expand := range []bool{false, true} {
		w := walk{document: op.document, active: map[string]int{}, expand: expand, valid: op.validSchema, seedPath: seedPath}
		built, err := w.build(op.Body, exemplar, nil)
		if err != nil {
			return nil, fmt.Errorf("%s /body: %w", op.ID, err)
		}
		if !expand && len(built) > 0 {
			built[0].minimal = true
		}
		shapes = append(shapes, built...)
	}
	seen := map[string]bool{}
	var forms []Form
	if !op.BodyRequired {
		absent := cloneSample(base)
		absent.Body, absent.Type = nil, ""
		form, err := op.form("absent body", absent, shape{}, bodyWire{})
		if err != nil {
			return nil, err
		}
		if len(shapes) > 0 {
			presentSample, err := op.applyShapeSample(base, shapes[0], wire)
			if err != nil {
				return nil, err
			}
			form.Omitted = []OmittedMember{{Pointer: "/body", Sample: presentSample}}
		}
		forms = append(forms, form)
	}
	for _, built := range shapes {
		nameByKind(built.value, seed.Kinds)
		if err := op.validSchema(op.Body, built.value); err != nil {
			return nil, fmt.Errorf("%s /body: generated request does not satisfy served schema: %w", op.ID, err)
		}
		identity := shapeIdentity(built)
		if seen[identity] {
			continue
		}
		seen[identity] = true
		name := "minimal"
		if !built.minimal && len(built.choices) > 0 {
			name = "present " + strings.Join(built.choices, " ")
		}
		sample, err := op.applyShapeSample(base, built, wire)
		if err != nil {
			return nil, err
		}
		form, err := op.form(name, sample, built, wire)
		if err != nil {
			return nil, err
		}
		forms = append(forms, form)
	}
	return forms, nil
}

// wholeForm is the name of the form that Whole makes.
const wholeForm = "whole"

// Whole is the admitted request as its caller sends it, with the members and parameters that a request may leave
// out, for an operation whose handler refuses each of its smallest requests for a rule that no schema states.
func (op Operation) Whole(seed Sample) (Form, error) {
	exemplar, wire, err := decodeBody(seed, op.MediaType)
	if err != nil {
		return Form{}, fmt.Errorf("%s: decode admitted fixture: %w", op.ID, err)
	}
	op, base, err := op.addressed(seed, true)
	if err != nil {
		return Form{}, err
	}
	if op.Body == nil || exemplar == nil {
		base.Body, base.Type = nil, ""
		return op.form(wholeForm, base, shape{}, bodyWire{})
	}
	wire.populateBinaryFiles(op.document, op.Body)
	if err := op.validSchema(op.Body, exemplar); err != nil {
		return Form{}, fmt.Errorf("%s /body: the admitted request does not satisfy the served schema: %w", op.ID, err)
	}
	w := walk{document: op.document, active: map[string]int{}, whole: true, valid: op.validSchema, seedPath: pathValues(op.Path, base.Target)}
	built, err := w.build(op.Body, exemplar, nil)
	if err != nil {
		return Form{}, fmt.Errorf("%s /body: %w", op.ID, err)
	}
	sample, err := wire.encode(base, exemplar)
	if err != nil {
		return Form{}, err
	}
	return op.form(wholeForm, sample, shape{value: exemplar, objects: built[0].objects}, wire)
}

func (op Operation) applyShapeSample(base Sample, built shape, wire bodyWire) (Sample, error) {
	targeted := cloneSample(base)
	for name, val := range built.pathValues {
		targeted.Target = replacePathValue(op.Path, targeted.Target, name, val)
		if id := base.Kinds[val]; name == "kind" && id != "" {
			targeted.Target = replacePathValue(op.Path, targeted.Target, "id", id)
		}
	}
	return wire.encode(targeted, built.value)
}

// nameByKind gives each object of value that states a kind and an id the id of a record of that kind.
func nameByKind(value any, kinds map[string]string) {
	switch stated := value.(type) {
	case map[string]any:
		if id := kinds[text(stated["kind"])]; id != "" && stated["id"] != nil {
			stated["id"] = id
		}
		for _, member := range stated {
			nameByKind(member, kinds)
		}
	case []any:
		for _, item := range stated {
			nameByKind(item, kinds)
		}
	}
}

type validator struct {
	mu       sync.RWMutex
	compiled map[string]*jsonschema.Schema
}

func (op Operation) validSchema(raw schema, value any) error {
	key := string(marshal(raw))
	op.validator.mu.RLock()
	compiled := op.validator.compiled[key]
	op.validator.mu.RUnlock()
	if compiled != nil {
		return compiled.Validate(value)
	}
	document := maps.Clone(op.document)
	document["allOf"] = []any{raw}
	compiler := jsonschema.NewCompiler()
	compiler.DefaultDraft(jsonschema.Draft2020)
	const location = "https://required-members.invalid/witness.json"
	if err := compiler.AddResource(location, document); err != nil {
		return err
	}
	compiled, err := compiler.Compile(location)
	if err != nil {
		return err
	}
	op.validator.mu.Lock()
	op.validator.compiled[key] = compiled
	op.validator.mu.Unlock()
	return compiled.Validate(value)
}

func (op Operation) form(name string, sample Sample, built shape, wire bodyWire) (Form, error) {
	form := Form{Name: name, Sample: sample, left: built.omitted, restore: func(members ...omittedCandidate) (Sample, error) {
		value := cloneValue(built.value)
		for _, omitted := range members {
			atObject(value, omitted.parent)[omitted.name] = cloneValue(omitted.value)
		}
		return wire.encode(sample, value)
	}}
	for _, omitted := range built.omitted {
		restored, err := form.restore(omitted)
		if err != nil {
			return Form{}, err
		}
		form.Omitted = append(form.Omitted, OmittedMember{Pointer: omitted.pointer, Sample: restored})
	}
	for _, p := range op.Parameters {
		if !p.Required || p.In == "path" {
			continue
		}
		changed := cloneSample(sample)
		if p.In == "query" {
			target, err := url.Parse(changed.Target)
			if err != nil {
				return Form{}, err
			}
			query := target.Query()
			for _, name := range p.encodedNames {
				query.Del(name)
			}
			target.RawQuery = query.Encode()
			changed.Target = target.String()
		} else {
			changed.Header.Del(p.Name)
		}
		form.Mutations = append(form.Mutations, Mutation{Kind: Missing, Pointer: "/" + p.In + step(p.Name), Sample: changed})
	}
	if op.BodyRequired && len(sample.Body) > 0 {
		changed := cloneSample(sample)
		changed.Body = nil
		form.Mutations = append(form.Mutations, Mutation{Kind: Missing, Pointer: "/body", Sample: changed})
	}
	for _, place := range built.objects {
		for _, member := range place.required {
			value := cloneValue(built.value)
			delete(atObject(value, place.path), member)
			if op.validSchema(op.Body, value) == nil {
				continue
			}
			changed, err := wire.encode(sample, value)
			if err != nil {
				return Form{}, err
			}
			form.Mutations = append(form.Mutations, Mutation{
				Kind:    Missing,
				Pointer: "/body" + pointer(append(slices.Clone(place.path), member)),
				Sample:  changed,
			})
		}
		member := "zz_required_members_unknown"
		for slices.Contains(place.properties, member) {
			member += "_"
		}
		value := cloneValue(built.value)
		atObject(value, place.path)[member] = map[string]any{"deep": []any{json.Number("1")}}
		changed, err := wire.encode(sample, value)
		if err != nil {
			return Form{}, err
		}
		form.Mutations = append(form.Mutations, Mutation{
			Kind:    Unknown,
			Pointer: "/body" + pointer(append(slices.Clone(place.path), member)),
			Sample:  changed,
		})
	}
	slices.SortFunc(form.Mutations, func(a, b Mutation) int {
		return strings.Compare(string(a.Kind)+a.Pointer, string(b.Kind)+b.Pointer)
	})
	return form, nil
}

func resolve(document schema, raw any) (schema, error) {
	if allowed, boolean := raw.(bool); boolean {
		if allowed {
			return schema{}, nil
		}
		return schema{"not": schema{}}, nil
	}
	s, ok := raw.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("schema or OpenAPI reference is not an object: %v", raw)
	}
	seen := map[string]bool{}
	for text(s["$ref"]) != "" {
		ref := text(s["$ref"])
		if seen[ref] {
			return nil, fmt.Errorf("reference-only cycle at %s", ref)
		}
		seen[ref] = true
		if !strings.HasPrefix(ref, "#/") {
			return nil, fmt.Errorf("external reference %s has no served witness", ref)
		}
		var value any = document
		for _, part := range strings.Split(strings.TrimPrefix(ref, "#/"), "/") {
			name := strings.NewReplacer("~1", "/", "~0", "~").Replace(part)
			value = object(value)[name]
		}
		next, ok := value.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("unresolved served reference %s", ref)
		}
		siblings := maps.Clone(s)
		delete(siblings, "$ref")
		var err error
		s, err = intersect(next, siblings)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", ref, err)
		}
	}
	return s, nil
}

func intersect(left, right schema) (schema, error) {
	out := maps.Clone(left)
	if out == nil {
		out = schema{}
	}
	for key, value := range right {
		prior, held := out[key]
		if !held || sameValue(prior, value) {
			out[key] = value
			continue
		}
		switch key {
		case "properties", "patternProperties":
			properties := maps.Clone(object(prior))
			if properties == nil {
				properties = schema{}
			}
			for name, child := range object(value) {
				if old, held := properties[name]; held {
					properties[name] = schema{"allOf": []any{old, child}}
				} else {
					properties[name] = child
				}
			}
			out[key] = properties
		case "required":
			names := append(stringArray(prior), stringArray(value)...)
			slices.Sort(names)
			out[key] = slices.Compact(names)
		case "type":
			asTypes := func(raw any) []string {
				if name, ok := raw.(string); ok {
					return []string{name}
				}
				return stringArray(raw)
			}
			var common []string
			for _, a := range asTypes(prior) {
				for _, b := range asTypes(value) {
					switch {
					case a == b:
						common = append(common, a)
					case a == "integer" && b == "number", a == "number" && b == "integer":
						common = append(common, "integer")
					}
				}
			}
			slices.Sort(common)
			common = slices.Compact(common)
			if len(common) == 0 {
				return nil, fmt.Errorf("types %v and %v do not intersect", prior, value)
			}
			out[key] = common
		case "enum":
			var common []any
			for _, a := range array(prior) {
				if slices.ContainsFunc(array(value), func(b any) bool { return sameValue(a, b) }) {
					common = append(common, a)
				}
			}
			if len(common) == 0 {
				return nil, fmt.Errorf("enumerations have no common value")
			}
			out[key] = common
		case "minimum", "exclusiveMinimum", "minLength", "minItems", "minProperties":
			out[key] = max(number(prior), number(value))
		case "maximum", "exclusiveMaximum", "maxLength", "maxItems", "maxProperties":
			out[key] = min(number(prior), number(value))
		case "allOf":
			out[key] = append(slices.Clone(array(prior)), array(value)...)
		case "additionalProperties", "unevaluatedProperties":
			if prior == false || value == false {
				out[key] = false
			} else if prior == true {
				out[key] = value
			} else if value != true {
				out[key] = schema{"allOf": []any{prior, value}}
			}
		case "description", "title", "$schema", "examples", "example", "default", "discriminator", "x-discriminator":
			out[key] = value
		default:
			if strings.HasPrefix(key, "x-") {
				out[key] = value
				continue
			}
			return nil, fmt.Errorf("cannot inhabit intersected %s constraints: %v and %v", key, prior, value)
		}
	}
	return out, nil
}

func scalar(s schema, sample any) (any, error) {
	if value, held := s["const"]; held {
		return value, nil
	}
	if enum := array(s["enum"]); len(enum) > 0 {
		for _, v := range enum {
			if bytes.Equal(marshal(v), marshal(sample)) {
				return sample, nil
			}
		}
		return enum[0], nil
	}
	kind := schemaType(s)
	if sample != nil && primitiveMatches(kind, sample) {
		return sample, nil
	}
	if value, held := s["example"]; held {
		return value, nil
	}
	if examples := array(s["examples"]); len(examples) > 0 {
		return examples[0], nil
	}
	if value, held := s["default"]; held {
		return value, nil
	}
	switch kind {
	case "null":
		return nil, nil
	case "boolean":
		return false, nil
	case "integer", "number":
		n := max(0.0, number(s["minimum"]))
		if bound, held := s["exclusiveMinimum"]; held {
			n = max(n, number(bound)+1)
		}
		if multiple := number(s["multipleOf"]); multiple > 0 {
			n = math.Ceil(n/multiple) * multiple
		}
		if kind == "integer" {
			n = math.Ceil(n)
		}
		return json.Number(strconv.FormatFloat(n, 'f', -1, 64)), nil
	case "string", "":
		value := "x"
		switch text(s["format"]) {
		case "uuid":
			value = "12345678-1234-4234-8234-123456789abc"
		case "date-time":
			value = "2026-12-01T00:00:00Z"
		case "date":
			value = "2026-12-01"
		case "time":
			value = "00:00:00Z"
		case "email", "idn-email":
			value = "alice@example.com"
		case "uri", "uri-reference", "url":
			value = "https://example.com/"
		case "hostname":
			value = "example.com"
		case "ipv4":
			value = "127.0.0.1"
		case "ipv6":
			value = "::1"
		case "byte":
			value = base64.StdEncoding.EncodeToString([]byte("x"))
		}
		if pattern := text(s["pattern"]); pattern != "" {
			parsed, err := syntax.Parse(pattern, syntax.Perl)
			if err != nil {
				return nil, err
			}
			value, err = patternWitness(parsed)
			if err != nil {
				return nil, err
			}
			if !regexp.MustCompile(pattern).MatchString(value) {
				return nil, fmt.Errorf("pattern %s has no generated witness", pattern)
			}
		}
		for len([]rune(value)) < integer(s["minLength"]) {
			value += "x"
		}
		return value, nil
	}
	return nil, fmt.Errorf("no scalar witness for type %q", kind)
}

func patternWitness(re *syntax.Regexp) (string, error) {
	switch re.Op {
	case syntax.OpEmptyMatch, syntax.OpBeginLine, syntax.OpEndLine, syntax.OpBeginText, syntax.OpEndText, syntax.OpWordBoundary, syntax.OpNoWordBoundary:
		return "", nil
	case syntax.OpLiteral:
		return string(re.Rune), nil
	case syntax.OpCharClass:
		if len(re.Rune) > 0 {
			return string(re.Rune[0]), nil
		}
	case syntax.OpAnyChar, syntax.OpAnyCharNotNL:
		return "x", nil
	case syntax.OpCapture:
		return patternWitness(re.Sub[0])
	case syntax.OpQuest, syntax.OpStar:
		return "", nil
	case syntax.OpPlus:
		return patternWitness(re.Sub[0])
	case syntax.OpRepeat:
		value, err := patternWitness(re.Sub[0])
		return strings.Repeat(value, re.Min), err
	case syntax.OpAlternate:
		return patternWitness(re.Sub[0])
	case syntax.OpConcat:
		var out strings.Builder
		for _, child := range re.Sub {
			value, err := patternWitness(child)
			if err != nil {
				return "", err
			}
			out.WriteString(value)
		}
		return out.String(), nil
	}
	return "", fmt.Errorf("unsupported regular expression form %s", re.Op)
}

func parameterSample(p Parameter, values []string) any {
	if len(values) == 0 {
		return nil
	}
	if schemaType(p.Schema) == "array" {
		parts := values
		if !p.Explode {
			parts = strings.Split(values[0], ",")
		}
		out := make([]any, len(parts))
		for i, v := range parts {
			out[i] = parameterSample(Parameter{Schema: object(p.Schema["items"])}, []string{v})
		}
		return out
	}
	switch schemaType(p.Schema) {
	case "integer", "number":
		return json.Number(values[0])
	case "boolean":
		v, _ := strconv.ParseBool(values[0])
		return v
	}
	return values[0]
}

func pathValues(pattern, target string) map[string]string {
	path, _, _ := strings.Cut(target, "?")
	values := strings.Split(path, "/")
	named := map[string]string{}
	for at, segment := range strings.Split(pattern, "/") {
		name, wildcard := strings.CutPrefix(segment, "{")
		if !wildcard || at >= len(values) {
			continue
		}
		name = strings.TrimSuffix(name, "}")
		value := values[at]
		if rest, ok := strings.CutSuffix(name, "..."); ok {
			name, value = rest, strings.Join(values[at:], "/")
		}
		if unescaped, err := url.PathUnescape(value); err == nil {
			named[name] = unescaped
		}
	}
	return named
}

func replacePathValue(pattern, target, name, replacement string) string {
	path, query, hasQuery := strings.Cut(target, "?")
	values := strings.Split(path, "/")
	segments := strings.Split(pattern, "/")
	for at, segment := range segments {
		if segment == "{"+name+"}" && at < len(values) {
			values[at] = url.PathEscape(replacement)
			break
		}
	}
	rebuilt := strings.Join(values, "/")
	if hasQuery {
		return rebuilt + "?" + query
	}
	return rebuilt
}

func scalarText(value any) string {
	if s, ok := value.(string); ok {
		return s
	}
	return string(marshal(value))
}

func primitiveMatches(kind string, value any) bool {
	switch value.(type) {
	case string:
		return kind == "string" || kind == ""
	case json.Number, float64:
		return kind == "integer" || kind == "number"
	case bool:
		return kind == "boolean"
	}
	return false
}

func schemaType(s schema) string {
	if t, ok := s["type"].(string); ok {
		return t
	}
	for _, t := range array(s["type"]) {
		if text(t) != "null" {
			return text(t)
		}
	}
	if s["properties"] != nil {
		return "object"
	}
	if s["items"] != nil {
		return "array"
	}
	return ""
}

func object(value any) schema { s, _ := value.(map[string]any); return s }

func array(value any) []any {
	if values, ok := value.([]string); ok {
		out := make([]any, len(values))
		for i, v := range values {
			out[i] = v
		}
		return out
	}
	values, _ := value.([]any)
	return values
}

func text(value any) string { s, _ := value.(string); return s }

func stringArray(value any) []string {
	var out []string
	for _, v := range array(value) {
		out = append(out, text(v))
	}
	return out
}

func number(value any) float64 {
	switch n := value.(type) {
	case json.Number:
		v, _ := n.Float64()
		return v
	case float64:
		return n
	case int:
		return float64(n)
	}
	return 0
}

func integer(value any) int { return int(number(value)) }

func step(name string) string {
	return "/" + strings.NewReplacer("~", "~0", "/", "~1").Replace(name)
}

func pointer(path []string) string {
	var out strings.Builder
	for _, name := range path {
		out.WriteString(step(name))
	}
	return out.String()
}

func marshal(value any) []byte {
	data, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	return data
}

func cloneValue(value any) any {
	var out any
	decoder := json.NewDecoder(bytes.NewReader(marshal(value)))
	decoder.UseNumber()
	if err := decoder.Decode(&out); err != nil {
		panic(err)
	}
	return out
}

func cloneSample(sample Sample) Sample {
	sample.Header = sample.Header.Clone()
	sample.Body = bytes.Clone(sample.Body)
	return sample
}

func atObject(value any, path []string) map[string]any {
	for _, name := range path {
		switch node := value.(type) {
		case map[string]any:
			value = node[name]
		case []any:
			index, err := strconv.Atoi(name)
			if err != nil {
				panic(err)
			}
			value = node[index]
		default:
			panic("request shape does not contain " + pointer(path))
		}
	}
	return value.(map[string]any)
}
