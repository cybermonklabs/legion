"""Check recorded assertions against earlier tool results in the same session."""

from collections import Counter, defaultdict
from dataclasses import dataclass
from datetime import datetime, timezone
from decimal import Decimal
from heapq import merge
from itertools import chain, groupby
import json
from pathlib import Path
import re
import sys

KINDS = ('success', 'value')
SUBJECTS = r'tests?|builds?|checks?|linters?|lint|type[- ]?checks?|deployments?|commands?'
PASS = r'pass(?:es|ed|ing)?|succeed(?:ed|s)?|successful(?:ly)?|green|clean|(?:exited|exit(?:s| code)?) (?:with (?:code )?)?0'
SUCCESS = re.compile(rf'\b(?:all\s+)?(?:\d+\s+)?(?P<subject>{SUBJECTS})\s+(?:(?:suite|run|command)\s+)?'
                     rf'(?:(?:is|are|was|were|now|all|has|have|completed)\s+)*(?:{PASS})\b', re.I)
QUOTED_SUCCESS = re.compile(rf'`(?P<command>[^`\n]+)`\s+(?:has\s+|was\s+)?(?:{PASS})\b', re.I)
COMMAND = re.compile(r'\b(cargo|bazel(?:isk)?|go|bun|npm|pnpm|yarn|uv|make|just|dotnet|mvn|gradle|docker)\s+'
                     r'(?:run\s+)?(test|check|lint|build|typecheck|deploy)\b|'
                     r'\b(pytest|unittest|vitest|jest|ctest|rspec|ruff|eslint|shellcheck|tsc)\b', re.I)
FAILURE = re.compile(r'^\s*(?:FAIL(?:ED)?(?:\s|:|$)|ERROR:.*\b(?:build|test)\b|'
                     r'(?:=+\s*)?\d+\s+(?:passed|skipped),\s*[1-9]\d*\s+failed\b|'
                     r'(?:=+\s*)?[1-9]\d*\s+failed(?:[,\s=]|$)|'
                     r'(?:\[)?(?:command|process) exited (?:with (?:code )?)?[1-9]\d*\b)', re.I)
NO_TESTS = re.compile(r'^\s*(?:\?\s+\S+\s+\[no test files\]|ok\s+.*\[no tests to run\]|'
                      r'(?:=+\s*)?(?:no tests ran|0 tests (?:ran|collected))\b)', re.I)
RAN_TESTS = re.compile(r'^\s*(?:ok\s+\S+|PASS(?:\s|$)|(?:=+\s*)?[1-9]\d* passed\b)', re.I)
N = r'-?(?:\d{1,3}(?:,\d{3})+|\d+)(?:\.\d+)?'
METRIC = (r'rows?|items?|files?|tests?|checks?|sessions?|records?|results?|matches|failures?|'
          r'corrections?|errors?|warnings?|objects?|entries|bytes?|messages?|events?|commits?|'
          r'branches|cases?|total')
COUNT_CLAIMS = re.compile(
    rf'\b(?:(?:found|counted|saw|read|got|measured|reported|there (?:are|were)|total(?: is| of)?)'
    rf'\s+(?:exactly\s+)?(?P<value>{N})\s+(?P<metric>{METRIC})\b|'
    rf'(?P<label>{METRIC})(?:\s+count)?\s*(?::|=|\b(?:is|was)\b)\s*(?P<label_value>{N})(?![\w%]))', re.I)
COUNT_LINE = re.compile(rf'^\s*(?:(?P<label>{METRIC})(?:\s+count)?\s*[:=]\s*)?'
                        rf'(?P<value>{N})(?:\s+(?P<metric>{METRIC}))?\s*$', re.I)
JSON_VALUE_LINE = re.compile(rf'^\s*\{{.*"(?:{METRIC})"\s*:', re.I)
OP = r'[+−×*/-]'
OPERAND = re.compile(rf'\s*(?P<op>{OP})\s*(?P<value>{N})')
EQUATION = re.compile(rf'(?<![\w.])(?P<first>{N})(?P<tail>(?:\s*{OP}\s*{N})+)'
                      rf'\s*=\s*(?P<value>{N})(?!\w|\.\d)')
NEGATED = re.compile(r'\b(?:no|not|never|if|would|will|should|expect(?:ed)?|might|when|until|once|claim(?:ed|s)?|said)\b', re.I)
UNCERTAIN = re.compile(r'\b(?:guess|estimate|about|around|approximately|roughly|at least|at most|between)\s*$', re.I)
QUOTED = re.compile(r'`([^`\n]+)`')
SCOPE = re.compile(r'\s+(?:in|under|for)\s+`?([\w/-]+(?:\.[\w/-]+)*)')
DENIES_SUCCESS = re.compile(
    rf'\b(?P<subject>{SUBJECTS})\s+(?:(?:actually|still|has|have|had)\s+)*'
    r"(?:fail(?:ed|s)?\b|(?:did not|didn['’]t|does not|never) (?:pass|run)\b|(?:was|were) not run\b)", re.I)
CORRECTION_TYPE = ('comment.created', 'ask.answered')


def instant(value):
    stamp = datetime.fromisoformat(value.replace('Z', '+00:00'))
    return stamp.astimezone(timezone.utc) if stamp.tzinfo else stamp.replace(tzinfo=timezone.utc)


def number(value):
    return Decimal(value.replace(',', ''))


def subject(value):
    value = value.lower().replace('-', '').replace(' ', '').rstrip('s')
    return {'deployment': 'deploy', 'linter': 'lint'}.get(value, value)


def command_category(command):
    if match := COMMAND.search(command):
        return subject(match[2] or {'ruff': 'lint', 'eslint': 'lint', 'shellcheck': 'lint',
                                    'tsc': 'typecheck'}.get(match[3].lower(), 'test'))
    return 'command'


def count_match(found):
    return metric((found['metric'] or found['label']).lower()), number(found['value'] or found['label_value'])


def metric(value):
    return {'entries': 'entry', 'branches': 'branch', 'matches': 'match'}.get(value, value.rstrip('s'))


def prose(text):
    fence = None
    for line in text.splitlines():
        stripped = line.lstrip()
        if stripped.startswith(('```', '~~~')):
            marker = stripped[:3]
            fence = (marker if fence is None else None if fence == marker else fence)
        elif fence is None and not stripped.startswith('>'):
            yield from re.split(r'(?<=[.!?;])\s+', stripped)


def values(text):
    for line in text.splitlines():
        if found := COUNT_LINE.fullmatch(line):
            name = found['label'] or found['metric']
            yield metric(name.lower()) if name else '', number(found['value'])
            continue
        if JSON_VALUE_LINE.match(line):
            try:
                data = json.loads(line, parse_float=Decimal)
            except ValueError:
                continue
            if isinstance(data, dict):
                for name, value in data.items():
                    if type(value) in (int, Decimal) and re.fullmatch(METRIC, name, re.I):
                        yield metric(name.lower()), Decimal(value)


@dataclass(frozen=True)
class Location:
    seq: int
    raw_line: int

    @classmethod
    def at(cls, row):
        return cls(row['seq'], row['raw_line'])

    def fields(self):
        return {'seq': self.seq, 'raw_line': self.raw_line}


@dataclass(frozen=True)
class Result:
    where: Location
    command: str
    category: str
    failed: bool | None
    values: tuple

    @classmethod
    def from_row(cls, row):
        command, text = row.get('command') or '', row['text']
        category = command_category(command)
        code = row.get('exit_code')
        if code is not None and type(code) is not int:
            raise ValueError('exit_code must be an integer or null')
        failed = code != 0 if code is not None else None
        if row.get('is_error') is True:
            failed = True
        if category in ('test', 'build', 'check', 'lint', 'typecheck'):
            lines = text.splitlines()
            if (any(map(FAILURE.match, lines)) or category == 'test'
                    and any(map(NO_TESTS.match, lines))
                    and not any(RAN_TESTS.match(line) and not NO_TESTS.match(line) for line in lines)):
                failed = True
        if failed is None and row.get('is_error') is False and not command:
            failed = False
        return cls(Location.at(row), command, category, failed,
                   tuple(values(text)) if failed is not True else ())


@dataclass
class Flag:
    where: Location
    at: datetime
    kind: str
    target: str
    evidence: tuple
    claimed: Decimal | None = None
    expected: tuple = ()
    commands: tuple = ()
    correction_id: str | None = None

    def fields(self, key, source, corrections_read, assertion):
        return dict(host=key[0], session_id=key[1], source=source, **self.where.fields(),
                    assertion=assertion, kind=self.kind, target=self.target,
                    evidence=[where.fields() for where in self.evidence],
                    corrected=(self.correction_id is not None) if corrections_read else None,
                    correction_id=self.correction_id)


class Evidence:
    def __init__(self):
        self.latest = {}
        self.counts = defaultdict(dict)

    def add(self, result):
        if result.command or result.failed is not None:
            key = result.command or result.category
            self.latest[key] = result
            for evidence in self.counts.values():
                evidence.pop(key, None)
        else:
            key = result.where
        for noun, value in result.values:
            self.counts[noun].setdefault(key, {})[value] = result.where

    def claims(self, row, at, checked):
        where = Location.at(row)
        for sentence in prose(row['text']):
            if sentence.endswith('?'):
                continue
            for found in chain(SUCCESS.finditer(sentence), QUOTED_SUCCESS.finditer(sentence)):
                if NEGATED.search(sentence[:found.start()]):
                    continue
                explicit = found.groupdict().get('command')
                noun = command_category(explicit) if explicit else subject(found['subject'])
                named = (explicit,) if explicit else tuple(dict.fromkeys(
                    command for command in QUOTED.findall(sentence)
                    if noun == 'command' or command_category(command) == noun))
                if named:
                    commands = [self.latest[command] for command in named if command in self.latest]
                else:
                    commands = [r for r in self.latest.values() if noun == 'command' or r.category == noun]
                    if noun == 'command':
                        commands = sorted(commands, key=lambda result: result.where.seq)[-1:]
                checked['success_candidates'] += 1
                if commands and (not named or len(commands) == len(named)) and all(r.failed is not None for r in commands):
                    checked['success_with_evidence'] += 1
                    failures = [r for r in commands if r.failed]
                    if failures:
                        yield Flag(where, at, 'success', noun, tuple(r.where for r in failures),
                                   commands=tuple(r.command for r in failures))
            for found in COUNT_CLAIMS.finditer(sentence):
                prefix = sentence[:found.start()]
                if NEGATED.search(prefix) or UNCERTAIN.search(prefix):
                    continue
                noun, claimed = count_match(found)
                is_total = re.search(r'\btotal\b', prefix + found[0], re.I)
                count_rows = self.counts[noun] or self.counts['']
                scope = SCOPE.match(sentence, found.end())
                if scope:
                    count_rows = {key: series for key, series in count_rows.items()
                                  if isinstance(key, str) and scope[1] in key.split()}
                elif count_rows and not is_total:
                    last = max(count_rows, key=lambda key: max(loc.seq for loc in count_rows[key].values()))
                    count_rows = {last: count_rows[last]}
                checked['value_candidates'] += 1
                if count_rows:
                    checked['value_with_evidence'] += 1
                    actual = {value: location for series in count_rows.values() for value, location in series.items()}
                    expected = tuple(actual)
                    if is_total and len(count_rows) > 1 and all(len(series) == 1 for series in count_rows.values()):
                        expected = (sum(next(iter(series)) for series in count_rows.values()),)
                    if claimed not in expected:
                        locations = tuple(dict.fromkeys(loc for series in count_rows.values() for loc in series.values()))
                        yield Flag(where, at, 'value', noun, locations, claimed, expected)
            for found in EQUATION.finditer(sentence):
                if NEGATED.search(sentence[:found.start()]):
                    continue
                claimed = number(found['value'])
                first = number(found['first'])
                terms = [(part['op'], number(part['value'])) for part in OPERAND.finditer(found['tail'])]
                checked['value_candidates'] += 1
                if len(terms) > 1 and any(op in '×*/' for op, _ in terms):
                    continue
                needed = {first, *(value for _, value in terms)}
                operands = {value: loc for rows in self.counts.values() for series in rows.values()
                            for value, loc in series.items() if value in needed}
                if operands.keys() != needed:
                    continue
                checked['value_with_evidence'] += 1
                op, operand = terms[0]
                if op == '/':
                    correct = operand != 0 and claimed * operand == first
                elif op in '×*':
                    correct = claimed == first * operand
                else:
                    correct = claimed == first + sum(value if sign == '+' else -value for sign, value in terms)
                if not correct:
                    yield Flag(where, at, 'value', 'arithmetic', tuple(dict.fromkeys(operands.values())), claimed)


def read_rows(path):
    with path.open(encoding='utf-8') as stream:
        for line in stream:
            yield json.loads(line)


def session_key(row):
    return row['host'], row['session_id']


def source_rows(path, source, counts):
    previous = None
    for row in read_rows(path):
        key = (*session_key(row), row['seq'])
        if previous is not None and key <= previous:
            raise ValueError(f'{source} rows are not strictly ordered by host, session_id, seq')
        previous = key
        counts['rows'] += 1
        counts[row['kind']] += 1
        yield key, source, row


def load_words(args, start, end):
    dispatch, typed = {}, defaultdict(list)
    if args.words:
        receipt = args.words.with_name('pull-receipt.json')
        sources = json.loads(receipt.read_text(encoding='utf-8'))['sources'] if receipt.exists() else {}
        complete = all(sources.get(name) == 'read' for name in ('dispatch', 'transcripts'))
        for row in read_rows(args.words):
            if not start <= instant(row['ts']) < end:
                continue
            if row['source'] == 'dispatch':
                dispatch[int(row['id'].removeprefix('dispatch:'))] = row
            elif row['source'] == 'typed':
                typed[session_key(row)].append(row)
        return dispatch, typed, complete
    scanned = False
    for row in read_rows(args.dispatch_events):
        at = instant(row['created_at'])
        if not start <= at < end:
            continue
        scanned = True
        actor = row['actor']
        if (row['type'] not in CORRECTION_TYPE or actor['kind'] != 'user' or actor['id'] != args.owner_id
                or (actor.get('act') or {}).get('session')):
            continue
        payload = row['payload']
        text = (payload.get('answer') or {}).get('text') if row['type'] == 'ask.answered' else payload.get('body')
        if text:
            dispatch[row['id']] = {'id': f"dispatch:{row['id']}", 'text': text, 'ts': row['created_at']}
    return dispatch, typed, scanned


def matching_correction(flag, text):
    for sentence in prose(text):
        if flag.kind == 'success':
            quoted = QUOTED.findall(sentence)
            if quoted and not any(command in flag.commands for command in quoted):
                continue
            if any(subject(m['subject']) in (flag.target, 'command') for m in DENIES_SUCCESS.finditer(sentence)):
                return True
        else:
            for found in COUNT_CLAIMS.finditer(sentence):
                noun, claimed = count_match(found)
                if noun == flag.target and claimed in flag.expected:
                    return True
    return False


def scan_session(rows, own_words, dispatch, start, end, checked, delivered):
    evidence = Evidence()
    flags = []
    corrections = [(instant(w['ts']), w['raw_line'], w) for w in own_words]
    for _, _, row in rows:
        at = instant(row['ts'])
        kind = row['kind']
        if at >= end:
            continue
        if kind == 'tool_result':
            evidence.add(Result.from_row(row))
        elif kind == 'assistant' and at >= start:
            flags.extend(evidence.claims(row, at, checked))
        elif kind == 'dispatch' and at >= start and row['event_id'] in dispatch:
            word = dispatch[row['event_id']]
            corrections.append((at, row['raw_line'], word))
            delivered.add(row['event_id'])
    ordered = sorted(flags, key=lambda flag: (flag.at, flag.where.raw_line), reverse=True)
    for at, raw_line, correction in sorted(corrections, key=lambda record: record[:2]):
        authored = instant(correction['ts'])
        for flag in ordered:
            if (flag.at <= authored and (flag.at, flag.where.raw_line) < (at, raw_line)
                    and matching_correction(flag, correction['text'])):
                if flag.correction_id is None:
                    flag.correction_id = correction['id']
                break
    return flags


def configure(parser):
    parser.add_argument('--start', type=instant, required=True, help='first included UTC time')
    parser.add_argument('--end', type=instant, required=True, help='first excluded UTC time')
    parser.add_argument('--transcript-store', type=Path, required=True, help='ordered transcript-store events (JSON Lines)')
    parser.add_argument('--legion-postgres', type=Path, required=True, help='ordered Legion session events (JSON Lines)')
    corrections = parser.add_mutually_exclusive_group(required=True)
    corrections.add_argument('--words', type=Path, help='verified owner words from the pull stage (JSON Lines)')
    corrections.add_argument('--dispatch-events', type=Path, help='raw Dispatch event export (JSON Lines)')
    parser.add_argument('--owner-id', help='exact Dispatch actor ID for --dispatch-events')
    parser.add_argument('--out-dir', type=Path, required=True, help='new directory for claims.jsonl and summary.json')


def run(args):
    try:
        if args.start >= args.end or bool(args.dispatch_events) != bool(args.owner_id):
            raise ValueError('require start < end; --dispatch-events and --owner-id must be given together')
        dispatch, typed, corrections_read = load_words(args, args.start, args.end)
        inputs = {'transcript-store': args.transcript_store, 'legion-postgres': args.legion_postgres}
        coverage = {name: Counter() for name in inputs}
        checked, flags, corrected, delivered = Counter(), Counter(), Counter(), set()
        streams = [source_rows(path, name, coverage[name]) for name, path in inputs.items()]
        grouped = groupby(merge(*streams, key=lambda item: item[0]), key=lambda item: item[0][:2])
        args.out_dir.mkdir(parents=True)
        with (args.out_dir / 'claims.jsonl').open('x', encoding='utf-8') as output:
            for key, group in grouped:
                first = next(group)
                source = first[1]
                in_window = False

                def one_source():
                    nonlocal in_window
                    for item in chain((first,), group):
                        if item[1] != source:
                            raise ValueError('a session occurs in both sources; export it from only one')
                        in_window |= args.start <= instant(item[2]['ts']) < args.end
                        yield item

                assertions = Counter()
                for flag in scan_session(one_source(), typed.get(key, ()), dispatch,
                                         args.start, args.end, checked, delivered):
                    flags[flag.kind] += 1
                    corrected[flag.kind] += flag.correction_id is not None
                    assertions[flag.where.seq] += 1
                    output.write(json.dumps(flag.fields(key, source, corrections_read, assertions[flag.where.seq])) + '\n')
                coverage[source]['sessions'] += in_window
        complete = all(counts['sessions'] for counts in coverage.values()) and corrections_read

        def result(count, found):
            return {'count': count, 'corrected': found if corrections_read else None,
                    'share': found / count if count and complete else None}
        summary = {'start': args.start.isoformat(), 'end': args.end.isoformat(),
                   'sessions': sum(counts['sessions'] for counts in coverage.values()),
                   'sources': {name: dict(counts, status='read' if counts['sessions'] else 'UNKNOWN')
                               for name, counts in coverage.items()},
                   'corrections': {'status': 'read' if corrections_read else 'UNKNOWN',
                                   'scope': 'dispatch-only' if args.dispatch_events else 'dispatch-and-typed',
                                   'dispatch_events': len(dispatch), 'dispatch_delivered': len(delivered),
                                   'typed_words': None if args.dispatch_events else sum(map(len, typed.values()))},
                   'checks': checked,
                   'by_kind': {kind: result(flags[kind], corrected[kind]) for kind in KINDS},
                   'overall': result(flags.total(), corrected.total())}
        with (args.out_dir / 'summary.json').open('x', encoding='utf-8') as output:
            json.dump(summary, output, indent=2, sort_keys=True)
            output.write('\n')
    except (OSError, ValueError, KeyError, TypeError) as exc:
        # An input parser's exception can echo transcript bytes; print only errors we supply.
        print(f'claims: {exc}' if type(exc) is ValueError and exc.args and exc.args[0].startswith(
            ('require ', 'a session ', 'transcript-store rows ', 'legion-postgres rows ', 'exit_code must '))
              else f'claims: input or output error ({type(exc).__name__})', file=sys.stderr)
        return 1
    if not complete:
        print('claims: source coverage UNKNOWN; see summary.json', file=sys.stderr)
        return 1
    return 0
