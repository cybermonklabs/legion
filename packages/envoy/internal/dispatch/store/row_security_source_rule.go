package store

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

const listedPullRequestNumber = `case when listed.number::text ~ '^[1-9][0-9]{0,9}$' then case when listed.number::text::bigint <= 2147483647 then listed.number::text::integer end end`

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
		"select from public.pull_request_items item where item.repo = " + ItemRepositorySQL(repository) + " and item.number = " + listedPullRequestNumber + "))"
}

func unrecordedCommit(edge RowSecurityParent, repository string) string {
	return `exists (select from (select given.sha, ` + itemSpellings("given.repo") + ` as spellings
			from (select ` + edge.Value + ` as sha, ` + ItemRepositorySQL(repository) + ` as repo) given) named cross join lateral (
		select h.repo, h.number from public.pull_request_heads h where lower(h.repo) = any(named.spellings) and h.head_sha = named.sha
		union all select h.repo, h.number from public.pull_request_heads h
			where h.read_via is not null and h.head_sha = named.sha and lower(h.read_via) = any(named.spellings)
		union all select h.repo, h.number from public.pull_request_former_heads f
			join public.pull_request_heads h on h.repo = f.repo and h.number = f.number
			where f.head_sha = named.sha and (lower(h.repo) = any(named.spellings) or lower(h.read_via) = any(named.spellings))
		) stored where not exists (select from public.pull_request_item_heads p where (` + edge.On + `)
			and p.repo = ` + ItemRepositorySQL("stored.repo") + ` and p.number = stored.number))`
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
	unread = some("p.words_unread")
	if table.PullRequests != "" {
		unread += " or " + unstoredPullRequest(table.PullRequests, table.repository())
	}
	for _, edge := range table.Targets {
		if edge.Table == "pull_request_item_heads" {
			unrecorded := unrecordedCommit(edge, table.repository())
			if read != nil {
				unrecorded = read.ownerValue(unrecorded) + "::boolean"
			}
			unread += " or " + unrecorded
		}
		if edge.Awaited != "" {
			awaited := edge.Awaited
			if read != nil {
				for _, known := range table.Targets {
					if known.Second && !known.Copy && l.gives(known) {
						awaited = strings.ReplaceAll(awaited, "exists (select from public."+known.Table+" p where "+known.On+")", read.exists(known, ""))
					}
				}
			}
			unread += " or not " + sourceRuledRow(edge, "", read) + " and (" + awaited + ")"
		}
	}
	protected := "not " + some("") + " or " + some("p.source_rule_required") + " or " + unread
	settled := func(column, held string) string {
		unfilled := some("p." + column + " is null")
		if table.SourceRuleFor != "" {
			unfilled = "not (" + table.SourceRuleFor + ") or " + unfilled
		}
		return "case when " + unfilled + " then null::boolean else " + held + " end"
	}
	return settled("source_rule_required", protected), settled("words_unread", unread)
}

// sourceRulePredicate renders who reads a row of a table whose rows store the source rule. A null key reads as a pull
// request with unread words, which leaves the row to full members, and to all of them while no project is private.
func sourceRulePredicate(table RowSecurityTable, name string, column func(string) string, viewer RowSecurityViewer) string {
	among := func(repositories string) string {
		return ItemRepositorySQL(ofRow(table.repository(), column)) + " = any((" + repositories + ")::text[])"
	}
	source := "(" + viewer.Open + ") and not " + among(viewer.ClosedRepositories) +
		" and (" + column("words_unread") + " is false or not " + among(viewer.HiddenNamedRepositories) + ")"
	if len(table.Targets) == 0 {
		return "(" + source + ")"
	}
	target, exempt := column(table.TargetColumn()), column("source_rule_required")+" is false"
	if name == "delivery_changes" {
		exempt += " or (" + column("repo") + " like '%/%') is not true"
	}
	return rowSecurityTargetPredicate(table, column, viewer) +
		" and case when " + exempt + " then cardinality(" + target + ") > 0 or (" + viewer.Open + ") else " + source + " end"
}

func sourceRuleKeyCheck(table RowSecurityTable) string {
	target := pgx.Identifier{table.TargetColumn()}.Sanitize()
	return target + " is not null and array_position(" + target + ", null) is null and not ('' = any(" + target + "))" +
		" and target_owner_required is not null and target_parties is not null and source_rule_required is not null and words_unread is not null"
}

// sourceRuleFill names the step of the key fill that gives name its source rule. An earlier release fills the other keys of
// a table that takes the rule for some of its rows alone, so those rows get it in a step of its own.
func (l RowSecurityList) sourceRuleFill(name string) string {
	if l[name].SourceRuleFor == "" {
		return name
	}
	return name + "_source_rule"
}

func (l RowSecurityList) copiedRuleFills() []keyFill {
	var fills []keyFill
	for _, name := range slices.Sorted(maps.Keys(l)) {
		if l[name].installed() && l[name].SourceRuleFor != "" {
			fills = append(fills, keyFill{table: name, progress: l.sourceRuleFill(name)})
		}
	}
	return fills
}

func (l RowSecurityList) leftToFill(name string) string {
	if !l[name].SourceRule || !slices.ContainsFunc(l[name].edges(), func(edge RowSecurityParent) bool { return l[edge.Table].LeavesUnfilled }) {
		return ""
	}
	return "tg_op = 'UPDATE' and (" + l.unfilledRow(name, "old") + ") and current_setting('" + keyFillTable + "', true) is distinct from '" + name +
		"' and not exists (select from public.key_fills fill where fill.table_name = '" + l.sourceRuleFill(name) + "' and fill.started_at is not null)"
}

func (l RowSecurityList) betweenWalks(parent string, steps []propagationStep) string {
	var waiting strings.Builder
	for _, step := range steps {
		if !step.above && l[parent].SourceRule && l[step.table].SourceRuleFor != "" {
			fmt.Fprintf(&waiting, " and not (fill.table_name = '%s' and fill.done_at is not null and not exists (select from public.key_fills own where own.table_name = '%s' and own.started_at is not null))",
				step.table, l.sourceRuleFill(step.table))
		}
	}
	return waiting.String()
}

func (l RowSecurityList) lacksSourceRule(name string, column func(string) string) string {
	return ofRow(l[name].SourceRuleFor, column) + " and (" + column("source_rule_required") + " is null or " + column("words_unread") + " is null)"
}
