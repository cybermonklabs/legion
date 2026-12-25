package deliveryaudit_test

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/deliveryaudit"
)

var captureTables = []string{
	"projects", "issues", "artifacts", "artifact_versions", "asks", "ask_followers", "comments",
	"comment_mentions", "comment_deliveries", "delivery_intents", "comment_thread_follows", "events",
}

func captureLabels(t *testing.T, r *rig) *strings.Replacer {
	t.Helper()
	_, rows := r.query(t, `
		select id::text as id, '<comment ' || body || '>' as label from comments
		union all select id::text, '<ask ' || coalesce(issue_key, '') || '>' from asks
		union all select id::text, '<artifact ' || coalesce(issue_key, project_key) || '/' || slug || '>' from artifacts
		union all select i.id::text, '<intent ' || c.body || ' ' || i.target || ' ' || i.attempt || '>'
			from delivery_intents i join comments c on c.id = i.post_id
	`)
	var pairs []string
	for _, row := range rows {
		pairs = append(pairs, row["id"], row["label"])
	}
	return strings.NewReplacer(pairs...)
}

func captureRows(t *testing.T, r *rig, stage string) {
	t.Helper()
	labels := captureLabels(t, r)
	for _, table := range captureTables {
		_, rows := r.query(t, `select to_jsonb(captured)::text as row from `+table+` captured`)
		for _, row := range rows {
			fmt.Printf("ROW\t%s\t%s\t%s\n", stage, table, labels.Replace(row["row"]))
		}
	}
}

var captureTime = regexp.MustCompile(`\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d\.\d{6}Z`)

func captureScripts(t *testing.T, r *rig) {
	t.Helper()
	labels := captureLabels(t, r)
	clean := func(s string) string { return captureTime.ReplaceAllString(labels.Replace(s), "TS") }
	_, events := r.query(t, `
		select id::text as id,
			coalesce(issue_key, artifact_id::text, project_key, '') || ' ' || type || ' ' || coalesce(payload ->> 'id', '') as at,
			coalesce(array_to_string(published_destinations, ' '), '') as destinations,
			(published_at is not null)::text as published
		from events order by id`)
	eventAt := map[string]string{}
	sorted := func(destinations []string) string {
		slices.Sort(destinations)
		return strings.Join(destinations, " ")
	}
	for _, event := range events {
		eventAt[event["id"]] = clean(event["at"])
		fmt.Printf("SENT\t%s\tpublished=%s\trecorded=%s\tsent=%s\n", clean(event["at"]), event["published"],
			sorted(strings.Fields(strings.ReplaceAll(clean(event["destinations"]), ", ", "_"))), sorted(r.sent.sent(event["id"])))
	}
	for _, row := range r.audit(t, time.Now().Add(-time.Hour), time.Now().Add(time.Minute)) {
		row["event_id"] = eventAt[row["event_id"]]
		for _, column := range commentColumns {
			fmt.Printf("COMMENTS\t%s\t%s\t%s\t%s\n", clean(row["comment_id"]), row["target"], column, clean(row[column]))
		}
	}
	_, comments := r.query(t, `select id::text as id, body from comments order by body`)
	for _, comment := range comments {
		results := readResults(t, r.run(t, deliveryaudit.TraceSQL, map[string]string{"comment": comment["id"]}), "section")
		for _, result := range results {
			for _, row := range result.rows {
				if row["section"] == "transaction_events" {
					row["event_id"] = eventAt[row["event_id"]]
				}
				for _, column := range result.columns[1:] {
					fmt.Printf("TRACE\t%s\t%s\t%s\t%s\n", comment["body"], row["section"], column, clean(row[column]))
				}
			}
		}
	}
}
