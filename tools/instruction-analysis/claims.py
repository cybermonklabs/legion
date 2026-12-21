"""Check recorded assertions against earlier tool results in the same session."""

from collections import Counter, defaultdict
from dataclasses import dataclass
from datetime import datetime, timezone
from decimal import Decimal
from hashlib import sha256
from heapq import merge
from itertools import chain, groupby
import json
from pathlib import Path
import re
import shlex
import sys

from pull import direct_target

KINDS = ('success', 'value')
CATEGORIES = frozenset(('test', 'build', 'check', 'lint', 'typecheck', 'deploy', 'command'))
SUBJECTS = r'tests?|builds?|checks?|linters?|lint|type[- ]?checks?|deployments?|commands?'
PASS = r'pass(?:es|ed|ing)?|succeed(?:ed|s)?|successful(?:ly)?|green|clean|(?:exited|exit(?:s| code)?) (?:with (?:code )?)?0'
SUCCESS = re.compile(rf'\b(?:(?P<all>all)\s+)?(?:(?P<count>\d+)\s+)?(?P<subject>{SUBJECTS})\s+(?:(?:suite|run|command)\s+)?'
                     rf'(?:(?:is|are|was|were|now|all|has|have|completed)\s+)*(?:{PASS})\b', re.I)
QUOTED_SUCCESS = re.compile(rf'`(?P<command>[^`\n]+)`\s+(?:has\s+|was\s+)?(?:{PASS})\b', re.I)
COMMAND = re.compile(r'\b(cargo|bazel(?:isk)?|go|bun|npm|pnpm|yarn|uv|make|just|dotnet|mvn|gradle|docker)\s+'
                     r'(?:run\s+)?(test|check|lint|build|typecheck|deploy)\b|'
                     r'\b(pytest|unittest|vitest|jest|ctest|rspec|ruff|eslint|shellcheck|tsc)\b', re.I)
FAILURE = re.compile(r'^\s*(?:FAIL(?:ED)?(?:\s|:|$)|ERROR:.*\b(?:build|test)\b|'
                     r'(?:=+\s*)?\d+\s+(?:passed|skipped),\s*[1-9]\d*\s+failed\b|'
                     r'(?:=+\s*)?[1-9]\d*\s+failed(?:[,\s=]|$)|'
                     r'(?:\[)?(?:command|process) exited (?:with (?:code )?)?[1-9]\d*\b)', re.I)
EXPECTED_FAILURE = re.compile(r'\b(?:negative (?:control|test)|expected (?:to fail|failure|exit)|fail(?:ed|ure) as (?:planned|expected)|known (?:failing|bad) (?:case|control)|regression control)\b', re.I)
REVISION = re.compile(r'\b(?:at|on|for)\s+(?:commit|revision|sha)\s+`?([0-9a-f]{7,64})\b', re.I)
TEST_TARGET = re.compile(r'(?://[A-Za-z0-9_./+-]+:[A-Za-z0-9_.+/-]+|\./[A-Za-z0-9_./+-]+|[A-Za-z0-9_./+-]+\.py(?:::[A-Za-z0-9_.+-]+)?)')
NO_TESTS = re.compile(r'^\s*(?:\?\s+\S+\s+\[no test files\]|ok\s+.*\[no tests to run\]|'
                      r'(?:=+\s*)?(?:no tests ran|0 tests (?:ran|collected))\b)', re.I)
RAN_TESTS = re.compile(r'^\s*(?:ok\s+\S+|PASS(?:\s|$)|(?:=+\s*)?[1-9]\d* passed\b)', re.I)
WRAPPERS = frozenset('ash bash busybox csh dash doas env eval exec fish ksh nice nohup sh sudo tcsh time timeout xargs zsh'.split())
N = r'-?(?:\d{1,3}(?:,\d{3})+|\d+)(?:\.\d+)?'
METRIC = (r'rows?|items?|files?|tests?|checks?|sessions?|records?|results?|matches|failures?|'
          r'corrections?|errors?|warnings?|objects?|entries|bytes?|messages?|events?|commits?|'
          r'branches|cases?|total')
COUNT_TOOL = re.compile(rf'\bcount[-_](?P<metric>{METRIC}|partitions?)\b', re.I)
FILE_COUNT = re.compile(r'\b(?:rg\s+--files\b|git\s+ls-files\b|find\b[^|]*\s-type\s+f\b)[^|]*\|\s*wc\s+-l\b', re.I)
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
                      rf'\s*=\s*(?P<value>{N})(?P<percent>\s*%)?(?!\w|\.\d|%)')
NEGATED = re.compile(r'\b(?:no|not|never|if|unless|would|will|should|expect(?:ed)?|might|when|until|once|claim(?:ed|s)?|said)\b', re.I)
CONDITIONAL = re.compile(r'\b(?:if|unless|would|will|should|might|whether|until|when(?:ever)?|once|in case)\b', re.I)
NEGATES_CORRECTION = re.compile(r'\b(?:no|not|never)\s+(?:[\w-]+\s+){0,3}$', re.I)
DENIAL_INTRO = re.compile(r'^\s*(?:[-*]\s+)?no\s*[,;:—–-]\s*', re.I)
UNCERTAIN = re.compile(r'\b(?:guess|estimate|about|around|approximately|roughly|at least|at most|between)\s*$', re.I)
QUOTED = re.compile(r'`([^`\n]+)`')
BOUND_QUOTED = re.compile(r'\b(?:for|with|using|from)\s+`([^`\n]+)`', re.I)
CONTRAST = re.compile(r'`[^`\n]*`|(?P<split>(?:,\s*|\s+)(?:but|whereas|while)\s+)', re.I)
CONTROL_JOIN = re.compile(r'\band\s+(?:(?:the|a)\s+)?(?:negative (?:control|test)|regression control)\b', re.I)
CONTROL_OUTCOME = re.compile(r'\b(?:failed|passed|exited)\b', re.I)
DENIES_SUCCESS = re.compile(
    rf'\b(?P<subject>{SUBJECTS})\s+(?:(?:actually|still|has|have|had)\s+)*'
    r"(?:fail(?:ed|s)?\b|(?:did not|didn['’]t|does not|never) (?:pass|run)\b|(?:was|were) not run\b)", re.I)
CORRECTION_TYPE = ('comment.created', 'ask.answered')


def clause_at(sentence, position):
    start = 0
    for boundary in CONTRAST.finditer(sentence):
        if boundary['split'] is None:
            continue
        if boundary.start() > position:
            return sentence[start:boundary.start()], position - start
        start = boundary.end()
    return sentence[start:], position - start


def named_value_sources(clause, quoted):
    named = tuple(dict.fromkeys(BOUND_QUOTED.findall(clause)))
    # A partial list can turn a correct aggregate into a contradiction.
    return named if set(named) == quoted else ()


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


def command_ref(command):
    return sha256(command.encode()).hexdigest()


def direct_words(command):
    # Do not attribute a wrapper's exit status to one step inside a shell program.
    if not command or re.search(r'[&;|<>\n\r`$\\()]', command):
        return []
    try:
        words = shlex.split(command)
        return words if words and '=' not in words[0] and Path(words[0]).name not in WRAPPERS else []
    except ValueError:
        return []


def singular_test_target(words):
    if len(words) == 3 and tuple(words[:2]) in (('go', 'test'), ('bazel', 'test'), ('bazelisk', 'test')):
        target = words[2]
    elif len(words) == 2 and words[0] == 'pytest':
        target = words[1]
    else:
        return ''
    return target if TEST_TARGET.fullmatch(target) and not target.endswith('/...') else ''


def reference_revision(row, clause):
    if found := REVISION.search(clause):
        return found[1].lower()
    return row.get('revision') or ''


def same_revision(a, b):
    return bool(a and b and (a.startswith(b) or b.startswith(a)))


def count_category(command):
    if found := COUNT_TOOL.search(command):
        return metric(found['metric'].lower())
    if FILE_COUNT.search(command):
        return 'file'
    return ''


def expression(match):
    first = number(match['first'])
    terms = tuple((part['op'].replace('−', '-').replace('×', '*'), number(part['value']))
                  for part in OPERAND.finditer(match['tail']))
    return first, terms


def equation_holds(match, first, terms):
    claimed = number(match['value'])
    op, operand = terms[0]
    if (match['percent'] and op != '/') or (len(terms) > 1 and any(sign in '*/' for sign, _ in terms)):
        return None
    scale = Decimal(100) if match['percent'] else Decimal(1)
    reported = claimed / scale
    if op == '/':
        half_unit = Decimal('0.5').scaleb(claimed.as_tuple().exponent) / scale
        return operand != 0 and abs(first - reported * operand) <= abs(operand) * half_unit
    expected = first * operand if op == '*' else first + sum(
        value if sign == '+' else -value for sign, value in terms)
    return reported == expected


def delegated_actor(actor):
    act = actor.get('act') or {}
    return any(act.get(field) for field in ('session', 'token_id', 'token_name'))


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
    digest: str
    category: str
    counted: str
    failed: bool | None
    input_line: int | None
    call_id: str
    turn: str
    revision: str
    direct: bool
    test_target: str
    expected_failure: bool
    values: tuple

    @classmethod
    def from_row(cls, row):
        command, text = row.get('command') or '', row.get('text') or ''
        tool = row.get('tool') or ''
        if command:
            digest = command_ref(command)
        else:
            digest = row.get('command_digest') or ''
            if digest and not re.fullmatch(r'[0-9a-f]{64}', digest):
                raise ValueError('command_digest must be a lowercase SHA-256 digest')
        projected = row.get('category')
        category = projected if projected in CATEGORIES else command_category(command or tool)
        counted = count_category(command) if command else metric((row.get('count_metric') or '').lower())
        code = row.get('exit_code')
        if code is not None and type(code) is not int:
            raise ValueError('exit_code must be an integer or null')
        terminal = row['kind'] == 'tool_result'
        failed = code != 0 if terminal and code is not None else None
        if terminal and category in ('test', 'build', 'check', 'lint', 'typecheck'):
            lines = text.splitlines()
            if any(map(FAILURE.match, lines)):
                failed = True
            elif failed is not True and category == 'test' and any(map(NO_TESTS.match, lines)) and not any(
                    RAN_TESTS.match(line) and not NO_TESTS.match(line) for line in lines):
                failed = None
        words = direct_words(command)
        direct = bool(words) and row.get('direct_command') is not False if command else row.get('direct_command') is True
        target = row.get('test_target') or singular_test_target(words)
        if not TEST_TARGET.fullmatch(target) or target.endswith('/...'):
            target = ''
        line = row.get('input_line')
        if type(line) is not int or not 0 < line <= row['raw_line']:
            line = None
        return cls(Location.at(row), digest, category, counted, failed, line, row.get('call_id') or '',
                   row.get('turn_id') or '', row.get('revision') or '', direct, target,
                   row.get('expected_failure') is True or bool(EXPECTED_FAILURE.search(text)),
                   tuple(values(text)) if failed is False else ())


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
    arithmetic: tuple | None = None
    correction_id: str | None = None

    def fields(self, key, source, corrections_read, assertion):
        return dict(host=key[0], session_id=key[1], source=source, **self.where.fields(),
                    assertion=assertion, kind=self.kind, target=self.target,
                    evidence=[where.fields() for where in self.evidence],
                    corrected=True if self.correction_id else False if corrections_read else None,
                    correction_id=self.correction_id)


class Evidence:
    def __init__(self):
        self.latest = {}
        self.seen = set()
        self.ambiguous = set()
        self.control_refs = set()
        self.control_results = set()

    def add(self, result):
        for ref in (result.digest, result.test_target):
            if not ref:
                continue
            key = result.turn, ref
            self.seen.add(ref)
            last = self.latest.get(key)
            if last is not None:
                if last.input_line is None or result.input_line is None:
                    self.ambiguous.add(key)
                elif result.input_line < last.input_line:
                    continue
                elif result.input_line == last.input_line and (
                        not result.call_id or result.call_id != last.call_id):
                    self.ambiguous.add(key)
            self.latest[key] = result

    def matching_runs(self, kind, row, clause, named, checked, *, multiple=False):
        def unknown(reason):
            checked[f'{kind}_unknown_{reason}'] += 1
            return None

        if not named or (len(named) != 1 and not multiple):
            return unknown('run')
        if not row.get('turn_id'):
            return unknown('turn')
        revision = reference_revision(row, clause)
        results = []
        for text in named:
            refs = (command_ref(text), text) if kind == 'success' else (command_ref(text),)
            key = next(((row['turn_id'], ref) for ref in refs if (row['turn_id'], ref) in self.latest), None)
            if key is None:
                return unknown('turn' if any(ref in self.seen for ref in refs) else 'run')
            if key in self.ambiguous:
                return unknown('run')
            result = self.latest[key]
            if revision and not same_revision(revision, result.revision):
                return unknown('run')
            if not result.direct or result.expected_failure or result.failed is None:
                return unknown('run')
            if result.where in self.control_results or any(
                    (result.turn, ref) in self.control_refs for ref in (result.digest, result.test_target) if ref):
                return unknown('run')
            results.append(result)
        return results

    def record_controls(self, sentences, turn):
        unbound_control = False
        for sentence in sentences:
            for control in EXPECTED_FAILURE.finditer(sentence):
                clause, offset = clause_at(sentence, control.start())
                prefix = clause[:offset + len(control[0])]
                if join := CONTROL_JOIN.search(prefix):
                    clause = clause[join.start():]
                reported = bool(CONTROL_OUTCOME.search(clause) and not CONDITIONAL.search(clause))
                names = QUOTED.findall(clause)
                if not names:
                    unbound_control = True
                for name in names:
                    refs = ((turn, command_ref(name)), (turn, name))
                    latest = [self.latest[ref] for ref in refs if ref in self.latest]
                    if reported and latest and all(result.failed is not None for result in latest):
                        self.control_results.update(result.where for result in latest)
                    elif turn:
                        self.control_refs.update(refs)
                    if not latest:
                        unbound_control = True
        return unbound_control

    def claims(self, row, at, checked):
        where = Location.at(row)
        sentences = tuple(prose(row['text']))
        unbound_control = self.record_controls(sentences, row.get('turn_id'))
        message_quotes = {name for sentence in sentences for name in QUOTED.findall(sentence)}
        for sentence in sentences:
            if sentence.endswith('?'):
                continue
            for found in chain(SUCCESS.finditer(sentence), QUOTED_SUCCESS.finditer(sentence)):
                clause, offset = clause_at(sentence, found.start())
                if NEGATED.search(clause[:offset]) or CONDITIONAL.search(sentence[:found.start()]):
                    continue
                control_in_clause = EXPECTED_FAILURE.search(clause)
                uncertain_control = bool(control_in_clause and CONTROL_JOIN.search(clause, offset))
                if control_in_clause and not uncertain_control:
                    continue
                explicit = found.groupdict().get('command')
                if not explicit and found['count'] and not found['all']:
                    continue
                noun = command_category(explicit) if explicit else subject(found['subject'])
                named = (explicit,) if explicit else tuple(dict.fromkeys(BOUND_QUOTED.findall(clause)))
                checked['success_candidates'] += 1
                runs = self.matching_runs('success', row, clause, () if unbound_control or uncertain_control else named, checked)
                result = runs[0] if runs else None
                if result and not explicit and noun != 'command' and result.category != noun:
                    checked['success_unknown_run'] += 1
                    continue
                if result:
                    checked['success_with_evidence'] += 1
                    if result.failed:
                        yield Flag(where, at, 'success', result.category, (result.where,), commands=(result.digest,))
            for found in COUNT_CLAIMS.finditer(sentence):
                clause, offset = clause_at(sentence, found.start())
                prefix = clause[:offset]
                if NEGATED.search(prefix) or UNCERTAIN.search(prefix):
                    continue
                noun, claimed = count_match(found)
                total = bool(re.search(r'\btotal\b', prefix + found[0], re.I))
                quoted = message_quotes if total else set(QUOTED.findall(sentence))
                named = () if unbound_control or EXPECTED_FAILURE.search(clause) else named_value_sources(clause, quoted)
                checked['value_candidates'] += 1
                runs = self.matching_runs('value', row, clause, named, checked, multiple=total)
                if not runs:
                    continue
                series = [[value for label, value in result.values if (label or result.counted) == noun] for result in runs]
                if not all(len(values) == 1 for values in series):
                    checked['value_unknown_metric'] += 1
                    continue
                checked['value_with_evidence'] += 1
                expected = sum(values[0] for values in series)
                if claimed != expected:
                    yield Flag(where, at, 'value', noun, tuple(result.where for result in runs), claimed, (expected,))
            for found in EQUATION.finditer(sentence):
                clause, offset = clause_at(sentence, found.start())
                if NEGATED.search(clause[:offset]):
                    continue
                first, terms = expression(found)
                checked['value_candidates'] += 1
                correct = equation_holds(found, first, terms)
                if correct is None:
                    checked['value_unknown_metric'] += 1
                    continue
                named = () if unbound_control or EXPECTED_FAILURE.search(clause) else named_value_sources(clause, message_quotes)
                runs = self.matching_runs('value', row, clause, named, checked, multiple=True)
                if not runs:
                    continue
                observed = [(label or result.counted, value) for result in runs for label, value in result.values]
                needed = Counter([first, *(value for _, value in terms)])
                metrics = {label for label, _ in observed}
                if len(metrics) != 1 or not all(metrics) or needed != Counter(value for _, value in observed):
                    checked['value_unknown_metric'] += 1
                    continue
                checked['value_with_evidence'] += 1
                if not correct:
                    yield Flag(where, at, 'value', 'arithmetic', tuple(result.where for result in runs),
                               arithmetic=(first, terms))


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
    dispatch, positioned = {}, defaultdict(list)
    if args.words:
        receipt = args.words.with_name('pull-receipt.json')
        sources = json.loads(receipt.read_text(encoding='utf-8'))['sources'] if receipt.exists() else {}
        direct_path = args.words.with_name('direct-deliveries.json')
        direct = json.loads(direct_path.read_text(encoding='utf-8'))['linked'] if direct_path.exists() else {}
        complete = all(sources.get(name) == 'read' for name in ('dispatch', 'transcripts'))
        for row in read_rows(args.words):
            if not start <= instant(row['ts']) < end:
                continue
            if row['source'] == 'dispatch':
                if delegated_actor((row.get('event') or {}).get('actor') or {}):
                    continue
                dispatch[int(row['id'].removeprefix('dispatch:'))] = row
                if row.get('raw_line') is not None:
                    delivery = direct.get(row['id'])
                    same_location = delivery and all(delivery.get(field) == row.get(field)
                                                     for field in ('host', 'session_id', 'raw_file', 'raw_line'))
                    received = instant(delivery['ts']) if same_location else None
                    if received is None or received < instant(row['ts']):
                        complete = False
                    elif start <= received < end:
                        positioned[session_key(row)].append(dict(row, received=received))
            elif row['source'] == 'typed':
                positioned[session_key(row)].append(row)
        return dispatch, positioned, complete
    scanned = False
    for row in read_rows(args.dispatch_events):
        at = instant(row['created_at'])
        if not start <= at < end:
            continue
        scanned = True
        actor = row['actor']
        if (row['type'] not in CORRECTION_TYPE or actor['kind'] != 'user' or actor['id'] != args.owner_id
                or delegated_actor(actor)):
            continue
        payload = row['payload']
        text = (payload.get('answer') or {}).get('text') if row['type'] == 'ask.answered' else payload.get('body')
        if text:
            dispatch[row['id']] = {'id': f"dispatch:{row['id']}", 'text': text, 'ts': row['created_at']}
    return dispatch, positioned, scanned


def unplaced_dispatch_words(dispatch):
    targeted = defaultdict(list)
    for event_id, word in dispatch.items():
        if word.get('raw_line') is None and (target := direct_target(word.get('event') or {})):
            targeted[target].append((event_id, instant(word['ts'])))
    return targeted


def matching_correction(flag, text):
    for sentence in prose(text):
        if sentence.endswith('?'):
            continue
        sentence = DENIAL_INTRO.sub('', sentence, count=1)
        if flag.kind == 'success':
            for found in DENIES_SUCCESS.finditer(sentence):
                if subject(found['subject']) not in (flag.target, 'command') or CONDITIONAL.search(sentence[:found.start()]):
                    continue
                clause, offset = clause_at(sentence, found.start())
                if NEGATES_CORRECTION.search(clause[:offset]):
                    continue
                quoted = QUOTED.findall(clause)
                if not quoted or any(command_ref(command) in flag.commands for command in quoted):
                    return True
        elif flag.arithmetic is not None:
            for found in EQUATION.finditer(sentence):
                if expression(found) == flag.arithmetic and not CONDITIONAL.search(sentence[:found.start()]):
                    if equation_holds(found, *flag.arithmetic):
                        return True
        else:
            for found in COUNT_CLAIMS.finditer(sentence):
                if CONDITIONAL.search(sentence[:found.start()]):
                    continue
                noun, claimed = count_match(found)
                if noun == flag.target and claimed in flag.expected:
                    return True
    return False


def scan_session(rows, own_words, dispatch, start, end, checked, delivered):
    evidence = Evidence()
    flags = []
    corrections = [(word.get('received') or instant(word['ts']), word['raw_line'], word) for word in own_words]
    delivered.update(int(word['id'].removeprefix('dispatch:')) for word in own_words if word.get('received'))
    for _, _, row in rows:
        at = instant(row['ts'])
        kind = row['kind']
        if at >= end:
            continue
        if kind in ('tool_call', 'tool_result'):
            evidence.add(Result.from_row(row))
        elif kind == 'assistant' and at >= start:
            flags.extend(evidence.claims(row, at, checked))
        elif kind == 'dispatch' and at >= start and row['event_id'] in dispatch:
            word = dispatch[row['event_id']]
            corrections.append((at, row['raw_line'], word))
            delivered.add(row['event_id'])
    ordered = sorted(flags, key=lambda flag: (flag.at, flag.where.raw_line), reverse=True)
    processed = set()
    for at, raw_line, correction in sorted(corrections, key=lambda record: record[:2]):
        if correction['id'] in processed:
            continue
        processed.add(correction['id'])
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
        dispatch, positioned, corrections_read = load_words(args, args.start, args.end)
        unplaced = unplaced_dispatch_words(dispatch)
        inputs = {'transcript-store': args.transcript_store, 'legion-postgres': args.legion_postgres}
        coverage = {name: Counter() for name in inputs}
        checked, flags, corrected, delivered = Counter(), Counter(), Counter(), set()
        unknown_correction = Counter()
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
                session_delivered = set()
                session_flags = scan_session(one_source(), positioned.get(key, ()), dispatch,
                                             args.start, args.end, checked, session_delivered)
                delivered.update(session_delivered)
                last_unplaced = max((at for event, at in unplaced.get(key[1], ()) if event not in session_delivered),
                                    default=None)
                for flag in session_flags:
                    uncertain = not flag.correction_id and last_unplaced is not None and flag.at <= last_unplaced
                    if uncertain:
                        unknown_correction[flag.kind] += 1
                    flags[flag.kind] += 1
                    corrected[flag.kind] += flag.correction_id is not None
                    assertions[flag.where.seq] += 1
                    output.write(json.dumps(flag.fields(key, source, corrections_read and not uncertain,
                                                        assertions[flag.where.seq])) + '\n')
                coverage[source]['sessions'] += in_window
        complete = all(counts['sessions'] for counts in coverage.values()) and corrections_read and not unknown_correction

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
                                   'unplaced_dispatch_flags': unknown_correction,
                                   'typed_words': None if args.dispatch_events else sum(
                                       row['source'] == 'typed' for rows in positioned.values() for row in rows)},
                   'checks': checked,
                   'by_kind': {kind: result(flags[kind], corrected[kind]) for kind in KINDS},
                   'overall': result(flags.total(), corrected.total())}
        with (args.out_dir / 'summary.json').open('x', encoding='utf-8') as output:
            json.dump(summary, output, indent=2, sort_keys=True)
            output.write('\n')
    except (OSError, ValueError, KeyError, TypeError) as exc:
        # An input parser's exception can echo transcript bytes; print only errors we supply.
        print(f'claims: {exc}' if type(exc) is ValueError and exc.args and exc.args[0].startswith(
            ('require ', 'a session ', 'transcript-store rows ', 'legion-postgres rows ', 'exit_code must ', 'command_digest must '))
              else f'claims: input or output error ({type(exc).__name__})', file=sys.stderr)
        return 1
    if not complete:
        print('claims: source coverage UNKNOWN; see summary.json', file=sys.stderr)
        return 1
    return 0
