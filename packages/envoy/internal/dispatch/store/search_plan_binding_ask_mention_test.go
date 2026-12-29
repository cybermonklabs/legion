package store

import (
	"strings"
	"testing"
)

const (
	askMentionTask = ":::plan_task{#build needs=\"dispatch://HUSHKEY-1/artifact/plan-md#b-umbraflint\" issue=\"dispatch://HUSHKEY-2\" role=\"implementer\"}\n" +
		"Search the cinnabar compass.\n:::\n"
	askMentionNeedsTask = ":::plan_task{#build needs=\"dispatch://HUSHKEY-1/artifact/plan-md#b-umbraflint\"}\nSearch the cinnabar compass.\n:::\n"
	askMentionIssueTask = ":::plan_task{#build issue=\"dispatch://HUSHKEY-2\"}\nSearch the cinnabar compass.\n:::\n"
)

var askMentions = []struct{ form, markdown string }{
	{"prose", "A question opens with :::ask{ and its options.\n\n"},
	{"inline code", "Write `:::ask{#q}` to ask a question.\n\n"},
	{"code block", "```\n:::ask{#q}\n```\n\n"},
	{"list item", "- a question opens with :::ask{\n\n"},
	{"quote", "> a question opens with :::ask{\n\n"},
}

func planKeyLeaks(text string) bool {
	lower := strings.ToLower(text)
	return strings.Contains(lower, "hushkey") || strings.Contains(lower, "umbraflint")
}

func TestSearchDocumentTextCutsPlanValuesAfterAnAskMention(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := openMigratedTestStore(t, latestVersion)
	check := func(name, markdown string, hidden string) {
		t.Helper()
		var text string
		if err := db.Pool.QueryRow(ctx, `select search_document_text($1)`, markdown).Scan(&text); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		lower := strings.ToLower(text)
		if planKeyLeaks(text) || !strings.Contains(lower, "cinnabar") || (hidden != "" && strings.Contains(lower, hidden)) {
			t.Errorf("%s: search text %q holds a plan value or ask text, or lost the task's prose", name, text)
		}
	}
	for _, mention := range askMentions {
		check(mention.form+" with needs", mention.markdown+askMentionNeedsTask, "")
		check(mention.form+" with issue", mention.markdown+askMentionIssueTask, "")
	}
	check("a plan task alone", askMentionTask, "")
	check("a real ask block before a task",
		":::ask{#q urgency=\"med\"}\nShould the vellum question stay out of search?\n:::\n\n"+askMentionTask, "vellum")
	for _, footnote := range []struct{ form, markdown string }{
		{"a footnote", "Text[^1].\n\n[^1]: " + askMentionTask},
		{"a footnote with a list item", "Text[^1].\n\n[^1]: - " + askMentionTask},
		{"a footnote in a quote", "> Text[^1].\n>\n> [^1]: " + askMentionTask},
		{"a footnote in a list item", "- Text[^1].\n\n  [^1]: " + askMentionTask},
		{"a footnote with a long label", "Text[^a-b_c].\n\n[^a-b_c]: " + askMentionTask},
		{"a footnote after an ask mention", "Text[^1]. Write `:::ask{#q}`.\n\n[^1]: " + askMentionTask},
	} {
		check(footnote.form, footnote.markdown, "")
	}
	var roleAsk string
	if err := db.Pool.QueryRow(ctx, `select search_document_text($1)`,
		":::plan_task{#build role=\":::ask{\" issue=\"dispatch://HUSHKEY-2\"}\nSearch the cinnabar compass.\n:::\n").Scan(&roleAsk); err != nil {
		t.Fatal(err)
	}
	if planKeyLeaks(roleAsk) {
		t.Errorf("a task whose role value names an ask block: search text %q holds a plan value", roleAsk)
	}
}

func TestStoreWritesAfterAnAskMentionKeepPlanValuesOutOfSearch(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := openMigratedTestStore(t, latestVersion)
	seedSearchItemsProject(t, db)
	issue := seedSearchItemsIssue(t, db, 1, "Task plan after an ask mention")
	document := seedSearchItemsRow(t, db, "primary plan", `insert into artifacts
		(issue_key, project_key, slug, name, kind, is_primary, created_by)
		values ($1, 'SRCH', 'plan', 'plan.md', 'doc', true, $2) returning id::text`, issue, searchItemsAlice)
	seedSearchItemsVersion(t, db, document, 1, "Write `:::ask{#q}` to ask a question.\n\n"+askMentionTask)
	drainSearchItems(t, db)

	rows, err := db.Pool.Query(ctx, `
		select 'artifact_versions', search::text from artifact_versions where artifact_id = $1::uuid
		union all select 'document_search', search::text from document_search where artifact_id = $1::uuid
		union all select 'issues', search::text from issues where key = $2
		union all select 'search_items/' || kind || '/text', text from search_items
			where (kind, id) in (('document', $1::text), ('issue', $2))
		union all select 'search_items/' || kind || '/vector', search::text from search_items
			where (kind, id) in (('document', $1::text), ('issue', $2))`, document, issue)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	seen := make(map[string]bool)
	for rows.Next() {
		var location, value string
		if err := rows.Scan(&location, &value); err != nil {
			t.Fatal(err)
		}
		seen[location] = true
		if planKeyLeaks(value) || !strings.Contains(strings.ToLower(value), "cinnabar") {
			t.Errorf("%s holds a plan value or lost the task's prose: %s", location, value)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(seen) != 7 {
		t.Fatalf("checked %d representations, want 7: %v", len(seen), seen)
	}
}
