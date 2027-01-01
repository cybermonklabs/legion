package store

import (
	"cmp"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

// A direct post is a comment of a conversation with an agent. It has no issue and no document, so its writer, the agent and
// the post that it answers say who reads it, as they do for a message.
const (
	directPost   = "t.direct_session_id is not null and t.issue_key is null and t.artifact_id is null"
	answeredPost = "coalesce(t.answers, t.reply_to)"
)

// directStamp names the stamp of a direct post. No other comment reaches it.
const directStamp = "direct"

// tablesOfOneComment hold rows that are about one comment and name nothing else.
var tablesOfOneComment = []string{
	"comment_block_state", "comment_block_texts", "comment_blocks", "comment_fallback_copies", "comment_mentions", "comment_thread_follows",
}

var directPostEventTypes = []string{"comment.answered", "comment.created", "comment.deleted", "comment.delivery", "comment.edited"}

var entriesBeforeDirectPosts = map[string]RowSecurityTable{}

// placeDirectPosts gives comments, and the tables that take their keys from one, the rule of a post without an issue or a
// document. The files before 20270101140000_direct_post_columns_other render beforeDirectPosts.
func placeDirectPosts(classes RowSecurityList) {
	change := func(name string, change func(table *RowSecurityTable)) {
		table := classes[name]
		entriesBeforeDirectPosts[name] = table
		table.Targets, table.Changes = slices.Clone(table.Targets), slices.Clone(table.Changes)
		change(&table)
		classes[name] = table
	}
	change("comments", func(table *RowSecurityTable) {
		quoted := rowOf("comments", directPost+" and (t.replies_to_quote is not null or t.replies_to_block is not null) and p.id = "+answeredPost)
		rewritten := requiredRowOf("asks", directPost+" and "+rewrittenAsk.On, directPost+" and "+rewrittenAsk.Required)
		table.Class, table.EachTarget = RowSecurityLink, true
		table.Owner, table.Writer, table.WriterActor = actorOwner("author"), true, "t.author"
		table.WriterWhen, table.WriterFactsFrom = directPost, "messages"
		table.Recipient, table.reachesUnseen = "'session:' || t.direct_session_id", true
		table.Answered = rowOf("comments", directPost+" and p.id = "+answeredPost)
		table.Targets = copiedRowsOf(from{quoted, secondProjectOf(quoted), rewritten})
		table.CopyChanges = []string{"answers", "reply_to", "replies_to_quote", "replies_to_block"}
		table.Unfound = heldByForeignKey + ", and only a comment without one falls to its writer"
		table.KeyOrder = []string{"created_at", "id"}
		table.KeyOrderReason = "a reply is written after the post it answers, so an earlier comment is taken before the replies that take its keys"
		table.Changes = append(table.Changes,
			RowSecurityParent{Table: "broadcasts", On: "p.id = t.broadcast_id", Late: true, LateWhen: "t.broadcast_id is not null"},
			rowOf("comments", "p.direct_session_id is not null and p.project_key is null and (p.answers = t.id or p.answers is null and p.reply_to = t.id)"))
	})
	for _, name := range tablesOfOneComment {
		change(name, func(table *RowSecurityTable) {
			table.Class, table.EachTarget, table.KeysOfParent = RowSecurityLink, true, true
			table.giveTargets(name, secondProjectsOf(table.Parents))
		})
	}
	change("comment_block_refs", func(table *RowSecurityTable) {
		table.Targets = append(table.Targets, secondProjectOf(commentOf("comment_id")))
	})
	change("comment_deliveries", func(table *RowSecurityTable) {
		table.giveTargets("comment_deliveries", from{copiedRowOf(secondProjectOf(commentOf("comment_id")))})
		table.ErrorAuthorFrom = "message_deliveries"
	})
	change("broadcasts", func(table *RowSecurityTable) {
		copies := rowOf("comments", "p.broadcast_id = t.id")
		table.Targets = append(table.Targets, copiedRowsOf(from{copies, secondProjectOf(copies)})...)
	})
	change("events", func(table *RowSecurityTable) {
		index := slices.IndexFunc(table.Parents, func(edge RowSecurityParent) bool { return edge.Table == "comments" })
		table.Targets = append(table.Targets, secondProjectOf(table.Parents[index]))
		table.EveryProjectWhen = eventsOfEveryProject(withoutCommentActs(judgedEventTypes), slices.Concat(ownerlessEventTypes, directPostEventTypes))
	})
	change("going_request_posts", func(table *RowSecurityTable) {
		post := secondProjectOf(commentOf("comment_id"))
		table.Targets = append(table.Targets, copiedRowOf(post), post)
	})
	change("search_text_versions", func(table *RowSecurityTable) {
		table.Owner = `case when t.project_key = '' then 'deployment' end`
		table.Targets = append(table.Targets, secondProjectOf(rowOf("comments", "t.kind = 'comment' and p.id::text = t.id")))
	})
	change("user_threads", func(table *RowSecurityTable) {
		table.Targets = append(table.Targets, secondProjectOf(rowOf("comments", "t.kind = 'comment' and p.id = t.thread_id")))
	})
}

func (l RowSecurityList) holdDirectPosts() bool { return l["comments"].WriterWhen != "" }

// directRootOfPerson finds the posts with which a person began a conversation. It is the predicate of comments_direct_roots.
const directRootOfPerson = `t.direct_session_id is not null
     and t.reply_to is null
     and t.author->>'kind' = 'user'
     and lower(t.author->>'id') = login`

// directPostEventArms are the conditions on the events that a comment writes where a message wrote its own. Each is the
// predicate of an index that holds these events alone, so a look-up reads two small indexes, and no event stands in both.
var directPostEventArms = map[string]string{
	"dispatch_comment_receipt_event_keys": `t.type in ('comment.accepted', 'comment.withdrawn')
     and t.payload->>'comment_id' = any(comment_ids)`,
	"dispatch_session_failed_delivery_event_keys": `t.actor->>'kind' = 'session' and t.type = 'comment.delivery' and t.payload->>'state' = 'failed'
     and t.actor->>'id' = session_id
     and t.created_at >= since and t.created_at <= through`,
}

func beforeDirectPosts(classes RowSecurityList) RowSecurityList {
	earlier := beforeCommentActTables(classes)
	for name, table := range entriesBeforeDirectPosts {
		now := earlier[name]
		table.Surface, table.Activated, table.Unkeyed, table.TargetOnly, table.onePlan, table.primaryKeyRead = now.Surface, now.Activated, now.Unkeyed, now.TargetOnly, now.onePlan, now.primaryKeyRead
		earlier[name] = table
	}
	return earlier
}

func contentBeforeDirectPosts() RowSecurityList {
	return contentOnlyRegistry(beforeJoinedStage(beforeDirectPosts(RowSecurityClasses)))
}

// stampsByWriterSQL renders two stamps for a table of which only some rows are placed by their writer: PostgreSQL then
// never loads the function that works out a writer for a row that has a parent.
func (l RowSecurityList) stampsByWriterSQL(name string) (string, error) {
	table := l[name]
	parented := table
	parented.Class, parented.EachTarget, parented.Targets, parented.CopyChanges = RowSecurityOwned, false, nil, nil
	parented.Writer, parented.WriterWhen, parented.WriterActor, parented.WriterFactsFrom, parented.FactsKeptWhen, parented.Recipient, parented.Owner = false, "", "", "", "", "", ""
	parented.Answered = RowSecurityParent{}
	written := table
	written.Parents, written.WriterWhen, written.GenericPlanStamp = nil, "", false
	var fixed strings.Builder
	for _, column := range rowSecurityStoredColumns(l, name) {
		switch column.Name {
		case table.KeyColumn(), table.OwnerColumn(), table.PartiesColumn():
		case table.TargetColumn():
			fmt.Fprintf(&fixed, "new.%[1]s := case when new.%[2]s = '%[3]s' then '{%[3]s}' else '{}' end;\n", column.Name, table.KeyColumn(), NobodyTarget)
		default:
			fmt.Fprintf(&fixed, "new.%s := %s;\n", column.Name, cmp.Or(defaultsOfAWholeRow[column.Name], "null"))
		}
	}
	var sql strings.Builder
	for _, stamp := range []struct {
		table RowSecurityTable
		form  stampForm
	}{
		{parented, stampForm{when: rowAlias.ReplaceAllString("("+table.WriterWhen+") is not true", "new."), fixed: fixed.String()}},
		{written, stampForm{name: directStamp, when: rowAlias.ReplaceAllString(table.WriterWhen, "new.")}},
	} {
		classes := maps.Clone(l)
		classes[name] = stamp.table
		one, err := classes.oneStampSQL(name, stamp.form)
		if err != nil {
			return "", err
		}
		sql.WriteString(one)
	}
	return sql.String(), nil
}

// writerFact says whether a column holds what is known about a row's writer or its recipient, rather than a key.
func writerFact(column string) bool {
	return strings.HasPrefix(column, "writer_") || strings.HasPrefix(column, "recipient_")
}

// factsOfTwinSQL gives a row the keys of the row with the same id in WriterFactsFrom, and all that is known there about its
// writer: a row that Dispatch copies says neither itself. A twin that the key fill has yet to reach leaves the row without
// keys, and the walk over this table gives them: it follows the one over the twin's, and waits before it begins for every
// transaction that could have seen the twin without its keys (prepareKeyFill). The row still keeps what the twin knows about
// its writer and its recipient, since it gets its keys from that alone where the twin is gone before the walk.
func (l RowSecurityList) factsOfTwinSQL(name string) (string, error) {
	twin := l[name].WriterFactsFrom
	if twin == "" {
		return "", nil
	}
	held := map[string]bool{}
	for _, column := range rowSecurityStoredColumns(l, twin) {
		held[column.Name] = true
	}
	var read, given, waiting []string
	for _, column := range rowSecurityStoredColumns(l, name) {
		if !held[column.Name] {
			return "", fmt.Errorf("row security: %s takes %s from %s, which has no such column", name, column.Name, twin)
		}
		takes := "    new." + column.Name + " := twin." + column.Name + ";\n"
		read, given = append(read, "held."+column.Name), append(given, takes)
		if writerFact(column.Name) {
			waiting = append(waiting, takes)
		} else {
			waiting = append(waiting, "    new."+column.Name+" := null;\n")
		}
	}
	return `if tg_op = 'INSERT' or replacing or was_unfilled then
  select ` + strings.Join(read, ", ") + ", (" + l.unfilledRow(twin, "held") + ") as waits into twin from public." + twin + ` held where held.id = new.id;
  if found and not twin.waits then
` + strings.Join(given, "") + `    return new;
  end if;
  if found and not exists (select from public.key_fills fill where fill.table_name = '` + twin + `' and fill.done_at is not null) then
` + strings.Join(waiting, "") + `    return new;
  end if;
end if;
`, nil
}

// errorProjectsOf are the projects that the message's attempt held names for its error, for the comment's attempt own. The mark of
// an unknown author says nothing where own names the author of the same error: an error that Dispatch wrote to the comment has
// its event under the comment's name, where the key fill does not look for a message's.
func errorProjectsOf(held, own string) string {
	named := "array_remove(" + held + ".copied_project_keys, null)"
	return "case when " + held + ".error_author is null and " + own + ".error_author is not null then array_remove(" + named + ", '" + EveryProjectTarget + "') else " + named + " end"
}

// errorAuthorOfTwinSQL gives an error all that the same attempt says in ErrorAuthorFrom about who wrote it: the author, the
// projects of everybody who wrote an error of the attempt, and the mark that keeps an error of an unknown author for readers
// of every project (errorProjectsOf). A null in the row's own copied_project_keys stays, since it says that the comment has no keys yet.
func (t RowSecurityTable) errorAuthorOfTwinSQL() string {
	if t.ErrorAuthorFrom == "" {
		return ""
	}
	return `if new.error is not null and (was_unfilled or ` + errorChanged + `) then
  select held.error_author, held.copied_project_keys into twin from public.` + t.ErrorAuthorFrom + ` held
  join public.messages sent on sent.id = held.message_id and sent.target = new.target
  where held.message_id = new.comment_id and held.attempt = new.attempt and held.error = new.error;
  if found then
    new.error_author := coalesce(new.error_author, twin.error_author);
    new.copied_project_keys := array(select distinct project from unnest(new.copied_project_keys || ` + errorProjectsOf("twin", "new") + `) project order by project);
  end if;
end if;
`
}

// parentKeysStampSQL renders the stamp of a KeysOfParent table. The lock has a statement of its own, so that the read after
// it sees the keys that the lock waited for.
func (l RowSecurityList) parentKeysStampSQL(name string) (string, error) {
	table := l[name]
	if len(table.Parents) != 1 || len(table.Targets) != 1 || table.Targets[0].On != table.Parents[0].On || table.Owner != "" || table.Writer || table.Parents[0].Copy || table.Parents[0].Required == "" {
		return "", fmt.Errorf("row security: %s is KeysOfParent and takes keys from more than one row", name)
	}
	parent := table.Parents[0]
	above := l[parent.Table]
	names, err := columnsRead(parent.On, "t")
	if err != nil {
		return "", err
	}
	on := rowAlias.ReplaceAllStringFunc(parent.On, func(alias string) string { return map[string]string{"p.": "p.", "t.": "new."}[alias] })
	own, given := l.KeyColumns(name), l.KeyColumns(parent.Table)
	if len(own) != len(given) {
		return "", fmt.Errorf("row security: %s cannot hold every key of %s", name, parent.Table)
	}
	read, into := make([]string, len(own)), make([]string, len(own))
	for index, column := range own {
		read[index], into[index] = "p."+given[index], "new."+column
		if given[index] == above.TargetColumn() {
			read[index] = "case when " + l.unfilledRow(parent.Table, "p") + " then null else p." + given[index] + " end"
		}
	}
	var sql strings.Builder
	fmt.Fprintf(&sql, `create or replace function public.%[1]s_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp%[10]s as $$
begin
if tg_op = 'INSERT' or %[2]s then
  perform 1 from public.%[3]s p where %[4]s for key share;
end if;
select %[5]s
  into %[6]s from public.%[3]s p where %[4]s;
if not found then
  new.%[7]s := '%[9]s'; new.%[8]s := '{%[9]s}'; new.target_owner_required := false; new.target_parties := '{}';
end if;
new.copied_project_keys := '{}'; new.copied_owner_required := false; new.copied_parties := '{}';
return new;
end
$$;
revoke all on function public.%[1]s_row_security_stamp() from public;
`, name, changedColumns(names), parent.Table, on, strings.Join(read, ", "), strings.Join(into, ", "), table.KeyColumn(), table.TargetColumn(), NobodyTarget, table.planSettings())
	columns := slices.Concat(names, own, []string{"copied_project_keys", "copied_owner_required", "copied_parties"})
	slices.Sort(columns)
	form := stampForm{}
	sql.WriteString(form.triggerSQL(name, columns))
	sql.WriteString(l.unfilledTriggerIn(name, form))
	return sql.String(), nil
}

// changedStatements are the functions and the triggers of the content tables that later renders in another form than earlier.
func changedStatements(earlier, later RowSecurityList) (string, error) {
	parts := func(classes RowSecurityList) (functions, triggers []string, err error) {
		rendered, err := rowSecuritySQL(classes, classes.contentSQLTables())
		if err != nil {
			return nil, nil, err
		}
		rest := installedTrigger.ReplaceAllStringFunc(rendered.Stamps, func(trigger string) string {
			triggers = append(triggers, trigger)
			return ""
		})
		return functionsOf(rest), triggers, nil
	}
	heldFunctions, heldTriggers, err := parts(earlier)
	if err != nil {
		return "", err
	}
	functions, triggers, err := parts(later)
	if err != nil {
		return "", err
	}
	var sql strings.Builder
	for _, function := range functions {
		if !slices.Contains(heldFunctions, function) && !sideTableWatermark.MatchString(function) {
			sql.WriteString(function)
		}
	}
	for _, trigger := range triggers {
		if !slices.Contains(heldTriggers, trigger) {
			sql.WriteString(trigger)
		}
	}
	return sql.String(), nil
}

// sideTableWatermark matches the function that RowSecurityErrorAuthorMarkSQL renders with a column more than the stage of
// all content tables does.
var sideTableWatermark = regexp.MustCompile(`^create or replace function public\.comment_side_table_watermark\(`)

const directPostStampsHead = `-- 20270101140020_direct_post_stamps.up.sql: a direct post, a comment of a conversation with an agent, takes the keys of its
-- writer, of the agent and of the post that it answers, as a message does. Its words, its deliveries, its events and its
-- broadcast take theirs from it.
-- A comment of an issue or a document keeps the short stamp that it had: the trigger of a direct post has a condition, so
-- PostgreSQL never loads that function for another comment. The rows below a comment copy its keys.
-- Replacing a function locks no table. The tables whose triggers change are locked at once or not at all, against writes
-- alone. No row is read or written: the key fill finds the direct posts that were stored before.
`

// RowSecurityDirectPostStampsSQL renders the stamps and the propagations that direct posts change.
func RowSecurityDirectPostStampsSQL() (string, error) {
	changed, err := changedStatements(contentBeforeDirectPosts(), contentOnlyRegistry(contentWithDirectPosts))
	if err != nil {
		return "", err
	}
	return triggersAtOnce(directPostStampsHead + "set local lock_timeout = '500ms';\n" + changed +
		RowSecurityClasses.commentSideTableWatermarkSQL(commentSideTables, map[string][]string{"comment_deliveries": {"error_author"}})), nil
}

const directPostLookupsHead = `-- 20270101140050_direct_post_lookups.up.sql: the functions that find rows of comments for a request apply the rule that
-- comments has now. dispatch_direct_message_keys also finds the posts of a person's conversations that are comments, and
-- the look-ups of receipts and of failed deliveries read the events that a comment writes in place of a message.
-- Each function keeps its name, its answer and its rights. No table is locked.
`

// RowSecurityDirectPostLookupsSQL renders each look-up that holds the rule of a table which direct posts change.
func RowSecurityDirectPostLookupsSQL() (string, error) {
	var sql strings.Builder
	sql.WriteString(directPostLookupsHead)
	for _, render := range []func(RowSecurityList) (string, error){
		RowSecurityBlockAnchorSQL, RowSecurityEventKeySQL, RowSecurityKeyLookupSQL, RowSecurityStatusCommentsSQL, RowSecurityTextSearchSQL,
	} {
		held, err := render(beforeDirectPosts(RowSecurityClasses))
		if err != nil {
			return "", err
		}
		now, err := render(withMessages(RowSecurityClasses))
		if err != nil {
			return "", err
		}
		before := functionsOf(held)
		for _, function := range functionsOf(now) {
			if !slices.Contains(before, function) {
				sql.WriteString(strings.Replace(function, "create function ", "create or replace function ", 1))
			}
		}
	}
	return sql.String(), nil
}

// functionsOf splits rendered SQL into its functions, each with the statements about its rights that follow it.
func functionsOf(sql string) []string {
	starts := functionStart.FindAllStringIndex(sql, -1)
	functions := make([]string, len(starts))
	for index, start := range starts {
		end := len(sql)
		if index+1 < len(starts) {
			end = starts[index+1][0]
		}
		functions[index] = sql[start[0]:end]
	}
	return functions
}

var (
	directPostColumns = tableStage{
		Step: "direct_post_columns", First: "20270101140001", Other: "20270101140000", Wait: "500ms",
		About: "A row of %s that a conversation with an agent holds stores its owner, the persons who read it and its second projects.\n" +
			"-- A constant default writes no stored row, and it is what the row of an issue or a document has, so none has to be filled again.",
		AboutOther: "A row of a conversation with an agent stores its owner, the persons who read it and its second projects in these tables too.\n" +
			"-- A constant default writes no stored row, and it is what the row of an issue or a document has, so none has to be filled again.",
	}
	directPostPolicies = tableStage{
		Step: "direct_post_policy", First: "20270101140031", Other: "20270101140030", Wait: "500ms",
		About:      "A row of %s that belongs to no project is for its owner and its parties, and one with second projects for who sees them all.",
		AboutOther: "A row of these tables that belongs to no project is for its owner and its parties, and one with second projects for who sees them all.",
	}
)

var defaultsOfAWholeRow = map[string]string{
	"target_project_keys": "'{}'", "target_owner_required": "false", "target_parties": "'{}'",
	"copied_project_keys": "'{}'", "copied_owner_required": "false", "copied_parties": "'{}'",
}

// RowSecurityDirectPostMigrations renders one file a table, as far as the table is busy, for the columns and for the
// policies that direct posts change.
func RowSecurityDirectPostMigrations() ([]RowSecurityMigration, error) {
	earlier, later := contentBeforeDirectPosts(), contentOnlyRegistry(contentWithDirectPosts)
	columns, policies := map[string]string{}, map[string]string{}
	for _, name := range later.contentSQLTables() {
		relation := pgx.Identifier{"public", name}.Sanitize()
		held := rowSecurityStoredColumns(earlier, name)
		var added, readable []string
		for _, column := range rowSecurityStoredColumns(later, name) {
			if slices.Contains(held, column) {
				continue
			}
			quoted := pgx.Identifier{column.Name}.Sanitize()
			value := ""
			if given := defaultsOfAWholeRow[column.Name]; given != "" {
				value = " default " + given
			}
			added, readable = append(added, "add column "+quoted+" "+column.Type+value), append(readable, quoted)
		}
		if len(added) != 0 {
			columns[name] = "alter table " + relation + " " + strings.Join(added, ", ") + ";\n" +
				readerColumnGrantsSQL("    grant select ("+strings.Join(readable, ", ")+") on "+relation+" to dispatch_reader;\n")
		}
		if later[name].ClosedLater != "" || later[name].Class == RowSecurityOpen {
			continue
		}
		before, err := rowSecurityPolicies(earlier, name)
		if err != nil {
			return nil, err
		}
		after, err := rowSecurityPolicies(later, name)
		if err != nil {
			return nil, err
		}
		if len(before) != len(after) {
			return nil, fmt.Errorf("row security: direct posts give %s another number of policies", name)
		}
		for index, policy := range after {
			if held := before[index]; held.Using != policy.Using || held.WithCheck != policy.WithCheck {
				policies[name] += "alter policy " + policy.Name + " on " + relation + " using (" + policy.Using + ") with check (" + policy.WithCheck + ");\n"
			}
		}
	}
	var migrations []RowSecurityMigration
	for _, stage := range []struct {
		tableStage
		parts map[string]string
	}{{directPostColumns, columns}, {directPostPolicies, policies}} {
		files, err := later.tableMigrations(stage.tableStage, stage.parts)
		if err != nil {
			return nil, err
		}
		migrations = append(migrations, files...)
	}
	return migrations, nil
}
