"""single-writes.py: times single inserts and edits on three databases in turns, on a server that measure-writes.sh starts.

main      the migrations of the tree of main; each write runs as the server's own login, as main's requests do
without   the migrations of our tree but MEASURE_WITHOUT; each write runs as a request does: role dispatch_app, a full member
with      the same database after MEASURE_WITHOUT

Every key is filled on ours, no project is private, autovacuum is off and the statistics are taken once, after the seed.
The timed rounds run with function tracking off. A round of its own then counts the rows written and the reads of the
viewer's projects. Each line that starts with { is one JSON object: a write, a count or a fact of the run.
"""
import concurrent.futures, glob, json, os, re, statistics, subprocess, sys, time

URL = os.environ["MEASURE_URL"]  # postgres://%s:ci@127.0.0.1:<port>/%s: the login, then the database
MIGRATIONS = "packages/envoy/internal/dispatch/store/migrations"
WITHOUT = os.environ.get("MEASURE_WITHOUT", "20261227201500_derived_row_trigger_owners")
ROUNDS, RUNS, WARM = (int(os.environ.get(name, default)) for name, default in (("MEASURE_ROUNDS", "3"), ("MEASURE_RUNS", "20"), ("MEASURE_WARMUP", "12")))
COUNTED = 10
SIDES = ["main", "without", "with"]
VIEWER = {"role": "dispatch_app", "dispatch.viewer_sees": "PRJA,PRJB,PRJC,PRJD,PRJE", "dispatch.viewer_person": "carol",
          "dispatch.viewer_session": "", "dispatch.viewer_project": "", "dispatch.viewer_open": "true"}
ACTOR = """'{"kind":"user","id":"carol"}'"""


def say(text):
    print("measure-writes: %s %s" % (time.strftime("%H:%M:%S", time.gmtime()), text), flush=True)


def fact(**line):
    print(json.dumps(line), flush=True)


def psql(database, text, login="measured", flags=()):
    done = subprocess.run(["psql", URL % (login, database), "-X", "-At", "-v", "ON_ERROR_STOP=1", *flags], input=text, capture_output=True, text=True)
    if done.returncode != 0:
        raise SystemExit("%s: %s\n%s" % (database, done.stderr.strip()[-1500:], text[:600]))
    return done.stdout


def migrate(database, tree, leave_out=""):
    files = sorted(glob.glob(os.path.join(tree, MIGRATIONS, "*.up.sql")), key=lambda path: int(os.path.basename(path).split("_")[0]))
    applied = 0
    for path in files:
        text = open(path).read()
        if "pgmigrate:baseline" in text or leave_out and os.path.basename(path) == leave_out + ".up.sql":
            continue
        flags = ["-q"] if "pgmigrate:non-transactional" in text else ["-q", "--single-transaction"]
        done = subprocess.run(["psql", URL % ("measured", database), "-X", "-v", "ON_ERROR_STOP=1", *flags, "-f", path], capture_output=True, text=True)
        if done.returncode != 0:
            raise SystemExit("%s: %s: %s" % (database, os.path.basename(path), done.stderr.strip()[-1500:]))
        applied += 1
    return applied


def key_of(n):
    return "'PRJ' || chr(65 + %s %% 5) || '-' || %s" % (n, n)


def seed(database):
    """4,000 issues with a document of two versions, five comments, a question, two messages and ten events each."""
    prose = "repeat('It says in a few words what was seen and what should happen next. ', 4)"
    psql(database, """
set statement_timeout = 0;
insert into people (email, member_kind) values ('carol', 'full') on conflict do nothing;
insert into projects (key, name, default_assignee) select 'PRJ' || chr(64 + n), 'Project ' || n, 'carol' from generate_series(1, 5) n;
select to_regclass('public.agent_sessions') is not null as sessions \\gset
\\if :sessions
insert into agent_sessions (id, person) select 'session-' || n, 'carol' from generate_series(1, 400) n;
\\endif""")
    for first, last in [(1, 40), (41, 400), (401, 1000), (1001, 1600), (1601, 2200), (2201, 2800), (2801, 3400), (3401, 4000)]:
        issues = "generate_series(%d, %d) n" % (first, last)
        psql(database, f"""
set statement_timeout = 0;
insert into issues (key, project_key, number, title, rank, created_by)
  select {key_of('n')}, 'PRJ' || chr(65 + n % 5), n, 'Issue ' || n || ' about the delivery of a change', lpad(n::text, 20, '0'), {ACTOR} from {issues};
insert into artifacts (id, issue_key, project_key, slug, name, kind, is_primary, created_by)
  select md5('doc-' || n)::uuid, {key_of('n')}, 'PRJ' || chr(65 + n % 5), 'spec', 'Spec', 'doc', true, {ACTOR} from {issues};
insert into artifact_versions (id, artifact_id, number, markdown, authors)
  select md5('version-' || n || '-' || v)::uuid, md5('doc-' || n)::uuid, v, '# Spec ' || n || E'\\n\\n'
    || repeat('The reader of this paragraph learns what the change does and why it is made in this way.' || E'\\n\\n', 10), '[{ACTOR[1:-1]}]'
  from {issues}, generate_series(1, 2) v;
insert into comments (id, issue_key, author, body, created_at)
  select md5('comment-' || n || '-' || s)::uuid, {key_of('n')}, {ACTOR}, 'Comment ' || s || ' on issue ' || n || '. ' || {prose}, now() - (s || ' hours')::interval
  from {issues}, generate_series(1, 5) s;
insert into asks (id, issue_key, author, question, options)
  select md5('ask-' || n)::uuid, {key_of('n')}, {ACTOR}, 'Which of the two forms do we keep for issue ' || n || '?', '["the first","the second"]' from {issues};
insert into messages (id, issue_key, author, body)
  select md5('message-' || n || '-' || s)::uuid, {key_of('n')}, {ACTOR}, 'Message ' || s || ' on issue ' || n || '. ' || {prose} from {issues}, generate_series(1, 2) s;
insert into events (issue_key, seq, type, actor, payload, notify, published_at)
  select {key_of('n')}, s, 'comment.created', {ACTOR}, jsonb_build_object('id', md5('comment-' || n || '-' || (1 + s % 5))::uuid, 'issue_key', {key_of('n')},
    'body', 'Comment ' || s, 'author', {ACTOR}::jsonb), false, now()
  from {issues}, generate_series(1, 10) s;
analyze;""")
    psql(database, "delete from search_items_queue; delete from search_term_queue;")


FILLED = """
update key_fill_control set paused = false;
insert into key_fills (table_name, started_at, done_at) select c.relname, now(), now() from pg_trigger t join pg_class c on c.oid = t.tgrelid
  where t.tgname = 'zz_row_security_stamp' on conflict (table_name) do update set started_at = now(), done_at = now();"""
WITHOUT_KEYS = """select (select count(*) from comments where project_key is null) + (select count(*) from asks where project_key is null)
  + (select count(*) from messages where project_key is null and owner is null) + (select count(*) from artifact_versions where project_key is null and owner is null)
  + (select count(*) from artifacts where subject_project is null and owner is null) + (select count(*) from events where subject_project is null and owner is null)"""


def writes(i):
    n = 1 + (i * 37) % 4000
    key = "PRJ%s-%d" % (chr(65 + n % 5), n)
    words = "'A new remark on this issue. ' || repeat('It says in a few words what was seen and what should happen next. ', 4)"
    document = ("'# Spec, version %d' || E'\\n\\n' || repeat('The reader of this paragraph learns what the change does and why it is made in this way.'"
                " || E'\\n\\n', 10)") % i
    return {
        "comment, insert": f"insert into comments (id, issue_key, author, body, created_at) values (gen_random_uuid(), '{key}', {ACTOR}, {words}, now())",
        "comment, edit": f"update comments set body = {words} || '{i}', edited_at = now() where id = md5('comment-{n}-1')::uuid",
        "question, insert": f"insert into asks (id, issue_key, author, question, options, created_at) values (gen_random_uuid(), '{key}', {ACTOR}, 'Which form do we keep, {i}?', '[\"first\",\"second\"]', now())",
        "question, edit": f"update asks set question = 'Which form do we keep after all, {i}?', edited_at = now() where id = md5('ask-{n}')::uuid",
        "message, insert": f"insert into messages (id, issue_key, author, body, created_at) values (gen_random_uuid(), '{key}', {ACTOR}, {words}, now())",
        "message, edit": f"update messages set body = {words} || '{i}', edited_at = now() where id = md5('message-{n}-1')::uuid",
        "document version, insert": f"insert into artifact_versions (id, artifact_id, number, markdown, authors, created_at) values (gen_random_uuid(), md5('doc-{n}')::uuid, {1000 + i}, {document}, '[{ACTOR[1:-1]}]', now())",
        "event, insert": f"insert into events (issue_key, seq, type, actor, payload, notify, published_at) values ('{key}', {100000 + i}, 'comment.created', {ACTOR}, jsonb_build_object('id', md5('comment-{n}-1')::uuid, 'issue_key', '{key}', 'body', 'Comment'), false, now())",
    }


def session(side, write, first, count):
    """One session's writes, a transaction each: the write, then what it deferred to the commit."""
    out = ["\\set QUIET 1"]
    for i in range(first, first + count):
        out.append("begin;")
        if side != "main":
            out.append("select %s \\g /dev/null" % ", ".join("set_config('%s', '%s', true)" % setting for setting in VIEWER.items()))
        out += ["\\echo @@W", "explain (analyze, costs off, timing off, buffers off, summary on, format json) " + writes(i)[write] + ";",
                "\\echo @@D", "\\timing on", "set constraints all immediate;", "\\timing off", "commit;"]
    return "\n".join(out) + "\n"


def timed(side, write, first, warm, count):
    took = []
    for part in psql(side, session(side, write, first, warm + count)).split("@@W\n")[1:]:
        plan, rest = part.split("@@D\n")
        plan = json.loads(plan)[0]
        took.append((plan["Planning Time"], plan["Execution Time"], float(re.search(r"Time: ([\d.]+) ms", rest)[1])))
    if len(took) != warm + count:
        raise SystemExit("%s, %s: %d of %d writes" % (side, write, len(took), warm + count))
    return took[warm:]


def counted(side, write, first):
    timed(side, write, first, 0, 3)
    psql(side, "select pg_stat_force_next_flush(); select pg_stat_reset();", login="postgres")
    psql(side, session(side, write, first + 3, COUNTED) + "select pg_stat_force_next_flush();\n")
    rows = psql(side, """select relname, n_tup_ins, n_tup_upd, n_tup_del from pg_stat_user_tables where n_tup_ins + n_tup_upd + n_tup_del > 0 order by 1;""", login="postgres")
    reads = psql(side, "select coalesce(sum(calls), 0) from pg_stat_user_functions where funcname = 'dispatch_viewer_projects'", login="postgres")
    tables = {}
    for line in rows.split():
        name, *counts = line.split("|")
        tables[name] = {what: int(count) / COUNTED for what, count in zip(("inserted", "updated", "deleted"), counts) if int(count)}
    return tables, int(reads) / COUNTED


def main():
    ours, theirs = os.environ["MEASURE_OURS"], os.environ["MEASURE_MAIN"]
    fact(fact="rounds", rounds=ROUNDS, timed=RUNS, before_them=WARM)
    for database in ("main", "without"):
        psql("postgres", "create database %s owner measured;" % database, login="postgres")
    say("migrate main and ours, ours without " + WITHOUT)
    with concurrent.futures.ThreadPoolExecutor() as both:
        done = {"main": both.submit(migrate, "main", theirs), "without": both.submit(migrate, "without", ours, WITHOUT)}
        fact(fact="migrations", applied={name: result.result() for name, result in done.items()}, left_out=WITHOUT)
        psql("without", FILLED)
        say("seed both")
        list(both.map(seed, ("main", "without")))
    psql("postgres", "create database \"with\" template without owner measured;", login="postgres")
    migration = open(os.path.join(ours, MIGRATIONS, WITHOUT + ".up.sql")).read()
    psql("with", migration, flags=("-q", "--single-transaction"))
    functions = re.findall(r"alter function public\.([a-z0-9_]+)\(\) security definer;", migration)
    as_owner = "select count(*) from pg_proc where prosecdef and pronamespace = 'public'::regnamespace and proname = any('{%s}')" % ",".join(functions)
    fact(fact="functions of the migration that run as their owner", of=len(functions), **{side: int(psql(side, as_owner)) for side in ("without", "with")})
    for side in SIDES:
        psql(side, "vacuum analyze;", login="postgres")
        sizes = psql(side, "select json_build_object(%s, 'size', pg_size_pretty(pg_database_size(current_database())))" % ", ".join(
            "'%s', (select count(*) from %s)" % (table, table) for table in ("issues", "artifact_versions", "comments", "asks", "messages", "events")))
        fact(fact="database", tree=side, **json.loads(sizes), rows_without_keys=None if side == "main" else int(psql(side, WITHOUT_KEYS)))

    kinds, i, raw = list(writes(1)), 1, {}
    for number in range(1, ROUNDS + 1):
        turn = SIDES[(number - 1) % 3:] + SIDES[:(number - 1) % 3]
        say("round %d, in the order %s, load %s" % (number, ", ".join(turn), open("/proc/loadavg").read().split()[0]))
        for write in kinds:
            for side in turn:
                for n, (plan, execute, deferred) in enumerate(timed(side, write, i, WARM, RUNS), 1):
                    fact(write=write, tree=side, round=number, n=n, plan_ms=plan, execute_ms=execute, deferred_ms=deferred)
                    raw.setdefault((write, side), {}).setdefault(number, []).append(execute)
            i += WARM + RUNS
    psql("postgres", "alter role measured set track_functions = 'all';", login="postgres")
    say("count the rows and the reads of %d writes each" % COUNTED)
    for write in kinds:
        for side in SIDES:
            tables, reads = counted(side, write, i)
            fact(counts=write, tree=side, writes=COUNTED, viewer_reads=reads, tables=tables)
        i += COUNTED + 3

    print("\n== execution in ms without what a commit defers: median of all, mean of the fastest quarter, median of each round")
    for (write, side), rounds in raw.items():
        every = sorted(value for values in rounds.values() for value in values)
        print("%-26s %-8s %7.2f %7.2f   %s" % (write, side, statistics.median(every), statistics.mean(every[:len(every) // 4]),
                                                " ".join("%.2f" % statistics.median(values) for values in rounds.values())))


if __name__ == "__main__":
    sys.exit(main())
