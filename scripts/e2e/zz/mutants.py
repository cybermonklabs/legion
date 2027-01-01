import pathlib
import sys

D = "packages/envoy/internal/dispatch/"
M = {
    "stored-excerpt": [(D + "refs/excerpts.go", "select r.from_id, coalesce(r.excerpt_block_id, ''), r.excerpt_text from refs r", "select r.from_id, coalesce(r.excerpt_block_id, ''), 'WRONG ' || r.excerpt_text from refs r")],
    "footnote-documents": [(D + "refs/referenced_by.go", "	if max < 1 {\n		return documents, nil", "	if max < 1 || query.Issue != \"\" {\n		return documents, nil")],
    "footnote-refs-arm": [(D + "refs/referenced_by.go", "strpos(x.excerpt_text, '[^') > 0)", "strpos(x.excerpt_text, '[^') < 0)")],
    "into-a-block-whole-text": [(D + "refs/graph.go", "from refs r where r.to_kind = '` + blockKind + `' and r.to_id = k.node_id`,", "from refs r where false and r.to_kind = '` + blockKind + `' and r.to_id = k.node_id`,")],
    "edges-in-whole-text": [(D + "refs/graph.go", "		source := `not ` + heldByABlock(\"g\")\n", "		source := `not (g.kind = 'mentions' and g.from_kind in ('artifact', 'comment', 'message', 'ask'))`\n")],
    "edges-out-document-whole-text": [(D + "refs/graph.go", "		arms = edgesOut + ` and g.from_id = ` + id + ` and not ` + heldByABlock(\"g\") +\n			` and ` + gatedEnd(\"g.to_kind\", \"g.to_id\", true, seen) + `\n			union all\n			` + edgesOut", "		arms = edgesOut + ` and g.from_id = ` + id + ` and g.kind <> 'mentions' ` +\n			` and ` + gatedEnd(\"g.to_kind\", \"g.to_id\", true, seen) + `\n			union all\n			` + edgesOut")],
    "closure-out-whole-text": [(D + "refs/closure.go", "where r.from_kind = s.kind and r.from_id = s.id` + kinds + `", "where r.kind <> 'mentions' and r.from_kind = s.kind and r.from_id = s.id` + kinds + `")],
    "closure-in-whole-text": [(D + "refs/closure.go", "byKeys(`refs`, refsColumns+`, `+created, `refs r`, refsNames)", "byKeys(`refs`, refsColumns+`, `+created, `(select * from refs where kind <> 'mentions') r`, refsNames)"),
                              (D + "refs/closure.go", "byRange(\"refs\", refsColumns+`, true, `+created, `refs r`, blockNames)", "byRange(\"refs\", refsColumns+`, true, `+created, `(select * from refs where kind <> 'mentions') r`, blockNames)")],
    "issue-count-whole-text": [(D + "refs/issue_backlink_counts.go", "	where r.kind = 'mentions' and not exists (", "	where false and r.kind = 'mentions' and not exists (")],
    "ask-count-whole-text": [(D + "refs/backlink_counts.go", "			and not ` + heldByABlock(\"r\") + `\n			offset 0`", "			and r.kind <> 'mentions'\n			offset 0`")],
    "candidates-whole-text": [(D + "refs/referenced_by.go", "		`refs r`, `r.to_kind = 'issue' and r.to_id = `+nodeIDParam)", "		`refs r`, `false and r.to_kind = 'issue' and r.to_id = `+nodeIDParam)")],
    "artifact-outgoing-target-hidden": [(D + "refs/refs.go", "		  and ` + VisibleEnd(AnyKind, \"e.to_kind\", \"e.to_id\", true, \"$3\") + `\n", "		  and $3::text is not null\n")],
    "search-comment-part": [(D + "api/search/searchkit/search.go", "when 'comment' then (select x.text from comment_block_texts x\n                                 where x.comment_id", "when 'comment' then (select x.text from comment_block_texts x\n                                 where false and x.comment_id")],
    "search-ask-part": [(D + "api/search/searchkit/search.go", "when 'ask' then (select x.text from ask_block_texts x\n                                 where x.ask_id", "when 'ask' then (select x.text from ask_block_texts x\n                                 where false and x.ask_id")],
    "plan-index-owed": [(D + "issuetree/plan.go", "r.kind='serves' and r.to_kind='block'\n	join artifacts a on a.ref_key", "r.kind='serves' and r.to_kind='none'\n	join artifacts a on a.ref_key")],
    "tree-requirement-parent": [(D + "issuetree/source.go", "having count(distinct eligible.node_id)=1)`", "having count(distinct eligible.node_id)=-1)`")],
    "coverage-serving": [(D + "api/core/documentkit/coverage.go", "and r.kind = 'serves' and a.issue_key = any($3)", "and r.kind = 'none' and a.issue_key = any($3)")],
    "shaped-created-version": [(D + "decisionread/decisions.go", "coalesce((select r.created_version from block_refs r", "coalesce((select r.created_version + 7 from block_refs r")],
    "decision-nodes-owed": [(D + "api/issues/decision_entries.go", "				where doc.owed and r.artifact_id = doc.id", "				where false and r.artifact_id = doc.id")],
}

def main():
    if sys.argv[1] == "list":
        print("\n".join(M))
        return
    root = pathlib.Path(sys.argv[2])
    for name in sys.argv[1].split(","):
        for path, old, new in M[name]:
            file = root / path
            text = file.read_text()
            if text.count(old) != 1:
                sys.exit(f"{name}: {path} holds the text {text.count(old)} times")
            file.write_text(text.replace(old, new))

main()
