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

func TestClosureLinksReadsTheLinksOfItsDirectionsAlone(t *testing.T) {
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
		for _, read := range []struct {
			name       string
			directions Directions
		}{{"out", LinksOut}, {"in", LinksIn}, {"both", LinksOut | LinksIn}} {
			recorder := &statementRecorder{Queryer: database.Pool}
			links, err := ClosureLinks(ctx, recorder, reader.who, accessIssue, text.Origins{}, read.directions)
			if err != nil {
				t.Fatalf("ClosureLinks %s of %s for %s: %v", read.name, accessIssue, reader.name, err)
			}
			for _, list := range []struct {
				name, statement string
				reads           bool
				got, closure    []model.ReferenceLink
			}{
				{"links", ClosureTag + linksOutQuery(), read.directions&LinksOut != 0, links.Links, whole.Links},
				{"linked_from", into, read.directions&LinksIn != 0, links.LinkedFrom, whole.LinkedFrom},
			} {
				sent := slices.ContainsFunc(recorder.statements, func(statement recordedStatement) bool { return statement.sql == list.statement })
				if sent != list.reads {
					t.Errorf("ClosureLinks %s for %s sent the statement of its %s: %t, want %t", read.name, reader.name, list.name, sent, list.reads)
				}
				for _, link := range list.got {
					if link.Name != "" {
						t.Errorf("ClosureLinks %s for %s answers %s %s of its %s named %q before Name", read.name, reader.name, link.Node.Kind, link.Node.ID, list.name, link.Name)
					}
				}
				named := slices.Clone(list.got)
				links.Name(named)
				switch {
				case !list.reads && len(named) != 0:
					t.Errorf("ClosureLinks %s for %s answers %d rows of its %s, which it does not read", read.name, reader.name, len(named), list.name)
				case list.reads && !reflect.DeepEqual(named, list.closure):
					t.Errorf("ClosureLinks %s for %s answers its %s, once named, as\n%+v\nwant Closure's\n%+v", read.name, reader.name, list.name, named, list.closure)
				}
				listed[list.name] = listed[list.name] || len(list.closure) > 0
			}
		}
	}
	for _, list := range []string{"links", "linked_from"} {
		if !listed[list] {
			t.Errorf("no reader's Closure of %s holds a row of its %s, so no read of it compares a row", accessIssue, list)
		}
	}
}
