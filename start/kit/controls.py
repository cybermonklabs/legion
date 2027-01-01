"""Each break by name: exact replacements that must match once, or the run stops."""
import subprocess, sys
D = 'packages/envoy/internal/dispatch/'
S, G, AB, CA, SH = D + 'api/search_as_of.go', D + 'api/search.go', D + 'docs/ask_blocks.go', D + 'docs/copied_asks.go', D + 'asof/shadows_asks.go'
MAIN = '3cdc0742bbd365e6410ca0c6ea834b7d0d983fed'
def base(*files): return [('git', f) for f in files]
OLD = '012c2576388c8f45af4c84eec6bef50e7422692e'
SHIM = ('append', S, "\nfunc searchAsOfEntryWrittenSince(table string) string { return \"no such filter of \" + table }\n")
READ = 'searchReadFailed(ctx, '
CONTROLS = {
    # the check's own controls
    'tests-against-every-issue': [
        (S, "var searchAsOfAsksOfProject = `($2 = '' or ` + searchAsOfIssueProject(\"k.issue_key\") + ` = $2", "var searchAsOfAsksOfProject = `($2 = '' or k.issue_key in (select present_issue.key from public.issues present_issue where present_issue.project_key = $2)"),
        (S, "`+project(searchAsOfIssueProject(\"m.issue_key\"))+\"", "`+map[bool]string{true: \" and ($2 = '' or m.issue_key in (select present_issue.key from public.issues present_issue where present_issue.project_key = $2))\", false: project(searchAsOfIssueProject(\"m.issue_key\"))}[scope == meaningOneProject]+\"")],
    'search-of-main': [('git', S), ('rename', S, 'searchAsOfPostFilters(', 'searchAsOfPostFiltersOfMain('), ('append', S, """
func searchAsOfPostFilters(table, post, cut string) string { return searchAsOfPostFiltersOfMain(table, cut) }
const searchWholeTexts = 32_000

func searchAsOfMeaningQueryComparing(versions store.TextVersions, ranksFirst bool, scope meaningProjectScope, whole, kinds searchKinds) string {
	return searchAsOfMeaningQueryWalking(versions, ranksFirst, scope, kinds)
}

func (s *server) searchKindsWithFewTexts(ctx context.Context, tx pgx.Tx, parameters searchParameters) (searchKinds, error) {
	return 0, nil
}
""")],
    'small-read-of-main': [(G, "\t\treturn displaymodel.SearchResponse{}, s.searchRefusal(ctx, err)\n\t}\n\tparameters.engine = &engine", "\t\treturn displaymodel.SearchResponse{}, err\n\t}\n\tparameters.engine = &engine")],
    'fill-read-500': [(G, "s.writeHandlerError(w, r, s.searchRefusal(r.Context(), err))", "s.writeHandlerError(w, r, err)")],
    'asks-at-the-cut-500': [(G, "\t\t\ttrace.fail(ctx, err)\n\t\t\treturn displaymodel.SearchResponse{}, s.searchRefusal(ctx, err)", "\t\t\ttrace.fail(ctx, err)\n\t\t\treturn displaymodel.SearchResponse{}, err")],
    'display-500': [(G, "\n\t\ttrace.fail(ctx, err)\n\t\treturn displaymodel.SearchResponse{}, s.searchRefusal(ctx, err)", "\n\t\ttrace.fail(ctx, err)\n\t\treturn displaymodel.SearchResponse{}, err")],
    # on the limit
    'limit-never': [(S, 'if parameters.project == "" || parameters', 'if parameters.project != "never" || parameters')],
    'limit-of-every-time': [(S, "x.model = $3 and x.embedded_at <= \"+cut)", "x.model = $3 and \"+cut+\" is not null\")")],
    'limit-counts-every-kind': [(S, "\t\tif kinds&(1<<kind) != 0 {\n\t\t\treturn \"0\"\n\t\t}\n", "")],
    'whole-but-walked': [(S, "\tif whole&(1<<kind) != 0 {\n\t\treturn searchNearestOfAll\n\t}\n\treturn searchNearestByIndex", "\treturn searchNearestByIndex")],
    'whole-dropped-on-the-way': [(G, "meaningOneProject, parameters.wholeKinds, parameters.kinds)", "meaningOneProject, 0, parameters.kinds)")],
    'post-kept-without-its-test': [
        (S, "on v.body = k.question || ' ' || ask_search_suffix(k.options, k.answer), q", "on true, q"),
        (S, "` on v.body = m.body, q", "` on true, q")],
    'changed-documents-status-of-today': [(S, "(select x.* from issues x where x.key = a.issue_key and v.search @@ q.tsq offset 0)", "(select x.* from public.issues x where x.key = a.issue_key and v.search @@ q.tsq offset 0)")],
    # the tester's, on the lines that changed since 012c2576
    'post-status-of-today': [(S, 'searchStatusFilter(searchAsOfIssueStatusOf(post+".issue_key", cut))', 'searchStatusFilter("(select now_issue.status from public.issues now_issue where now_issue.key = "+post+".issue_key)")')],
    'post-status-dropped': [(S, 'searchStatusFilter(searchAsOfIssueStatusOf(post+".issue_key", cut)) + `', '`')],
    'ask-of-any-project': [(S, 'where k.id = `+windowItemUUID+` and `+askProject+" and "+', 'where k.id = `+windowItemUUID+` and `+askProject[:0]+" true and "+')],
    'message-of-any-project': [(S, '`+project(searchAsOfIssueProject("m.issue_key"))+"', '`+project(searchAsOfIssueProject("m.issue_key"))[:0]+"')],
    'ask-without-the-documents-project': [(S, "($2 = '' or ` + searchAsOfIssueProject(\"k.issue_key\") + ` = $2\n                   or case when k.issue_key is null then ` + searchAsOfAskDocumentProject + ` = $2 end)`", "($2 = '' or ` + searchAsOfIssueProject(\"k.issue_key\") + ` = $2)`")],
    'message-readable-by-all': [(S, '+" and "+searchAsOfReadable("v.project_key")+searchAuthorFilter("m.author")', '+searchAuthorFilter("m.author")')],
    'ask-readable-by-all': [(S, 'and `+askProject+" and "+searchAsOfOwnedReadable("(k.issue_key is not null or "+searchAsOfAskSessionNow+" is null)", "v.project_key", searchAsOfAskSessionNow)+', 'and `+askProject+')],
    'hidden-asks-shown': [(S, 'searchAsOfVisibleItem("ask", windowItemUUIDOf("x")+"::text", seen)', '"true or "+searchAsOfVisibleItem("ask", windowItemUUIDOf("x")+"::text", seen)')],
    'message-deleted-kept': [(S, "and m.deleted_at is null and m.created_at <= `+cut+`\n", "and m.created_at <= `+cut+`\n")],
    'message-author-dropped': [(S, '+searchAuthorFilter("m.author")+searchAsOfPostFilters("messages", "m", cut)', '+searchAsOfPostFilters("messages", "m", cut)')],
    'ask-author-dropped': [(S, '+searchAuthorFilter("k.author")+searchAsOfPostFilters("asks", "k", cut)', '+searchAsOfPostFilters("asks", "k", cut)')],
    # the implementer's two fallback forms (infra-7377-search-sort 7b90e2b9), on this head
    # on the final form (311a2d22)
    'since-edits-ignored': [(S, "when ` + post + `.edited_at >= q.updated_since then ` + searchAsOfEditedAt(table, post+\".id\") + ` >= q.updated_since\n                           else false end)`", "else false end)`")],
    'since-edits-of-today': [(S, "then ` + searchAsOfEditedAt(table, post+\".id\") + ` >= q.updated_since", "then true")],
    'search-waits': [(G, '\t`set local plan_cache_mode = force_custom_plan`,\n}', '\t`set local plan_cache_mode = force_custom_plan`,\n\t`select pg_sleep(0.1)`,\n}')],
    'search-sleeps': [(S, 'return searchQOpener(12, true) + searchAsOfVersions(versions, ranksFirst, searchMeaningSeenParam, kinds) +', 'return strings.Replace(searchQOpener(12, true), "select", "select (select pg_sleep(0.1)) is null as slept,", 1) + searchAsOfVersions(versions, ranksFirst, searchMeaningSeenParam, kinds) +')],
}
def apply(name):
    for step in CONTROLS[name]:
        if step[0] == 'git':
            subprocess.run(['git', 'checkout', '-q', (step[2:] or [MAIN])[0], '--', step[1]], check=True); continue
        if step[0] == 'rename':
            old = open(step[1]).read(); assert step[2] in old; open(step[1], 'w').write(old.replace(step[2], step[3])); continue
        if step[0] == 'append':
            open(step[1], 'a').write(step[2]); continue
        if step[0] == 'git-hunk':
            _, path, start = step
            old = subprocess.run(['git', 'show', MAIN + ':' + path], check=True, capture_output=True, text=True).stdout
            now = open(path).read()
            cut = lambda s: s[s.index(start):s.index('\n}\n', s.index(start)) + 3]
            assert cut(old) != cut(now); open(path, 'w').write(now.replace(cut(now), cut(old))); continue
        path, was, new = step
        s = open(path).read()
        if s.count(was) != 1: sys.exit(f'PROVES NOTHING: {name}: {s.count(was)} matches in {path} for {was[:90]!r}')
        open(path, 'w').write(s.replace(was, new))
if __name__ == '__main__':
    if sys.argv[1] == 'list': print('\n'.join(CONTROLS))
    else: apply(sys.argv[1])
