package store

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

const listedPullRequestNumber = `case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end`

// repository is the SQL over row t of the repository whose source rule it takes.
func (t RowSecurityTable) repository() string { return cmp.Or(t.Repository, "t.repo") }

// ofRow renders sql, which is over row t, with column giving each column of that row.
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

// unstoredPullRequest is whether the jsonb array numbers holds a pull request of repository that Dispatch stores nothing
// of. The branch of such a pull request can name an issue of a hidden project, so its words count as not read.
func unstoredPullRequest(numbers, repository string) string {
	return "exists (select from jsonb_array_elements(" + numbers + ") listed(number) where listed.number not in ('0', 'null') and not exists (" +
		"select from public.pull_request_items item where item.repo = lower(" + repository + ") and item.number = " + listedPullRequestNumber + "))"
}

// unrecordedCommit is whether a stored pull request has the commit of edge as its head or a former head, and no item
// records it for row t yet. The record brings the claims of the pull request, so until then its words count as not read.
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

// sourceRuledRow is whether predicate holds for a row that edge gives row t, or whether there is one where predicate is
// empty.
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

// sourceRuledRows is sourceRuledRow for all the edges by which a row of name takes the source rule.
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

// outlivesSource is whether row t holds the keys that it took from a row about a repository, and no such row stands.
func (l RowSecurityList) outlivesSource(name string, read *stampSourceCache) string {
	return "(" + l[name].SourceRuleFor + ") and t.source_rule_required is not null and t.words_unread is not null and not " +
		l.sourceRuledRows(name, "", read)
}

// sourceRuleOfRow renders both source-rule keys of row t. A pull request whose claims are not settled leaves a key null
// beside any other pull request of the row, so that the row counts as unfilled until the last one settles.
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

// sourceRulePredicate renders who reads a row of a table whose rows store the source rule. A null key reads as a pull
// request with unread words, which leaves the row to full members, and to all of them while no project is private. An
// anonymous viewer brings no repository list, so it reads no row that needs one.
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

// sourceRuleKeyCheck is whether a row holds its targets and both source-rule keys.
func sourceRuleKeyCheck(table RowSecurityTable) string {
	target := pgx.Identifier{table.TargetColumn()}.Sanitize()
	return target + " is not null and array_position(" + target + ", null) is null and not ('' = any(" + target + "))" +
		" and target_owner_required is not null and target_parties is not null and source_rule_required is not null and words_unread is not null"
}

// sourceRuleFill is the progress of the walk of name for its source rule, which is the last to look for rows without keys.
func sourceRuleFill(name string) string { return name + "_source_rule" }

// leftToFill is whether an update leaves row old, which has no keys, to the fill. The row can name an item that another
// transaction is storing, whose insert passes over the row until the fill begins. The fill waits for that transaction and
// comes back to a row without keys until a walk finds none, while an update that wrote keys could have missed the item.
func (l RowSecurityList) leftToFill(name string) string {
	if !l[name].SourceRule || !slices.ContainsFunc(l[name].edges(), func(edge RowSecurityParent) bool { return l[edge.Table].LeavesUnfilled }) {
		return ""
	}
	return "tg_op = 'UPDATE' and (" + l.unfilledRow(name, "old") + ") and current_setting('" + keyFillTable + "', true) is distinct from '" + name +
		"' and not exists (select from public.key_fills fill where fill.table_name = '" + sourceRuleFill(name) + "' and fill.done_at is not null)"
}

// betweenWalks takes out of the started fills, a row of key_fills named fill, a table below parent whose first walk has ended
// and whose walk for the source rule has not begun. An earlier release can have ended that first walk, and the first keys
// of one row of parent would stamp every row that names it.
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

// sourceRuleKeyFills fill again each table that takes its source rule, under a progress of its own: an earlier release
// can have ended the fill of its targets. A table comes after the tables that it takes the rule from, as in existing. A
// table whose rows only copy such a row comes last.
func sourceRuleKeyFills(existing []keyFill) []keyFill {
	var fills, copies []keyFill
	for _, fill := range existing {
		table := RowSecurityClasses[fill.table]
		if fill.progress != "" || !table.SourceRule {
			continue
		}
		own := keyFill{table: fill.table, progress: sourceRuleFill(fill.table)}
		if table.SourceRuleFor != "" {
			copies = append(copies, own)
			continue
		}
		fills = append(fills, own)
	}
	return append(fills, copies...)
}

// lacksSourceRule is whether a row of name that copies a row about a repository lacks a source-rule key, over the
// columns that column gives.
func (l RowSecurityList) lacksSourceRule(name string, column func(string) string) string {
	return ofRow(l[name].SourceRuleFor, column) + " and (" + column("source_rule_required") + " is null or " + column("words_unread") + " is null)"
}
