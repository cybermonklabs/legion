import dataclasses
import json
import re
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from threading import Thread
from urllib.parse import parse_qs, urlsplit


AT = '2026-01-02T03:04:05Z'
ACTOR = {'id': 'fixture-observer', 'kind': 'human'}
TARGET = 'DSP-1'
TOKEN = 'synthetic-backlink-acceptance-only'
ASK = 'Synthetic open question stays visible'
EVENT = 'Synthetic event content stays visible'
COVERAGE = 'Synthetic check has no recorded evidence'
TITLE = 'Synthetic issue details stay visible'
EXTERNAL = 'https://example.invalid/fixture-check'
OUTBOUND = 'DSP-8000'
VIA = {'kind': 'issue', 'id': TARGET}
TOKEN_CUT = '2026-01-03T03:04:05Z'
ASK_ID = 'bb0f8bc1-fd62-44a6-9c0b-73c2bdb1f100'
DOC_ID = 'bb0f8bc1-fd62-44a6-9c0b-73c2bdb1f101'


@dataclasses.dataclass(frozen=True)
class Relationship:
    source: str
    kind: str
    engine: str
    visible_when_narrow: bool

    @property
    def identity(self):
        return (self.source, self.kind)


def source_ledger(count):
    if count == 0:
        return ()
    members = [Relationship(f'DSP-{1000+i}', 'mentions', 'member', i % 3 != 0) for i in range(count - 4)]
    same = members[0].source
    members.append(Relationship(same, 'depends_on', 'member', False))
    members.extend([Relationship('DSP-9000', 'child_of', 'graph', True),
                    Relationship('DSP-9000', 'blocked_by', 'graph', True),
                    Relationship('DSP-9001', 'child_of', 'graph', False)])
    assert len(members) == count and len({rel.identity for rel in members}) == count
    return tuple(members)


def node(key):
    return {'id': key, 'kind': 'issue', 'ref': f'dispatch://{key}', 'made_by': [ACTOR], 'changed_by': [ACTOR]}


def link(source, kind):
    return {'node': node(source), 'name': f'Link at {source}', 'kinds': [kind], 'via': VIA}


def edge(endpoint, kind):
    return {'node': node(endpoint), 'kind': kind, 'created_at': AT,
            'excerpt': {'text': f'The fixture source records the {kind} relationship. ' * 3}}


def issue_record(key, relation_lines=()):
    target = key == TARGET
    open_asks = [{'id': ASK_ID, 'question': ASK, 'created_at': AT}] if target else []
    artifact = {'id': DOC_ID, 'slug': 'acceptance-spec', 'name': 'acceptance-spec.md', 'kind': 'doc',
                'project': 'DSP', 'primary': True, 'created_at': AT, 'updated_at': AT}
    return {
        'key': key, 'project': 'DSP', 'number': int(key.split('-')[1]),
        'title': TITLE if target else f'Independent source record {key}',
        'body': '\n'.join(f'{entry.kind} dispatch://{TARGET}' for entry in relation_lines),
        'status': 'todo', 'assignee': 'fixture@example.invalid', 'claim': None, 'priority': 2,
        'rank': '0|hzzzzz:', 'labels': ['fixture'], 'parent': None, 'blocked_by': [],
        'components': {'mode': 'explicit', 'ids': ['fixture'], 'unknown': [], 'reason': None, 'inherited_from': None},
        'advances': [], 'route': None, 'repo': None, 'resolved_repo': None, 'due_date': None,
        'progress': {'tasks': None, 'children': None}, 'created_by': ACTOR, 'created_at': AT,
        'updated_at': AT, 'closed_at': None, 'external_links': [{'url': EXTERNAL, 'kind': 'check'}] if target else [],
        'last_seq': 13 if target else 0, 'artifacts': [artifact] if target else [],
        'open_asks': open_asks, 'children': [],
    }


def events():
    return [{'seq': i, 'issue_key': TARGET, 'actor': ACTOR, 'created_at': AT,
             'type': 'comment.created' if i == 12 else 'issue.updated',
             'payload': {'body': EVENT} if i == 12 else {'status': f'fixture-event-{i}'}}
            for i in range(1, 14)]


class Fixture:
    def __init__(self, count, force_duplicate=False, scoped_wire=False):
        self.ledger = source_ledger(count)
        self.by_source = {}
        for entry in self.ledger:
            self.by_source.setdefault(entry.source, []).append(entry)
        self.force_duplicate = force_duplicate
        self.scoped_wire = scoped_wire
        self.narrow = False
        self.legacy = False
        self.target_denied = False
        self.historical = False
        self.references_denied = False
        self.graph_unavailable = False
        self.requests = []
        fixture = self

        class Handler(BaseHTTPRequestHandler):
            def do_POST(self):
                self.reply(405, {'code': 'METHOD', 'message': 'fixture permits GET only'})

            def do_GET(self):
                self.reply(*fixture.route(self.path, self.headers))

            def reply(self, status, result):
                encoded = json.dumps(result, ensure_ascii=False).encode()
                self.send_response(status)
                self.send_header('Content-Type', 'application/json')
                self.send_header('Content-Length', str(len(encoded)))
                self.end_headers()
                self.wfile.write(encoded)

            def log_message(self, *args):
                return

        self.server = ThreadingHTTPServer(('127.0.0.1', 0), Handler)
        self.url = f'http://127.0.0.1:{self.server.server_port}'
        self.thread = Thread(target=self.server.serve_forever, kwargs={'poll_interval': 0.05}, daemon=True)

    def __enter__(self):
        self.thread.start()
        return self

    def __exit__(self, kind, value, trace):
        self.server.shutdown()
        self.server.server_close()
        self.thread.join()

    def visible(self):
        return [r for r in self.ledger if not self.narrow or r.visible_when_narrow]

    def write_expected(self, path: Path):
        path.write_text(json.dumps([dataclasses.asdict(r) for r in self.ledger], indent=2) + '\n')

    def route(self, url, headers):
        parsed = urlsplit(url)
        query = parse_qs(parsed.query)
        path = parsed.path
        auth = headers.get('Authorization') == f'Bearer {TOKEN}'
        self.requests.append({'path': path, 'query': query, 'valid_credential': auth,
                              'user_agent': headers.get('User-Agent'), 'narrow': self.narrow})
        if not auth:
            return 401, {'code': 'UNAUTHENTICATED', 'message': 'synthetic credential required'}
        if path == '/api/v1/whoami':
            return 200, {'kind': 'agent', 'owner': 'fixture@example.invalid', 'service': None,
                         'cut': TOKEN_CUT if self.historical else None}
        population = self.visible()
        if self.historical and (path == '/api/v1/references' or path.endswith('/references')):
            return 403, {'code': 'HISTORICAL_ROUTE', 'error': 'fixture refuses current graph for a historical token'}
        if path == '/api/v1/references':
            if self.scoped_wire:
                return 403, {'code': 'RAW_GRAPH_DISABLED', 'error': 'fixture permits scoped graph replies only'}
            to = query.get('to', [''])[0].removeprefix('dispatch://')
            if self.graph_unavailable and to == TARGET:
                return 503, {'code': 'FIXTURE_GRAPH_UNAVAILABLE', 'error': 'fixture graph is unavailable'}
            source = query.get('from', [''])[0].removeprefix('dispatch://')
            if to == TARGET:
                allowed = query.get('kind', [''])[0].split(',')
                chosen = [r for r in population if allowed == [''] or r.kind in allowed]
                links = [edge(r.source, r.kind) for r in chosen]
                if self.force_duplicate and links:
                    links.insert(1, links[0])
                return 200, {'node': node(TARGET), 'edges': links}
            if source == TARGET:
                return 200, {'node': node(TARGET), 'edges': [edge(OUTBOUND, 'mentions')]}
            if source in self.by_source:
                current = [r for r in population if r.source == source]
                if not current:
                    return 403, {'code': 'FORBIDDEN', 'message': 'source outside fixture reader scope'}
                return 200, {'node': node(source), 'edges': [edge(TARGET, r.kind) for r in current]}
            if to in self.by_source or to == OUTBOUND:
                return 200, {'node': node(to), 'edges': []}
        pattern = re.fullmatch(r'/api/v1/issues/(DSP-\d+)(?:/(events|coverage|references))?', path)
        if pattern:
            key, suffix = pattern.groups()
            if self.target_denied and key == TARGET:
                return 403, {'code': 'FIXTURE_TARGET_DENIED', 'error': 'fixture target is outside this reader scope'}
            current = [r for r in population if r.source == key]
            if key not in (TARGET, OUTBOUND) and not current:
                return 403, {'code': 'FORBIDDEN', 'message': 'source outside fixture reader scope'}
            if suffix == 'references':
                if self.references_denied and key == TARGET:
                    return 403, {'code': 'FIXTURE_REFERENCES_DENIED', 'error': 'fixture references are outside this reader scope'}
                if self.legacy and key == TARGET:
                    return 200, {'members': [], 'truncated': False}
                rows = [link(r.source, r.kind) for r in population if r.engine == 'member'] if key == TARGET else []
                if self.force_duplicate and rows:
                    rows.insert(1, rows[0])
                reply = {'members': [], 'truncated': False, 'links': [], 'linked_from': rows}
                if self.scoped_wire and query.get('graph') == ['true']:
                    if key == TARGET and self.graph_unavailable:
                        return 503, {'code': 'FIXTURE_GRAPH_UNAVAILABLE', 'error': 'fixture graph is unavailable'}
                    incoming = [edge(r.source, r.kind) for r in population if r.engine == 'graph'] if key == TARGET else []
                    if self.force_duplicate and incoming:
                        incoming.insert(1, incoming[0])
                    outgoing = [edge(OUTBOUND, 'mentions')] if key == TARGET else [edge(TARGET, r.kind) for r in current]
                    reply['graph'] = {'node': node(key), 'incoming': incoming, 'outgoing': outgoing}
                return 200, reply
            if suffix == 'coverage':
                return 200, {'gaps': [COVERAGE] if key == TARGET else []}
            if suffix == 'events':
                after = int(query.get('after', ['0'])[0])
                limit = int(query.get('limit', ['100'])[0])
                return 200, [event for event in events() if event['seq'] > after][:limit] if key == TARGET else []
            return 200, issue_record(key, current)
        if path.startswith('/api/v1/asks/open') or path.endswith('/open-asks'):
            return 200, {'asks': []}
        return 404, {'code': 'NOT_FOUND', 'message': 'unimplemented fixture route'}
