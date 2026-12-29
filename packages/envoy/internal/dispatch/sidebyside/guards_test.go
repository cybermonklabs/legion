package sidebyside

import (
	"net/http"
	"reflect"
	"slices"
	"testing"
)

type guardBlock struct {
	ID    string `json:"id" required:"true"`
	Token string `json:"token"`
}

type guardedBody struct {
	Name         string `json:"name" required:"true"`
	Precondition *struct {
		Document string       `json:"document"`
		Blocks   []guardBlock `json:"blocks"`
	} `json:"precondition"`
	DeleteCount *int64 `json:"delete_count"`
	ReadHead    string `json:"read_head"`
}

type guardedArm struct {
	ExpectedAnswerAt string `json:"expected_answer_at"`
	BaseRevision     int    `json:"base_revision"`
	DeleteCount      *int64 `json:"delete_count"`
	Unexpected       string `json:"unexpected"`
	Header           string `json:"header"`
}

func TestAWritesGuardsAreReadFromItsDeclaration(t *testing.T) {
	t.Parallel()
	body, arm := ObjectOf(reflect.TypeFor[guardedBody]()), ObjectOf(reflect.TypeFor[guardedArm]())
	matched := Template{Header: http.Header{"If-Match": {`"b1"`}}}
	got := GuardsOf(matched, body, nil, arm)
	want := []string{"precondition.document", "precondition.blocks", "delete_count", "read_head", "expected_answer_at", "base_revision", "If-Match"}
	if !slices.Equal(got, want) {
		t.Errorf("the guards are %q, want %q", got, want)
	}
	if got := GuardsOf(Template{}, ObjectOf(reflect.TypeFor[guardBlock]())); len(got) != 0 {
		t.Errorf("a body with no guard names %q", got)
	}
}

func TestAMemberIsSetInABodyAndInAForm(t *testing.T) {
	t.Parallel()
	set := map[string]any{"precondition": map[string]any{"document": "sha256:1"}, "name": "other.md"}
	body := Template{Method: http.MethodPost, Type: "application/json", Body: []byte(`{"name":"notes.md","content":"One."}`)}
	if got := string(body.WithMembers(set).WithText("Two.").Body); got != `{"content":"Two.","name":"other.md","precondition":{"document":"sha256:1"}}` {
		t.Errorf("the body is %s", got)
	}
	form := formTemplate(t, map[string]string{"name": "notes.txt"}, "notes.txt", "One.")
	changed := form.WithMembers(set).WithText("Two.")
	fields, content := readForm(t, changed)
	if want := map[string]string{"name": "other.md", "precondition": `{"document":"sha256:1"}`}; !reflect.DeepEqual(fields, want) || content != "Two." {
		t.Errorf("the form holds %v and the file %q, want %v and Two.", fields, content, want)
	}
	for _, valid := range []Template{body.WithMembers(set), changed} {
		if got := valid.Text("name"); got != "other.md" {
			t.Errorf("the name reads %q, want other.md", got)
		}
	}
}

func TestTheOptionalPartsOfADeclarationAreNamedByTheirPath(t *testing.T) {
	t.Parallel()
	query := QueryKeys(reflect.TypeFor[struct {
		Kind string `query:"type"`
		Must string `query:"repo" required:"true"`
	}]())
	got := OptionalOf(query, []string{"If-Match"}, ObjectOf(reflect.TypeFor[guardedBody]()))
	want := []string{"body delete_count", "body precondition", "body precondition.blocks", "body precondition.blocks.id", "body precondition.blocks.token",
		"body precondition.document", "body read_head", "header If-Match", "query type"}
	if !slices.Equal(got, want) {
		t.Errorf("the optional parts are %q, want %q", got, want)
	}
}
