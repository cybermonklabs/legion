package routing

import (
	"reflect"
	"testing"
)

type renamedAnswer struct {
	Value string `json:"value"`
}

func (renamedAnswer) SchemaName() (string, reflect.Type) {
	return "AnswerOfTheMethod", reflect.TypeFor[renamedAnswer]()
}

type answerEmbeddingARenamedOne struct {
	renamedAnswer
	Extra string `json:"extra"`
}

type renamedThroughItsPointer struct{}

func (*renamedThroughItsPointer) SchemaName() (string, reflect.Type) {
	return "PointerNamed", reflect.TypeFor[renamedThroughItsPointer]()
}

type pagedItem struct{}

func (pagedItem) PageSchemaName() string { return "PageOfPagedRow" }

type unpagedItem struct{}

type testPage[T any] struct {
	Items []T `json:"items"`
}

func (testPage[T]) SchemaName() (string, reflect.Type) {
	named, ok := reflect.Zero(reflect.TypeFor[T]()).Interface().(interface{ PageSchemaName() string })
	if !ok {
		return "", nil
	}
	return named.PageSchemaName(), reflect.TypeFor[testPage[T]]()
}

func TestANameMethodNamesOnlyItsOwnType(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		typ    reflect.Type
		want   string
		naming bool
	}{
		{"its own method", reflect.TypeFor[renamedAnswer](), "AnswerOfTheMethod", true},
		{"through a pointer to it", reflect.TypeFor[*renamedAnswer](), "AnswerOfTheMethod", true},
		{"a pointer receiver", reflect.TypeFor[renamedThroughItsPointer](), "PointerNamed", true},
		{"an embedding struct keeps its own name", reflect.TypeFor[answerEmbeddingARenamedOne](), "", false},
		{"a generic instance named from its argument's page name", reflect.TypeFor[testPage[pagedItem]](), "PageOfPagedRow", true},
		{"another instance keeps its generic name", reflect.TypeFor[testPage[unpagedItem]](), "", false},
		{"a type with no method", reflect.TypeFor[unpagedItem](), "", false},
		{"a type that is no struct", reflect.TypeFor[[]renamedAnswer](), "", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			name, naming := NameMethod(c.typ)
			if name != c.want || naming != c.naming {
				t.Fatalf("NameMethod(%v) = %q, %v; want %q, %v", c.typ, name, naming, c.want, c.naming)
			}
		})
	}
}
