package storetest

import (
	"context"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ownerCall is a call that an owner step of rule makes of a function whose answer rests on the role of the transaction.
type ownerCall struct {
	rule     store.OwnerRule
	function string
}

// everyRowReasons says where what a step of the rule reads from the function is judged for the reader. Such a function filters for
// a request alone, and in an owner step the role is the owner's, so it gives the step every row.
var everyRowReasons = map[ownerCall]string{
	{store.OwnerFiltersIssueKeys, "dispatch_external_link_keys"}:       "resolveImportHolder leaves out each holder whose project the caller does not see, and says of it only that one exists",
	{store.OwnerRepairsIssueTree, "dispatch_ask_event_keys"}:           "planReopenAbove answers the restored questions of an issue only to a caller who sees its project",
	{store.OwnerRepairsIssueTree, "dispatch_ask_block_keys"}:           "a copied question is looked for only in the documents of the same issue or project",
	{store.OwnerMaintainsDocumentAnchors, "dispatch_ask_event_keys"}:   "the refreshed anchors leave the write as events, and a reader gets an event by the rules of events",
	{store.OwnerStoresPullRequestHeads, "dispatch_external_link_keys"}: "a head is stored with its issue for everybody, and each answer leaves out an issue that its reader does not see",
}

type ownerStatement struct {
	rule store.OwnerRule
	sql  string
}

type ownerSteps struct {
	mu   sync.Mutex
	sent map[ownerStatement]bool
}

type ownOwnerStepsKey struct{}

var processOwnerSteps ownerSteps

func observeOwnerSteps() {
	store.ObserveOwnerStatementsForTest(func(ctx context.Context, rule store.OwnerRule, sql string) {
		if own, _ := ctx.Value(ownOwnerStepsKey{}).(*ownerSteps); own != nil {
			own.add(rule, sql)
			return
		}
		processOwnerSteps.add(rule, sql)
	})
}

func (s *ownerSteps) add(rule store.OwnerRule, sql string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sent == nil {
		s.sent = map[ownerStatement]bool{}
	}
	s.sent[ownerStatement{rule, sql}] = true
}

// roleFunctions are the functions and views of schema public whose answer rests on the role of the transaction, also through
// another of them, and apart from them the trigger functions that do.
type roleFunctions struct{ called, triggers []string }

const roleFunctionsQuery = `
	with recursive body (name, called, trigger, text) as materialized (
		select p.proname::text, p.proname || '(', p.prorettype = 'trigger'::regtype,
			coalesce(p.prosrc, '') || coalesce(pg_get_function_sqlbody(p.oid), '')
		from pg_proc p where p.pronamespace = 'public'::regnamespace and p.prokind in ('f', 'p')
		union all
		select c.relname::text, c.relname::text, false, pg_get_viewdef(c.oid)
		from pg_class c where c.relnamespace = 'public'::regnamespace and c.relkind in ('v', 'm')
	), rests (name, called, trigger) as (
		select name, called, trigger from body where text ~* '\mcurrent_user\M'
		union
		select b.name, b.called, b.trigger from rests r join body b on strpos(b.text, r.called) > 0
	)
	select array(select distinct name from rests where not trigger order by 1), array(select distinct name from rests where trigger order by 1)`

func readRoleFunctions(ctx context.Context, q store.Queryer) (roleFunctions, error) {
	var read roleFunctions
	if err := q.QueryRow(ctx, roleFunctionsQuery).Scan(&read.called, &read.triggers); err != nil {
		return roleFunctions{}, fmt.Errorf("read the functions whose answer rests on the role: %w", err)
	}
	return read, nil
}

var learnedRoleFunctions = struct {
	sync.Mutex
	called, triggers map[string]bool
}{called: map[string]bool{}, triggers: map[string]bool{}}

func learnRoleFunctions(ctx context.Context, q store.Queryer) error {
	read, err := readRoleFunctions(ctx, q)
	if err != nil {
		return err
	}
	learnedRoleFunctions.Lock()
	defer learnedRoleFunctions.Unlock()
	for _, name := range read.called {
		learnedRoleFunctions.called[name] = true
	}
	for _, name := range read.triggers {
		learnedRoleFunctions.triggers[name] = true
	}
	return nil
}

type ownerStepReport struct {
	statements, rules, calls int
	faults                   []string
}

func (s *ownerSteps) judge(functions roleFunctions) ownerStepReport {
	s.mu.Lock()
	defer s.mu.Unlock()
	report := ownerStepReport{statements: len(s.sent)}
	rules, faults := map[store.OwnerRule]bool{}, map[string]bool{}
	for statement := range s.sent {
		rules[statement.rule] = true
		text := strings.ToLower(statement.sql)
		for _, function := range functions.called {
			if !strings.Contains(text, function) {
				continue
			}
			report.calls++
			if everyRowReasons[ownerCall{statement.rule, function}] == "" {
				faults[fmt.Sprintf("a step of the owner rule %q calls %s, which filters for a request alone, so the step gets every row. "+
					"Send the call as the request, or judge for the reader what leaves the step and say where in everyRowReasons: %s",
					statement.rule, function, excerpt(statement.sql))] = true
			}
		}
	}
	for _, trigger := range functions.triggers {
		faults[fmt.Sprintf("the trigger function %s rests on the role of the transaction, and no statement of an owner step shows that it runs there", trigger)] = true
	}
	report.rules, report.faults = len(rules), slices.Sorted(maps.Keys(faults))
	return report
}

// checkOwnerSteps judges every statement that a request of this process sent as the tables' owner.
func checkOwnerSteps(w io.Writer) bool {
	learnedRoleFunctions.Lock()
	functions := roleFunctions{slices.Sorted(maps.Keys(learnedRoleFunctions.called)), slices.Sorted(maps.Keys(learnedRoleFunctions.triggers))}
	learnedRoleFunctions.Unlock()
	report := processOwnerSteps.judge(functions)
	if report.statements == 0 {
		return true
	}
	fmt.Fprintf(w, "storetest: owner step check: %d statements of %d owner rules, %d calls of the %d functions that rest on the role, %d faults\n",
		report.statements, report.rules, report.calls, len(functions.called), len(report.faults))
	for _, fault := range report.faults {
		fmt.Fprintf(w, "storetest: FAIL: %s\n", fault)
	}
	return len(report.faults) == 0
}
