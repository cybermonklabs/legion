//go:build testhooks

package issuelists_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	apiissues "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func TestIssueSummariesAreWrittenAsEncodingJSONWritesEveryField(t *testing.T) {
	t.Parallel()
	var filled [2]displaymodel.IssueSummary
	fillIssueSummaryJSONValue(t, reflect.ValueOf(&filled).Elem(), "issues", 0)
	east := time.Date(2026, 12, 11, 12, 34, 56, 123456789, time.FixedZone("east", 5*3600+30*60))
	west := time.Date(2026, 12, 10, 23, 59, 59, 987654321, time.FixedZone("west", -8*3600))
	zero := time.Time{}
	empty := ""
	for _, row := range []struct {
		name   string
		issues []displaymodel.IssueSummary
	}{
		{"every exported field", filled[:]},
		{"nil pointers and slices and omitted moves", []displaymodel.IssueSummary{{}}},
		{"empty slices", []displaymodel.IssueSummary{{
			Labels: []string{}, BlockedBy: []string{}, Advances: []model.IssueAdvance{},
			Components: model.IssueComponents{IDs: []string{}, Unknown: []string{}},
		}}},
		{"zero omitempty actor members and nonnil zero moved time", []displaymodel.IssueSummary{{
			MovedAt: &zero, MovedBy: &model.Actor{},
			CreatedBy: &model.Actor{
				Origin: &model.ActorOrigin{}, Act: &model.ActorAct{Scopes: []string{}},
				Owner: &empty, Service: &empty, Project: &empty,
			},
		}}},
		{"non-UTC times with nanoseconds", []displaymodel.IssueSummary{{
			CreatedAt: east, UpdatedAt: west, ClosedAt: &west, MovedAt: &east,
			Claim: &model.IssueClaim{At: west},
		}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			want, err := json.Marshal(row.issues)
			if err != nil {
				t.Fatalf("encoding/json: %v", err)
			}
			written := *apiissues.NewEntryJSONForTest(apiissues.EntryJSONFieldsForTest{Out: []byte{'['}})
			for index := range row.issues {
				if index > 0 {
					(*apiissues.EntryJSONOutForTest(&written)) = append((*apiissues.EntryJSONOutForTest(&written)), ',')
				}
				apiissues.WriteIssueSummaryJSONForTest(&written, &row.issues[index])
			}
			if got := append((*apiissues.EntryJSONOutForTest(&written)), ']'); apiissues.EntryJSONErrForTest(&written) != nil || !bytes.Equal(got, want) {
				t.Errorf("writeIssueSummaryJSON = %q (%v), want encoding/json's %q", got, apiissues.EntryJSONErrForTest(&written), want)
			}
		})
	}
}

const originMark = "where the agent works"

type namedAgent struct {
	name, kind, id, session, project, without string
	hidden, shown                             bool
}

func (agent namedAgent) fill(t *testing.T, value reflect.Value, member, path string) {
	t.Helper()
	if strings.Count(path, ".") > 32 {
		t.Fatalf("%s: recursive type needs an explicit finite fixture", path)
	}
	writesItself := reflect.PointerTo(value.Type()).Implements(reflect.TypeFor[json.Marshaler]())
	switch {
	case value.Kind() == reflect.Pointer:
		value.Set(reflect.New(value.Type().Elem()))
		agent.fill(t, value.Elem(), member, path)
	case value.Type() == reflect.TypeFor[time.Time]():
		fillIssueSummaryJSONValue(t, value, path, 0)
	case writesItself && value.Kind() == reflect.Slice && value.Type().Elem().Kind() == reflect.Uint8:
		value.SetBytes(agent.text(t, path))
	case value.Kind() == reflect.Interface && value.Type().NumMethod() == 0:
		value.Set(reflect.ValueOf(json.RawMessage(agent.text(t, path))))
	case writesItself:
		t.Fatalf("%s: say how %s, which writes its own JSON, can hold an agent", path, value.Type())
	case value.Kind() == reflect.Struct:
		for index := range value.NumField() {
			field := value.Type().Field(index)
			name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
			if !field.IsExported() || name == "-" || name != "" && name == agent.without {
				continue
			}
			agent.fill(t, value.Field(index), name, path+"."+field.Name)
		}
	case value.Kind() == reflect.Slice:
		value.Set(reflect.MakeSlice(value.Type(), 2, 2))
		for index := range value.Len() {
			agent.fill(t, value.Index(index), member, fmt.Sprintf("%s[%d]", path, index))
		}
	case value.Kind() == reflect.Array:
		for index := range value.Len() {
			agent.fill(t, value.Index(index), member, fmt.Sprintf("%s[%d]", path, index))
		}
	case value.Kind() == reflect.Map:
		key, entry := reflect.New(value.Type().Key()).Elem(), reflect.New(value.Type().Elem()).Elem()
		agent.fill(t, key, "", path+".key")
		agent.fill(t, entry, member, path+".value")
		value.Set(reflect.MakeMap(value.Type()))
		value.SetMapIndex(key, entry)
	case value.Kind() == reflect.String:
		value.SetString(agent.word(member, path))
	default:
		fillIssueSummaryJSONValue(t, value, path, 0)
	}
}

func (agent namedAgent) word(member, path string) string {
	switch member {
	case "kind":
		return agent.kind
	case "id":
		if !strings.Contains(path, ".Advances[") {
			return agent.id
		}
	case "session":
		return agent.session
	case "project":
		return agent.project
	}
	if strings.Contains(path, ".Origin.") {
		return originMark + ` "<&>" \ ` + path
	}
	return `"<&>" \ ` + path
}

func (agent namedAgent) text(t *testing.T, path string) []byte {
	t.Helper()
	var actor model.Actor
	agent.fill(t, reflect.ValueOf(&actor).Elem(), "", path+".JSON")
	encoded, err := json.Marshal(actor)
	if err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	return fmt.Appendf(nil, `{ "type": "doc", "<by>": [ %s, null ], "answer": { "user": "bob", "act": { "session": %q, "title": %q, "run": "<&>%s" } } }`,
		encoded, agent.session, originMark, "\u2028")
}

func TestAListedIssueLosesTheOriginOfAHiddenAgentAtEveryPlaceThatCanHoldOne(t *testing.T) {
	t.Parallel()
	const (
		hiddenAgent = "session-of-quarry-0001"
		seenAgent   = "session-of-lighthouse-0001"
		reader      = "session-of-reader-0001"
		daemon      = contracts.LegionDaemonSessionPrefix + "PRIV"
	)
	viewer := model.Viewer{Session: reader, Open: true, AnyPrivate: true, Sees: []string{"OPEN"}}
	seen := map[string]bool{hiddenAgent: false, seenAgent: true}
	agents := []namedAgent{
		{name: "a hidden agent", kind: "session", id: hiddenAgent, session: hiddenAgent, project: "OPEN", hidden: true},
		{name: "a hidden agent that gives no origin", kind: "session", id: hiddenAgent, session: hiddenAgent, project: "OPEN", without: "origin", hidden: true},
		{name: "a hidden agent that gives no project", kind: "session", id: hiddenAgent, session: hiddenAgent, without: "project", hidden: true},
		{name: "a hidden agent through one that the reader sees", kind: "session", id: hiddenAgent, session: seenAgent, project: "OPEN"},
		{name: "an agent that the reader sees, through a hidden one", kind: "session", id: seenAgent, session: hiddenAgent, project: "OPEN"},
		{name: "an agent that the reader sees, in a hidden project", kind: "session", id: seenAgent, session: seenAgent, project: "PRIV"},
		{name: "an agent that the reader sees, through the daemon of a hidden project", kind: "session", id: seenAgent, session: daemon, project: "OPEN", hidden: true},
		{name: "the daemon of a hidden project", kind: "session", id: daemon, session: daemon, project: "PRIV", hidden: true},
		{name: "a person through the daemon of a hidden project", kind: "user", id: "alice", session: daemon, project: "OPEN", hidden: true},
		{name: "an agent that the reader sees", kind: "session", id: seenAgent, session: seenAgent, project: "OPEN", shown: true},
		{name: "the reader", kind: "session", id: reader, session: reader, project: "PRIV", shown: true},
		{name: "a person through a hidden agent", kind: "user", id: "alice", session: hiddenAgent, project: "OPEN", hidden: true},
		{name: "a person through an agent that the reader sees", kind: "user", id: "alice", session: seenAgent, project: "OPEN", shown: true},
		{name: "a person", kind: "user", id: "alice", project: "PRIV", shown: true},
		{name: "Dispatch itself", kind: "system", id: "dispatch", project: "PRIV", shown: true},
	}
	issues := make([]displaymodel.IssueSummary, len(agents))
	for index, agent := range agents {
		agent.fill(t, reflect.ValueOf(&issues[index]).Elem(), "", "issue")
	}
	encode := func(origins *core.StreamOrigins, issues []displaymodel.IssueSummary) []byte {
		t.Helper()
		encoded, err := apiissues.EncodeIssuesForTest(t.Context(), origins, issues)
		if err != nil {
			t.Fatal(err)
		}
		return encoded
	}
	rows := func(encoded []byte) (each []json.RawMessage) {
		t.Helper()
		if err := json.Unmarshal(encoded, &each); err != nil || len(each) != len(agents) {
			t.Fatalf("%d issues (%v), want %d: %s", len(each), err, len(agents), encoded)
		}
		return each
	}

	whole := encode(nil, issues)
	named, err := contracts.FindDispatchAgents(whole)
	if err != nil {
		t.Fatal(err)
	}
	want := named.HideOrigins(core.AgentsHiddenFrom(viewer, seen), core.NamesDaemonTo(viewer))
	got := encode(core.NewStreamOriginsForTest(viewer, seen), issues)

	wholeRows, wantRows, gotRows := rows(whole), rows(want), rows(got)
	for index, agent := range agents {
		if !bytes.Equal(gotRows[index], wantRows[index]) {
			t.Errorf("%s: the issue is\n%s\nwant it as the cut of its text leaves it\n%s", agent.name, gotRows[index], wantRows[index])
		}
		if agent.hidden && bytes.Contains(wantRows[index], []byte(originMark)) {
			t.Errorf("%s: the cut of the text leaves an origin: %s", agent.name, wantRows[index])
		}
		if agent.shown && !bytes.Equal(wantRows[index], wholeRows[index]) {
			t.Errorf("%s: the cut of the text takes something out: %s", agent.name, wantRows[index])
		}
	}
	if !bytes.Equal(got, want) {
		t.Error("the encoded block differs from the cut of its text")
	}
	for _, named := range []string{`"kind":"session","id":"` + daemon, `"session":"` + daemon} {
		if bytes.Contains(got, []byte(named)) || !bytes.Contains(whole, []byte(named)) {
			t.Errorf("the encoded block names the daemon of a hidden project as %s, or its whole text does not", named)
		}
	}
}

func TestActorsAreWrittenAsEncodingJSONWritesEveryField(t *testing.T) {
	t.Parallel()
	var filled model.Actor
	fillIssueSummaryJSONValue(t, reflect.ValueOf(&filled).Elem(), "actor", 0)
	empty := ""
	for _, row := range []struct {
		name  string
		actor *model.Actor
	}{
		{"every exported field", &filled},
		{"nil actor", nil},
		{"zero actor", &model.Actor{}},
		{"empty origin", &model.Actor{Origin: &model.ActorOrigin{}}},
		{"empty act and nil scopes", &model.Actor{Act: &model.ActorAct{}}},
		{"empty act and empty scopes", &model.Actor{Act: &model.ActorAct{Scopes: []string{}}}},
		{"nonnull empty string pointers", &model.Actor{Owner: &empty, Service: &empty, Project: &empty}},
	} {
		t.Run(row.name, func(t *testing.T) {
			want, err := json.Marshal(row.actor)
			if err != nil {
				t.Fatalf("encoding/json: %v", err)
			}
			if got := apiissues.AppendActorJSONForTest(nil, row.actor); !bytes.Equal(got, want) {
				t.Errorf("appendActorJSON = %q, want encoding/json's %q", got, want)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestClonedActorsOwnEveryNestedReference(t *testing.T) {
	t.Parallel()
	var source model.Actor
	fillIssueSummaryJSONValue(t, reflect.ValueOf(&source).Elem(), "actor", 0)
	cloned := issuekit.CloneActorForTest(&source)
	if !reflect.DeepEqual(cloned, &source) {
		t.Fatalf("cloneActor = %#v, want a deep-equal copy of %#v", cloned, &source)
	}
	if issuekit.CloneActorForTest(nil) != nil {
		t.Error("cloneActor(nil) is nonnil")
	}

	type backingArray struct {
		start, end uintptr
		path       string
	}
	pointers := make(map[uintptr]string)
	var arrays []backingArray
	walkIssueSummaryJSONReferences(reflect.ValueOf(&source), "source", func(value reflect.Value, path string) {
		switch value.Kind() {
		case reflect.Pointer:
			pointers[value.Pointer()] = path
		case reflect.Map:
			pointers[uintptr(value.UnsafePointer())] = path
		case reflect.Slice:
			start := value.Pointer()
			arrays = append(arrays, backingArray{start, start + uintptr(value.Cap())*value.Type().Elem().Size(), path})
		}
	})
	walkIssueSummaryJSONReferences(reflect.ValueOf(cloned), "clone", func(value reflect.Value, path string) {
		switch value.Kind() {
		case reflect.Pointer:
			if original, ok := pointers[value.Pointer()]; ok {
				t.Errorf("%s shares its pointer with %s", path, original)
			}
		case reflect.Map:
			if original, ok := pointers[uintptr(value.UnsafePointer())]; ok {
				t.Errorf("%s shares its map with %s", path, original)
			}
		case reflect.Slice:
			start := value.Pointer()
			end := start + uintptr(value.Cap())*value.Type().Elem().Size()
			for _, original := range arrays {
				if start < original.end && original.start < end {
					t.Errorf("%s shares its slice backing array with %s", path, original.path)
				}
			}
		}
	})
	runtime.KeepAlive(&source)
}

func fillIssueSummaryJSONValue(t *testing.T, value reflect.Value, path string, depth int) {
	t.Helper()
	if depth > 32 {
		t.Fatalf("%s: recursive type needs an explicit finite fixture", path)
	}
	if value.Type() == reflect.TypeFor[time.Time]() {
		value.Set(reflect.ValueOf(time.Date(2026, 12, 11, 12, 34, 56, 123456789, time.FixedZone("east", 5*3600+30*60))))
		return
	}
	if value.Type() == reflect.TypeFor[displaymodel.DisplayTree]() {
		value.Set(reflect.ValueOf(displaymodel.DisplayTree(`{ "type": "doc", "content": [ { "type": "text", "text": "<>&` + "\u2028" + `" } ] }`)))
		return
	}
	switch value.Kind() {
	case reflect.Pointer:
		value.Set(reflect.New(value.Type().Elem()))
		fillIssueSummaryJSONValue(t, value.Elem(), path, depth+1)
	case reflect.Struct:
		for index := range value.NumField() {
			field := value.Type().Field(index)
			if field.IsExported() {
				fillIssueSummaryJSONValue(t, value.Field(index), path+"."+field.Name, depth+1)
			}
		}
	case reflect.Slice:
		value.Set(reflect.MakeSlice(value.Type(), 2, 2))
		for index := range value.Len() {
			fillIssueSummaryJSONValue(t, value.Index(index), fmt.Sprintf("%s[%d]", path, index), depth+1)
		}
	case reflect.Array:
		for index := range value.Len() {
			fillIssueSummaryJSONValue(t, value.Index(index), fmt.Sprintf("%s[%d]", path, index), depth+1)
		}
	case reflect.Map:
		value.Set(reflect.MakeMapWithSize(value.Type(), 2))
		for index := range 2 {
			key, entry := reflect.New(value.Type().Key()).Elem(), reflect.New(value.Type().Elem()).Elem()
			fillIssueSummaryJSONValue(t, key, fmt.Sprintf("%s.key[%d]", path, index), depth+1)
			fillIssueSummaryJSONValue(t, entry, fmt.Sprintf("%s.value[%d]", path, index), depth+1)
			value.SetMapIndex(key, entry)
		}
	case reflect.String:
		value.SetString(path + " quote\" backslash\\ <>&\u2028\x01\xff")
	case reflect.Bool:
		value.SetBool(true)
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		value.SetInt(37)
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		value.SetUint(41)
	case reflect.Float32, reflect.Float64:
		value.SetFloat(1.5)
	default:
		t.Fatalf("%s: add a nonzero fixture for %s", path, value.Type())
	}
}

func walkIssueSummaryJSONReferences(value reflect.Value, path string, visit func(reflect.Value, string)) {
	if value.Type() == reflect.TypeFor[time.Time]() {
		return
	}
	switch value.Kind() {
	case reflect.Pointer:
		if !value.IsNil() {
			visit(value, path)
			walkIssueSummaryJSONReferences(value.Elem(), path, visit)
		}
	case reflect.Struct:
		for index := range value.NumField() {
			field := value.Type().Field(index)
			if field.IsExported() {
				walkIssueSummaryJSONReferences(value.Field(index), path+"."+field.Name, visit)
			}
		}
	case reflect.Slice:
		if !value.IsNil() {
			visit(value, path)
		}
		for index := range value.Len() {
			walkIssueSummaryJSONReferences(value.Index(index), fmt.Sprintf("%s[%d]", path, index), visit)
		}
	case reflect.Array:
		for index := range value.Len() {
			walkIssueSummaryJSONReferences(value.Index(index), fmt.Sprintf("%s[%d]", path, index), visit)
		}
	case reflect.Map:
		if !value.IsNil() {
			visit(value, path)
			for iter := value.MapRange(); iter.Next(); {
				walkIssueSummaryJSONReferences(iter.Key(), path+".key", visit)
				walkIssueSummaryJSONReferences(iter.Value(), path+".value", visit)
			}
		}
	}
}
