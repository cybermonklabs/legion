package store

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

const listedPullRequestNumber = `case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end`

func (t RowSecurityTable) repository() string { return cmp.Or(t.Repository, "t.repo") }

func ofRow(sql string, column func(string) string) string {
	return rowColumn.ReplaceAllStringFunc(sql, func(found string) string {
		parts := rowColumn.FindStringSubmatch(found)
		if parts[2] != "t" {
			return found
		}
		return parts[1] + column(parts[3])
	})
}

func bareColumn(column string) string { return column }

func unstoredPullRequest(numbers, repository string) string {
	return "exists (select from jsonb_array_elements(" + numbers + ") listed(number) where listed.number not in ('0', 'null') and not exists (" +
		"select from public.pull_request_items item where item.repo = lower(" + repository + ") and item.number = " + listedPullRequestNumber + "))"
}

func unrecordedCommit(edge RowSecurityParent, repository string) string {
	return `exists (select from (select ` + edge.Value + ` as sha, lower(` + repository + `) as repo) named cross join lateral (
		select h.repo, h.number from public.pull_request_heads h where lower(h.repo) = named.repo and h.head_sha = named.sha
		union all select h.repo, h.number from public.pull_request_heads h
			where h.read_via is not null and h.head_sha = named.sha and lower(h.read_via) = named.repo
		union all select h.repo, h.number from public.pull_request_former_heads f
			join public.pull_request_heads h on h.repo = f.repo and h.number = f.number
			where f.head_sha = named.sha and (lower(h.repo) = named.repo or lower(h.read_via) = named.repo)
		) stored where not exists (select from public.pull_request_item_heads p where (` + edge.On + `)
			and p.repo = regexp_replace(lower(stored.repo), '\.git$', '') and p.number = stored.number))`
}

func sourceRuledRow(edge RowSecurityParent, predicate string, read *stampSourceCache) string {
	if read != nil {
		return read.exists(edge, predicate)
	}
	rows := "exists (select from public." + edge.Table + " p where (" + edge.On + ")"
	if predicate != "" {
		rows += " and " + predicate
	}
	return rows + ")"
}

func (l RowSecurityList) sourceRuledRows(name, predicate string, read *stampSourceCache) string {
	var held []string
	for _, edge := range l[name].Targets {
		if edge.Second && !edge.Copy && l[edge.Table].SourceRule && l.gives(edge) {
			held = append(held, sourceRuledRow(edge, predicate, read))
		}
	}
	if len(held) == 0 {
		return "false"
	}
	return "(" + strings.Join(held, " or ") + ")"
}

func (l RowSecurityList) outlivesSource(name string, read *stampSourceCache) string {
	return "(" + l[name].SourceRuleFor + ") and t.source_rule_required is not null and t.words_unread is not null and not " +
		l.sourceRuledRows(name, "", read)
}

func (l RowSecurityList) sourceRuleOfRow(name string, read *stampSourceCache) (required, unread string) {
	table := l[name]
	if table.SourceRuleWhen != "" {
		return table.SourceRuleWhen, table.WordsUnreadWhen
	}
	some := func(predicate string) string { return l.sourceRuledRows(name, predicate, read) }
	protected, words := "not "+some("")+" or "+some("p.source_rule_required"), some("p.words_unread")
	if table.PullRequests != "" {
		unstored := " or " + unstoredPullRequest(table.PullRequests, table.repository())
		protected, words = protected+unstored, words+unstored
	}
	for _, edge := range table.Targets {
		if edge.Table == "pull_request_item_heads" {
			unrecorded := unrecordedCommit(edge, table.repository())
			if read != nil {
				unrecorded = read.ownerValue(unrecorded) + "::boolean"
			}
			protected, words = protected+" or "+unrecorded, words+" or "+unrecorded
		}
		if edge.Awaited != "" {
			words += " or (" + edge.Awaited + ") and not " + sourceRuledRow(edge, "", read)
		}
	}
	settled := func(column, held string) string {
		unfilled := some("p." + column + " is null")
		if table.SourceRuleFor != "" {
			unfilled = "not (" + table.SourceRuleFor + ") or " + unfilled
		}
		return "case when " + unfilled + " then null::boolean else " + held + " end"
	}
	return settled("source_rule_required", protected), settled("words_unread", words)
}

func sourceRulePredicate(table RowSecurityTable, name string, column func(string) string, viewer RowSecurityViewer) string {
	among := func(repositories string) string {
		return "lower(" + ofRow(table.repository(), column) + ") = any((" + repositories + ")::text[])"
	}
	source, exempt := "false", column("source_rule_required")+" is false"
	if viewer.Anonymous {
		exempt = "(" + exempt + " and " + column("words_unread") + " is false)"
	} else {
		source = "(" + viewer.Open + ") and not " + among(viewer.ClosedRepositories) +
			" and (" + column("words_unread") + " is false or not " + among(viewer.HiddenNamedRepositories) + ")"
	}
	if len(table.Targets) == 0 {
		return "(" + source + ")"
	}
	target := column(table.TargetColumn())
	if name == "delivery_changes" {
		exempt += " or (" + column("repo") + " like '%/%') is not true"
	}
	rule := "case when " + exempt + " then cardinality(" + target + ") > 0 or (" + viewer.Open + ") else " + source + " end"
	if table.SourceRuleFor != "" {
		return "case when " + ofRow(table.SourceRuleFor, column) + " then " + rule + " else true end"
	}
	return rowSecurityTargetPredicate(table, column, viewer) + " and " + rule
}

func sourceRuleKeyCheck(table RowSecurityTable) string {
	target := pgx.Identifier{table.TargetColumn()}.Sanitize()
	return target + " is not null and array_position(" + target + ", null) is null and not ('' = any(" + target + "))" +
		" and target_owner_required is not null and target_parties is not null and source_rule_required is not null and words_unread is not null"
}

func sourceRuleFill(name string) string { return name + "_source_rule" }

func (l RowSecurityList) leftToFill(name string) string {
	if !l[name].SourceRule || !slices.ContainsFunc(l[name].edges(), func(edge RowSecurityParent) bool { return l[edge.Table].LeavesUnfilled }) {
		return ""
	}
	return "tg_op = 'UPDATE' and (" + l.unfilledRow(name, "old") + ") and current_setting('" + keyFillTable + "', true) is distinct from '" + name +
		"' and not exists (select from public.key_fills fill where fill.table_name = '" + sourceRuleFill(name) + "' and fill.done_at is not null)"
}

func (l RowSecurityList) betweenWalks(parent string, steps []propagationStep) string {
	var waiting strings.Builder
	for _, step := range steps {
		if !step.above && l[parent].SourceRule && l[step.table].SourceRuleFor != "" {
			fmt.Fprintf(&waiting, " and not (fill.table_name = '%s' and fill.done_at is not null and not exists (select from public.key_fills own where own.table_name = '%s' and own.started_at is not null))",
				step.table, sourceRuleFill(step.table))
		}
	}
	return waiting.String()
}

func (l RowSecurityList) lacksSourceRule(name string, column func(string) string) string {
	return ofRow(l[name].SourceRuleFor, column) + " and (" + column("source_rule_required") + " is null or " + column("words_unread") + " is null)"
}
