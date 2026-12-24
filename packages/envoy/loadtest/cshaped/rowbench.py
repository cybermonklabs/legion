#!/usr/bin/env python3
"""rowbench.py: the issue row statement's variants timed under pgbench -M prepared, for rowbench.sh
and rowbench-pair.sh. A diagnostic, not a reading.

  capture <pg log> <reads tsv> <dir>       each capture read's one row statement bind: text and parameters
  build <dir>                              the variants, the G2 function and one pgbench script each
  check <dir> <db> <base db> <fixture db>  the gate of ROWBENCH_STUDY's variants on the copy's rows and on fixtures
  gate <dir> <db> <base db>                the pair study's gate in ROWBENCH_STATE
  run <dir>                                the interleaved blocks of the study's steady runs and fresh connections
  judge <dir>                              medians, p90s and each variant against the study's references

ROWBENCH_STUDY names the study: variants times the head's candidate rewrites against the base and
full, steady and fresh; parts, on the primary set alone, times one_lookup_and_g2_function with one
part of its stored count subquery taken out at a time on fresh connections, and the same statement
calling a copy of the fingerprint function that has a SET clause both steady and fresh, against the
base and one_lookup_and_g2_function; combine, on the primary set alone, times that statement with
its key expressions in one function, with a twin of user_threads_login that has a SET clause, and
with one more part taken out at a time, against the base, one_lookup_and_g2_function, the SET-clause
statement and the key function; pair, on the primary set alone, times each build's own statement
as its server sent it, with no variant built, for two readers: the fixed head (head), the head
before the fix (prev, where it was captured) and the base, as a reader who sees every row reads
them, and as a restricted reader (<unit>_scoped), steady and fresh, each against the base and prev
of its own reader, in each ROWBENCH_STATE of the copy (miss, then hit), each state with its own
gate, files (rowbench-<state>-*) and judgement.
Every file is <dir>/rowbench-*. Lines start with $P-.
"""
import array
import csv
import functools
import glob
import hashlib
import io
import itertools
import json
import os
import random
import re
import shutil
import subprocess
import sys
import tempfile
import time
from fractions import Fraction

P = os.environ.get('P', 'ROWBENCH')
HOST = '127.0.0.1'
PORT = os.environ.get('ROWBENCH_PG_PORT', '5432')
ROW_MARK = 'with recursive subjects as (select $1::text as key)'
FUNCTION = 'rowbench.catalog_rows'
REFERENCE = 'one_lookup_and_g2_function'
# REFERENCE calling, in place of the head's fingerprint function, a copy of it with a SET clause,
# which keeps the planner from parsing its body each time it plans the statement.
FINGERPRINT_SET = 'one_lookup_g2fn_fingerprint_set'
FINGERPRINT_COPY = 'rowbench.issue_backlink_count_fingerprint_of'
# FINGERPRINT_SET with its two key expressions moved into one function, which returns the parts the
# lookup reads.
KEYS_FN = 'fp_set_keys_fn'
KEY_FUNCTION = 'rowbench.issue_count_parts'
# FINGERPRINT_SET calling, in place of user_threads_login, a twin of it with a SET clause.
LOGIN_TWIN = 'fp_set_login_twin'
LOGIN_TWIN_FUNCTION = 'rowbench.user_threads_login_set'
# The functions a candidate calls that the gate holds to their bodies, as immutable SQL with the SET
# clause: the key function's body is the captured key text, the twin's its original's.
CHECKED_FUNCTIONS = {KEYS_FN: (KEY_FUNCTION + '(jsonb)', None), LOGIN_TWIN: (LOGIN_TWIN_FUNCTION + '(text)', 'public.user_threads_login(text)')}
# The parts study's ablations of REFERENCE, each named by the one part of its stored count subquery
# it takes out.
ABLATIONS = ['without_key_expressions', 'without_fingerprint_fallback', 'without_definitions_probe',
             'without_count_probes', 'without_catalog_rows_call']
# The combine study's ablations of FINGERPRINT_SET, each with the parts study's ablation it repeats.
FP_SET_ABLATIONS = {'fp_set_without_keys': 'without_key_expressions', 'fp_set_without_definitions_probe': 'without_definitions_probe',
                    'fp_set_without_count_probes': 'without_count_probes'}
# The base build's statement on its own schema first: it is the reference of every difference from
# the base. measure_plans.py's names for the head's variants.
REWRITES = ['base', 'base_on_head_schema', 'full', 'plain', 'without_g2', 'g2_function', REFERENCE]
WITH_COUNT = ['full', 'without_g2', 'g2_function', REFERENCE, FINGERPRINT_SET, KEYS_FN, LOGIN_TWIN]
CANDIDATES = ['g2_function', REFERENCE, FINGERPRINT_SET, KEYS_FN, LOGIN_TWIN]
# The variants that bind the base's captured parameters.
BASE_PARAMS = ('base', 'base_on_head_schema', 'plain')
# Each line names its variant's role. plain drops the count column, and an ablation a part of the
# stored count, so none of them can ever be a fix.
ROLES = {'base': 'reference', 'base_on_head_schema': 'figure', 'full': 'head', 'plain': 'diagnostic',
         'without_g2': 'ablation', **{c: 'candidate' for c in CANDIDATES}, **{a: 'ablation' for a in ABLATIONS + list(FP_SET_ABLATIONS)},
         'prev': 'reference', 'head': 'head', 'base_scoped': 'reference', 'base_on_head_schema_scoped': 'figure',
         'prev_scoped': 'reference', 'head_scoped': 'head'}
# The pair study's units, each a build's own statement as its server sent it: the base, the head
# before the fix and the fixed head.
# Reader A sees every row (viewerSeesEveryRow); reader B, a restricted member the three issues'
# projects list, does not, so each build reads its row through its statement for a viewer. Reader
# B's units are reader A's with this suffix, judged against reader B's base and prev.
SCOPED = '_scoped'
PAIR = ['base', 'prev', 'head', 'base' + SCOPED, 'prev' + SCOPED, 'head' + SCOPED]
# The pair study's states of the copy, in the order the Job times them: before any fill, no stored
# count; after the fixed head's own fill.
STATES = ['miss', 'hit']
# The case's test that takes G2's fast path, around the G2 each count text compares the definition's
# catalog_rows with.
G2_TEST = ('when d.catalog_rows = ', ' then true')
# checked: the variants the gate runs, timed: those of them the blocks time, readings: the timed
# variants each reading times, references: the variants every other is judged against, the base
# first, required: the variants whose failed gate stops the run, shape_only: the ablations the gate
# holds only to one row as wide as full's, explain: the variants whose stored count subquery the gate
# explains on db.
PARTS_TIMED = ['base', 'full', REFERENCE, FINGERPRINT_SET] + ABLATIONS
COMBINE_TIMED = ['base', 'full', REFERENCE, FINGERPRINT_SET, KEYS_FN, LOGIN_TWIN] + list(FP_SET_ABLATIONS)
STUDIES = {
    'variants': {'checked': REWRITES, 'timed': REWRITES, 'readings': {'steady': REWRITES, 'fresh': REWRITES},
                 'references': ['base', 'full'], 'required': ['full'], 'primary_only': False, 'shape_only': [], 'explain': []},
    'parts': {'checked': ['base', 'base_on_head_schema', 'full', REFERENCE, FINGERPRINT_SET] + ABLATIONS, 'timed': PARTS_TIMED,
              'readings': {'steady': ['base', 'full', REFERENCE, FINGERPRINT_SET], 'fresh': PARTS_TIMED},
              'references': ['base', REFERENCE], 'required': ['full', REFERENCE], 'primary_only': True, 'shape_only': ABLATIONS,
              'explain': []},
    'combine': {'checked': ['base', 'base_on_head_schema'] + COMBINE_TIMED[1:], 'timed': COMBINE_TIMED,
                'readings': {'steady': ['base', 'full', FINGERPRINT_SET, KEYS_FN, LOGIN_TWIN], 'fresh': COMBINE_TIMED},
                'references': ['base', REFERENCE, FINGERPRINT_SET, KEYS_FN], 'required': ['full', REFERENCE, FINGERPRINT_SET],
                'primary_only': True, 'shape_only': list(FP_SET_ABLATIONS), 'explain': [FINGERPRINT_SET, KEYS_FN, LOGIN_TWIN]},
    'pair': {'checked': ['base', 'base_on_head_schema', 'prev', 'head', 'base' + SCOPED, 'base_on_head_schema' + SCOPED, 'prev' + SCOPED, 'head' + SCOPED],
             'timed': PAIR, 'readings': {'steady': PAIR, 'fresh': PAIR},
             'references': ['base', 'prev'], 'required': ['head', 'head' + SCOPED], 'primary_only': True, 'shape_only': [], 'explain': []},
}
FRESH_EXECUTIONS = 6
TAG = 'rowbench-measured'


def say(line):
    print(f'{P}-{line}', flush=True)


def fail(line):
    say(f'FAILED {line}')
    sys.exit(1)


def path(d, name):
    return os.path.join(d, 'rowbench-' + name)


def state_path(d, name):
    """A file of the gate, the run or the judgement: the pair study keeps one of each a state
    (ROWBENCH_STATE), the other studies one."""
    state = os.environ.get('ROWBENCH_STATE', '')
    return path(d, f'{state}-{name}' if state else name)


def sha(text):
    return hashlib.sha256(text.encode()).hexdigest()


# ---- capture

RECORD = re.compile(r'(?m)^\d{4}-\d\d-\d\d \d\d:\d\d:\d\d\.\d{3} \S+ \[(\d+)\] (\S*) \S+ ([A-Z]+[0-9]?):  ')
BIND = re.compile(r'duration: ([0-9.]+) ms  bind ([^:/]*)(?:/[^:]*)?: (.*)\Z', re.S)
PARAM = re.compile(r"\$(\d+) = (NULL|'((?:[^']|'')*)')(, |\Z)", re.S)


def log_records(text):
    """The log's records under rowbench.sh's log_line_prefix ('%m [%p] %d %e '): pid, database,
    level and message. Postgres ends a record with a newline and writes a tab after each newline
    inside its message (elog.c's append_with_tabs); both are taken off, so a statement's text is
    the one its client sent. A record with a newline that no tab follows is no whole record."""
    starts = list(RECORD.finditer(text))
    for i, m in enumerate(starts):
        end = starts[i + 1].start() if i + 1 < len(starts) else len(text)
        body = text[m.end():end]
        if not body.endswith('\n') or body[:-1].count('\n') != body[:-1].count('\n\t'):
            continue
        yield m[1], m[2], m[3], body[:-1].replace('\n\t', '\n')


def parse_params(detail):
    if not detail.startswith('Parameters: '):
        raise ValueError(f'not a parameters detail: {detail[:80]!r}')
    rest, values, at = detail[len('Parameters: '):], [], 0
    while at < len(rest):
        m = PARAM.match(rest, at)
        if not m or int(m[1]) != len(values) + 1:
            raise ValueError(f'unparsed parameters at {at}: {rest[at:at + 80]!r}')
        values.append(None if m[2] == 'NULL' else m[3].replace("''", "'"))
        at = m.end()
    return values


def capture(log, reads_tsv, d):
    """Each read's window of the Postgres log holds exactly one bind of the row statement on its
    database; its text and its parameters are the read's."""
    with open(log, 'rb') as f:
        data = f.read()
    reads = []
    for line in open(reads_tsv):
        side, issue, form, db, lo, hi, status = line.rstrip('\n').split('\t')
        records = list(log_records(data[int(lo):int(hi)].decode()))
        binds = []
        for i, (pid, rdb, level, msg) in enumerate(records):
            m = BIND.match(msg) if level == 'LOG' and rdb == db else None
            if not m or ROW_MARK not in m[3]:
                continue
            detail = next((r for r in records[i + 1:] if r[0] == pid), None)
            if detail is None or detail[2] != 'DETAIL':
                fail(f'capture {side} {issue}|{form}: the row bind on backend {pid} has no parameters detail')
            try:
                params = parse_params(detail[3])
            except ValueError as e:
                fail(f'capture {side} {issue}|{form}: {e}')
            binds.append({'pid': pid, 'name': m[2], 'bind_ms': float(m[1]), 'text': m[3], 'params': params})
        if len(binds) != 1:
            fail(f'capture {side} {issue}|{form}: {len(binds)} row statement binds on {db} in log bytes [{lo}, {hi}), want 1')
        b = binds[0]
        if None in b['params']:
            fail(f'capture {side} {issue}|{form}: a parameter is NULL, which pgbench cannot bind')
        # pgx names a cached statement stmtcache_ and the first 24 bytes of its text's sha256, so
        # the name proves the text read back from the log byte for byte.
        if b['name'] != 'stmtcache_' + sha(b['text'])[:48]:
            fail(f'capture {side} {issue}|{form}: statement {b["name"]} is not named by the sha256 of the text read from the log')
        reads.append({'side': side, 'issue': issue, 'form': form, 'db': db, 'status': status, **b})
        say(f'CAPTURE side={side} set={issue}|{form} db={db} backend={b["pid"]} statement={b["name"]} (its text\'s sha256) '
            f'bind_ms={b["bind_ms"]} params={len(b["params"])}')
    # The pair study's capture also holds the head before the fix (prev), which carries the count,
    # and reader B's reads of each build (<side>_scoped).
    sides = ['head', 'base'] + [side for side in ('prev', 'head' + SCOPED, 'base' + SCOPED, 'prev' + SCOPED) if any(r['side'] == side for r in reads)]
    texts = {}
    for side in sides:
        seen = {r['text'] for r in reads if r['side'] == side}
        if len(seen) != 1:
            fail(f'capture: the {side} sent {len(seen)} row statement texts, want 1')
        texts[side] = seen.pop()
        with open(path(d, f'{side}-row.sql'), 'w') as f:
            f.write(texts[side])
    for side in sides:
        if side.startswith('base') == ('public.issue_backlink_counts' in texts[side]):
            fail(f'capture: the {side} text must {"not " if side.startswith("base") else ""}carry the stored count column')
    viewers = {side: viewer_parameter(next(r['params'] for r in reads if r['side'] == side)) for side in sides}
    for side in sides:
        say(f'CAPTURE-STATEMENT side={side} text_sha256={sha(texts[side])} binds_viewer={f"${viewers[side]}" if viewers[side] else "no"} '
            f'stored_count_column={str("public.issue_backlink_counts" in texts[side]).lower()}')
    # Reader B's statements must be the ones for a viewer: main's visible statement, the viewer at
    # $2, on the base; the visible stored-count statement, the viewer at $7, on the head.
    for side, want, what in (('base' + SCOPED, 2, "main's visible statement"), ('head' + SCOPED, 7, 'the visible stored-count statement')):
        if side in texts and viewers[side] != want:
            fail(f'capture: reader B on the {side[:4]} sent a statement that binds {f"its viewer at ${viewers[side]}" if viewers[side] else "no viewer"}, '
                 f'not {what} (its viewer at ${want}): text_sha256={sha(texts[side])}')
    # A prev whose read for reader B binds no viewer predates main's visible statement: it sends reader
    # B the statement for every row, so its time beside head_scoped would be main's visibility change
    # and not the fix's, and reader B has no prev unit.
    no_unit = {}
    if 'prev' + SCOPED in texts and not viewers['prev' + SCOPED]:
        no_unit['prev' + SCOPED] = ('the head before the fix sends reader B the statement for every row, binding no viewer '
                                    f'(same_as_reader_A_prev={str(texts["prev" + SCOPED] == texts["prev"]).lower()}), so it predates main\'s '
                                    'visible statement and reader B has no prev of its kind')
        say(f'CAPTURE-UNIT side=prev{SCOPED} reader=B none: {no_unit["prev" + SCOPED]}')
    for r in reads:
        del r['text']
    with open(path(d, 'capture.json'), 'w') as f:
        json.dump({'texts_sha256': {k: sha(v) for k, v in texts.items()}, 'viewers': viewers, 'no_unit': no_unit, 'reads': reads}, f, indent=1)
    say(f'CAPTURED reads={len(reads)} head_text_sha256={sha(texts["head"])} base_text_sha256={sha(texts["base"])}'
        + ''.join(f' {side}_text_sha256={sha(texts[side])}' for side in sides[2:]))


def viewer_parameter(params):
    """The number of the parameter that binds a viewer (access.VisibilityArgument's JSON, which
    names the projects it sees), or None."""
    for i, value in enumerate(params, 1):
        try:
            got = json.loads(value)
        except ValueError:
            continue
        if isinstance(got, dict) and 'sees' in got:
            return i
    return None


# ---- build

def at(text, needle, start=0):
    i = text.find(needle, start)
    if i < 0:
        raise ValueError(f'the head text holds no {needle!r}')
    return i


def edited(text, *pairs):
    """text with each pair's old, which it must hold exactly once, put as its new, in turn."""
    for old, new in pairs:
        if text.count(old) != 1:
            raise ValueError(f'the text to edit holds {text.count(old)} of {old!r}, want 1')
        text = text.replace(old, new)
    return text


def build_variants(head, base):
    """measure_plans.py's transformations of the head's own row statement, with G2's function in
    the schema rowbench, since pgbench's connections share no pg_temp; then the parts study's
    ablations of one_lookup_and_g2_function, each with one part of the head's stored count taken
    out, and the combine study's variants of the statement that calls the fingerprint function's
    copy. An ablation that binds a value the head's statement computes in SQL numbers it from $7,
    and extras holds the SQL, in the head's parameters, that computes it. bodies holds the key
    function's body, the captured key text with $3 named; subqueries the stored count subquery of
    each variant the combine study explains."""
    start = at(head, '(\n\tselect (select c.count')
    end = at(head, '\n\t\tfrom issues i', start)
    stored = head[start:end][1:-1]
    plain = head[:start].rstrip()[:-1] + head[end:]
    select_end = at(stored, '\n\tfrom public.issue_backlink_count_definitions d')
    args = re.findall(r"and c.part = '(author:|credential:)' \|\| \((.*?)\)::text\), 0\)", stored[:select_end])
    keys = dict(args)
    if len(args) != 2 or set(keys) != {'author:', 'credential:'}:
        raise ValueError(f'the stored column holds key expressions {args!r}, want one author and one credential')
    g2_start = at(stored, '(select pg_catalog.md5(')
    g2_end = at(stored, ' then true', g2_start)
    g2 = stored[g2_start:g2_end]
    if not (g2.startswith('(') and g2.endswith(')')) or stored.count(g2) != 1:
        raise ValueError('G2 is not one parenthesized subquery of the stored column')
    body = g2[1:-1]
    fingerprint = 'public.issue_backlink_count_fingerprint_of($4, $5, $6)'
    for part in ('c.issue_key = $1 and c.definition_id = d.id', 'where d.id = $2 and case', 'when d.catalog_rows = (select',
                 f'else d.catalog_fingerprint = {fingerprint} end'):
        at(stored, part)
    key_parts = ("'author:' || (" + keys['author:'] + ")::text,\n                      'credential:' || (" + keys['credential:'] + ')::text')
    three_parts = '''
 select parts.total
 from public.issue_backlink_count_definitions d
 cross join lateral (
   select sum(c.count)::bigint as total, bool_or(c.part = '') as has_empty
   from public.issue_backlink_counts c
   where c.issue_key = $1 and c.definition_id = d.id
   and c.part in ('', ''' + key_parts + ''')
 ) parts
 where d.id = $2 and case when parts.has_empty is not true then false
   when d.catalog_rows = ''' + g2 + ''' then true
   else d.catalog_fingerprint = ''' + fingerprint + ''' end'''

    def row(inner):
        return head[:start] + '(' + inner + ')' + head[end:]

    call = FUNCTION + '($4, $5, $6)'
    reference = three_parts.replace(g2, call)
    lookup = reference[reference.index('   select sum(c.count)'):reference.index('\n ) parts')]
    edits = {
        'without_key_expressions': [(key_parts, '$7, $8')],
        'without_fingerprint_fallback': [(fingerprint, 'd.catalog_fingerprint')],
        'without_definitions_probe': [('\n from public.issue_backlink_count_definitions d\n cross join lateral (', '\n from ('),
                                      ('c.definition_id = d.id', 'c.definition_id = $2'), ('where d.id = $2 and case', 'where case'),
                                      ('d.catalog_rows', '$7'), ('d.catalog_fingerprint', '$8')],
        # has_empty stays a value the planner cannot fold: a constant would let it fold the case and
        # leave the stamps' parts out of the plan with the lookup. It is false when the statement
        # runs, so the case stops before G2, as the reference's does where the issue has no part.
        'without_count_probes': [(lookup, '   select null::bigint as total, pg_catalog.now() is null as has_empty')],
        'without_catalog_rows_call': [(call, 'd.catalog_rows')],
    }
    extras = {
        'without_key_expressions': ("select k.author, k.credential from (select 'author:' || (" + keys['author:'] + ')::text as author,\n'
                                    "  'credential:' || (" + keys['credential:'] + ')::text as credential) k\n'
                                    'where k.author is not null and k.credential is not null'),
        'without_definitions_probe': ('select d.catalog_rows, d.catalog_fingerprint from public.issue_backlink_count_definitions d\n'
                                      'where d.id = $2 and d.catalog_rows is not null and d.catalog_fingerprint is not null'),
    }
    extras.update({name: extras[part] for name, part in FP_SET_ABLATIONS.items() if part in extras})
    candidate = edited(reference, (fingerprint, FINGERPRINT_COPY + '($4, $5, $6)'))
    # One function returning the whole list keeps the work of both keys in one call, so a generic
    # plan makes one call an execution, and a custom plan, which folds an immutable call of
    # constants, evaluates one function while it plans.
    key_body = "\nselect array['', " + re.sub(r'\$3\b', 'p_credential', key_parts) + ']\n'
    inners = {
        REFERENCE: reference,
        FINGERPRINT_SET: candidate,
        KEYS_FN: edited(candidate, ("c.part in ('', " + key_parts + ')', f'c.part = any({KEY_FUNCTION}($3))')),
        LOGIN_TWIN: edited(candidate, ('user_threads_login(', LOGIN_TWIN_FUNCTION + '(')),
        **{name: edited(reference, *edits[name]) for name in ABLATIONS},
        **{name: edited(candidate, *edits[part]) for name, part in FP_SET_ABLATIONS.items()},
    }
    variants = {
        'base': base,
        'full': head,
        'plain': plain,
        'without_g2': row(stored.replace(g2, 'd.catalog_rows')),
        'g2_function': row(stored.replace(g2, call)),
        **{name: row(text) for name, text in inners.items()},
    }
    function_body = re.sub(r'\$4\b', 'p_relations', body)
    function_body = re.sub(r'\$5\b', 'p_views', function_body)
    function_body = re.sub(r'\$6\b', 'p_functions', function_body)
    if '$' in function_body:
        raise ValueError('G2 binds a parameter other than $4, $5 and $6')
    # SET search_path keeps Postgres from inlining the function into the statement's plan.
    function = ('create schema rowbench;\n'
                f'create function {FUNCTION}(p_relations text[], p_views text[], p_functions text[]) returns text\n'
                'language sql stable set search_path = pg_catalog, public as $fn$\n' + function_body + '\n$fn$;\n'
                + FINGERPRINT_COPY_SQL
                + f'create function {KEY_FUNCTION}(p_credential jsonb) returns text[]\n'
                'language sql immutable set search_path = pg_catalog, public as $fn$' + key_body + '$fn$;\n'
                + LOGIN_TWIN_SQL)
    subqueries = {name: 'select (' + inners[name] + ') as stored_count' for name in (FINGERPRINT_SET, KEYS_FN, LOGIN_TWIN)}
    return variants, function, keys, extras, {KEYS_FN: key_body}, subqueries


def sql_text(value):
    return "E'" + value.replace('\\', '\\\\').replace("'", "''").replace('\n', '\\n') + "'"


def copy_function_sql(original, expected_head, copy, refuse):
    """A do block that makes copy from pg_get_functiondef of original in the database the head's
    server migrated, so the copy's body is the head's byte for byte; only its name and the SET clause
    before its body differ. It refuses an original whose definition up to its body is not
    expected_head, and a copy whose body is not the original's: with refuse = 'exception' the whole
    file fails; with 'warning' no copy is left, and the gate leaves out what calls it."""
    name = expected_head[:expected_head.index('(') + 1]
    copy_head = expected_head.replace(name, 'CREATE FUNCTION ' + copy + '(', 1)
    copy_signature = copy + original[original.index('('):]
    give_up = 'return;\n' if refuse == 'warning' else ''
    return f"""do $do$
declare
  original pg_catalog.regprocedure := '{original}';
  def text := pg_catalog.pg_get_functiondef(original);
  body_at integer := pg_catalog.strpos(def, E'\\nAS ');
begin
  if body_at = 0 or pg_catalog.substr(def, 1, body_at) <> {sql_text(expected_head)} then
    raise {refuse} 'rowbench makes no copy of a {original} it does not know: %', def;
    {give_up}  end if;
  execute {sql_text(copy_head)} || ' SET search_path TO ''pg_catalog'', ''public''' || pg_catalog.substr(def, body_at);
  if (select p.prosrc from pg_catalog.pg_proc p where p.oid = original) is distinct from
     (select p.prosrc from pg_catalog.pg_proc p where p.oid = '{copy_signature}'::pg_catalog.regprocedure) then
    {'drop function ' + copy_signature + ';' if refuse == 'warning' else ''}
    raise {refuse} 'the copy {copy_signature} holds another body than {original}';
  end if;
end $do$;
"""


# The fingerprint copy's body still hashes the public function's own definition, so it answers the
# stored fingerprint. Every statement but the candidates' calls the public functions.
FINGERPRINT_COPY_SQL = copy_function_sql(
    'public.issue_backlink_count_fingerprint_of(text[], text[], text[])',
    'CREATE OR REPLACE FUNCTION public.issue_backlink_count_fingerprint_of(relations text[], views text[], functions text[])\n'
    ' RETURNS text\n LANGUAGE sql\n STABLE\n', FINGERPRINT_COPY, 'exception')
LOGIN_TWIN_SQL = copy_function_sql(
    'public.user_threads_login(text)',
    'CREATE OR REPLACE FUNCTION public.user_threads_login(p_author_id text)\n RETURNS text\n LANGUAGE sql\n IMMUTABLE\n',
    LOGIN_TWIN_FUNCTION, 'warning')


def compact(sql):
    """sql with the parameters it uses renumbered $1.. in their order, and that order. pgbench
    prepares a statement with as many untyped parameters as it binds, and Postgres can give no type
    to one the text never uses, as where an ablation takes out a parameter's only use."""
    used = sorted({int(n) for n in re.findall(r'\$(\d+)\b', sql)})
    return renumber(sql, used), used


def pgbench_variables(sql):
    """The variables pgbench -M prepared binds in sql, in order (pgbench.c's parseQuery: each ':'
    that a name follows, each occurrence its own parameter)."""
    out, i = [], 0
    while True:
        i = sql.find(':', i)
        if i < 0:
            return out
        j = i + 1
        while j < len(sql) and (sql[j].isalnum() or sql[j] == '_' or ord(sql[j]) > 127):
            j += 1
        if j == i + 1:
            while i < len(sql) and sql[i] == ':':
                i += 1
            continue
        out.append(sql[i + 1:j])
        i = j


def script_of(name, text, n):
    """One pgbench script: the variant's statement as the server sent it, its $1..$n bound by
    pgbench through a trailing comment that names :p1..:pn once each, since pgbench makes each
    :name it finds a parameter of its own; then, on the run's last transaction, the session's own
    plan counts of that statement."""
    names = ' '.join(f':p{i}' for i in range(1, n + 1))
    measured = f'{text}/* {TAG} v={name} {names} */;\n'
    found = pgbench_variables(measured)
    if found != [f'p{i}' for i in range(1, n + 1)]:
        raise ValueError(f'{name}: pgbench would bind {found}, want p1..p{n}')
    return ('\\set rb_i :rb_i + 1\n' + measured +
            '\\if :rb_i = :rb_n\n'
            "select count(*) as statements, coalesce(sum(generic_plans), -1) as generic_plans, "
            "coalesce(sum(custom_plans), -1) as custom_plans, current_setting('plan_cache_mode') as plan_cache_mode "
            f"from pg_catalog.pg_prepared_statements where statement like '%{TAG}%' "
            "and statement not like '%pg_prepared_statements%' \\gset rb_\n"
            '\\shell echo :rb_label statements :rb_statements generic_plans :rb_generic_plans '
            'custom_plans :rb_custom_plans plan_cache_mode :rb_plan_cache_mode >> :rb_plans_file\n'
            '\\endif\n')


def write_units(d, variants, orders):
    """Each variant's text, and its pgbench script binding its parameters in its order."""
    for name, text in variants.items():
        with open(path(d, f'variant-{name}.sql'), 'w') as f:
            f.write(text)
        try:
            script = script_of(name, text, len(orders[name]))
        except ValueError as e:
            fail(f'build: {e}')
        with open(path(d, f'script-{name}.sql'), 'w') as f:
            f.write(script)
        say(f'VARIANT {name} params={len(orders[name])} binds={",".join(map(str, orders[name]))} bytes={len(text)} sha256={sha(text)}')


def group_sets(reads, sides):
    """The capture's reads in sets: the reads whose sides each bound the same parameters are one
    set, and the set that holds ROWBENCH_PRIMARY is the primary one."""
    by_set = {}
    for r in reads:
        by_set.setdefault(f'{r["issue"]}|{r["form"]}', {})[r['side']] = r['params']
    primary = os.environ.get('ROWBENCH_PRIMARY', 'PRJC-1|noform')
    if primary not in by_set:
        fail(f'build: no capture of the primary set {primary}')
    groups = {}
    for member in [primary] + sorted(m for m in by_set if m != primary):
        got = by_set[member]
        if set(got) != set(sides):
            fail(f'build: set {member} has captures of {sorted(got)}, want {" and ".join(f"the {side}" for side in sides)}')
        groups.setdefault(tuple(tuple(got[side]) for side in sides), []).append(member)
    sets = []
    for i, (params, members) in enumerate(groups.items()):
        bound_by = dict(zip(sides, params))
        sets.append({'id': f's{i}', 'members': members, 'primary': primary in members, **{f'{side}_params': list(p) for side, p in bound_by.items()}})
        say(f'SET s{i} members={"+".join(members)} primary={str(primary in members).lower()} '
            + ''.join(f'{side}_params_sha256={sha(json.dumps(p))} ' for side, p in bound_by.items() if side != 'base')
            + f'base_params={json.dumps(list(bound_by["base"]))}')
    return sets


def build(d):
    if os.environ.get('ROWBENCH_STUDY') == 'pair':
        build_pair(d)
        return
    head = open(path(d, 'head-row.sql')).read()
    base = open(path(d, 'base-row.sql')).read()
    reads = json.load(open(path(d, 'capture.json')))['reads']
    try:
        variants, function, keys, extras, bodies, subqueries = build_variants(head, base)
        variants['base_on_head_schema'] = base
    except ValueError as e:
        fail(f'build: {e}')
    orders = {}
    for name in variants:
        variants[name], orders[name] = compact(variants[name])
    want = {name: [1] if name in BASE_PARAMS else [1, 2, 3, 4, 5, 6] for name in variants if name not in ABLATIONS + list(FP_SET_ABLATIONS)}
    wrong = {name: orders[name] for name in want if orders[name] != want[name]}
    if wrong:
        fail(f'build: parameters {wrong}, want $1 for the base and the plain statement and $1 to $6 for the head\'s')
    with open(path(d, 'function.sql'), 'w') as f:
        f.write(function)
    for name, text in subqueries.items():
        if compact(text)[1] != [1, 2, 3, 4, 5, 6]:
            fail(f'build: the stored count subquery of {name} binds {compact(text)[1]}, want $1 to $6')
        with open(path(d, f'subquery-{name}.sql'), 'w') as f:
            f.write(text)
    write_units(d, variants, orders)
    say(f'VARIANT plain_equals_base={str(variants["plain"] == base).lower()} '
        f'(the head with its stored column taken off, against the base build\'s own text)')
    sets = group_sets(reads, ['head', 'base'])
    with open(path(d, 'sets.json'), 'w') as f:
        json.dump({'keys': keys, 'orders': orders, 'extras': extras, 'bodies': bodies, 'sets': sets}, f, indent=1)


def g2_of(text, name):
    """What a count text's case compares the definition's catalog_rows with to take G2's fast path:
    the inline G2 subquery of the head before the fix, the G2 function's call of the fixed head."""
    if text.count(G2_TEST[0]) != 1:
        fail(f'build: the {name} text holds {text.count(G2_TEST[0])} of {G2_TEST[0]!r}, want 1')
    start = text.index(G2_TEST[0]) + len(G2_TEST[0])
    end = text.find(G2_TEST[1], start)
    if end < 0:
        fail(f'build: the {name} text holds no {G2_TEST[1]!r} after its {G2_TEST[0]!r}')
    return text[start:end]


def build_pair(d):
    """The pair study's units, each build's own captured text as it is, for each reader the capture
    holds: base, prev (where PREV was captured and the capture left reader B one) and head, and the
    base's also as base_on_head_schema, which the gate runs on the fixed head's database and does not
    time; and the G2 of each count text, which the hit state's gate evaluates."""
    captured = json.load(open(path(d, 'capture.json')))
    sides = [side for side in captured['texts_sha256'] if side not in captured['no_unit']]
    variants = {}
    for reader in ('', SCOPED):
        if 'base' + reader not in sides:
            continue
        base = open(path(d, f'base{reader}-row.sql')).read()
        variants.update({'base' + reader: base, 'base_on_head_schema' + reader: base})
        for side in ('prev' + reader, 'head' + reader):
            if side in sides:
                variants[side] = open(path(d, f'{side}-row.sql')).read()
    orders = {name: compact(text)[1] for name, text in variants.items()}
    for name, used in orders.items():
        if used != list(range(1, len(used) + 1)):
            fail(f'build: {name} uses parameters {used}, want each of $1 to ${len(used)}')
    counted = [name for name in variants if name.startswith(('prev', 'head'))]
    for name in counted:
        if 'd.id = $2' not in variants[name]:
            fail(f"build: the {name} text holds no 'd.id = $2', which the study binds to head's definition id")
    g2 = {name: g2_of(variants[name], name) for name in counted}
    write_units(d, variants, orders)
    for reader in ('', SCOPED):
        if 'prev' + reader in variants:
            say(f'VARIANT prev{reader}_equals_head{reader}={str(variants["prev" + reader] == variants["head" + reader]).lower()} '
                '(the head before the fix against the fixed head)')
    sets = group_sets([r for r in captured['reads'] if r['side'] in sides], sides)
    with open(path(d, 'sets.json'), 'w') as f:
        json.dump({'orders': orders, 'g2': g2, 'units': list(variants), 'no_unit': captured['no_unit'], 'sets': sets}, f, indent=1)


def variant_params(s, name, orders, extras):
    """The values set s binds for name, in the order of its parameters: the base's captured ones for
    the base's statement and the plain one; the head before the fix's own, but the fixed head's
    definition id as $2, for prev; else the head's, then the ablation's own that the gate computed
    (extras). A pair unit of reader B binds reader B's captures of its build."""
    reader = SCOPED if name.endswith(SCOPED) else ''
    unit = name[:-len(SCOPED)] if reader else name
    if unit == 'prev':
        values = s['prev' + reader + '_params'][:1] + s['head' + reader + '_params'][1:2] + s['prev' + reader + '_params'][2:]
    elif reader:
        values = s[('base' if unit == 'base_on_head_schema' else unit) + reader + '_params']
    else:
        values = s['base_params'] if name in BASE_PARAMS else s['head_params'] + extras.get(name, [])
    return [values[i - 1] for i in orders[name]]


# ---- check

def bind_arg(value):
    return "'" + value.replace('\\', '\\\\').replace("'", "''") + "'"


def psql(db, script, header=False):
    proc = subprocess.run(['psql', '-X', '-q', '-v', 'ON_ERROR_STOP=1', '--csv', *([] if header else ['-t']), '-h', HOST, '-p', PORT,
                           '-U', 'postgres', '-d', db], input=script, capture_output=True, text=True)
    if proc.returncode:
        raise RuntimeError(proc.stderr.strip()[-2000:])
    return list(csv.reader(io.StringIO(proc.stdout)))


def short(value):
    return json.dumps(value if len(value) <= 40 else value[:40] + '...')


def bound(sql, params):
    return sql + '\n\\bind ' + ' '.join(bind_arg(p) for p in params) + ' \\g\n'


INSERT = ('insert into public.issue_backlink_counts (issue_key, definition_id, part, count, counted_at, first_counted_at, generation) '
          'values ($1, $2, {part}, {count}, now(), now(), 1)')
# check_variants.py's seven cases, in its order: each case's changes, then its expected count.
FIXTURE_CASES = [
    ('no-parts', 'null', [('delete from public.issue_backlink_counts where issue_key = $1 and definition_id = $2', [1, 2])]),
    ('empty-zero', '0', [(INSERT.format(part="''", count=0), [1, 2])]),
    ('empty-only', '7', [('update public.issue_backlink_counts set count = 7 where issue_key = $1 and definition_id = $2', [1, 2])]),
    ('three-parts-plus-unrelated', '15', [
        (INSERT.format(part="'author:' || ({author})::text", count=3), [1, 2, 3]),
        (INSERT.format(part="'credential:' || ({credential})::text", count=5), [1, 2, 3]),
        (INSERT.format(part="'author:other'", count=100), [1, 2])]),
    ('private-parts-no-empty', 'null', [("delete from public.issue_backlink_counts where issue_key = $1 and definition_id = $2 and part = ''", [1, 2])]),
    ('g2-mismatch-full-fingerprint-matches', '15', [
        (INSERT.format(part="''", count=7), [1, 2]),
        ("update public.issue_backlink_count_definitions set catalog_rows = 'diagnostic-mismatch' where id = $2", [2])]),
    ('both-stamps-mismatch', 'null', [("update public.issue_backlink_count_definitions set catalog_fingerprint = 'diagnostic-mismatch' where id = $2", [2])]),
]


def renumber(sql, used):
    """sql with its $n renumbered $1.. in the order used lists them, for psql's \\bind."""
    for new, old in enumerate(used, 1):
        sql = re.sub(rf'\${old}\b', f'$__{new}', sql)
    return sql.replace('$__', '$')


def study_of(name):
    if name not in STUDIES:
        fail(f'ROWBENCH_STUDY={name} names no study: {" or ".join(STUDIES)}')
    return STUDIES[name]


def check(d, db, base_db, fixture_db):
    """The gate before any timing, of ROWBENCH_STUDY's variants. On the copy's own rows on db every
    variant answers as the head's full statement does: the base's statement and the plain one
    without full's last column. On base_db, at the base build's own schema, the base's statement
    must answer one row as wide as on db, or nothing is timed; a build's start writes values such as
    timestamps and ids there, which change no work the statement does, so the columns whose values
    differ are a figure that gates nothing. In a rolled-back transaction on a clone of db,
    check_variants.py's seven fixture cases give each statement with the count column a count; a
    candidate rewrite answers each as full does. without_g2 is an ablation, so its fixture answers
    are reported and gate nothing. The parts study's ablations answer wrongly by design, so each is
    held only to one row as wide as full's, and to one value of each parameter of its own, which
    the gate computes on db. A candidate that calls a function of its own also needs that function on
    db to be immutable SQL with the SET clause and the body it was made with. The combine study's
    candidates' stored count subqueries are explained on db, with a custom and a generic plan."""
    study = os.environ.get('ROWBENCH_STUDY', '')
    st = study_of(study)
    if study == 'pair':
        fail('check: the pair study has a gate of its own, rowbench.py gate')
    checked = st['checked']
    variants = {name: open(path(d, f'variant-{name}.sql')).read() for name in checked}
    databases = {name: base_db if name == 'base' else db for name in checked}
    meta = json.load(open(path(d, 'sets.json')))
    keys, orders = meta['keys'], meta['orders']
    sets = [s for s in meta['sets'] if s['primary'] or not st['primary_only']]
    with_count = [name for name in WITH_COUNT if name in checked]
    out = {'study': study, 'sets': [s['id'] for s in sets], 'databases': databases, 'extras': {}, 'copy_rows': {},
           'base_across_databases': {}, 'fixtures': {}}
    excluded = {}
    for name, (signature, original) in CHECKED_FUNCTIONS.items():
        if name not in checked:
            continue
        got = psql(db, 'select p.prosrc, p.provolatile, l.lanname, coalesce(pg_catalog.array_to_string(p.proconfig, \';\'), \'\') '
                       'from pg_catalog.pg_proc p join pg_catalog.pg_language l on l.oid = p.prolang '
                       f'where p.oid = pg_catalog.to_regprocedure(\'{signature}\')')
        if original:
            want = psql(db, f"select p.prosrc from pg_catalog.pg_proc p where p.oid = pg_catalog.to_regprocedure('{original}')")
            want, body_of = (want[0][0] if want else None), f"{original}'s"
        else:
            want, body_of = meta['bodies'][name], 'the captured key text'
        if not got:
            problems = [f'{signature} does not exist on {db}']
        else:
            body, volatility, language, config = got[0]
            problems = [why for bad, why in ((body != want, f'its body differs from {body_of}'), (volatility != 'i', f'volatility {volatility}'),
                                             (language != 'sql', f'language {language}'),
                                             (config != 'search_path=pg_catalog, public', f'settings {config or "none"}')) if bad]
        say(f'CHECK function variant={name} role={ROLES[name]} db={db} function={signature} body_of={body_of.replace(" ", "_")} '
            + ('immutable_sql_with_search_path_and_that_body=true' if not problems else 'problems=' + '; '.join(problems)))
        if problems:
            excluded.setdefault(name, []).append(f'{signature} on {db}: ' + '; '.join(problems))
    explained = open(path(d, 'explain.txt'), 'w')
    for s in sets:
        extras = out['extras'][s['id']] = {}
        for name, sql in meta['extras'].items():
            if name not in checked:
                continue
            sql, used = compact(sql)
            try:
                got = psql(db, bound(sql, [s['head_params'][i - 1] for i in used]))
            except RuntimeError as e:
                got = f'error {e}'
            if not isinstance(got, list) or len(got) != 1:
                excluded.setdefault(name, []).append(f'{s["id"]} its own parameters on {db}: '
                                                     f'{got if isinstance(got, str) else f"{len(got)} rows, want 1"}')
                continue
            extras[name] = got[0]
            say(f'CHECK parameters set={s["id"]} variant={name} role={ROLES[name]} db={db} values={" ".join(short(v) for v in got[0])}')
        rows, headers, errors = {}, {}, {}
        for name in checked:
            if name in meta['extras'] and name not in extras:
                rows[name] = None
                continue
            try:
                got = psql(databases[name], bound(variants[name], variant_params(s, name, orders, extras)), header=True)
                headers[name], rows[name] = (got[0], got[1:]) if got else ([], [])
            except RuntimeError as e:
                rows[name] = None
                errors[name] = f'error {e}'
                excluded.setdefault(name, []).append(f'{s["id"]} copy rows on {databases[name]}: error {e}')
        reference = rows['full']
        if not reference or len(reference) != 1:
            fail(f'check {s["id"]}: the full statement answered {reference!r}, want one row')
        for name in checked:
            if name == 'base':
                continue
            got = rows[name]
            want = [reference[0][:-1]] if name in BASE_PARAMS else reference
            same = got == want
            out['copy_rows'][f'{s["id"]}/{name}'] = {'db': databases[name], 'same': same, 'rows': got}
            if name in st['shape_only']:
                say(f'CHECK shape set={s["id"]} variant={name} role={ROLES[name]} db={databases[name]} '
                    f'rows={len(got) if got is not None else "none"} columns={len(got[0]) if got else 0} '
                    f'same_as_full={str(same).lower()} (a figure that gates nothing)')
                if got is not None and (len(got) != 1 or len(got[0]) != len(reference[0])):
                    excluded.setdefault(name, []).append(f'{s["id"]} copy rows on {databases[name]}: {len(got)} rows of '
                                                         f'{len(got[0]) if got else 0} columns, want 1 of {len(reference[0])}')
                continue
            say(f'CHECK copy-rows set={s["id"]} variant={name} role={ROLES[name]} db={databases[name]} '
                f'{"same_as_full_less_its_count" if name in BASE_PARAMS else "same_as_full"}={str(same).lower()} '
                f'columns={len(got[0]) if got else 0}')
            if not same and got is not None:
                excluded.setdefault(name, []).append(f'{s["id"]} copy rows on {databases[name]} differ from full on {db}')
        base, figure = rows['base'], rows['base_on_head_schema']
        width = len(figure[0]) if figure and len(figure) == 1 else len(reference[0]) - 1
        if base is None:
            fail(f'check {s["id"]}: base on {base_db}, the reference of every comparison against the base, {errors["base"]}, so nothing is timed')
        if len(base) != 1:
            fail(f'check {s["id"]}: base on {base_db}, the reference of every comparison against the base, answered {len(base)} rows, want 1, so nothing is timed')
        if len(base[0]) != width:
            fail(f'check {s["id"]}: base on {base_db}, the reference of every comparison against the base, answered {len(base[0])} columns, '
                 f'base_on_head_schema on {db} {width}, so nothing is timed')
        out['copy_rows'][f'{s["id"]}/base'] = {'db': base_db, 'rows': base}
        if figure and len(figure) == 1:
            differ = [{'column': i + 1, 'name': headers['base'][i], base_db: a, db: b} for i, (a, b) in enumerate(zip(base[0], figure[0])) if a != b]
            shown = '; '.join(f'{c["column"]}:{c["name"]} {base_db}={short(c[base_db])} {db}={short(c[db])}' for c in differ)
            say(f'CHECK base-across-databases set={s["id"]} a figure that gates nothing: base on {base_db} against base_on_head_schema on {db} '
                f'differing_columns={len(differ)}{": " + shown if differ else ""}')
        else:
            differ = None
            say(f'CHECK base-across-databases set={s["id"]} a figure that gates nothing: base_on_head_schema on {db} answered no single row to compare')
        out['base_across_databases'][s['id']] = differ
        for name in st['explain']:
            if rows.get(name) is None:
                continue
            sql, used = compact(open(path(d, f'subquery-{name}.sql')).read())
            for plan, script in (('custom', 'explain ' + bound(sql, [s['head_params'][i - 1] for i in used])),
                                 ('generic', 'explain (generic_plan) ' + sql + '\n\\g\n')):
                try:
                    lines = [r[0].replace('\n', '\\n').replace('\r', '\\r').replace('\t', '\\t') for r in psql(db, script)]
                except RuntimeError as e:
                    lines = [f'error {e}']
                explained.write(f'== set={s["id"]} variant={name} plan={plan} db={db}\n' + '\n'.join(lines) + '\n')
                for line in lines:
                    say(f'EXPLAIN set={s["id"]} variant={name} plan={plan} | {line}')
        # A unit whose statement errored on the copy is left out of the fixtures, whose one transaction
        # it would end.
        fixture_names = [name for name in with_count if rows.get(name) is not None]
        script = 'begin;\n'
        for case, expected, steps in FIXTURE_CASES:
            for sql, used in steps:
                sql = sql.format(author=keys['author:'], credential=keys['credential:'])
                script += bound(renumber(sql, used), [s['head_params'][i - 1] for i in used])
            script += f"select 'CASE {case} {expected}';\n"
            for name in fixture_names:
                script += bound(variants[name], variant_params(s, name, orders, extras))
        script += 'rollback;\n'
        try:
            got = psql(fixture_db, script)
        except RuntimeError as e:
            fail(f'check {s["id"]} fixtures: {e}')
        width = 1 + len(fixture_names)
        if len(got) != len(FIXTURE_CASES) * width:
            fail(f'check {s["id"]} fixtures: {len(got)} rows, want {len(FIXTURE_CASES) * width}')
        for k, (case, expected, _) in enumerate(FIXTURE_CASES):
            block = got[k * width:(k + 1) * width]
            if block[0] != [f'CASE {case} {expected}']:
                fail(f'check {s["id"]} fixtures: row {k * width} is {block[0]!r}, want case {case}')
            answers = {name: (block[1 + i][-1] or 'null') for i, name in enumerate(fixture_names)}
            out['fixtures'][f'{s["id"]}/{case}'] = {'expected': expected, 'answers': answers}
            say(f'CHECK fixture set={s["id"]} case={case} expected={expected} ' + ' '.join(f'{n}={a}' for n, a in answers.items()))
            for name in CANDIDATES:
                if name in answers and answers[name] != answers['full']:
                    excluded.setdefault(name, []).append(f'{s["id"]} fixture {case}: {answers[name]}, full {answers["full"]}')
    explained.close()
    timed = [name for name in st['timed'] if name not in excluded]
    for name, why in excluded.items():
        say(f'CHECK excluded variant={name} (not timed): {"; ".join(why)}')
    for name in st['required']:
        if name not in timed:
            fail(f'check: {name}, which every comparison of the {study} study needs, did not pass, so nothing is timed: {"; ".join(excluded[name])}')
    out['timed'] = timed
    out['excluded'] = excluded
    with open(path(d, 'equivalence.json'), 'w') as f:
        json.dump(out, f, indent=1)
    say(f'CHECK timed={",".join(timed)}')


def differing(headers, a, b, a_name, b_name):
    """The columns whose values differ between two rows of one width, each shown short."""
    return [f'{i + 1}:{headers[i] if i < len(headers) else "?"} {a_name}={short(x)} {b_name}={short(y)}'
            for i, (x, y) in enumerate(zip(a, b)) if x != y]


def one_line(text):
    """text on one log line: a plan's constants can hold newlines and tabs."""
    return text.replace('\n', '\\n').replace('\r', '\\r').replace('\t', '\\t')


def counts_reads(plan):
    """Every node of an EXPLAIN (FORMAT JSON) plan that reads issue_backlink_counts."""
    found, todo = [], [plan[0]['Plan']]
    while todo:
        node = todo.pop()
        if node.get('Relation Name') == 'issue_backlink_counts':
            found.append(node)
        todo += node.get('Plans', [])
    return found


def plan_problems(plan, reads):
    """What keeps a plan (custom or generic) of head's statement from the one the design names, given
    its reads of issue_backlink_counts: each must be an Index Scan using issue_backlink_counts_pkey,
    whose condition calls the keys function in the generic plan and holds the call folded to a
    constant array in the custom plan."""
    problems = [] if reads else ['it reads issue_backlink_counts nowhere']
    for node in reads:
        cond = one_line(node.get('Index Cond', ''))
        if node.get('Node Type') != 'Index Scan' or node.get('Index Name') != 'issue_backlink_counts_pkey':
            problems.append(f'{node.get("Node Type")}{" using " + node["Index Name"] if node.get("Index Name") else ""}, '
                            'not an Index Scan using issue_backlink_counts_pkey')
        elif plan == 'generic' and 'issue_backlink_count_keys_' not in cond:
            problems.append(f'its index condition calls no keys function: {cond}')
        elif plan == 'custom' and not re.search(r"= ANY \('\{.*\}'::text\[\]\)", cond):
            problems.append(f'its index condition holds no folded constant array: {cond}')
    return problems


def pair_gate(d, db, base_db):
    """The pair study's gate of ROWBENCH_STATE, before that state's timing, for each reader's units
    against that reader's head. On the copy's own rows on db, prev answers head's row, its stored
    count included, and the base's statement head's row less that count; on base_db the base's
    statement answers one row as wide, and the columns whose values differ from its row on db are a
    figure. head's count is null in the miss state and a stored count in the hit state, or the copy is
    not in that state and nothing is timed in it. In the hit state prev and head each take G2's fast
    path: its G2, over its own captured $4, $5, $6, answers d.catalog_rows of head's definition ($2).
    head's statement is explained in both plan modes on db; in the hit state each of its reads of
    issue_backlink_counts must be an Index Scan using issue_backlink_counts_pkey whose index
    condition, in the generic plan, calls the keys function and, in the custom plan, holds the folded
    constant array. With ROWBENCH_DRY_RUN=1, a run on a stand-in for the saved copy, the plans are
    recorded and gate nothing. A unit that fails is left out of the state's timing; either reader's
    head, which every comparison of its reader needs, stops it."""
    study = os.environ.get('ROWBENCH_STUDY', '')
    if study != 'pair':
        fail(f'gate: rowbench.py gate is the pair study\'s, not ROWBENCH_STUDY={study}\'s')
    state = os.environ.get('ROWBENCH_STATE', '')
    if state not in STATES:
        fail(f'ROWBENCH_STATE={state} names no state of the pair study: {" or ".join(STATES)}')
    dry = os.environ.get('ROWBENCH_DRY_RUN', '') == '1'
    st = STUDIES[study]
    meta = json.load(open(path(d, 'sets.json')))
    checked = [name for name in st['checked'] if name in meta['units']]
    orders = meta['orders']
    variants = {name: open(path(d, f'variant-{name}.sql')).read() for name in checked}
    databases = {name: base_db if name in ('base', 'base' + SCOPED) else db for name in checked}
    sets = [s for s in meta['sets'] if s['primary']]
    out = {'study': study, 'state': state, 'sets': [s['id'] for s in sets], 'databases': databases, 'extras': {s['id']: {} for s in sets},
           'copy_rows': {}, 'base_across_databases': {}, 'fast_path': {}, 'plans': {}, 'fixtures': {}}
    excluded = {}
    explained = open(state_path(d, 'explain.txt'), 'w')
    gated = state == 'hit' and not dry
    for s in sets:
        sid = s['id']
        params = {name: variant_params(s, name, orders, {}) for name in checked}
        rows, headers, errors = {}, {}, {}
        for name in checked:
            try:
                got = psql(databases[name], bound(variants[name], params[name]), header=True)
                headers[name], rows[name] = (got[0], got[1:]) if got else ([], [])
            except RuntimeError as e:
                rows[name], errors[name] = None, f'error {e}'
        for reader in [r for r in ('', SCOPED) if 'head' + r in checked]:
            u = {name: name + reader for name in ('base', 'base_on_head_schema', 'prev', 'head')}
            head = rows[u['head']]
            if not head or len(head) != 1:
                fail(f'gate {state} {sid}: {u["head"]} on {db} answered {errors.get(u["head"]) or f"{len(head)} rows"}, want one row, '
                     f'so nothing is timed in the {state} state')
            count = head[0][-1]
            say(f'CHECK state={state} set={sid} variant={u["head"]} role=head db={db} stored_count={count or "null"}')
            if (count == '') != (state == 'miss'):
                fail(f'gate {state} {sid}: {u["head"]}\'s stored count on {db} is {count or "null"}, so the copy is not in the {state} state '
                     '(miss: null, before any fill; hit: a count, after the fill), and nothing is timed in it')
            for name, unit, want, label in ((u['prev'], u['prev'], head, 'same_as_head'),
                                            (u['base_on_head_schema'], u['base'], [head[0][:-1]], 'same_as_head_less_its_count')):
                if name not in checked:
                    continue
                got = rows[name]
                same = got == want
                out['copy_rows'][f'{sid}/{name}'] = {'db': db, 'same': same, 'rows': got}
                say(f'CHECK copy-rows state={state} set={sid} variant={name} role={ROLES[name]} db={db} {label}={str(same).lower()} '
                    f'columns={len(got[0]) if got else 0}')
                if not same:
                    why = errors.get(name) or ('; '.join(differing(headers[u['head']], got[0], want[0], name, u['head']))
                                               if len(got) == 1 and len(got[0]) == len(want[0])
                                               else f'{len(got)} rows of {len(got[0]) if got else 0} columns, want 1 of {len(want[0])}')
                    excluded.setdefault(unit, []).append(f'{sid} {name} on {db} answers otherwise than {u["head"]}'
                                                         f'{"" if unit == u["prev"] else " less its stored count"}: {why}')
            base, figure, width = rows[u['base']], rows[u['base_on_head_schema']], len(head[0]) - 1
            why = errors.get(u['base']) or (f'{len(base)} rows, want 1' if len(base) != 1 else
                                            f'{len(base[0])} columns, want {width}' if len(base[0]) != width else '')
            out['copy_rows'][f'{sid}/{u["base"]}'] = {'db': base_db, 'rows': base}
            if why:
                excluded.setdefault(u['base'], []).append(f'{sid} {u["base"]} on {base_db}: {why}')
            elif figure and len(figure) == 1 and len(figure[0]) == width:
                differ = differing(headers[u['base']], base[0], figure[0], base_db, db)
                out['base_across_databases'][f'{sid}/{u["base"]}'] = differ
                say(f'CHECK base-across-databases state={state} set={sid} variant={u["base"]} a figure that gates nothing: {u["base"]} on {base_db} '
                    f'against {u["base_on_head_schema"]} on {db} differing_columns={len(differ)}{": " + "; ".join(differ) if differ else ""}')
            for name in [n for n in (u['prev'], u['head']) if state == 'hit' and n in checked]:
                sql, used = compact(f'select coalesce(({meta["g2"][name]}) = d.catalog_rows, false), ({meta["g2"][name]}), d.catalog_rows\n'
                                    'from public.issue_backlink_count_definitions d where d.id = $2')
                try:
                    got = psql(db, bound(sql, [params[name][i - 1] for i in used]))
                    shown = f'g2={short(got[0][1])} catalog_rows={short(got[0][2])}' if len(got) == 1 else f'{len(got)} definitions with head\'s id'
                except RuntimeError as e:
                    got, shown = [], f'error {e}'
                fast = len(got) == 1 and got[0][0] == 't'
                out['fast_path'][f'{sid}/{name}'] = {'fast': fast, 'shown': shown}
                say(f'CHECK fast-path state={state} set={sid} variant={name} role={ROLES[name]} db={db} {shown} takes_the_fast_path={str(fast).lower()}')
                if not fast:
                    excluded.setdefault(name, []).append(f'{sid} its G2 over its captured $4, $5, $6 does not answer d.catalog_rows of head\'s '
                                                         f'definition on {db}, so it would not take the fast path: {shown}')
            for plan in ('custom', 'generic'):
                script = bound(variants[u['head']], params[u['head']]) if plan == 'custom' else variants[u['head']] + '\n\\g\n'
                generic = 'generic_plan, ' if plan == 'generic' else ''
                try:
                    text = [one_line(r[0]) for r in psql(db, f'explain ({generic}costs on) ' + script)]
                    reads = counts_reads(json.loads(psql(db, f'explain ({generic}format json) ' + script)[0][0]))
                    problems = plan_problems(plan, reads)
                except RuntimeError as e:
                    text, reads, problems = [f'error {e}'], [], [f'error {e}']
                out['plans'][f'{sid}/{u["head"]}/{plan}'] = {'reads': reads, 'problems': problems, 'gated': gated}
                explained.write(f'== state={state} set={sid} variant={u["head"]} plan={plan} db={db}\n' + '\n'.join(text) + '\n')
                say(f'CHECK plan state={state} set={sid} variant={u["head"]} role=head db={db} plan={plan} reads_of_issue_backlink_counts='
                    + (' | '.join(f'{n.get("Node Type")} using {n.get("Index Name", "-")} cond={one_line(n.get("Index Cond", n.get("Filter", "-")))}' for n in reads)
                       or 'none')
                    + f' index_scan_as_the_design_says={str(not problems).lower()}'
                    + ('' if gated else ' (recorded, gates nothing: ' + ('ROWBENCH_DRY_RUN=1, a stand-in copy' if dry else 'the plan gate is the hit state\'s') + ')'))
                if problems and gated:
                    excluded.setdefault(u['head'], []).append(f'{sid} its {plan} plan on {db}: ' + '; '.join(problems))
    explained.close()
    timed = [name for name in st['timed'] if name in checked and name not in excluded]
    for name, why in excluded.items():
        say(f'CHECK excluded state={state} variant={name} (not timed in the {state} state): {"; ".join(why)}')
    for head in [h for h in ('head', 'head' + SCOPED) if h in checked]:
        if head not in timed:
            fail(f'gate {state}: {head}, which every comparison of its reader needs, did not pass, so nothing is timed in the {state} state: '
                 + '; '.join(excluded[head]))
        if not {head.replace('head', 'base'), head.replace('head', 'prev')} & set(timed):
            fail(f'gate {state}: neither base nor prev of {head}\'s reader passed, so it has nothing to be judged against and nothing is timed in the {state} state')
    out['timed'] = timed
    out['excluded'] = excluded
    with open(state_path(d, 'equivalence.json'), 'w') as f:
        json.dump(out, f, indent=1)
    say(f'CHECK timed={",".join(timed)} state={state}')


# ---- run

def setting(name, default):
    value = os.environ.get(name, str(default))
    if not re.fullmatch(r'[1-9][0-9]*', value):
        fail(f'{name}={value} is no positive whole number')
    return int(value)


def sizes():
    s = {'blocks': setting('ROWBENCH_BLOCKS', 30), 'steady_tx': setting('ROWBENCH_STEADY_TX', 5000),
         'steady_drop': setting('ROWBENCH_STEADY_DROP', 500), 'fresh_conns': setting('ROWBENCH_FRESH_CONNS', 40)}
    if s['steady_drop'] >= s['steady_tx']:
        fail('ROWBENCH_STEADY_DROP must be below ROWBENCH_STEADY_TX')
    return s


def scalar(db, sql):
    proc = subprocess.run(['psql', '-X', '-q', '-tA', '-v', 'ON_ERROR_STOP=1', '-h', HOST, '-p', PORT, '-U', 'postgres', '-d', db, '-c', sql],
                          capture_output=True, text=True)
    if proc.returncode:
        fail(f'psql on {db}: {proc.stderr.strip()[-500:]}')
    return proc.stdout.strip()


def autovacuum(dbs):
    workers = scalar('postgres', "select string_agg(pid || ':' || coalesce(datname, '-'), ' ' order by pid) "
                                 "from pg_catalog.pg_stat_activity where backend_type = 'autovacuum worker'")
    counts = ' '.join(f'{db}:[' + scalar(db, "select string_agg(relname || ':' || autovacuum_count || '/' || autoanalyze_count, ' ' order by relname) "
                                             "from pg_catalog.pg_stat_all_tables where autovacuum_count + autoanalyze_count > 0") + ']'
                      for db in dbs)
    return workers, counts


class Runner:
    def __init__(self, d, databases, params):
        self.d, self.databases, self.params = d, databases, params
        self.tmp = tempfile.mkdtemp(prefix='rowbench-', dir=os.environ.get('TMPDIR'))
        self.plans = state_path(d, 'plans-raw.log')
        self.env = dict(os.environ, PGOPTIONS='-c jit=off')
        self.out = open(state_path(d, 'pgbench.out'), 'a')
        self.raw = {r: open(state_path(d, f'{r}-raw.log'), 'a') for r in ('steady', 'fresh')}

    def pgbench(self, reading, block, s, name, run, transactions):
        """One pgbench connection: transactions runs of the variant's script, each line of its
        per-transaction log kept with its block, set, variant and run."""
        label = f'{reading}.b{block}.{s["id"]}.{name}.r{run}'
        prefix = os.path.join(self.tmp, label)
        cmd = ['pgbench', '-n', '-M', 'prepared', '-c', '1', '-j', '1', '-t', str(transactions),
               '-f', path(self.d, f'script-{name}.sql'),
               '-D', 'rb_i=0', '-D', f'rb_n={transactions}', '-D', f'rb_label={label}', '-D', f'rb_plans_file={self.plans}']
        for i, value in enumerate(self.params[s['id'], name], 1):
            cmd += ['-D', f'p{i}={value}']
        cmd += ['-l', f'--log-prefix={prefix}', '-h', HOST, '-p', PORT, '-U', 'postgres', self.databases[name]]
        proc = subprocess.run(cmd, env=self.env, capture_output=True, text=True)
        self.out.write(f'== {label} exit={proc.returncode}\n{proc.stdout}{proc.stderr}')
        files = glob.glob(prefix + '.*')
        lines = open(files[0]).read().splitlines() if len(files) == 1 else []
        for f in files:
            os.remove(f)
        if proc.returncode or len(lines) != transactions:
            self.out.flush()
            fail(f'pgbench {label}: exit {proc.returncode}, {len(lines)} log lines of {transactions}: {proc.stderr.strip()[-500:]}')
        raw = self.raw[reading]
        for line in lines:
            fields = line.split()
            if len(fields) < 6 or not fields[1].isdigit() or not fields[2].isdigit():
                fail(f'pgbench {label}: a log line with no latency: {line}')
            raw.write(f'{block}\t{s["id"]}\t{name}\t{run}\t{line}\n')
        return label


def run(d):
    """The timed blocks of the gate's study, each variant on the database the gate checked it on
    and bound with the values it checked it with."""
    sz = sizes()
    seed = os.environ.get('ROWBENCH_SEED', '')
    if not re.fullmatch(r'[0-9]+', seed):
        fail(f'ROWBENCH_SEED={seed} is no whole number')
    meta = json.load(open(path(d, 'sets.json')))
    gate = json.load(open(state_path(d, 'equivalence.json')))
    readings = STUDIES[gate['study']]['readings']
    sets = [s for s in meta['sets'] if s['id'] in gate['sets']]
    timed, databases = gate['timed'], gate['databases']
    dbs = sorted({databases[name] for name in timed})
    for f in ('plans-raw.log', 'steady-raw.log', 'fresh-raw.log', 'pgbench.out', 'order.tsv', 'blocks.tsv'):
        open(state_path(d, f), 'w').close()
    params = {(s['id'], name): variant_params(s, name, meta['orders'], gate['extras'][s['id']]) for s in sets for name in timed}
    runner = Runner(d, databases, params)
    rng = random.Random(int(seed))
    units = {reading: [(s, name) for s in sets for name in timed if name in names] for reading, names in readings.items()}
    steady = f'steady_tx={sz["steady_tx"]} steady_drop={sz["steady_drop"]} ' if 'steady' in readings else ''
    say(f'RUN study={gate["study"]}{" state=" + gate["state"] if "state" in gate else ""} seed={seed} blocks={sz["blocks"]} sets={",".join(gate["sets"])} units_per_set={len(timed)} '
        f'variants={",".join(f"{n}@{databases[n]}" for n in timed)} '
        + ' '.join(f'{reading}={",".join(n for n in timed if n in names)}' for reading, names in readings.items())
        + f' {steady}fresh_conns={sz["fresh_conns"]} fresh_executions={FRESH_EXECUTIONS} '
        f'pgbench=-M prepared -c 1 -j 1 PGOPTIONS=-c jit=off')
    order = open(state_path(d, 'order.tsv'), 'a')
    blocks = open(state_path(d, 'blocks.tsv'), 'a')
    probes = 0
    for b in range(sz['blocks']):
        started = time.time()
        workers0, counts0 = autovacuum(dbs)
        took = {}
        for reading in readings:
            seq = units[reading][:]
            rng.shuffle(seq)
            order.write(f'{b}\t{reading}\t' + ' '.join(f'{s["id"]}/{n}' for s, n in seq) + '\n')
            order.flush()
            t0 = time.time()
            for s, name in seq:
                if reading == 'steady':
                    labels = [runner.pgbench('steady', b, s, name, 0, sz['steady_tx'] + 1)]
                else:
                    labels = [runner.pgbench('fresh', b, s, name, c, FRESH_EXECUTIONS + 1) for c in range(sz['fresh_conns'])]
                probes += len(labels)
                for raw in runner.raw.values():
                    raw.flush()
                with open(runner.plans) as f:
                    have = sum(1 for _ in f)
                if have != probes:
                    fail(f'{labels[-1]}: {have} plan probes recorded, want {probes}')
            took[reading] = round(time.time() - t0, 1)
        workers1, counts1 = autovacuum(dbs)
        blocks.write(f'{b}\t{started:.3f}\t{time.time():.3f}\t{workers0}\t{workers1}\t{counts0}\t{counts1}\n')
        blocks.flush()
        say(f'BLOCK {b} {" ".join(f"{r}_s={took[r]}" for r in readings)} autovacuum_workers=[{workers0}]->[{workers1}] '
            f'autovacuum_counts_moved={str(counts0 != counts1).lower()}')
    runner.out.close()
    for raw in runner.raw.values():
        raw.close()
    shutil.rmtree(runner.tmp)
    say(f'RUN ended probes={probes}')


# ---- judge

def median(values):
    v = sorted(values)
    n = len(v)
    return Fraction(v[n // 2]) if n % 2 else Fraction(v[n // 2 - 1] + v[n // 2], 2)


def p90(values):
    """Nearest rank, as the harness's p reads it."""
    v = sorted(values)
    return Fraction(v[max(1, -(-90 * len(v) // 100)) - 1])


def mid_ranks2(magnitudes):
    """Each magnitude's rank among them, doubled so that a tie's mean rank is whole."""
    order = sorted(range(len(magnitudes)), key=lambda i: magnitudes[i])
    ranks = [0] * len(magnitudes)
    i = 0
    while i < len(order):
        j = i
        while j + 1 < len(order) and magnitudes[order[j + 1]] == magnitudes[order[i]]:
            j += 1
        for k in range(i, j + 1):
            ranks[order[k]] = i + j + 2
        i = j + 1
    return ranks


@functools.lru_cache(maxsize=4096)
def null_cdf(ranks):
    """The signed-rank statistic's null distribution over these doubled ranks, cumulative: each
    sign assignment of the ranks equally likely. An interval tries hundreds of shifts whose ranks
    are mostly one multiset, so each multiset is counted once; ties make many rarer multisets,
    whose distributions the cache's bound keeps from filling memory."""
    total = sum(ranks)
    dist = [0.0] * (total + 1)
    dist[0] = 1.0
    for r in ranks:
        nxt = [0.0] * (total + 1)
        for s, w in enumerate(dist):
            if w:
                nxt[s] += w / 2
                nxt[s + r] += w / 2
        dist = nxt
    return array.array('d', itertools.accumulate(dist))


def signed_rank_p(values):
    """The exact two-sided Wilcoxon signed-rank p, zeros left out and ties at their mean rank, as
    the c-shaped judge computes it (cshapedSignedRankTails)."""
    nonzero = [v for v in values if v != 0]
    if not nonzero:
        return 1.0, 0
    ranks = mid_ranks2([abs(v) for v in nonzero])
    observed = sum(r for r, v in zip(ranks, nonzero) if v > 0)
    cdf = null_cdf(tuple(sorted(ranks)))
    lower = cdf[observed]
    upper = cdf[-1] - (cdf[observed - 1] if observed > 0 else 0.0)
    return min(1.0, 2 * min(lower, upper, 1.0)), len(nonzero)


def hodges_lehmann(values):
    return median([(values[i] + values[j]) / 2 for i in range(len(values)) for j in range(i, len(values))])


def hl_interval(values, conf=0.95):
    """Every shift whose signed-rank test keeps p > 1 - conf, tried at each Walsh average, between
    each two and beyond both ends (cshapedAttribInterval); None for an unbounded end."""
    averages = sorted({(values[i] + values[j]) / 2 for i in range(len(values)) for j in range(i, len(values))})
    shifts = [averages[0] - 1]
    for i, a in enumerate(averages):
        shifts.append(a)
        if i + 1 < len(averages):
            shifts.append((a + averages[i + 1]) / 2)
    shifts.append(averages[-1] + 1)
    kept = [signed_rank_p([v - s for v in values])[0] > 1 - conf for s in shifts]
    if not any(kept):
        return None, None, False
    first = kept.index(True)
    last = len(kept) - 1 - kept[::-1].index(True)
    convex = all(kept[first:last + 1])
    low = None if first == 0 else (shifts[first] if first % 2 == 1 else shifts[first - 1])
    high = None if last == len(shifts) - 1 else (shifts[last] if last % 2 == 1 else shifts[last + 1])
    return low, high, convex


def us(x):
    return 'none' if x is None else f'{float(x):.1f}'


def compare(per_block, name, ref):
    """The variant's difference from ref, block by block, over the blocks both ran: its
    Hodges-Lehmann estimate, the 95% interval by inverting the signed-rank test, and that test's p."""
    diffs = [v[name] - v[ref] for _, v in sorted(per_block.items()) if name in v and ref in v]
    if not diffs:
        return None
    p, nonzero = signed_rank_p(diffs)
    low, high, convex = hl_interval(diffs)
    return {'blocks': len(diffs), 'hl_us': float(hodges_lehmann(diffs)),
            'ci95_us': [None if low is None else float(low), None if high is None else float(high)],
            'convex': convex, 'p_two_sided': p, 'nonzero': nonzero, 'diffs_us': [float(x) for x in diffs]}


def summarize(entry, samples, name, references):
    """entry's pooled median and p90 over samples' values, and per block each statistic's
    difference from each reference; samples maps a block to its variants' values."""
    for stat_name, stat in (('median', median), ('p90', p90)):
        per_block = {b: {n: stat(vs) for n, vs in by_name.items() if vs} for b, by_name in samples.items()}
        pooled = [v for by_name in samples.values() for v in by_name.get(name, ())]
        entry[stat_name + '_us'] = float(stat(pooled)) if pooled else None
        entry[stat_name + '_by_block_us'] = [float(per_block[b][name]) for b in sorted(per_block) if name in per_block[b]]
        for ref in references:
            # A pair unit of reader B is judged against reader B's base and prev.
            unit = ref + SCOPED if name.endswith(SCOPED) else ref
            if name != unit:
                entry[f'{stat_name}_vs_{ref}'] = compare(per_block, name, unit)


def comparison_lines(kind, subject, entry, references):
    """<kind>-VS-<REFERENCE> lines, one a reference and a statistic. The reference names the line
    and each of its keys, so a reader cannot take one comparison for another."""
    lines = []
    for ref in references:
        for stat_name in ('median', 'p90'):
            c = entry.get(f'{stat_name}_vs_{ref}')
            if c:
                lines.append(f'{kind}-VS-{ref.upper()} {subject} stat={stat_name} vs_{ref}_hl_us={c["hl_us"]:.1f} '
                             f'vs_{ref}_ci95_us=[{us(c["ci95_us"][0])}, {us(c["ci95_us"][1])}]{"" if c["convex"] else " (not convex)"} '
                             f'vs_{ref}_p={c["p_two_sided"]:.6g} blocks={c["blocks"]} nonzero={c["nonzero"]}')
    return lines


def subject(sid, name, databases, fixtures, state=None):
    """A line's state where the study has states, its set, variant, role and database; for an
    ablation the gate gave fixture cases, the set's cases where it answers otherwise than full, which
    keep it from ever being a fix."""
    text = (f'state={state} reader={"B" if name.endswith(SCOPED) else "A"} ' if state else '') \
        + f'set={sid} variant={name} role={ROLES[name]} db={databases[name]}'
    answered = [(key.split('/', 1)[1], f['answers']) for key, f in sorted(fixtures.items()) if key.startswith(sid + '/') and name in f['answers']]
    if ROLES[name] == 'ablation' and answered:
        differ = [f'{case}:{name}={a[name]},full={a["full"]}' for case, a in answered if a[name] != a['full']]
        text += ' never_a_candidate=' + (';'.join(differ) or 'catalog_check_removed(no_fixture_case_differed)')
    return text


def pair_verdicts(state, sid, res, timed, built, no_unit):
    """The pair study's verdict lines of one state and set, for each reader, figures that decide
    nothing. SLOWER, where PREV was built: the 95% intervals of head minus prev, on the median, at
    steady state and at each fresh position, that lie wholly above 0 µs; a reader whose prev the
    capture left no unit (no_unit) has the reason. WORKS, the architect's bar, in the miss state
    alone: head minus base at steady state above about +25 µs, or at one of positions 3 to 6 above
    about +200 µs, marks head for the architect."""
    lines = []
    for reader in [r for r in ('', SCOPED) if 'head' + r in built]:
        tag = f'state={state} reader={"B" if reader else "A"} set={sid}'
        head = [('steady', res['steady'].get('head' + reader, {}))] + [(f'position={p}', res['fresh'].get('head' + reader, {}).get(str(p), {}))
                                                                       for p in range(1, FRESH_EXECUTIONS + 1)]
        if 'prev' + reader in timed:
            intervals = [(at, e['median_vs_prev']['ci95_us']) for at, e in head if e.get('median_vs_prev')]
            above = [f'{at} [{us(low)}, {us(high)}]' for at, (low, high) in intervals if low is not None and low > 0]
            lines.append(f'VERDICT-SLOWER {tag} head_minus_prev stat=median intervals_wholly_above_0_us={len(above)}_of_{len(intervals)}'
                         + (': ' + '; '.join(above) if above else '') + ' (figures; the Job decides nothing)')
        elif 'prev' + reader in built:
            lines.append(f'VERDICT-SLOWER {tag} none: prev was not timed in the {state} state')
        elif 'prev' + reader in no_unit:
            lines.append(f'VERDICT-SLOWER {tag} none: {no_unit["prev" + reader]}')
        if state != 'miss':
            continue
        if 'base' + reader not in timed:
            lines.append(f'VERDICT-WORKS {tag} none: base was not timed in the {state} state')
            continue
        bars = [(at, e.get('median_vs_base'), 25 if at == 'steady' else 200) for at, e in head
                if at in ('steady', 'position=3', 'position=4', 'position=5', 'position=6')]
        shown = [f'{at} {c["hl_us"]:+.1f} [{us(c["ci95_us"][0])}, {us(c["ci95_us"][1])}]' if c else f'{at} none' for at, c, _ in bars]
        over = [at for at, c, bar in bars if c and c['hl_us'] > bar]
        lines.append(f'VERDICT-WORKS {tag} head_minus_base stat=median hl_us_ci95: {"; ".join(shown)}; '
                     f'bars_us: steady +25, positions 3 to 6 +200; marked_for_the_architect={str(bool(over)).lower()}'
                     + (f' ({", ".join(over)} over)' if over else '') + ' (figures; the Job decides nothing)')
    return lines


def judge(d):
    sz = sizes()
    gate = json.load(open(state_path(d, 'equivalence.json')))
    state = gate.get('state')
    st = STUDIES[gate['study']]
    references = st['references']
    meta = json.load(open(path(d, 'sets.json')))
    sets = [s for s in meta['sets'] if s['id'] in gate['sets']]
    timed, databases, fixtures = gate['timed'], gate['databases'], gate['fixtures']
    # pgbench numbers a connection's transactions from 1. steady[sid][block][variant]: the kept
    # latencies, the first steady_drop and the probe's last transaction left out;
    # fresh[sid][position][block][variant]: one latency a connection, the probe's seventh left out.
    steady, fresh = {}, {}
    for line in open(state_path(d, 'steady-raw.log')):
        b, sid, name, _, rest = line.rstrip('\n').split('\t')
        f = rest.split()
        if sz['steady_drop'] < int(f[1]) <= sz['steady_tx']:
            by = steady.setdefault(sid, {}).setdefault(int(b), {})
            if name not in by:
                by[name] = array.array('l')
            by[name].append(int(f[2]))
    for line in open(state_path(d, 'fresh-raw.log')):
        b, sid, name, _, rest = line.rstrip('\n').split('\t')
        f = rest.split()
        if int(f[1]) <= FRESH_EXECUTIONS:
            fresh.setdefault(sid, {}).setdefault(int(f[1]), {}).setdefault(int(b), {}).setdefault(name, []).append(int(f[2]))
    plans = {}
    for line in open(state_path(d, 'plans-raw.log')):
        f = line.split()
        reading, _, sid, name = f[0].split('.')[:4]
        plans.setdefault((reading, sid, name), []).append(
            (int(f[2]), int(f[4]), int(f[6]), f[8]) if len(f) == 9 and f[1:8:2] == ['statements', 'generic_plans', 'custom_plans', 'plan_cache_mode'] else line.strip())
    result = {'study': gate['study'], **({'state': state} if state else {}), 'references': references, 'sizes': sz, 'timed': timed,
              'databases': {n: databases[n] for n in timed},
              'roles': {n: ROLES[n] for n in timed}, 'sets': {}}
    lines = []
    for s in sets:
        sid = s['id']
        res = result['sets'][sid] = {'members': s['members'], 'primary': s['primary'], 'steady': {}, 'fresh': {}}
        lines.append(f'SET {sid} members={"+".join(s["members"])} primary={str(s["primary"]).lower()}' + (f' state={state}' if state else ''))
        for name in [n for n in timed if n in st['readings'].get('steady', ())]:
            subj = subject(sid, name, databases, fixtures, state)
            e = res['steady'][name] = {'runs': sum(1 for by in steady.get(sid, {}).values() if name in by),
                                       'kept': sum(len(by.get(name, ())) for by in steady.get(sid, {}).values())}
            summarize(e, steady.get(sid, {}), name, references)
            pl = plans.get(('steady', sid, name), [])
            ok = [x for x in pl if isinstance(x, tuple)]
            settled = sum(1 for x in ok if x[0] == 1 and x[2] == 5 and x[1] == sz['steady_tx'] + 1 - 5)
            custom = sum(1 for x in ok if x[0] == 1 and x[1] == 0)
            e['plans'] = {'generic_settled_runs': settled, 'custom_only_runs': custom,
                          'other': sorted({str(x) for x in pl if not (isinstance(x, tuple) and x[0] == 1 and (x[1] == 0 or (x[2] == 5 and x[1] == sz['steady_tx'] + 1 - 5)))}),
                          'plan_cache_mode': sorted({x[3] for x in ok})}
            lines.append(f'STEADY {subj} runs={e["runs"]} kept_tx={e["kept"]} median_us={us(e["median_us"])} p90_us={us(e["p90_us"])} '
                         f'plan_cache_mode={",".join(e["plans"]["plan_cache_mode"]) or "none"} '
                         f'generic_settled_runs={settled} custom_only_runs={custom} other_runs={len(pl) - settled - custom}')
            lines += comparison_lines('STEADY', subj, e, references)
        for position in range(1, FRESH_EXECUTIONS + 1):
            samples = fresh.get(sid, {}).get(position, {})
            for name in timed:
                subj = f'{subject(sid, name, databases, fixtures, state)} position={position}'
                e = res['fresh'].setdefault(name, {})[str(position)] = {'connections': sum(len(by.get(name, [])) for by in samples.values())}
                summarize(e, samples, name, references)
                lines.append(f'FRESH {subj} connections={e["connections"]} median_us={us(e["median_us"])} p90_us={us(e["p90_us"])}')
                lines += comparison_lines('FRESH', subj, e, references)
        for name in timed:
            counts = {}
            for x in plans.get(('fresh', sid, name), []):
                counts[str(x)] = counts.get(str(x), 0) + 1
            res['fresh'][name]['plans_after'] = counts
            lines.append(f'FRESH-PLANS {subject(sid, name, databases, fixtures, state)} after={FRESH_EXECUTIONS + 1} executions '
                         f'(statements, generic_plans, custom_plans, plan_cache_mode): ' + ' '.join(f'{k}x{v}' for k, v in sorted(counts.items())))
        if gate['study'] == 'pair':
            lines += pair_verdicts(state, sid, res, timed, gate['databases'], meta['no_unit'])
    with open(state_path(d, 'judgement.json'), 'w') as f:
        json.dump(result, f, indent=1)
    with open(state_path(d, 'judgement.txt'), 'w') as f:
        f.write('\n'.join(lines) + '\n')
    for line in lines:
        say(line)


def main():
    commands = {'capture': (capture, 3), 'build': (build, 1), 'check': (check, 4), 'gate': (pair_gate, 3), 'run': (run, 1), 'judge': (judge, 1)}
    if len(sys.argv) < 2 or sys.argv[1] not in commands:
        fail('usage: rowbench.py capture|build|check|gate|run|judge ...')
    fn, want = commands[sys.argv[1]]
    if len(sys.argv) - 2 != want:
        fail(f'usage: rowbench.py {sys.argv[1]} takes {want} arguments')
    fn(*sys.argv[2:])


if __name__ == '__main__':
    main()
