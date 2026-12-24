package capabilitycensus

import (
	"go/constant"
	"go/token"
	"go/types"
	"slices"
	"strings"

	pg_query "github.com/pganalyze/pg_query_go/v6"
	pgquery "github.com/wasilibs/go-pgquery"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/sjawhar/envoy/internal/lint/internal/routes"
)

const (
	controllerRuleName       = "controllerRule"
	controllerTable          = "project_controllers"
	controllerStop           = "the function literal #1 in api.recheckAdmittedController"
	controllerStopCode       = "OAUTH_SCOPE_REQUIRED"
	controllerBindingSubject = "controller-binding"
)

func (r *run) controllerBindingFaults() []finding {
	if _, held := r.stops.site[controllerStop][controllerStopCode]; !held {
		return nil
	}
	rule, _ := r.c.pass.Pkg.Scope().Lookup(controllerRuleName).(*types.Const)
	if rule == nil {
		return nil
	}
	declared := map[*routes.Declaration]routes.Declared{}
	for _, each := range r.c.read.Declared {
		declared[each.Declaration] = each
	}
	var layers []*node
	if routeLayers := r.c.apiNode(routeLayersName); routeLayers != nil {
		layers = append(layers, routeLayers)
	}
	var assigned map[string]bool
	walked := map[*node][]string{}
	var faults []finding
	for _, route := range r.c.read.Table.Routes() {
		each, ok := declared[route.Declaration]
		if !ok {
			continue
		}
		fault := func(message string) {
			faults = append(faults, finding{at: each.Call.Pos(), check: checkStop, subject: controllerBindingSubject, message: route.Name() + ": " + message})
		}
		why := each.Alternatives.Unread
		for _, variable := range each.Alternatives.Through {
			if assigned == nil {
				assigned = assignedVars(r.c.prog)
			}
			if assigned[variable.Pkg().Path()+"."+variable.Name()] {
				why = "it takes them from " + variable.Name() + ", which a function assigns"
				break
			}
		}
		if !slices.ContainsFunc(each.Alternatives.Values, func(value constant.Value) bool { return constant.Compare(value, token.EQL, rule.Val()) }) {
			if why != "" {
				fault("the census cannot read whether the controller rule admits it, since " + why + ", so it cannot tell whether a route the rule admits writes " +
					controllerTable + ": write OAuthAlternative and each authority's Alternative as constants, and Authorities as a literal or a package-level " +
					"variable no function assigns")
			}
			continue
		}
		var handler *node
		if each.Handler != nil {
			handler = r.c.nodeOf(each.Handler)
		}
		if handler == nil {
			fault("the controller rule admits it, and the census cannot read its handler, so it cannot tell whether the route writes " + controllerTable)
			continue
		}
		found, read := walked[handler]
		if !read {
			for _, statement := range r.tablesOf(nil, 0, 0, append([]*node{handler}, layers...)...) {
				if what := bindingWrite(statement); what != "" {
					found = append(found, r.where(statement)+" "+what)
				}
			}
			slices.Sort(found)
			found = slices.Compact(found)
			walked[handler] = found
		}
		if len(found) > 0 {
			fault("the controller rule admits it, and on the walk from its handler and its layers, " + strings.Join(found, "; ") + ". recheckAdmittedController " +
				"reads the route's binding in " + controllerTable + " again before the write commits and refuses " + controllerStopCode + " where it changed, " +
				"and the site stop of capabilitycensus.Stops holds that refusal only while no route the rule admits writes the binding: take the write off the " +
				"route or the route off the controller rule, make each statement or call the census cannot read one it reads, or take the site stop off, " +
				"and the census then holds the judges to the refusal")
		}
	}
	return faults
}

func bindingWrite(statement statementTables) string {
	switch {
	case statement.unwritten != "":
		return statement.unwritten
	case slices.Contains(statement.writes, controllerTable):
		return "writes " + controllerTable
	case slices.Contains(statement.writes, "projects") && deletesFrom(statement.text, "projects"):
		return "deletes from projects, which cascades to " + controllerTable
	}
	return ""
}

func deletesFrom(text, table string) bool {
	tree, err := pgquery.Parse(text)
	if err != nil {
		return true
	}
	deletes := false
	var visit func(message protoreflect.Message)
	visit = func(message protoreflect.Message) {
		switch x := message.Interface().(type) {
		case *pg_query.DeleteStmt:
			deletes = deletes || relationName(x.GetRelation()) == table
		case *pg_query.TruncateStmt:
			for _, relation := range x.GetRelations() {
				deletes = deletes || relationName(relation.GetRangeVar()) == table
			}
		case *pg_query.MergeStmt:
			for _, clause := range x.GetMergeWhenClauses() {
				deletes = deletes || relationName(x.GetRelation()) == table && clause.GetMergeWhenClause().GetCommandType() == pg_query.CmdType_CMD_DELETE
			}
		}
		message.Range(func(field protoreflect.FieldDescriptor, value protoreflect.Value) bool {
			switch {
			case field.IsList() && field.Message() != nil:
				for index := range value.List().Len() {
					visit(value.List().Get(index).Message())
				}
			case !field.IsMap() && field.Message() != nil:
				visit(value.Message())
			}
			return true
		})
	}
	visit(tree.ProtoReflect())
	return deletes
}
