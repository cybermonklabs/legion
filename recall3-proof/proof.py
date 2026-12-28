"""proof.py EVIDENCE STDOUT DSN: compares each exact reference of a whole run with a separate query of the same database.

The separate query is written here from the owner tables and does not use the check's SQL: one `fetch first 100 rows with ties`
for each kind, case, form and query. It also scores each counted walk against that answer and compares the R lines."""
import collections, concurrent.futures, json, subprocess, sys

evidence, stdout, dsn = sys.argv[1:]
owners = {
    "issue": ("public.issues i", "i.key", "i.created_by->>'id'", "i.updated_at"),
    "ask_part": ("public.asks k left join public.issues i on i.key = k.issue_key", "k.id::text", "k.author->>'id'", "coalesce(k.edited_at, k.created_at)"),
    "message_block": ("public.messages m join public.issues i on i.key = m.issue_key", "m.id::text", "m.author->>'id'", "coalesce(m.edited_at, m.created_at)"),
    "document_block": ("public.artifacts a join public.document_search ds on ds.artifact_id = a.id left join public.issues i on i.key = a.issue_key",
                       "a.id::text", "a.created_by->>'id'", "ds.created_at"),
    "comment_block": ("public.comments c left join public.issues i on i.key = c.issue_key", "c.id::text", "c.author->>'id'", "coalesce(c.edited_at, c.created_at)"),
}
quote = lambda text: "'" + text.replace("'", "''") + "'"
queries, counted, exact, cases = {}, collections.defaultdict(dict), {}, []
for line in open(evidence):
    record = json.loads(line)
    value = record["value"]
    if record["kind"] == "queries":
        queries[value["kind"]] = value["queries"]
    elif record["kind"] == "counted":
        counted[value["kind"], value["case"], value["form"]][value["query"]] = value["run"]
    elif record["kind"] == "exact":
        exact[value["kind"], value["case"], value["form"]] = value["exact"]
    elif record["kind"] == "form":
        cases.append(value["Case"])
lines = {}
for line in open(stdout):
    part = line.rstrip("\n").split("|")
    if part[0] == "R":
        lines[part[1], part[2], part[3], int(part[4])] = (int(part[5]), int(part[6]))
# The form records stand in the order of the exact records, and carry each case's value.
order = list(exact)
assert len(order) == len(cases) and all(key[1] == case["Name"] for key, case in zip(order, cases))
values = dict(zip(order, cases))


def separate(key, at):
    kind, name, form = key
    case, query = values[key], queries[kind][at]
    source, owner, author, written = owners[kind]
    test = {"": "true", "status": f"i.status = {quote(case['Value'])}", "author": f"{author} = {quote(case['Value'])}",
            "written": f"{written} >= {quote(case['Value'])}::timestamptz"}[case["Filter"]]
    scope = f" and v.project_key = {quote(case['Project'] or query['Project'])}" if form == "one" else ""
    # A graph leaves out a window whose bits are null, and only a slice of at most 10,000 copies is read without its graph.
    bits = {"document_block": "document_bits", "comment_block": "comment_bits"}.get(kind)
    graph = (f" and (v.{bits} is not null or v.project_key in (select project_key from public.meaning_vectors where kind = {quote(kind)} group by 1 having count(*) <= 10000))"
             if bits else "")
    sql = (f"set statement_timeout = 0; set jit = off; select v.project_key, v.id from public.meaning_vectors v where v.kind = {quote(kind)} and v.model = {quote(query['Model'])}{scope}{graph}"
           f" and not (v.project_key = {quote(query['Project'])} and v.id = {quote(query['ID'])}) and exists (select from {source} where {owner} = v.owner_id and {test})"
           f" order by v.embedding <=> {quote(query['Vector'])}::halfvec(1536) fetch first 100 rows with ties")
    out = subprocess.run(["psql", dsn, "-X", "-q", "-At", "-F", "\t", "-v", "ON_ERROR_STOP=1", "-f", "-"], input=sql, capture_output=True, text=True)
    if out.returncode:
        raise SystemExit(out.stderr[:400])
    return [tuple(row.split("\t")) for row in out.stdout.splitlines()]


same, twice, ties, short, scored, wrong, projects = 0, 0, 0, 0, 0, [], collections.defaultdict(set)
with concurrent.futures.ThreadPoolExecutor(6) as pool:
    jobs = {(key, at): pool.submit(separate, key, at) for key in order for at in range(len(queries[key[0]]))}
    for (key, at), job in jobs.items():
        rows = job.result()
        mine = [(row["project"], row["id"]) for row in exact[key][at].get("rows") or []]
        twice += len(mine) != len(set(mine))
        same += set(mine) == set(rows) and len(mine) == len(rows)
        ties += len(rows) > 100
        short += len(rows) < 100
        projects[key[0]].update(project for project, _ in mine)
        if set(mine) != set(rows):
            wrong.append(f"reference {key} query {at + 1}: {len(set(mine) - set(rows))} rows only in the check, {len(set(rows) - set(mine))} only in the separate query")
        walk = {(row["project"], row["id"]) for row in counted[key][at + 1].get("rows") or []}
        score = (len(walk & set(rows)), min(len(rows), 100))
        scored += score == lines[(*key, at + 1)]
        if score != lines[(*key, at + 1)]:
            wrong.append(f"score {key} query {at + 1}: R says {lines[(*key, at + 1)]}, the separate query {score}")
total = len(jobs)
print(f"{total} exact references against `fetch first 100 rows with ties`: {same} hold the same rows; {twice} hold a row twice")
print(f"references with more than 100 rows: {ties}; with fewer: {short}")
print(f"R lines whose hits and k the separate query repeats: {scored} of {total}")
print("projects whose rows stand in a reference: " + ", ".join(f"{kind} {len(found)}" for kind, found in sorted(projects.items())))
print("\n".join(wrong[:12]))
sys.exit(1 if wrong or not total else 0)
