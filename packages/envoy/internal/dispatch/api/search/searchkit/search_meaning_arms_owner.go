package searchkit

import (
	"context"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type meaningArmsFormKey struct {
	kinds    SearchKinds
	projects searchProjectScope
	window   searchWindow
	scope    meaningProjectScope
}

type meaningArmsStatement struct {
	sql    string
	unread []int
}

var meaningArmsForms sync.Map

func meaningArmsSQL(kinds SearchKinds, form searchMeaningForm) meaningArmsStatement {
	key := meaningArmsFormKey{kinds: kinds, projects: form.projects, window: form.window, scope: form.scope}
	if built, ok := meaningArmsForms.Load(key); ok {
		return built.(meaningArmsStatement)
	}
	seen, _, opener := form.opening()
	first := seen + 4
	var left meaningLeft
	columns := make([]string, len(meaningVectorArmKinds))
	for index, arm := range meaningVectorArmKinds {
		left[arm.search] = searchParam(first + index)
		columns[index] = "'[]'::text"
		if kinds&(1<<arm.search) == 0 {
			columns[index] = "coalesce((select jsonb_agg(to_jsonb(a) order by " + meaningArmOrder + ") from " + arm.name + " a(" + meaningArmColumnNames + ")), '[]')::text"
		}
	}
	text := "/* meaning arms */" + opener + searchMeaningArmsLeaving(seen, form.scope, form.window, kinds, left)
	answer := "select " + strings.Join(columns, ", ")
	unread := searchParamsUnread(text+answer, first+len(meaningVectorArmKinds)-1)
	built, _ := meaningArmsForms.LoadOrStore(key, meaningArmsStatement{sql: text + meaningArmsUnreadSQL(unread) + answer, unread: unread})
	return built.(meaningArmsStatement)
}

func meaningBoundTwin(parameters SearchParameters, statement string) (searchMeaningForm, string, bool) {
	set := parameters.pageStatements()
	unbound, bound := set.searchMeaningForms.forms(), set.bound.forms()
	for index, form := range unbound {
		if *form.text == statement {
			return form, *bound[index].text, true
		}
	}
	return searchMeaningForm{}, "", false
}

func (s *Server) meaningArmsForCaller(
	ctx context.Context, tx pgx.Tx, parameters SearchParameters, statement string, query []any, deadline time.Time,
) (string, []any, error) {
	if !callerScreens(tx) {
		return statement, nil, nil
	}
	form, bound, ok := meaningBoundTwin(parameters, statement)
	if !ok {
		return statement, nil, nil
	}
	arms := meaningArmsSQL(parameters.Kinds.candidateKinds()|searchMeaningUnindexedKinds, form)
	left := make([][]string, len(meaningVectorArmKinds))
	seen := map[meaningAnswerKey]bool{}
	dropped := 0
	for rounds := 1; ; rounds++ {
		if err := setSearchRemainingBound(ctx, tx, parameters, deadline, 0); err != nil {
			return statement, nil, err
		}
		arguments := slices.Clone(query)
		for _, owners := range left {
			arguments = append(arguments, append([]string{}, owners...))
		}
		for _, number := range arms.unread {
			if number <= len(arguments) {
				arguments[number-1] = nil
			}
		}
		texts := make([]string, len(meaningVectorArmKinds))
		scan := make([]any, len(texts))
		for index := range texts {
			scan[index] = &texts[index]
		}
		batch := &pgx.Batch{}
		if err := store.QueueReadAsOwner(ctx, tx, batch, store.OwnerPicksSearchCandidates, func(batch *pgx.Batch) {
			batch.Queue(arms.sql, arguments...).QueryRow(func(row pgx.Row) error { return row.Scan(scan...) })
		}); err != nil {
			return statement, nil, err
		}
		if err := tx.SendBatch(ctx, batch).Close(); err != nil {
			return statement, nil, err
		}
		answers := make([]meaningAnswerRows, len(texts))
		var asked []meaningAnswerKey
		taken := map[meaningAnswerKey]bool{}
		for index, arm := range meaningVectorArmKinds {
			read, err := readMeaningAnswer(arm, texts[index])
			if err != nil {
				return statement, nil, err
			}
			answers[index] = read
			for _, key := range read.keys {
				if _, known := seen[key]; !known && !taken[key] {
					taken[key] = true
					asked = append(asked, key)
				}
			}
		}
		kinds, ids := make([]string, len(asked)), make([]string, len(asked))
		for at, key := range asked {
			kinds[at], ids[at] = key.Kind, key.ID
		}
		sees, err := callerSeesKeys(ctx, tx, kinds, ids)
		if err != nil {
			return statement, nil, err
		}
		for at := range sees {
			sees[at] = true
		}
		for at, key := range asked {
			seen[key] = sees[at]
		}
		lost := 0
		for index, read := range answers {
			for _, key := range read.keys {
				if !seen[key] && !slices.Contains(left[index], key.ID) {
					left[index] = append(left[index], key.ID)
					lost++
				}
			}
		}
		if lost == 0 {
			noteCallerScreen(ctx, "meaning", rounds, dropped)
			bindings := make([]any, len(answers))
			for index, read := range answers {
				bindings[index] = read.seenOnly(seen, texts[index])
			}
			return bound, bindings, nil
		}
		dropped += lost
	}
}

func (read meaningAnswerRows) seenOnly(seen map[meaningAnswerKey]bool, answer string) string {
	var kept []string
	for at, raw := range read.raw {
		if seen[read.keys[at]] {
			kept = append(kept, string(raw))
		}
	}
	if len(kept) == len(read.raw) && answer != "" {
		return answer
	}
	return "[" + strings.Join(kept, ",") + "]"
}

func meaningArmsBindings(arguments, answers []any) []any {
	arguments = append(arguments, meaningVectorBindings(meaningVectorReach{})...)
	return append(append(arguments, true), answers...)
}
