package ownerlocks

import (
	"go/ast"
	"go/constant"
	"go/types"
	"regexp"
	"slices"
	"strings"

	pg_query "github.com/pganalyze/pg_query_go/v6"
	pgquery "github.com/wasilibs/go-pgquery"
	"golang.org/x/tools/go/analysis"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/sjawhar/envoy/internal/lint/internal/astread"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
	"github.com/sjawhar/envoy/internal/lint/internal/sqltext"
)

var Analyzer = &analysis.Analyzer{
	Name:     "ownerlocks",
	Doc:      "reports a statement of a non-test file that locks a row of issues, artifacts, projects or asks at the update level, or takes any row lock on issues, artifacts or projects outside OwnerRowLockSites",
	Requires: []*analysis.Analyzer{sqltext.Analyzer},
	Run:      run,
}

var OwnerRowLockSites = map[string][]string{
	"internal/dispatch/events/broker.go": {"lockEventOwner"},
}

var parentPresenceProbes = [...]struct{ path, name, text string }{
	{"internal/dispatch/store/issue_sessions_fill.go", "Store.tryFillIssueSessionsBatch", parentPresenceFillFirst},
	{"internal/dispatch/store/issue_sessions_fill.go", "Store.tryFillIssueSessionsBatch", parentPresenceFillNext},
	{"internal/dispatch/store/issue_sessions_fill.go", "fillIssueSessionsFirstBatchQuery", parentPresenceFillFirst},
	{"internal/dispatch/store/issue_sessions_fill.go", "fillIssueSessionsNextBatchQuery", parentPresenceFillNext},
	{"internal/dispatch/store/issue_sessions_fill.go", "fillIssueSessionsBatchTail", parentPresenceFillTail},
	{"internal/dispatch/store/row_security_document_revisions.go", "documentRevisionBumpSQL", "  perform 1 from public.artifacts source where source.id = $1 for key share;\n  -- bump:probe"},
	{"internal/dispatch/store/row_security_document_revisions.go", "documentRevisionBumpSQL", "    perform 1 from public.issues source where source.key = $1 for key share;\n    if not found then\n      raise exception 'the named parent of question_owner_revisions is missing' using errcode = 'foreign_key_violation';\n    end if;\n    -- bump:issue-probe"},
	{"internal/dispatch/store/row_security_document_revisions.go", "documentRevisionBumpSQL", "    perform 1 from public.artifacts source where source.id = $2 for key share;\n    -- bump:artifact-probe"},
	{"internal/dispatch/store/row_security_document_revisions.go", "documentRevisionMaintenanceSQL", "  if tg_op <> 'DELETE' or old.issue_key is null then\n      \n  else\n    perform 1 from public.issues source where source.key = old.issue_key for key share;\n    if found then\n        \n    end if;\n  end if;"},
	{"internal/dispatch/store/row_security_document_revisions.go", "RowSecurityDocumentRevisionsSQL", parentPresenceRetainedArtifact},
	{"internal/dispatch/store/row_security_document_revisions.go", "retainedArtifactQuestionRevisionsSQL", parentPresenceRetainedArtifact},
	{"internal/dispatch/store/row_security_issue_sessions.go", "RowSecurityIssueSessionsSQL", "-- Deferred event maintenance cannot create a pair after its live issue has disappeared.\n" + parentPresenceIssueSessions + "  "},
	{"internal/dispatch/store/row_security_issue_sessions.go", "issueSessionsParentFunctionsSQL", parentPresenceIssueSessions},
}

const parentPresenceFillFirst = `
	with batch as materialized (
		select issue_key, seq, actor, created_at
		  from events
		 where issue_key is not null
		 order by issue_key, seq
		 limit $1
	), ` + parentPresenceFillTail

const parentPresenceFillNext = `
	with batch as materialized (
		select issue_key, seq, actor, created_at
		  from events
		 where (issue_key, seq) > ($1, $2)
		 order by issue_key, seq
		 limit $3
	), ` + parentPresenceFillTail

const parentPresenceFillTail = `pairs as (
		select issue_key, actor->>'id' as session_id, min(created_at) as first_at
		  from batch
		 where actor->>'kind' = 'session' and actor->>'id' is not null
		 group by issue_key, actor->>'id'
	), parents as materialized (
		select issue.key
		  from public.issues issue
		 where issue.key in (select issue_key from pairs)
		 order by issue.key
		   for key share of issue nowait
	), filled as (
		insert into issue_sessions (issue_key, session_id, first_at)
		select pairs.issue_key, pairs.session_id, pairs.first_at
		  from pairs join parents on parents.key = pairs.issue_key
		on conflict (issue_key, session_id) do update
		   set first_at = excluded.first_at
		 where excluded.first_at < issue_sessions.first_at
		returning 1
	), last_row as (
		select issue_key, seq
		  from batch
		 order by issue_key desc, seq desc
		 limit 1
	)
	select (select count(*) from filled),
	       (select issue_key from last_row),
	       (select seq from last_row)
`

const parentPresenceRetainedArtifact = `create or replace function public.artifacts_question_revisions() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  if tg_op = 'INSERT' then
    perform question_owner_bump(new.issue_key, null);
    return null;
  end if;
  if tg_op = 'DELETE' then
    insert into public.question_document_removals (artifact_id) values (old.id) on conflict (artifact_id) do nothing;
    update public.question_document_revisions set project_key = project_key where artifact_id = old.id;
    update public.question_version_revisions set project_key = project_key where artifact_id = old.id;
    update public.question_owner_revisions set project_key = project_key where artifact_id = old.id;
  end if;
  perform question_document_bump(old.id);
  if tg_op = 'DELETE' then
    if old.is_primary then
      perform 1 from public.issues source where source.key = old.issue_key for key share;
      if found then
        perform question_owner_bump(old.issue_key, null);
      end if;
    end if;
    return null;
  end if;
  perform question_document_bump(new.id);
  if old.is_primary is distinct from new.is_primary or old.issue_key is distinct from new.issue_key then
    if old.is_primary then
      perform question_owner_bump(old.issue_key, null);
    end if;
    if new.is_primary then
      perform question_owner_bump(new.issue_key, null);
    end if;
  end if;
  return null;
end $$;
revoke all on function public.artifacts_question_revisions() from public;
`

const parentPresenceIssueSessions = `create or replace function public.recompute_issue_session(p_issue_key text, p_session_id text) returns void
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  earliest timestamptz;
begin
  insert into public.issue_sessions (issue_key, session_id, first_at)
  select issue.key, p_session_id, 'infinity'::timestamptz
    from public.issues issue
   where issue.key = p_issue_key
     for key share of issue
  on conflict (issue_key, session_id) do update
     set first_at = public.issue_sessions.first_at;

  select min(e.created_at)
    into earliest
    from public.events e
   where e.issue_key = p_issue_key
     and e.actor->>'kind' = 'session'
     and e.actor->>'id' = p_session_id;

  if earliest is null then
    delete from public.issue_sessions s
     where s.issue_key = p_issue_key
       and s.session_id = p_session_id;
  else
    update public.issue_sessions s
       set first_at = earliest
     where s.issue_key = p_issue_key
       and s.session_id = p_session_id;
  end if;
end;
$$;
revoke all on function public.recompute_issue_session(text, text) from public;
create or replace function public.events_issue_sessions_inserted() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  insert into public.issue_sessions (issue_key, session_id, first_at)
  select new.issue_key, new.actor->>'id', new.created_at
    from public.issues issue
   where issue.key = new.issue_key
     and exists (select from public.events event where event.id = new.id)
     for key share of issue
  on conflict (issue_key, session_id) do update
     set first_at = excluded.first_at
   where excluded.first_at < public.issue_sessions.first_at;
  return null;
end;
$$;
revoke all on function public.events_issue_sessions_inserted() from public;
`

var ownerLockTables = []string{"issues", "artifacts", "projects", "asks"}

var ownerRowTables = []string{"issues", "artifacts", "projects"}

var (
	updateClause   = regexp.MustCompile(`\bfor\s+update\b`)
	rowLockClause  = regexp.MustCompile(`\bfor\s+(?:update|no\s+key\s+update|share|key\s+share)\b`)
	ownerLockTable = regexp.MustCompile(`\b(?:` + strings.Join(ownerLockTables, "|") + `)\b`)
	ownerRowTable  = regexp.MustCompile(`\b(?:` + strings.Join(ownerRowTables, "|") + `)\b`)
)

// Excluded names each package, with the packages under it, whose statements the rule does not
// read, with the reason.
var Excluded = map[string]string{
	report.ModulePath + "/internal/lint": "the code-rule analyzers hold the statements their rules are about as data, such as " +
		"lockwaits.Exemptions' row locks, and send no statement to Postgres",
}

func excluded(path string) bool {
	for prefix := range Excluded {
		if path == prefix || strings.HasPrefix(path, prefix+"/") {
			return true
		}
	}
	return false
}

func run(pass *analysis.Pass) (any, error) {
	if excluded(strings.TrimSuffix(pass.Pkg.Path(), "_test")) {
		return nil, nil
	}
	folded := pass.ResultOf[sqltext.Analyzer].(*sqltext.Result)
	for _, file := range folded.Files {
		if file.Test {
			continue
		}
		site, ok := report.SiteOf(pass, file.Syntax.Package)
		if !ok {
			continue
		}
		seen := map[string]bool{}
		for _, statement := range file.Statements() {
			if !strings.Contains(statement.Text, "for ") {
				continue
			}
			offence := where(statement) + ": " + statement.Text
			if seen[offence] {
				continue
			}
			update := updateClause.MatchString(statement.Text) && ownerLockTable.MatchString(statement.Text)
			row := rowLockClause.MatchString(statement.Text) && ownerRowTable.MatchString(statement.Text)
			if !update && !row {
				continue
			}
			if parsedUpdate, parsedRow, known := statementOwnerLocks(pass, statement); known {
				update, row = parsedUpdate, parsedRow
			}
			if update {
				seen[offence] = true
				report.Reportf(pass, statement.Expr.Pos(), "%s locks a row of %s at the update level, which the room lock's rule refuses: %q. "+
					"Take a weaker level, unless the transaction deletes the row or changes a key column, which the weaker levels do not cover: then revisit the rule at lockDocumentRoom",
					place(statement), strings.Join(ownerLockTables, ", "), statement.Text)
				continue
			}
			if row && !ownerRowLockSite(site.Path, statement) {
				if parentPresenceProbe(site.Path, statement, folded) {
					continue
				}
				seen[offence] = true
				report.Reportf(pass, statement.Expr.Pos(), "%s takes a row lock on %s outside the owner lock's own owner-row locks (ownerlocks.OwnerRowLockSites: events.lockEventOwner): %q. "+
					"Take the owner's advisory lock (store.LockOwner, LockOwners, LockOwnersShared or TryLockOwners) and read the row plainly in the statement after it",
					place(statement), strings.Join(ownerRowTables, ", "), statement.Text)
			}
		}
	}
	return nil, nil
}

func constantStatement(pass *analysis.Pass, statement sqltext.Statement) (string, bool) {
	if text, ok := astread.StringValue(pass, statement.Expr); ok {
		return text, true
	}
	if name, ok := statement.Expr.(*ast.Ident); ok {
		if object, ok := pass.TypesInfo.ObjectOf(name).(*types.Const); ok && object.Val().Kind() == constant.String {
			return constant.StringVal(object.Val()), true
		}
	}
	return "", false
}

func selectOwnerLocks(sql string) (update, row, known bool) {
	if strings.ContainsAny(sql, "%\x00") {
		return false, false, false
	}
	defer func() {
		if recover() != nil {
			known = false
		}
	}()
	tree, err := pgquery.Parse(sql)
	if err != nil || len(tree.GetStmts()) == 0 {
		return false, false, false
	}
	for _, statement := range tree.GetStmts() {
		if statement.GetStmt().GetSelectStmt() == nil {
			return false, false, false
		}
	}
	known = visitOwnerLocks(tree.ProtoReflect(), 0, &update, &row)
	return update, row, known
}

const maxLockDepth = 128

func visitOwnerLocks(message protoreflect.Message, depth int, update, row *bool) bool {
	if depth > maxLockDepth {
		return false
	}
	switch node := message.Interface().(type) {
	case *pg_query.SelectStmt:
		if node.GetWithClause() != nil || node.GetIntoClause() != nil || node.GetOp() != pg_query.SetOperation_SETOP_NONE {
			return false
		}
		if !selectLockTargets(node, depth, update, row) {
			return false
		}
	case *pg_query.RangeSubselect:
		return false
	}
	known := true
	message.Range(func(field protoreflect.FieldDescriptor, value protoreflect.Value) bool {
		switch {
		case field.Kind() != protoreflect.MessageKind:
		case field.IsList():
			list := value.List()
			for i := range list.Len() {
				if !visitOwnerLocks(list.Get(i).Message(), depth+1, update, row) {
					known = false
					break
				}
			}
		default:
			known = visitOwnerLocks(value.Message(), depth+1, update, row)
		}
		return known
	})
	return known
}

func selectLockTargets(selected *pg_query.SelectStmt, depth int, update, row *bool) bool {
	if len(selected.GetLockingClause()) == 0 {
		return true
	}
	relations := map[string]string{}
	for _, from := range selected.GetFromClause() {
		if !addLockRelations(from, depth+1, relations) {
			return false
		}
	}
	for _, clause := range selected.GetLockingClause() {
		lock := clause.GetLockingClause()
		switch lock.GetStrength() {
		case pg_query.LockClauseStrength_LCS_FORUPDATE,
			pg_query.LockClauseStrength_LCS_FORNOKEYUPDATE,
			pg_query.LockClauseStrength_LCS_FORSHARE,
			pg_query.LockClauseStrength_LCS_FORKEYSHARE:
		default:
			return false
		}
		if len(lock.GetLockedRels()) == 0 {
			for _, table := range relations {
				*update = *update || lock.GetStrength() == pg_query.LockClauseStrength_LCS_FORUPDATE && slices.Contains(ownerLockTables, table)
				*row = *row || slices.Contains(ownerRowTables, table)
			}
			continue
		}
		for _, target := range lock.GetLockedRels() {
			relation := target.GetRangeVar()
			if relation == nil || relation.GetSchemaname() != "" || relation.GetCatalogname() != "" {
				return false
			}
			table, resolved := relations[relation.GetRelname()]
			if !resolved {
				return false
			}
			*update = *update || lock.GetStrength() == pg_query.LockClauseStrength_LCS_FORUPDATE && slices.Contains(ownerLockTables, table)
			*row = *row || slices.Contains(ownerRowTables, table)
		}
	}
	return true
}

func addLockRelations(node *pg_query.Node, depth int, relations map[string]string) bool {
	if depth > maxLockDepth {
		return false
	}
	if relation := node.GetRangeVar(); relation != nil {
		alias := relation.GetRelname()
		if relation.GetAlias() != nil {
			alias = relation.GetAlias().GetAliasname()
		}
		if alias == "" || relation.GetRelname() == "" {
			return false
		}
		if _, duplicate := relations[alias]; duplicate {
			return false
		}
		relations[alias] = strings.ToLower(relation.GetRelname())
		return true
	}
	if join := node.GetJoinExpr(); join != nil && join.GetAlias() == nil && join.GetJoinUsingAlias() == nil {
		return addLockRelations(join.GetLarg(), depth+1, relations) && addLockRelations(join.GetRarg(), depth+1, relations)
	}
	return false
}

func ownerRowLockSite(path string, statement sqltext.Statement) bool {
	for file, sites := range OwnerRowLockSites {
		if !strings.HasSuffix("/"+path, "/"+file) {
			continue
		}
		if statement.Function != "" && slices.Contains(sites, statement.Function) ||
			statement.Value != "" && slices.Contains(sites, statement.Value) {
			return true
		}
	}
	return false
}

func parentPresenceProbe(path string, statement sqltext.Statement, folded *sqltext.Result) bool {
	for _, probe := range parentPresenceProbes {
		if probe.path != path || probe.name != where(statement) {
			continue
		}
		text, known := folded.Text(statement.Expr)
		if known && text == probe.text {
			return true
		}
	}
	return false
}

func where(statement sqltext.Statement) string {
	if statement.Function != "" {
		return statement.Function
	}
	return statement.Value
}

func place(statement sqltext.Statement) string {
	if name := where(statement); name != "" {
		return "the statement in " + name
	}
	return "the statement"
}
