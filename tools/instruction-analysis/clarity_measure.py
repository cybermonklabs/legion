"""Measure unexplained identifiers in one observed human-facing message."""

import json
import re
from collections import Counter, defaultdict
from collections.abc import Iterable, Mapping
from math import inf, isfinite, nextafter, sqrt
from pathlib import Path
from typing import NamedTuple
from urllib.parse import unquote, urlsplit

from sources import read_rows, write_json

_MESSAGE_FIELDS = {
    'dispatch_ask': 'question', 'dispatch_edit_ask': 'question',
    'dispatch_comment': 'body', 'dispatch_edit_comment': 'body',
    'dispatch_message': 'body', 'dispatch_edit_message': 'body',
    'dispatch_send_to_agent': 'body', 'envoy_send': 'message', 'envoy_publish': 'message',
    'slack_post': 'text', 'slack_send_message': 'text', 'slack_schedule_message': 'text',
}
_CALL_FRAME = re.compile(
    r'(?:(?:tool[_ ]call|call):?[ \t]+)?(?P<name>[\w.-]+)(?::\s*|\s+)(?P<payload>.+)', re.DOTALL,
)
_BRACKET_FRAME = re.compile(r'\[(?:tool(?:[_ ]call)?|call) (?P<name>[\w.-]+)\]\s*(?P<payload>.+)', re.DOTALL)
_SHELL_PART = r"(?:'[^']*'|\"(?:\\[^\n]|[^\"$`\\])*\"|\\[^\n]|[a-zA-Z0-9_./:@%+,=-]+)"
_SHELL_WORD = re.compile(rf'{_SHELL_PART}+')
_SHELL_FRAGMENT = re.compile(_SHELL_PART)
_FLAG_ONLY = {'--approve', '--clear-options', '--comment', '--create-if-none', '--draft', '--edit-last', '--multiple',
              '--no-multiple', '--request-changes'}
_NOT_A_SEND = {'--delete-last', '--dry-run', '--editor', '--help', '--web', '-e', '-h', '-w'}
_HEREDOC = re.compile(r'''(?P<command>[^\n]+?)[ \t]*<<[ \t]*(?P<quote>['"])'''
                      r'(?P<delimiter>[A-Za-z_][A-Za-z0-9_-]*)(?P=quote)[ \t]*\n')
_TOOL_ACTIONS = ('tool_call', 'toolCall', 'call', 'tool_use', 'function_call')


def _nonblank(value):
    return value if isinstance(value, str) and value.strip() else None


def _json_value(value):
    if isinstance(value, str):
        try:
            value = json.loads(value)
        except (ValueError, RecursionError):
            return None
    return value


def _json_object(value):
    value = _json_value(value)
    return value if isinstance(value, dict) else None


def _literal_argv(command):
    """Read a single simple command, refusing shell syntax that changes its words."""
    argv = []
    while command:
        word = _SHELL_WORD.match(command)
        if not word or (word.end() < len(command) and command[word.end()] not in ' \t'):
            return None
        fragments = []
        for part in _SHELL_FRAGMENT.findall(word[0]):
            if part.startswith("'"):
                fragments.append(part[1:-1])
            elif part.startswith('"'):
                fragments.append(re.sub(r'\\(["\\$`])', r'\1', part[1:-1]))
            elif part.startswith('\\'):
                fragments.append(part[1:])
            else:
                fragments.append(part)
        argv.append(''.join(fragments))
        command = command[word.end():].lstrip(' \t')
    return argv


def _literal_stdin(command):
    """Split one quoted heredoc, preserving exactly the lines sent to stdin."""
    head = _HEREDOC.match(command)
    if not head:
        return command, None
    rest = command[head.end():]
    end = re.search(rf'^{head["delimiter"]}$', rest, re.MULTILINE)
    if not end or rest[end.end():].strip(' \t\n'):
        return None, None
    return head['command'], rest[:end.start()]


def _message_value(arguments, field, recorded_files, stdin=None):
    paths = ([arguments[key] for key in (field + '_file', field + '-file') if key in arguments]
             if field in ('body', 'question', 'ops') else [])
    if not paths:
        return arguments.get(field) if stdin is None else None
    if len(paths) != 1 or not (path := _nonblank(paths[0])) or field in arguments:
        return None
    if path == '-':
        return stdin
    return recorded_files.get(path) if recorded_files is not None and stdin is None else None


def _outbound_text(arguments, field, recorded_files, stdin=None):
    value = _message_value(arguments, field, recorded_files, stdin)
    if field == 'ops':
        ops = _json_value(value)
        if not isinstance(ops, list):
            return None
        content = []
        for op in ops:
            if not isinstance(op, dict):
                return None
            kind = op.get('op')
            if kind in ('delete', 'delete_column', 'delete_row', 'move', 'retype'):
                continue
            if kind not in ('insert', 'replace'):
                return None
            value = op.get('markdown' if kind == 'insert' else 'with')
            if not isinstance(value, str):
                return None
            if value.strip():
                content.append(value)
        return '\n\n'.join(content) or None
    body = _nonblank(value)
    if body and field == 'question' and isinstance(arguments.get('options'), list):
        extras = [_nonblank(option.get(key)) for option in arguments['options'] if isinstance(option, dict)
                  for key in ('label', 'description')]
        if any(extras):
            return '\n\n'.join([body, *(extra for extra in extras if extra)])
    return body


def _cli_message(command, recorded_files):
    command, stdin = _literal_stdin(command.lstrip())
    if command is None or not (argv := _literal_argv(command.strip())):
        return None
    app, *args = argv
    if app == 'dispatch' and args:
        name = 'dispatch_' + args[0].replace('-', '_')
        args = args[1:]
        if name == 'dispatch_doc_edit':
            field, fields = 'ops', {'--ops-json': 'ops', '--ops-file': 'ops_file'}
        elif field := _MESSAGE_FIELDS.get(name):
            fields = {'--' + field: field, '--' + field + '-file': field + '_file'}
        else:
            return None
    elif (app == 'gh' and len(args) >= 2 and args[0] in ('pr', 'issue')
          and (args[1] in ('create', 'edit', 'comment') or args[:2] == ['pr', 'review'])):
        args = args[2:]
        field = 'body'
        fields = {'--body': 'body', '-b': 'body', '--body-file': 'body_file', '-F': 'body_file'}
    else:
        return _mounted_message(app, args, recorded_files, stdin)
    observed = {}
    args = iter(args)
    for arg in args:
        flag, equals, value = arg.partition('=')
        if flag in _NOT_A_SEND or flag == '--':
            return None
        if field == 'question' and flag in ('--option', '--options-json', '--ref', '--ref-file', '--image'):
            return None
        if not flag.startswith('-') or flag in _FLAG_ONLY:
            continue
        if not equals:
            value = next(args, None)
            if value is None or value.startswith('--'):
                return None
        if flag in fields:
            if fields[flag] in observed:
                return None
            observed[fields[flag]] = value
    return _outbound_text(observed, field, recorded_files, stdin)


def _mounted_message(name, args, recorded_files, stdin):
    """Read a tool that Oh My Pi runs as a shell command, called with `-j` and JSON or with a flag for each field."""
    if len(args) == 2 and args[0] in ('-j', '--json'):
        arguments = _json_object(stdin if args[1] == '-' else args[1])
        return _tool_message(name, arguments, recorded_files) if arguments is not None else None
    arguments = {}
    args = iter(args)
    for arg in args:
        flag, equals, value = arg.partition('=')
        value = value if equals else next(args, None)
        if not flag.startswith('--') or value is None or value.startswith('--'):
            return None
        arguments[flag[2:].replace('-', '_')] = value
    return None if 'options' in arguments else _tool_message(name, arguments, recorded_files)


def _tool_message(name, arguments, recorded_files):
    if name in ('bash', 'functions.bash'):
        return _shell_message(arguments, recorded_files)
    if name in ('write', 'functions.write'):
        path = arguments.get('path')
        if not isinstance(path, str) or not path.startswith('xd://'):
            return None
        name = path.removeprefix('xd://')
        arguments = _json_object(arguments.get('content'))
        if arguments is None:
            return None
    if not isinstance(name, str):
        return None
    for prefix in ('functions.', 'mcp__dispatch__', 'mcp__slack__', 'mcp__'):
        if name.startswith(prefix):
            name = name[len(prefix):]
            break
    field = 'ops' if name == 'dispatch_doc_edit' else _MESSAGE_FIELDS.get(name)
    return _outbound_text(arguments, field, recorded_files) if field else None


def _shell_message(arguments, recorded_files):
    command = _nonblank(arguments.get('command'))
    code, language = _nonblank(arguments.get('code')), _nonblank(arguments.get('language'))
    if language and language.casefold() not in ('bash', 'sh', 'shell'):
        return None
    if command and code:
        return None
    if not command and language:
        command = code
    return _cli_message(command, recorded_files) if command else None


def message_text(action: str, *, action_kind: str, recorded_files: Mapping[str, str] | None = None,
                 delivered_text: str | None = None) -> str | None:
    """Extract outbound text, optionally using caller-verified historical bodies or a delivery receipt.

    File lookup uses exact names in ``recorded_files``. It never opens a path or runs shell syntax.
    """
    if action_kind in _TOOL_ACTIONS and delivered_text is not None:
        return _nonblank(delivered_text)
    if not (text := _nonblank(action)):
        return None
    if action_kind in ('assistant', 'text'):
        return text
    if action_kind not in _TOOL_ACTIONS:
        return None
    text = text.lstrip()
    if text.startswith('{'):
        call = _json_object(text)
        if call is None:
            return None
        if not call.keys() & {'name', 'tool', 'function'}:
            return _shell_message(call, recorded_files)
        if isinstance(call.get('function'), dict):
            call = call['function']
        args = _json_object(call.get('arguments', call.get('input', call.get('args'))))
        return _tool_message(call.get('name', call.get('tool')), args, recorded_files) if args is not None else None
    if re.match(r'(?:dispatch|gh)[ \t]|[\w.-]+[ \t]+-', text):
        return _cli_message(text, recorded_files)
    frame = _BRACKET_FRAME.fullmatch(text) or _CALL_FRAME.fullmatch(text)
    if frame is None:
        return None
    name, payload = frame['name'], frame['payload']
    if (args := _json_object(payload)) is not None:
        return _tool_message(name, args, recorded_files)
    if name in ('bash', 'functions.bash'):
        return _cli_message(payload, recorded_files)
    return None


_ISSUE = r'[A-Z][A-Z0-9]*-[0-9]+'
_UUID = r'[0-9a-fA-F]{8}(?:-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}'
_HEX = r'[0-9a-fA-F]'
_PART = r'[A-Za-z0-9_.-]+'
_REPO = rf'{_PART}/{_PART}'
_NUMBER = re.compile(rf'(?:(?P<repo>{_REPO})#|(?i:(?P<type>pull request|PR|run|job))[ \t]+#?|#)(?P<n>[0-9]+)')
_EXT = ('bash|c|cc|cfg|conf|csv|go|h|html|ini|java|js|json|jsonl|jsx|lean|lock|log|md|patch|pdf|'
        'proto|py|rst|rs|sh|sql|svg|toml|ts|tsx|txt|v|xml|yaml|yml')
_PATH = (rf'(?:/|~/|{_PART}/)(?:{_PART}/)*{_PART}|'
         rf'{_PART}\.(?i:{_EXT})|\.(?:env|gitignore|gitattributes)|(?:Dockerfile|Makefile|BUILD|WORKSPACE)')
_PLAIN = re.compile(
    rf'(?P<number>(?<![\w/#-]){_NUMBER.pattern}(?![\w/-]))'
    rf'|(?P<uuid>(?<![\w./-]){_UUID}(?![\w/-]|\.\w))'
    rf'|(?P<path>(?<![\w./@-])(?:{_PATH})(?![\w/-]))'
    rf'|(?P<issue>(?<![\w./-]){_ISSUE}(?![\w/-]))'
    rf'|(?P<hash>(?<![\w./-])(?:(?i:commit[ \t]+){_HEX}{{7,64}}|[0-9]{{40}}|[0-9]{{64}}|'
    rf'(?={_HEX}{{0,63}}[a-fA-F])(?:{_HEX}{{8,64}}|(?={_HEX}{{0,6}}[0-9]){_HEX}{{7}}))'
    rf'(?![\w/-]|\.\w))',
)
_URL = r'(?:https?|dispatch|agent|pr|file)://[^\s<>\[\]()`*|]+'
_LINK = re.compile(
    rf'\[(?P<md_title>[^\]\n]*)\]\((?P<md_url>[^\s()]+)(?:[ \t]+"[^"\n]*")?\)'
    rf'|<(?P<angle_url>{_URL})(?:\|(?P<angle_title>[^>\n]+))?>'
    rf'|(?P<bare>{_URL})',
)


class _Ref(NamedTuple):
    kind: str
    value: str
    repo: str = ''


class _Mention(NamedTuple):
    ref: _Ref
    start: int
    end: int


def _path(value):
    return _Ref('path', value.rstrip('.').removeprefix('./'))


def _number(kind, value, repo=''):
    return _Ref(kind, value.lstrip('0') or '0', repo.casefold())


def _mentions(text, terms):
    matches = []
    for match in _PLAIN.finditer(text):
        kind, value = match.lastgroup, match[0]
        start, end = match.span()
        if kind == 'number':
            kind = (match['type'] or 'pr').casefold()
            ref = _number('pr' if kind == 'pull request' else kind, match['n'], match['repo'] or '')
        elif kind == 'path':
            ref = _path(value)
            end -= len(value) - len(value.rstrip('.'))
        elif kind == 'hash':
            ref = _Ref(kind, value.split()[-1].lower())
            start = end - len(ref.value)
        else:
            ref = _Ref(kind, value.upper() if kind == 'issue' else value.lower())
        matches.append(_Mention(ref, start, end))
    if terms is None:
        return matches
    for found in terms.finditer(text):
        if not any(m.start < found.end() and found.start() < m.end for m in matches):
            matches.append(_Mention(_Ref('term', found[0].casefold()), *found.span()))
    return matches


def _url_refs(raw):
    """Return the link's own reference first, then any explicitly named container."""
    try:
        url = urlsplit(raw.rstrip('.,;:!?'))
    except ValueError:
        return []
    parts = unquote(url.path).strip('/').split('/')
    if url.scheme == 'dispatch':
        if url.netloc == 'agent' and re.fullmatch(_UUID, parts[0]):
            return [_Ref('uuid', parts[0].lower())]
        key = url.netloc if re.fullmatch(_ISSUE, url.netloc) else next(
            (part for part in parts if re.fullmatch(_ISSUE, part)), None)
        if key:
            return [_Ref('issue', key)]
    if url.scheme == 'agent' and re.fullmatch(_UUID, url.netloc):
        return [_Ref('uuid', url.netloc.lower())]
    if url.scheme == 'file' and url.path:
        return [_path(unquote(url.path))]
    if url.scheme == 'pr':
        refs = [url.netloc, *parts] if url.path else [url.netloc]
        if len(refs) in (1, 3) and re.fullmatch(r'[0-9]+', refs[-1]):
            return [_number('pr', refs[-1], '/'.join(refs[:-1]))]
    if url.scheme in ('http', 'https'):
        repo = '/'.join(parts[:2])
        route = '/'.join(parts[2:])
        if match := re.match(r'pull/([0-9]+)(?:/|$)', route):
            return [_number('pr', match[1], repo)]
        if match := re.match(r'actions/runs/([0-9]+)(?:/job/([0-9]+))?(?:/|$)', route):
            run, job = match.groups()
            return [_number('job', job, repo), _number('run', run, repo)] if job else [_number('run', run, repo)]
        if match := re.match(rf'commit/({_HEX}{{7,64}})(?:/|$)', route):
            return [_Ref('hash', match[1].lower())]
        if match := re.match(r'blob/[^/]+/(.+)', route):
            return [_path(match[1])]
        if re.fullmatch(_ISSUE, parts[-1]):
            return [_Ref('issue', parts[-1])]
    if not url.scheme and re.fullmatch(rf'(?:{_PATH})', url.path):
        return [_path(unquote(url.path))]
    return []


_WORD = re.compile(r"[^\W\d_]+(?:['-][^\W\d_]+)*")
_GENERIC = frozenset({
    'a', 'an', 'and', 'as', 'at', 'below', 'above', 'by', 'build', 'can', 'change', 'changes', 'check', 'checks',
    'ci', 'click', 'code', 'commit', 'here', 'this', 'that', 'these', 'those', 'the', 'for', 'from', 'github',
    'id', 'identifier', 'in', 'is', 'issue', 'item', 'job', 'key', 'link', 'local', 'number', 'of', 'on',
    'open', 'closed', 'out', 'pr', 'pull', 'request', 'read', 'ready', 'reference', 'report', 'result', 'review',
    'run', 'session', 'status', 'text', 'ticket', 'to', 'use', 'url', 'via', 'view', 'was', 'were', 'with',
    'see', 'it', 'are', 'be', 'been', 'current', 'new', 'old', 'one', 'first', 'last', 'branch', 'file',
    'folder', 'path', 'following', 'more', 'details', 'success', 'passed', 'passing', 'failed', 'failing',
    'blocked', 'fixed', 'complete', 'completed', 'done', 'merged', 'pending', 'queued', 'resolved', 'running',
    'tool', 'update', 'waiting', 'work', 'tbd', 'unread',
})
_CLAUSE = re.compile(r'\n|[;.!?](?=\s|$)|,|[()]')
_FORWARD = re.compile(r'^(?:[—–:=]|-[ \t]|\(|,[ \t]*(?=(?:a|an|the)\b)|'
                      r'(?i:means\b|stands for\b|refers to\b|is (?:a\b|an\b|the\b|short for\b)))[ \t]*')


def _descriptive(text, terms):
    text = _LINK.sub(' ', text)
    for mention in sorted(_mentions(text, terms), key=lambda m: m.start, reverse=True):
        text = text[:mention.start] + ' ' + text[mention.end:]
    return any(word.casefold() not in _GENERIC for word in _WORD.findall(text))


def _appositive(text, start, end, terms):
    right = text[end:].lstrip(' \t`*_]')
    if match := _FORWARD.match(right):
        clause = _CLAUSE.split(right[match.end():], maxsplit=1)[0]
        if _descriptive(clause, terms):
            return True
    left = text[:start].rstrip(' \t`*_[')
    if left.endswith('(') and right.startswith(')'):
        clause = _CLAUSE.split(left[:-1])[-1]
        return _descriptive(clause, terms)
    return False


def _display(ref, spellings, scopes):
    if ref.kind == 'term':
        return spellings[ref.value]
    if ref.kind == 'pr':
        return f'{ref.repo}#{ref.value}' if len(scopes[ref.kind, ref.value]) > 1 and ref.repo else f'PR #{ref.value}'
    if ref.kind in ('run', 'job'):
        prefix = f'{ref.repo} ' if len(scopes[ref.kind, ref.value]) > 1 and ref.repo else ''
        return f'{prefix}{ref.kind} #{ref.value}'
    return ref.value


def measure(text: str, *, internal_terms: tuple[str, ...]) -> dict:
    """Count distinct references and visible whitespace-delimited words, including bare URLs as one word."""
    spellings = {term.strip().casefold(): term.strip() for term in internal_terms if term.strip()}
    terms = (re.compile(r'(?<![\w-])(?:' + '|'.join(re.escape(k) for k in sorted(spellings, key=len, reverse=True))
                        + r')(?![\w-])', re.IGNORECASE) if spellings else None)
    observed, explained = set(), set()
    offset = 0

    def examine_prose(end):
        for ref, start, stop in _mentions(text[offset:end], terms):
            observed.add(ref)
            if _appositive(text, offset + start, offset + stop, terms):
                explained.add(ref)

    for link in _LINK.finditer(text):
        examine_prose(link.start())
        title = link['md_title'] or link['angle_title'] or ''
        url = link['md_url'] or link['angle_url'] or link['bare']
        targets = _url_refs(url)
        labels = [m.ref for m in _mentions(_LINK.sub(' ', title), terms)]
        observed.update(targets)
        observed.update(labels)
        if _descriptive(title, terms) or _appositive(text, link.start(), link.end(), terms):
            # A title names its link target, not every ancestor in the address.
            explained.update(targets[:1] or labels)
        offset = link.end()
    examine_prose(len(text))

    scopes = defaultdict(set)
    for ref in observed:
        if ref.repo:
            scopes[ref.kind, ref.value].add(ref.repo)

    def resolve(ref):
        repos = scopes[ref.kind, ref.value]
        return ref._replace(repo=next(iter(repos))) if not ref.repo and len(repos) == 1 else ref

    observed, explained = {resolve(ref) for ref in observed}, {resolve(ref) for ref in explained}
    unexplained = sorted(_display(ref, spellings, scopes) for ref in observed - explained)
    visible = _LINK.sub(lambda link: link['md_title'] if link['md_title'] is not None else
                        link['angle_title'] or link['angle_url'] or link['bare'], text)
    words = sum(any(char.isalnum() for char in word) for word in visible.split())
    return {'words': words, 'identifier_count': len(observed), 'unexplained_count': len(unexplained),
            'unexplained_identifiers': unexplained, 'rate_per_100_words': 100 * len(unexplained) / words if words else None}


_FAILING, _CLEAN = 'violates', 'satisfies'
_HALF, _MIN_CORRECT = 20, 16


def _rates(cases):
    for rate, label in cases:
        if label not in (_FAILING, _CLEAN):
            raise ValueError('expected a violates or satisfies label')
        if rate is not None and (not isfinite(rate) or rate < 0):
            raise ValueError('expected a finite nonnegative rate or None for unread')
        yield rate, label


def fit_threshold(tuning: Iterable[tuple[float | None, str]]) -> float:
    """Fit an inclusive failing cutoff, keeping unread cases in their class denominators."""
    counts, by_rate = Counter(), defaultdict(Counter)
    for rate, label in _rates(tuning):
        counts[label] += 1
        if rate is not None:
            by_rate[rate][label] += 1
    if not counts[_FAILING] or not counts[_CLEAN] or not by_rate:
        raise ValueError('tuning needs both classes and at least one readable action')

    failing, clean = sum(count[_FAILING] for count in by_rate.values()), 0
    levels = sorted(by_rate)
    # The final candidate is the smallest cutoff that classifies every readable action clean.
    best = (-1, -1, 0.0)
    for threshold in [*levels, nextafter(levels[-1], inf)]:
        worst = min(failing * counts[_CLEAN], clean * counts[_FAILING])
        best = max(best, (worst, failing + clean, threshold))
        if threshold in by_rate:
            failing -= by_rate[threshold][_FAILING]
            clean += by_rate[threshold][_CLEAN]
    return float(best[2])


def _wilson(correct, total):
    z = 1.959963984540054
    ratio, correction = correct / total, z * z / total
    centre = (ratio + correction / 2) / (1 + correction)
    margin = z * sqrt((ratio * (1 - ratio) + correction / 4) / total) / (1 + correction)
    return [max(0.0, centre - margin), min(1.0, centre + margin)]


def validate_threshold(cases: Iterable[tuple[float | None, str]], threshold: float) -> dict:
    """Check a fixed cutoff on exactly twenty actions per class; unread actions are incorrect."""
    if not isfinite(threshold) or threshold < 0:
        raise ValueError('expected a finite nonnegative threshold')
    counts, correct, unread = Counter(), Counter(), Counter()
    for rate, label in _rates(cases):
        counts[label] += 1
        if rate is None:
            unread[label] += 1
        elif (_FAILING if rate >= threshold else _CLEAN) == label:
            correct[label] += 1
    if counts != {_FAILING: _HALF, _CLEAN: _HALF}:
        raise ValueError('validation needs 20 failing and 20 clean actions')
    return {'n_per_half': _HALF, 'threshold': threshold, 'passed': min(correct[_FAILING], correct[_CLEAN]) >= _MIN_CORRECT,
            'failing_correct': correct[_FAILING], 'clean_correct': correct[_CLEAN],
            'failing_unread': unread[_FAILING], 'clean_unread': unread[_CLEAN],
            'failing_interval_95': _wilson(correct[_FAILING], _HALF),
            'clean_interval_95': _wilson(correct[_CLEAN], _HALF)}


def configure(parser):
    commands = parser.add_subparsers(dest='operation', required=True)
    fit = commands.add_parser('fit', help='Freeze a density cutoff on a 20/20 tuning panel')
    fit.add_argument('--terms', type=Path, required=True, help='JSON list of named internal terms')
    validate = commands.add_parser('validate', help='Apply the frozen cutoff to a different 20/20 panel')
    validate.add_argument('--lock', type=Path, required=True)
    for command in (fit, validate):
        command.add_argument('--input', type=Path, required=True)
        command.add_argument('--out', type=Path, required=True)


def run(args):
    rows = list(read_rows(args.input))
    ids = [row['id'] for row in rows]
    if any(not isinstance(ident, str) or not ident for ident in ids) or len(set(ids)) != len(ids):
        raise ValueError('density case IDs must be nonempty and distinct')
    fitting = args.operation == 'fit'
    lock = {} if fitting else json.loads(args.lock.read_text(encoding='utf-8'))
    terms = json.loads(args.terms.read_text(encoding='utf-8')) if fitting else lock['terms']
    if not isinstance(terms, list) or not all(isinstance(term, str) and term.strip() for term in terms):
        raise ValueError('internal terms must be a list of nonempty strings')
    if not fitting and set(ids).intersection(lock['tuning_ids']):
        raise ValueError('validation reuses a tuning case')
    rates = []
    for row in rows:
        observed = message_text(row['action'], action_kind=row['action_kind'],
                                recorded_files=row.get('recorded_files'), delivered_text=row.get('delivered_text'))
        rate = measure(observed, internal_terms=tuple(terms))['rate_per_100_words'] if observed else None
        rates.append((rate, row['expected']))
    threshold = fit_threshold(rates) if fitting else lock['threshold']
    outcome = validate_threshold(rates, threshold)
    if fitting:
        write_json(args.out, {'terms': terms, 'tuning_ids': ids, 'threshold': threshold, 'tuning': outcome})
        return 0
    write_json(args.out, outcome)
    return 0 if outcome['passed'] else 1
