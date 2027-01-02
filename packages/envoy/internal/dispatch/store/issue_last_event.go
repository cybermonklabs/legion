package store

// IssueNewestEventID is the id of the newest event of the issue whose key the SQL expression key
// names, as a scalar subquery: null for an issue with no event, since the subquery then answers no
// row. It is grouped by issue_key, which turns off the planner's min/max rewrite (order by id desc
// limit 1), whose backward scan of the primary key would pass every newer event of other issues.
// The broker's append (events.Broker) reads it for an issue with no row of issue_last_event, which
// is one with no event yet; migration 20261203094525's delete trigger writes the same read in its
// own SQL.
func IssueNewestEventID(key string) string {
	return `(select max(e.id) from events e where e.issue_key = ` + key + ` group by e.issue_key)`
}

// IssueLastEventOnConflict is the conflict clause of an insert into issue_last_event aliased
// alias: the row an issue already has takes the inserted last_event_id only where its own is
// lower, so a newer id another writer stored stays. The broker's append (events.Broker) writes it;
// migration 20261203094525's triggers write the same guard in their own SQL.
func IssueLastEventOnConflict(alias string) string {
	return `on conflict (key) do update set last_event_id = excluded.last_event_id
		  where ` + alias + `.last_event_id < excluded.last_event_id`
}
