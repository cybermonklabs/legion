package refs

import (
	"context"
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

func TestClosureLinksNamesTheLinksOfClosure(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seedStatementAccess(t, ctx, database.Pool)
	listed := map[string]bool{}
	for _, reader := range statementReaders {
		whole, err := Closure(ctx, database.Pool, reader.who, accessIssue, text.Origins{})
		if err != nil {
			t.Fatalf("Closure of %s for %s: %v", accessIssue, reader.name, err)
		}
		argument, err := readerAccess(reader.who)
		if err != nil {
			t.Fatalf("bind the access of %s: %v", reader.name, err)
		}
		into := ClosureTag + linksInQuery()
		if argument != nil {
			into = ClosureTag + heldLinksInQuery()
		}
		recorder := &statementRecorder{Queryer: database.Pool}
		links, err := ClosureLinks(ctx, recorder, reader.who, accessIssue, text.Origins{})
		if err != nil {
			t.Fatalf("ClosureLinks of %s for %s: %v", accessIssue, reader.name, err)
		}
		for _, list := range []struct {
			name, statement string
			got, closure    []model.ReferenceLink
		}{
			{"links", ClosureTag + linksOutQuery(), links.Links, whole.Links},
			{"linked_from", into, links.LinkedFrom, whole.LinkedFrom},
		} {
			if !slices.ContainsFunc(recorder.statements, func(statement recordedStatement) bool { return statement.sql == list.statement }) {
				t.Errorf("ClosureLinks for %s did not read its %s", reader.name, list.name)
			}
			for _, link := range list.got {
				if link.Name != "" {
					t.Errorf("ClosureLinks for %s answers %s %s of its %s named %q before Name", reader.name, link.Node.Kind, link.Node.ID, list.name, link.Name)
				}
			}
			named := slices.Clone(list.got)
			links.Name(named)
			if !reflect.DeepEqual(named, list.closure) {
				t.Errorf("ClosureLinks for %s answers its %s, once named, as\n%+v\nwant Closure's\n%+v", reader.name, list.name, named, list.closure)
			}
			listed[list.name] = listed[list.name] || len(list.closure) > 0
		}
	}
	for _, list := range []string{"links", "linked_from"} {
		if !listed[list] {
			t.Errorf("no reader's Closure of %s holds a row of its %s, so no read of it compares a row", accessIssue, list)
		}
	}
}
