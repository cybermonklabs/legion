package graphstore

import (
	"context"
	"encoding/json/jsontext"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type testNodeAttributes struct {
	Title string `json:"title"`
	Rank  int    `json:"rank"`
}

func (testNodeAttributes) HasSupertag(name string) bool { return name == KindSession }

func TestANodeWrittenFromAStructReadsBackEqual(t *testing.T) {
	database := storetest.Open(t)
	ctx := context.Background()
	node := Node{
		Kind: KindSession, ID: "typed-attributes", Supertag: KindSession,
		Visibility: VisibilityProject, State: StateLive,
		MadeAt: time.Now(), MadeBy: model.Actor{Kind: "system", ID: "test"},
	}
	want := testNodeAttributes{Title: "stored title", Rank: 3}
	node.Attributes = want
	writeNode(t, ctx, database, node)
	if got, held, err := ReadNode[testNodeAttributes](ctx, database.Pool, node.Kind, node.ID); err != nil || !held || got.Attributes != want {
		t.Fatalf("read the typed node: attributes %+v, held %t, err %v; want %+v", got.Attributes, held, err, want)
	}
	node.Kind, node.ID, node.Supertag = KindArtifact, "bare-attributes", SupertagDocument
	if _, _, err := WriteArms(1, []Node{node}, nil, nil); err == nil || !strings.Contains(err.Error(), node.Supertag) {
		t.Fatalf("encode a node with the wrong struct: %v, want an error naming %q", err, node.Supertag)
	}
	node.Attributes = nil
	arms, args, err := WriteArms(1, []Node{node}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, "with "+arms+" select 1", args...); err != nil {
		t.Fatal(err)
	}
	if got, held, err := ReadNode[NoAttributes](ctx, database.Pool, node.Kind, node.ID); err != nil || !held || got.Attributes != (NoAttributes{}) {
		t.Fatalf("read the bare node: attributes %+v, held %t, err %v; want an empty object", got.Attributes, held, err)
	}
	if _, _, err := ReadNode[testNodeAttributes](ctx, database.Pool, node.Kind, node.ID); err == nil || !strings.Contains(err.Error(), node.Supertag) {
		t.Fatalf("read a node with the wrong struct: %v, want an error naming %q", err, node.Supertag)
	}
}

func TestAgentInteractionProjectsOnlySourceAndConversation(t *testing.T) {
	t.Parallel()
	const runID = "58e54d37-5a7b-467a-92dd-d6df1b6db60d"
	const conversation = "3269d4ab-7ecf-4eaf-95bb-b0afc82062cb"
	at := time.Unix(1700000000, 0)
	wantAuthor := model.Actor{Kind: "user", ID: "alice@example.com", Proven: true}
	nodes, tuples := AgentInteractionFacts(AgentInteraction{
		ID: runID, Conversation: conversation, Project: "CORE", At: at,
		Author: AgentRunAuthor("Alice@Example.COM"),
	})
	if len(nodes) == 0 {
		t.Fatal("the run has no interaction node")
	}
	node := nodes[0]
	if node.ID != runID || node.Kind != KindInteraction || node.Project != "CORE" ||
		node.Visibility != VisibilityAuthor || node.State != StateLive ||
		node.MadeBy != wantAuthor || !node.MadeAt.Equal(at) || node.SourceEvent != NoEvent {
		t.Fatalf("run node: %+v, want a live, private interaction owned by %v", node, wantAuthor)
	}
	stored, err := encodeAttributes(node.Supertag, node.Attributes)
	if err != nil {
		t.Fatal(err)
	}
	var attrs InteractionAttributes
	if err := DecodeAttributes(stored, &attrs); err != nil {
		t.Fatal(err)
	}
	if attrs.Source != "going_runs" || attrs.Conversation != conversation {
		t.Fatalf("run attributes did not round-trip: %+v", attrs)
	}
	values, err := carriedValues(node.Supertag, node.Attributes)
	if err != nil || len(values) != 2 || values["source"] != "going_runs" || values["conversation"] != conversation {
		t.Fatalf("run node carries %+v (%v), want source and conversation alone", values, err)
	}
	var valueCount int
	var authored bool
	for _, tuple := range tuples {
		if tuple.FromKind != KindInteraction || tuple.FromID != runID {
			continue
		}
		if tuple.ToKind == KindValue {
			valueCount++
			if want, ok := values[tuple.Kind]; !ok || tuple.ToID != want {
				t.Errorf("unexpected run value tuple: %+v", tuple)
			}
			delete(values, tuple.Kind)
		}
		if tuple.Kind == TupleAuthoredBy && tuple.ToKind == KindPerson && tuple.ToID == wantAuthor.ID {
			authored = true
		}
	}
	if valueCount != 2 || len(values) != 0 || !authored {
		t.Fatalf("want both value tuples and a person author tuple, got %+v", tuples)
	}
}

func TestReadNodeRefusesAnUnknownAttribute(t *testing.T) {
	t.Run("typed node", func(t *testing.T) {
		requireAttributeRefusal[testNodeAttributes](t, KindSession, KindSession, `{"unknown_key":1}`, "unknown_key", false)
	})
	t.Run("artifact", func(t *testing.T) {
		requireAttributeRefusal[NoAttributes](t, KindArtifact, SupertagDocument, `{"x":1}`, "x", false)
	})
}

func TestAReadRefusesAnAttributeInAnotherCase(t *testing.T) {
	requireAttributeRefusal[testNodeAttributes](t, KindSession, KindSession, `{"Title":"x"}`, "Title", true)
}

func TestAReadRefusesARetypedAttribute(t *testing.T) {
	requireAttributeRefusal[testNodeAttributes](t, KindSession, KindSession, `{"rank":"3"}`, "rank", false)
}

func TestAReadRefusesANullAttribute(t *testing.T) {
	requireAttributeRefusal[testNodeAttributes](t, KindSession, KindSession, `{"title":null}`, "title", true)
}

type nestedTestAttribute struct {
	Label string `json:"label"`
}

type nestedTestNodeAttributes struct {
	Nested   nestedTestAttribute            `json:"nested"`
	ByName   map[string]nestedTestAttribute `json:"by_name"`
	Labels   [1]string                      `json:"labels"`
	Optional *nestedTestAttribute           `json:"optional"`
	List     []string                       `json:"list"`
	Flexible any                            `json:"flexible"`
	Custom   jsontext.Value                 `json:"custom"`
	When     time.Time                      `json:"when"`
}

func (nestedTestNodeAttributes) HasSupertag(name string) bool { return name == KindSession }

func TestAReadRefusesANestedNullAttribute(t *testing.T) {
	for _, c := range []struct {
		name, attributes, path string
	}{
		{"nested field", `{"nested":{"label":null}}`, "/nested/label"},
		{"map value", `{"by_name":{"a/b~":null}}`, "/by_name/a~1b~0"},
		{"field in map value", `{"by_name":{"a":{"label":null}}}`, "/by_name/a/label"},
		{"array element", `{"labels":[null]}`, "/labels/0"},
		{"field behind pointer", `{"optional":{"label":null}}`, "/optional/label"},
		{"slice element", `{"list":[null]}`, "/list/0"},
		{"null custom struct", `{"when":null}`, "/when"},
	} {
		t.Run(c.name, func(t *testing.T) {
			requireAttributeRefusal[nestedTestNodeAttributes](t, KindSession, KindSession, c.attributes, c.path, false)
		})
	}
	for _, c := range []struct {
		name, attributes string
	}{
		{"no nulls", `{"nested":{"label":"nested"},"by_name":{"a":{"label":"mapped"}},"labels":["array"],"optional":{"label":"pointed"},"list":["slice"]}`},
		{"nullable types", `{"optional":null,"list":null,"by_name":null,"flexible":null}`},
		{"opaque values", `{"custom":[null],"flexible":{"untyped":[null]}}`},
	} {
		t.Run(c.name, func(t *testing.T) {
			database := storetest.Open(t)
			ctx := context.Background()
			id := insertAttributeNode(t, ctx, database, KindSession, KindSession, c.attributes)
			if _, held, err := ReadNode[nestedTestNodeAttributes](ctx, database.Pool, KindSession, id); err != nil || !held {
				t.Fatalf("read attributes %s: held %t, err %v; want a successful read", c.attributes, held, err)
			}
		})
	}
}

func requireAttributeRefusal[A Attributes](t *testing.T, kind, supertag, attributes, key string, list bool) {
	t.Helper()
	database := storetest.Open(t)
	ctx := context.Background()
	id := insertAttributeNode(t, ctx, database, kind, supertag, attributes)
	var err error
	if list {
		_, err = NodesOfKind[A](ctx, database.Pool, kind)
	} else {
		_, _, err = ReadNode[A](ctx, database.Pool, kind, id)
	}
	if err == nil || !strings.Contains(err.Error(), key) {
		t.Fatalf("read attributes %s: %v, want an error naming %q", attributes, err, key)
	}
}

func insertAttributeNode(t *testing.T, ctx context.Context, database *store.Store, kind, supertag, attributes string) string {
	t.Helper()
	const id = "attribute-decode"
	if _, err := database.Pool.Exec(ctx, `
		insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
		values ($1, $2, $3, 'project', 'live', $4::jsonb, now(), '{"kind":"system","id":"test"}', 0)
	`, kind, id, supertag, attributes); err != nil {
		t.Fatal(err)
	}
	return id
}

func TestAllowingFutureAttributesStillRefusesWrongTypesAndNull(t *testing.T) {
	t.Parallel()
	const future = `{"source":"going_runs","conversation":"future","future_attribute":true}`
	var value InteractionAttributes
	if err := DecodeAttributes([]byte(future), &value); err == nil {
		t.Fatal("the default decoder accepted an unknown attribute")
	}
	if err := DecodeAttributes([]byte(future), &value, AllowUnknownAttributes); err != nil {
		t.Fatalf("the older reader refused a future attribute: %v", err)
	}
	if value.Source != "going_runs" || value.Conversation != "future" {
		t.Fatalf("known attributes changed while ignoring a future one: %#v", value)
	}
	for _, raw := range []string{
		`{"source":null,"future_attribute":true}`,
		`{"source":42,"future_attribute":true}`,
	} {
		if err := DecodeAttributes([]byte(raw), &value, AllowUnknownAttributes); err == nil {
			t.Errorf("the future-attribute reader accepted invalid known attributes: %s", raw)
		}
	}
}
