//go:build testhooks

package rest_test

import (
	"cmp"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// TestARowsPolicyKeepsEachGate holds, for every row and every route file's declaration, each field
// of each apiRoute the table mounts for it to the field routeFromPolicy builds from the route's
// Policy: a gate fact the Policy does not carry would be lost to every route built from one. It
// holds each fact a route file's declaration states to the field the table mounts too, so v1Route
// cannot leave one out. Each field of apiRoute is either compared or excluded by name, so a field
// added later fails here until it is one or the other.
func TestARowsPolicyKeepsEachGate(t *testing.T) {
	t.Parallel()
	compared := map[string]bool{
		"Method": true, "Pattern": true, "Caller": true, "VariesOnAsks": true, "Versions": true,
		"Undecoded": true, "Resource": true, "Kind": true, "Key": true, "TimeFields": true,
		"Position": true, "CrossProject": true, "Query": true, "Body": true, "Refusals": true,
		"List": true, "Orders": true, "OwnPage": true, "AdminsReach": true, "AccessAccountsReach": true, "PrivacyStoresReach": true, "FullMembersOnly": true, "OnRequestPool": true, "Authorities": true, "CreatesCredential": true,
		"CreatesCredentialStates": true, "Scope": true, "ProjectOf": true, "SessionPath": true,
		"IDs": true, "Read": true, "CallerIntrospection": true, "CLI": true, "NoCommand": true,
		"DataChecks": true, "BodyLimit": true, "RefusesClosedOwner": true, "NoRequestKey": true, "RequiresRequestKey": true, "SharedKeysOf": true, "NoWriteRecipients": true, "KeptAnswer": true, "SessionOwnsKey": true, "NoSession": true,
		"Resumes": true, "AnswerHoldsSecret": true, "DocumentOwner": true, "StatusChangeForm": true,
		"RefusesCut": true, "AbsentFields": true, "Freshness": true, "Sight": true, "OwnerRules": true,
		"Deadline": true, "Version": true, "ResultsScope": true,
		"ApproveOnly": true, "ApproveStates": true, "ApproveApprovalAsks": true, "Delegation": true, "DelegationState": true,
		"DelegationRead": true, "DryRunKey": true, "Judge": true, "PublisherReads": true, "DeploysScope": true,
		"TargetsPathIssue": true, "OutsideTeam": true, "OwnProjectOnly": true, "CacheControl": true, "HidesRow": true,
	}
	excluded := map[string]string{
		"Description":            "the declaration's prose",
		"Handler":                "the declaration's own, bound to the server",
		"Shape":                  "the declaration's answer types, of which the success answer's type is compared below",
		"Recovery":               "the handler of a keyed row that recovers, with its keyed hooks, bound to the server",
		"Reread":                 "a keyed hook that takes the server",
		"KeyedFor":               "a keyed hook of the row",
		"Successor":              "where the route moves, which the mount decides",
		"Internal":               "the row's address under /api/internal, which the mount reads and no layer reads",
		"OfRow":                  "the address that the row declares, which its mount under /api/internal stamps",
		"Called":                 "the address of the route with cases, which a refusal of one of its entries names",
		"StoresNothing":          "computed by routes() across rows",
		"Columns":                "which kind of declaration mounted the route",
		"TestHook":               "stamped by testHookRoutes",
		"Ref":                    "the declaration's reference",
		"Hooks":                  "the lookups of a module operation's binding, which no row has",
		"HumaReads":              "who reads a module operation's request, which the mount decides and no row states",
		"PassedOver":             "what Huma would read past in a module operation's request, which no row states",
		"HandlerKey":             "the declaration's handler key, which binds its handler",
		"GoingExempt":            "why the going catalogue leaves the route's write out, which the going test reads and no layer reads",
		"ProjectScopedCallers":   "that every caller holds a project-scoped credential, which the route tour reads and no layer reads",
		"WritesContent":          "that the route writes a document's content, which the document emitter reads for the request body's delete count and no layer reads",
		"AuthorizeBeforeRun":     "a keyed hook bound to the server",
		"AuthorizeRequestKey":    "a keyed hook bound to the server",
		"AuthorizeStoredSuccess": "a keyed hook bound to the server",
		"By":                     "which case of the row a request is, which the switch reads in front of the layers",
		"Cases":                  "the entries of a row with cases, each of which the table mounts with the policy of its own row",
		"DryRun":                 "the entries for a try, mounted as those of Cases are",
		"Entries":                "the mounted entries of Cases and DryRun",
		"SwitchReads":            "the fields that the switch takes from a request of the entry, which the mount stamps",
		"WithholdsStoredSuccess": "a keyed hook bound to the server",
		"KeepsDecision":          "a keyed hook bound to the server",
	}
	var undecided []string
	for _, field := range routeFieldsOf(reflect.TypeFor[core.ApiRouteForTest]()) {
		if _, skipped := excluded[field]; !compared[field] && !skipped {
			undecided = append(undecided, field)
		}
	}
	if len(undecided) > 0 {
		t.Fatalf("apiRoute fields neither compared nor excluded by name: %s", strings.Join(undecided, ", "))
	}

	served := api.NewServerForTest(core.ServerFieldsForTest{Deps: core.Deps{TestHooks: core.TestHooks{Enabled: true}}})
	walked := 0
	hold := func(mounted core.ApiRouteForTest, policy routing.Policy, query any, body routing.RequestBody, response any) {
		walked++
		built := routeFromPolicy(mounted.Method, mounted.Pattern, policy, query, body, reflect.TypeOf(response))
		name := mounted.Method + " " + mounted.Pattern
		want, got := reflect.ValueOf(mounted), reflect.ValueOf(built)
		for field := range compared {
			if wanted, fromPolicy := want.FieldByName(field), got.FieldByName(field); !sameFact(wanted, fromPolicy) {
				t.Errorf("%s: its Policy builds %s %#v, and the table mounts %#v", name, field, fromPolicy, wanted)
			}
		}
		if reflect.TypeOf(built.Shape.Response) != reflect.TypeOf(response) {
			t.Errorf("%s: its Policy builds a success answer of %T, and the table answers %T", name, built.Shape.Response, response)
		}
	}
	renamed := map[string]string{"WriteClass": "Scope", "ID": "IDs"}
	mountsAsStated := func(mounted core.ApiRouteForTest, declaration core.RouteDeclForTest) {
		stated, got := reflect.ValueOf(declaration), reflect.ValueOf(mounted)
		for field := range reflect.TypeFor[core.RouteDeclForTest]().Fields() {
			name, value := cmp.Or(renamed[field.Name], field.Name), stated.FieldByIndex(field.Index)
			if name == "Pattern" || !compared[name] || value.IsZero() {
				continue
			}
			if mounts := got.FieldByName(name); !sameFact(value, mounts) {
				t.Errorf("%s %s: its declaration states %s %#v, and the table mounts %#v", mounted.Method, mounted.Pattern, field.Name, value, mounts)
			}
		}
		if mounts := slices.Contains(mounted.Refusals, core.RefPrefixAmbiguousRefusalForTest); mounts != declaration.ResolvesQueryIDPrefix {
			t.Errorf("%s %s: its declaration states ResolvesQueryIDPrefix %t, and the table mounts its refusal: %t",
				mounted.Method, mounted.Pattern, declaration.ResolvesQueryIDPrefix, mounts)
		}
	}
	for _, declaration := range core.RouteRegistriesDeclarationsForTest(core.PackageRegistriesForTest()) {
		mounted := []core.ApiRouteForTest{api.V1RouteForTest(served, declaration)}
		if declaration.TestHook {
			mounted = api.TestHookRoutesForTest(served, declaration)
		}
		for _, route := range mounted {
			mountsAsStated(route, declaration)
			hold(route, core.ApiRoutePolicyForTest(route), nil, routing.RequestBody{}, declaration.Shape.Response)
		}
	}
	for _, row := range append(api.ServerRouteRowsForTest(served), testserver.MadeUpRows(served)...) {
		entries := row.EntriesOfCases()
		for _, route := range requestkit.MountRowForTest(row) {
			hold(route, core.RouteRowPolicyForTest(row), row.Query, row.Body, row.Shape.Response)
			for index, entry := range route.Entries {
				stated := entries[index]
				stated.Versions = core.OnlyV2ForTest
				hold(entry.Route, core.RouteRowPolicyForTest(stated), stated.Query, stated.Body, stated.Shape.Response)
			}
		}
	}
	if walked == 0 {
		t.Fatal("the walk held no route")
	}
}

func routeFromPolicy(method, pattern string, p routing.Policy, query any, body routing.RequestBody, out reflect.Type) core.ApiRoute {
	row := core.RouteRow{
		Method: method, Pattern: pattern, Caller: p.Caller, Sight: p.Sight, OwnerRules: p.OwnerRules, VariesOnAsks: p.VariesOnAsks,
		Versions: p.Versions, Undecoded: p.Undecoded, Resource: p.Resource, Kind: p.Kind,
		Key: p.Key, TimeFields: p.TimeFields, Position: p.Position, CrossProject: p.CrossProject,
		Query: query, Body: body, Refusals: p.Refusals, List: p.List, Orders: p.Orders, OwnPage: p.OwnPage,
		AdminsReach: p.AdminsReach, AccessAccountsReach: p.AccessAccountsReach, PrivacyStoresReach: p.PrivacyStoresReach, FullMembersOnly: p.FullMembersOnly, OnRequestPool: p.OnRequestPool,
		Authorities: p.Authorities, CreatesCredential: p.CreatesCredential,
		CreatesCredentialStates: p.CreatesCredentialStates, Scope: p.Scope, ProjectOf: p.ProjectOf,
		SessionPath: p.SessionPath, IDs: p.IDs, HidesRow: p.HidesRow, Read: p.Read, CallerIntrospection: p.CallerIntrospection,
		CLI: p.CLI, NoCommand: p.NoCommand, DataChecks: p.DataChecks, BodyLimit: p.BodyLimit,
		RefusesClosedOwner: p.RefusesClosedOwner, NoRequestKey: p.NoRequestKey, SessionOwnsKey: p.SessionOwnsKey, NoSession: p.NoSession, Resumes: p.Resumes,
		RequiresRequestKey: p.RequiresRequestKey, SharedKeysOf: p.SharedKeysOf, NoWriteRecipients: p.NoWriteRecipients, KeptAnswer: p.KeptAnswer,
		AnswerHoldsSecret: p.AnswerHoldsSecret, DocumentOwner: p.DocumentOwner, Freshness: p.Freshness,
		Deadline: p.Deadline, StatusChangeForm: p.StatusChangeForm,
		RefusesCut: p.RefusesCut, AbsentFields: p.AbsentFields,
		ApproveOnly: p.ApproveOnly, ApproveStates: p.ApproveStates, ApproveApprovalAsks: p.ApproveApprovalAsks,
		Delegation: p.Delegation, DelegationState: p.DelegationState, DelegationRead: p.DelegationRead, DryRunKey: p.DryRunKey,
		Judge: p.Judge, PublisherReads: p.PublisherReads, ResultsScope: p.ResultsScope, DeploysScope: p.DeploysScope,
		TargetsPathIssue: p.TargetsPathIssue, OutsideTeam: p.OutsideTeam, OwnProjectOnly: p.OwnProjectOnly, CacheControl: p.CacheControl,
	}
	if out != nil {
		row.Shape.Response = reflect.New(out).Elem().Interface()
	}
	row.BodyLimit = row.BodyLimitForAPI()
	version := core.ApiV1
	if strings.HasPrefix(pattern+"/", core.VersionPrefix(core.ApiV2)+"/") || strings.HasPrefix(pattern, core.InternalPrefix+"/") {
		version = core.ApiV2
	}
	return core.ApiRoute{RouteRow: row, Version: version}
}

func routeFieldsOf(route reflect.Type) []string {
	var fields []string
	for field := range route.Fields() {
		if field.Anonymous {
			fields = append(fields, routeFieldsOf(field.Type)...)
			continue
		}
		fields = append(fields, field.Name)
	}
	return fields
}

// sameFact compares two functions by their address, since reflect.DeepEqual holds no two of them equal.
func sameFact(a, b reflect.Value) bool {
	if a.Kind() == reflect.Func {
		return a.Pointer() == b.Pointer()
	}
	return reflect.DeepEqual(a.Interface(), b.Interface())
}
