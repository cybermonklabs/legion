package changeplan

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/going/question"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
)

const (
	indexGroup = "index"
	groupRunes = 360
	readPage   = 50
	daysBack   = 7
	shapeNames = 14
	usersPath  = "/api/v2/users"
	usersRead  = 200

	peoplePages = 25
	eachOne     = "each of these"
)

const readsHeld = "None of these: what `read` holds already answers `request`, or no read of these kinds gives what it asks."

var codeSetKeys = []string{"limit", "offset", "session"}

type decider interface {
	Decide(ctx context.Context, state json.RawMessage, questions map[string]agentloop.Question) (map[string]agentloop.Decision, error)
}

type reader interface {
	Issue(ctx context.Context, key string) (Issue, bool, error)
	People(ctx context.Context) (people []Person, everyone bool, err error)
	Projects(ctx context.Context) (projects []string, whole bool, err error)
	Read(ctx context.Context, path string, query url.Values) (json.RawMessage, bool, error)
	Decide(ctx context.Context, state json.RawMessage, questions map[string]agentloop.Question) (map[string]agentloop.Decision, error)
}

type answerSource struct{ question.ReadSource }

func (s answerSource) Issue(ctx context.Context, key string) (Issue, bool, error) {
	title, found, err := s.ReadSource.Issue(ctx, key)
	project, _, _ := strings.Cut(key, "-")
	return Issue{Key: key, Project: project, Title: title}, found, err
}

func (s answerSource) People(ctx context.Context) ([]Person, bool, error) {
	return ReadPeople(ctx, readInto(s.Read))
}

func (s answerSource) Projects(context.Context) ([]string, bool, error) {
	projects, whole := s.ReadSource.Projects()
	return projects, whole, nil
}

// ReadPeople reads every page of the people of Dispatch through read (question.ReadList), up to
// peoplePages of usersRead, and whether it read them all.
func ReadPeople(ctx context.Context, read func(ctx context.Context, path string, into any) (bool, error)) ([]Person, bool, error) {
	users, whole, err := question.ReadList(ctx, read, question.PagedList[listedUser]{Path: usersPath, Limit: usersRead, Pages: peoplePages,
		Key: func(user listedUser) string { return strings.ToLower(user.Login) }})
	people := make([]Person, 0, len(users))
	for _, user := range users {
		person := Person{Email: user.Login}
		if user.Name != nil {
			person.Name = *user.Name
		}
		people = append(people, person)
	}
	return people, whole, err
}

type listedUser struct {
	Login string  `json:"login"`
	Name  *string `json:"name"`
}

func readInto(read func(ctx context.Context, path string, query url.Values) (json.RawMessage, bool, error)) func(ctx context.Context, at string, into any) (bool, error) {
	return func(ctx context.Context, at string, into any) (bool, error) {
		asked, err := url.Parse(at)
		if err != nil {
			return false, nil
		}
		raw, found, err := read(ctx, asked.Path, asked.Query())
		if err != nil || !found {
			return false, err
		}
		return json.Unmarshal(raw, into) == nil, nil
	}
}

type reads struct {
	catalogue goingapi.Catalogue
	request   Request
}

// QuestionReads chooses and fills, for the question request asks, the reads of catalogue that its
// answer makes beside its own.
func QuestionReads(catalogue goingapi.Catalogue, request Request) question.Reads {
	return reads{catalogue: catalogue, request: request}
}

func (r reads) Catalogue() goingapi.Catalogue { return r.catalogue }

func readGroups(catalogue goingapi.Catalogue) map[string][]goingapi.Operation {
	groups := map[string][]goingapi.Operation{}
	for _, operation := range catalogue.Operations() {
		if !operation.Writes() {
			group := cmp.Or(operation.Group, indexGroup)
			groups[group] = append(groups[group], operation)
		}
	}
	return groups
}

func (r reads) Groups(covered string) map[string]string {
	options := map[string]string{question.NoRead: covered}
	for group, operations := range readGroups(r.catalogue) {
		says := make([]string, 0, len(operations))
		for _, operation := range operations {
			says = append(says, operation.Says())
		}
		said := "Reads of " + group + ": " + strings.Join(says, "; ") + "."
		if runes := []rune(said); len(runes) > groupRunes {
			said = string(runes[:groupRunes]) + "…"
		}
		options[group] = said
	}
	return options
}

func (r reads) Choose(ctx context.Context, source question.ReadSource, group agentloop.Decision, held string, left []string) (string, error) {
	groups := readGroups(r.catalogue)
	if _, known := groups[group.Choice]; !known {
		return "", nil
	}
	words, _, _ := r.request.whole()
	page := going.Page{Path: r.request.Path, Project: r.request.Project, Issue: r.request.Issue, Block: r.request.Block, Session: r.request.Session}
	state, err := json.Marshal(map[string]string{"request": words, "page": page.Words(), "read": held})
	if err != nil {
		return "", err
	}
	c := chooser{ctx: ctx, source: source, state: state, groups: groups}
	var offered []goingapi.Operation
	for _, name := range c.weighed(group) {
		for _, operation := range groups[name] {
			if !slices.Contains(left, operation.Name) {
				offered = append(offered, operation)
			}
		}
	}
	if len(offered) == 0 {
		return "", nil
	}
	found, err := c.decide(map[string]agentloop.Question{
		"route": choice(readOptions(r.catalogue, offered), "%sWhich of these reads of Dispatch gives what `request` asks, beyond what `read` already holds?", askedOn),
	})
	if err != nil {
		return "", err
	}
	route := found.pick("route")
	if route == noRoute || chosenLikelihood(found["route"]) < routeFloor {
		return "", nil
	}
	return route, nil
}

func readOptions(catalogue goingapi.Catalogue, operations []goingapi.Operation) map[string]string {
	options := map[string]string{noRoute: readsHeld}
	for _, operation := range operations {
		said := summary(operation)
		if names := answerNames(catalogue, operation.Answer); len(names) != 0 {
			said += " Its answer holds " + strings.Join(names, ", ") + "."
		}
		options[operation.Name] = said
	}
	return options
}

func answerNames(catalogue goingapi.Catalogue, answer json.RawMessage) []string {
	var schema map[string]any
	if json.Unmarshal(answer, &schema) != nil {
		return nil
	}
	schema = catalogue.Schema(schema)
	properties, _ := schema["properties"].(map[string]any)
	if items, held := properties["items"].(map[string]any); held {
		schema = catalogue.Schema(items)
	}
	if items, held := schema["items"].(map[string]any); held {
		schema = catalogue.Schema(items)
	}
	properties, _ = schema["properties"].(map[string]any)
	names := slices.Sorted(maps.Keys(properties))
	return names[:min(len(names), shapeNames)]
}

func (r reads) Fill(ctx context.Context, source question.ReadSource, operation string, optional bool) (calls []goingapi.Call, why string, left []string, err error) {
	read, held := r.catalogue.Named(operation)
	if !held || read.Writes() {
		return nil, "", nil, fmt.Errorf("changeplan: %s is no read of the catalogue", operation)
	}
	request := r.request
	words, said, _ := request.whole()
	latest := issueKeys(request.Words)
	request.Words = words
	page := going.Page{Path: request.Path, Project: request.Project, Issue: request.Issue, Block: request.Block, Session: request.Session}
	state, err := json.Marshal(map[string]string{"request": words, "page": page.Words(), "read": read.Description})
	if err != nil {
		return nil, "", nil, err
	}
	f := &filler{ctx: ctx, source: answerSource{source}, catalogue: r.catalogue, operation: read, request: request, said: said, latest: latest, page: page,
		asks: chooser{ctx: ctx, source: source, state: state}, path: map[string]string{}, query: map[string]goingapi.QueryValues{}, body: map[string]any{},
		issues: map[string]*Issue{}, read: true, optional: optional, known: source.Known}
	err = f.fill()
	if err == nil {
		f.pageSize()
		calls, err = f.calls()
	}
	var asked askError
	if errors.As(err, &asked) {
		return nil, asked.question, f.left, nil
	}
	if err != nil {
		return nil, "", f.left, err
	}
	return calls, "", f.left, nil
}

func (f *filler) calls() ([]goingapi.Call, error) {
	if f.each == "" {
		call, err := f.call()
		return []goingapi.Call{call}, err
	}
	calls := make([]goingapi.Call, 0, len(f.eachOf))
	for _, value := range f.eachOf {
		f.path[f.each] = value
		call, err := f.call()
		if err != nil {
			return nil, err
		}
		calls = append(calls, call)
	}
	return calls, nil
}

func (f *filler) pageSize() {
	at := slices.IndexFunc(f.operation.Query, func(parameter goingapi.Parameter) bool { return parameter.Name == "limit" })
	if _, set := f.query["limit"]; at < 0 || set {
		return
	}
	size := readPage
	var schema map[string]any
	if json.Unmarshal(f.operation.Query[at].Schema, &schema) == nil {
		if most, held := schema["maximum"].(float64); held && int(most) < size {
			size = int(most)
		}
	}
	f.query["limit"] = goingapi.QueryValues{strconv.Itoa(max(size, 1))}
}

func codeSet(field field) bool { return field.query && slices.Contains(codeSetKeys, field.name) }

func (f *filler) wordsSaid(schema map[string]any) map[string]string {
	options := map[string]string{}
	add := func(value, meaning string) {
		if _, held := options[value]; !held && fits(schema, value) {
			options[value] = meaning
		}
	}
	switch format, _ := schema["format"].(string); format {
	case "date", "date-time":
		for _, day := range f.days() {
			value := day.text
			if format == "date-time" {
				value += "T00:00:00Z"
			}
			add(value, "The day "+day.text+", "+day.said+".")
		}
		return options
	}
	for _, span := range quoted(f.said) {
		add(span, "The words “"+span+"”, which `request` quotes.")
	}
	keys := issueKeys(f.said)
	if known, err := f.ofKnownProjects(keys); err == nil {
		keys = known
	}
	for _, key := range keys {
		add(key, "The issue key "+key+", which `request` names.")
	}
	for _, word := range labelWords(f.said) {
		add(word, "The word “"+word+"” of `request`.")
	}
	return options
}

type day struct{ text, said string }

func (f *filler) days() []day {
	now := f.request.Now
	if now.IsZero() {
		now = time.Now()
	}
	today := time.Date(now.UTC().Year(), now.UTC().Month(), now.UTC().Day(), 0, 0, 0, 0, time.UTC)
	var found []day
	add := func(at time.Time, said string) {
		text := at.Format(time.DateOnly)
		if !slices.ContainsFunc(found, func(held day) bool { return held.text == text }) {
			found = append(found, day{text: text, said: said})
		}
	}
	for _, text := range isoDate.FindAllString(f.said, -1) {
		if at, err := time.Parse(time.DateOnly, text); err == nil {
			add(at, "which `request` names")
		}
	}
	add(today, "today")
	add(today.AddDate(0, 0, -1), "yesterday")
	for back := 2; back <= daysBack; back++ {
		at := today.AddDate(0, 0, -back)
		add(at, fmt.Sprintf("last %s, %d days before today", at.Weekday(), back))
	}
	add(today.AddDate(0, 0, -14), "two weeks before today")
	add(today.AddDate(0, -1, 0), "a month before today")
	return found
}

func fits(schema map[string]any, value string) bool {
	runes := float64(len([]rune(value)))
	if least, held := schema["minLength"].(float64); held && runes < least {
		return false
	}
	if most, held := schema["maxLength"].(float64); held && runes > most {
		return false
	}
	pattern, held := schema["pattern"].(string)
	if !held {
		return true
	}
	compiled, err := regexp.Compile(pattern)
	return err == nil && compiled.MatchString(value)
}

func firstNumber(item map[string]any, keys []string) string {
	for _, key := range keys {
		if number, isNumber := item[key].(float64); key != "" && isNumber && number == float64(int64(number)) {
			return strconv.FormatInt(int64(number), 10)
		}
	}
	return ""
}
