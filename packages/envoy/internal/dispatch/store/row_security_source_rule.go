package store

import (
	"cmp"
	"strings"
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

func sourceRuledRow(edge RowSecurityParent, predicate string, read stampReader) string {
	if read != nil {
		return read.exists(edge, predicate)
	}
	rows := "exists (select from public." + edge.Table + " p where (" + edge.On + ")"
	if predicate != "" {
		rows += " and " + predicate
	}
	return rows + ")"
}

func (l RowSecurityList) sourceRuledRows(name, predicate string, read stampReader) string {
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

func (l RowSecurityList) outlivesSource(name string, read stampReader) string {
	return "(" + l[name].SourceRuleFor + ") and t.source_rule_required is not null and t.words_unread is not null and not " +
		l.sourceRuledRows(name, "", read)
}

func (l RowSecurityList) sourceRuleOfRow(name string, read stampReader) (required, unread string) {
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

func (l RowSecurityList) lacksSourceRule(name string, column func(string) string) string {
	return ofRow(l[name].SourceRuleFor, column) + " and (" + column("source_rule_required") + " is null or " + column("words_unread") + " is null)"
}
