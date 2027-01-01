package store

import (
	"cmp"
	"maps"
	"slices"
	"strings"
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
			unread += " or not " + sourceRuledRow(edge, "", read) + " and (" + edge.Awaited + ")"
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

func (l RowSecurityList) lacksSourceRule(name string, column func(string) string) string {
	return ofRow(l[name].SourceRuleFor, column) + " and (" + column("source_rule_required") + " is null or " + column("words_unread") + " is null)"
}
