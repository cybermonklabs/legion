"""Reads the evidence of the INFRA-204 held orders and says whether each case holds "One answer".

usage: python3 -I verify_orders.py EVIDENCE --matrix MATRIX [--bypass] [--release-artifacts] [--case KIND/ORDER ...]

MATRIX is release-qualification (the shipping engine port, the C12b successor, Dispatch with the
production AnswerTransferEvidence) or stock-interoperability (the stock 60b21e0b pair and the
test-tagged adapter with fixture inventories; not release qualification). EVIDENCE holds
KIND/ORDER/ for KIND in message, comment and ORDER in engine-held, harness-held, simultaneous.
Each case directory holds trace.json (written by answer-orders.ts) and the Dispatch snapshots
before.json, during.json and after.json (dispatch-evidence.sql); scripts/e2e/docs/answer-orders.md
names every field. Without --bypass a case passes when exactly one reply is stored; with --bypass
(the bypass-answer-key control) it passes when two are, which shows that the count can see a second
reply. --release-artifacts also requires the digest of every release artifact that the run used.
The first failing assertion of a case is printed as "FAIL KIND/ORDER: <assertion>", and the exit
code is 1. A missing file, or a case that a synthetic writer produced, is
"UNKNOWN KIND/ORDER: <reason>" with exit code 3: it is never a pass.
"""
import argparse
from hashlib import sha256
import json
from pathlib import Path
import sys
from uuid import UUID


sys.path.insert(0, str(Path(__file__).resolve().parent))  # run with python3 -I, which drops the script's folder

from verify_stock import BINARIES

ROUTES = {'message': 'dispatch.message_reply', 'comment': 'dispatch.comment_reply'}
ORDERS = ('engine-held', 'harness-held', 'simultaneous')
WRITERS = ('engine', 'harness')
REPLAYED = 'Dispatch-Answer-Replayed'
# The stock 60b21e0b daemon's Dispatch client gives up after 10 s
# (packages/daemon/internal/dispatch/client.go, requestTimeout).
ENGINE_CLIENT_TIMEOUT_MS = 10_000
STOCK_LABEL = 'stock writer interoperability, fixture inventories; not release qualification'
# What each matrix runs: the engine writer's release and the AnswerTransferEvidence of Dispatch.
MATRICES = {
    'release-qualification': {'engine': 'shipping-port', 'adapter': 'production-transfer-evidence', 'label': None},
    'stock-interoperability': {'engine': 'stock-60b21e0b', 'adapter': 'test-fixture-adapter', 'label': STOCK_LABEL},
    'refusal-control': {'engine': 'stock-60b21e0b', 'adapter': 'production-transfer-evidence', 'label': None},
}
HEADS = ('runner', 'dispatch', 'successor', 'engine', 'driver')


class Unknown(Exception):
    pass


def require(condition, failure):
    if not condition:
        raise ValueError(failure)


def read(directory, name):
    path = directory / (name + '.json')
    try:
        return json.loads(path.read_bytes())
    except FileNotFoundError:
        raise Unknown(f'required evidence absent: {path}') from None


def answer_key(recipient, delivery, route, origin):
    """listenerwire.AnswerKey: hex of the first 16 bytes of SHA-256 over the compact JSON array."""
    words = json.dumps(['answer/v1', recipient, delivery, route, origin], separators=(',', ':'), ensure_ascii=False)
    return sha256(words.encode()).hexdigest()[:32]


def grant_of(row):
    return tuple(row[key] for key in ('recipient', 'delivery', 'route', 'origin'))


def request_records(calls):
    """The request records: for each writer, its first authenticated POST to the origin that reached
    the reply write boundary (the gate observer saw its response). A post that the gate dropped, or
    that never got a response, is an arrival, not a request record."""
    records = {}
    for call in sorted(calls, key=lambda call: call['n']):
        if call['authenticated'] is True and not call.get('dropped') and call.get('status') is not None:
            records.setdefault(call['writer'], call)
    return list(records.values())


def check_identity(trace, kind, snapshots):
    origin, recipient, route = trace['origin'], trace['recipient'], ROUTES[kind]
    require(str(UUID(origin)) == origin, 'origin is not a Dispatch post id')
    require(trace['route'] == route, f'trace route {trace["route"]} is not the {kind} reply route')
    for name, sample in snapshots.items():
        require(sample['origin'] == origin and sample['route'] == route and sample['recipient'] == recipient,
                f'{name} snapshot reads another origin, recipient or route')
        require(sample['database'] == trace['database'], f'{name} snapshot read another database')
    intents = snapshots['after']['intents']
    require(intents and {row['target'] for row in intents} == {recipient} and recipient.startswith('role:'),
            f'the delivery record names {sorted({row["target"] for row in intents})}, not one role recipient')
    grants = [row for row in snapshots['after']['grants'] if row['revoked_at'] is None]
    require(len(grants) == 1, f'{len(grants)} active answer grants for the origin, want 1')
    grant = grant_of(grants[0])
    require(grant[0] == recipient,
            f'grant recipient {grant[0]} is not the delivery\'s original recipient {recipient}')
    require(grant[1] == trace['delivery'] and grant[2] == route and grant[3] == origin,
            'the grant names another delivery, route or origin than the frames carried')
    return grant


def check_requests(trace, grant):
    """Two request records, one per writer, carrying one recipient-derived key."""
    key = answer_key(*grant)
    records = request_records(trace['calls'])
    writers = sorted(call['writer'] for call in records)
    require(len(records) == 2 and writers == sorted(WRITERS),
            f'request records hold {len(records)} request(s) {writers}, want 2 (one per writer)')
    by = {call['writer']: call for call in records}
    for writer in WRITERS:
        call = by[writer]
        require(call.get('key') is not None,
                f'request records do not carry one recipient-derived key: {writer} request has no answer_key'
                f' (answered {call.get("status")} {call.get("code") or ""})'.rstrip())
        require(call['key'] == key,
                f'request records do not carry one recipient-derived key: {writer} key {call["key"]} != {key}')
        require((call['recipient'], call['delivery']) == grant[:2],
                f'{writer} request names recipient {call["recipient"]} delivery {call["delivery"]}, not the grant\'s')
    population = trace['kind'] + 's'
    for writer, first_attempt in (('engine', 1), ('harness', 2)):
        call = by[writer]
        require(call['method'] == 'POST' and call['path'] == f'/api/v1/{population}/{grant[3]}/reply',
                f'{writer} did not post to the v1 reply route of the origin')
        require(call['attempt'] == first_attempt if writer == 'engine' else call['attempt'] >= first_attempt,
                f'{writer} posted attempt {call["attempt"]}')
        require(trace['kind'] != 'comment' or call.get('target') == grant[0],
                f'{writer} comment reply targets {call.get("target")}, not {grant[0]}')
    engine, harness = by['engine'], by['harness']
    require(engine['session'] != harness['session'] and engine['principal'] != harness['principal'],
            'the writers share a session or a principal')
    require(engine['session'] == trace['engine']['session'] and engine['principal'] == trace['engine']['principal'],
            'the engine request was not authenticated as the stopped Oh My Pi session')
    return by, key


def check_transfer(trace, grant, during, held_writer):
    """The transfer record is readable while the post is held."""
    harness = trace['harness']
    transfer = ([row for row in during['runtime_bindings'] if row['revoked_at'] is None
                 and (row['session'], row['principal']) == (harness['session'], harness['principal'])],
                [row for row in during['authorized_attempts'] if row['attempt'] >= 2 and row['target'] == grant[0]])
    refusal = trace.get('transfer_refusal')
    require(all(transfer),
            f'no transfer record while the {held_writer} post was held'
            + (f' (the move was refused: {refusal})' if refusal else ''))
    require(trace['transfer_committed'] < trace['successor_submitted'],
            'the successor started before the transfer committed')


def check_successor(trace, by):
    """The successor's session holds role R, posts with its own broker token, and is the recorded actor."""
    harness, call = trace['harness'], by['harness']
    role = trace['recipient'].removeprefix('role:')
    require(harness['role_holder']['role'] == role and harness['role_holder']['session'] == harness['session'],
            f'the listener names {harness["role_holder"]} as the holder of {role}, not the successor session')
    require((harness['token_session'], harness['token_principal']) == (harness['session'], harness['principal']),
            'the successor\'s bearer does not prove its own session and principal')
    require((call['session'], call['principal']) == (harness['session'], harness['principal']),
            'Dispatch did not verify the successor\'s own credential on its reply')
    require(call['actor'] == {'kind': 'session', 'id': harness['session']},
            f'the request record names actor {call["actor"]}, not the successor session')
    require(harness['exit'] == 0, f'TestMessageTurnRepliesAtTheOrigin exited {harness["exit"]}')
    require(trace['successor_submitted'] < call['begin'], 'the successor posted before it was started')


def check_order(trace, order, by, during):
    engine, harness = by['engine'], by['harness']
    transfer = trace['transfer_committed']
    for call in trace['calls']:
        if call.get('held'):
            require(call['begin'] <= call['gate'] < call['release'] < call['finish'],
                    f'invalid hold interval of the {call["writer"]} request {call["n"]}')
    if order == 'simultaneous':
        require(engine.get('held') and harness.get('held'), 'both requests were not held')
        require(engine['barrier'] and engine['barrier'] == harness['barrier'] and engine['release'] == harness['release'],
                'both requests were not released through one barrier')
        require(max(engine['gate'], harness['gate'], transfer) < trace['during_read'] < engine['release'],
                'the during snapshot was not read after both arrivals and the transfer, before the release')
        require(len(during['posts']) == 0, f'the during snapshot holds {len(during["posts"])} posts, want 0')
        return None
    held, winner = (engine, harness) if order == 'engine-held' else (harness, engine)
    require(held.get('held') and not winner.get('held'), f'the {held["writer"]} request alone was not held')
    require(held['gate'] < winner['finish'] < trace['during_read'] < held['release'] < held['finish'],
            'the other reply did not commit while the selected writer was held')
    require(held['gate'] < transfer if order == 'engine-held' else transfer < held['gate'],
            'the transfer committed on the wrong side of the hold')
    require(winner['status'] == 201, f'the {winner["writer"]} reply answered {winner["status"]} while the other was held, want 201')
    require([post['id'] for post in during['posts']] == [winner['post']],
            f'the during snapshot holds {len(during["posts"])} posts {[p["id"] for p in during["posts"]]}, '
            f'want exactly the {winner["writer"]} reply {winner["post"]}')
    return winner


def check_one_answer(trace, by, key, grant, after):
    posts = after['posts']
    require(len(posts) == 1, f'permanent reservation stored {len(posts)} replies')
    post = posts[0]
    created = [call for call in by.values() if call['status'] == 201]
    require(len(created) == 1, f'{len(created)} request records answered 201, want 1')
    created = created[0]
    replayed = [call for call in trace['calls'] if call is not created]
    require(created['post'] == post['id'] and post['deleted_at'] is None,
            'the stored reply is not the post that the 201 named')
    require(post['body'] == created['request_body'] == created['response_body'],
            'the stored reply is not the body of the writer whose keyed post committed first')
    require(post['author'].get('kind') == 'session' and post['author'].get('id') == created['session'],
            'the stored reply is not authored by the writer that committed first')
    require(by['engine']['request_body'] != by['harness']['request_body'],
            'the writers sent the same body, so a replay cannot be told from a second write')
    for call in replayed:
        require(call['status'] == 200 and call['replay_header'] == '?1',
                f'{call["writer"]} request {call["n"]} answered {call["status"]} {REPLAYED}={call["replay_header"]}, want 200 ?1')
        require(call['post'] == post['id'] and call['response_body'] == post['body'],
                f'{call["writer"]} request {call["n"]} replay did not return the one stored post and body unchanged')
    require([(row['key'], grant_of(row), row['post_id']) for row in after['reservations']] == [(key, grant, post['id'])],
            'the answer reservation does not name the stored reply under the recipient-derived key')
    receipts = after['callback_receipts']
    require([(row['post_id'], row['session'], row['keyed']) for row in receipts] == [(post['id'], created['session'], True)],
            f'callback receipts {[(r["post_id"], r["session"], r["keyed"]) for r in receipts]}, want one keyed receipt for the stored reply')


def check_bypass(trace, by, after):
    posts = after['posts']
    require(len(posts) == 2, f'masked by an older dedupe: bypass stored {len(posts)} replies, want 2')
    require({call['status'] for call in by.values()} == {201},
            'bypass did not answer 201 to both request records')
    require({call['post'] for call in by.values()} == {post['id'] for post in posts},
            'the two 201s do not name the two stored replies')


def check_engine_client(by):
    """The engine client got its response: a hold under the stock client's 10 s timeout, no
    client-side cancel, and the status the gate wrote to it."""
    engine = by['engine']
    require(engine.get('client_gone') is False,
            'the engine daemon cancelled its Dispatch request before the response was written')
    if engine.get('held'):
        require(engine['hold_ms'] < ENGINE_CLIENT_TIMEOUT_MS,
                f'the engine request was held {engine["hold_ms"]} ms, past the stock client\'s 10 s timeout')
    require(engine['status'] in (200, 201), f'the engine daemon got {engine["status"]}')


def check_terminal_reads(trace):
    """A keyed cell makes no terminal-evidence read: that read is for the legacy unkeyed drain only."""
    reads = trace['terminal_reads']
    require(reads['source'] and isinstance(reads['count'], int),
            'the run does not name its terminal-evidence read counter')
    require(reads['count'] == 0, f'Dispatch made {reads["count"]} terminal-evidence read(s) in a keyed cell, want 0')


def check_provenance(trace, matrix, release_artifacts):
    want = MATRICES[matrix]
    require(trace['matrix'] == matrix, f'the case belongs to matrix {trace["matrix"]}, not {matrix}')
    require(trace.get('label') == want['label'], f'the case is labelled {trace.get("label")!r}, want {want["label"]!r}')
    engine = trace['engine']
    require(engine['release'] == want['engine'], f'the engine writer is {engine["release"]}, want {want["engine"]}')
    require(engine['exe_sha256'] == engine['built_sha256'],
            'the engine processes that ran are not the pair that the run staged')
    require(want['engine'] != 'stock-60b21e0b' or engine['exe_sha256'] == BINARIES,
            'the executed engine pair differs from the stock 60b21e0b pin')
    require(trace['adapter'] == want['adapter'],
            f'Dispatch used the AnswerTransferEvidence {trace["adapter"]}, want {want["adapter"]}')
    heads = trace['heads']
    require(all(heads.get(name) for name in HEADS), f'the trace does not name every tested head {HEADS}')
    if release_artifacts:
        artifacts = trace.get('artifacts') or {}
        require(artifacts and all(len(digest) == 64 for digest in artifacts.values()),
                'the run does not record the digest of every release artifact')


def verify(directory, kind, order, bypass, matrix='release-qualification', release_artifacts=False):
    trace = read(directory, 'trace')
    if trace.get('synthetic') is not False:
        raise Unknown('a synthetic stand-in wrote this case; it is never a result')
    require(trace['kind'] == kind and trace['order'] == order, 'trace names another case')
    check_provenance(trace, matrix, release_artifacts)
    snapshots = {name: read(directory, name) for name in ('before', 'during', 'after')}
    require(not snapshots['before']['posts'] and not snapshots['before']['reservations'],
            'the origin is not fresh before the race')
    grant = check_identity(trace, kind, snapshots)
    held_writer = {'engine-held': 'engine', 'harness-held': 'harness', 'simultaneous': 'engine and harness'}[order]
    check_transfer(trace, grant, snapshots['during'], held_writer)
    by, key = check_requests(trace, grant)
    check_successor(trace, by)
    check_order(trace, order, by, snapshots['during'])
    if bypass:
        check_bypass(trace, by, snapshots['after'])
    else:
        check_one_answer(trace, by, key, grant, snapshots['after'])
    check_engine_client(by)
    check_terminal_reads(trace)
    return trace['origin']


def main():
    parser = argparse.ArgumentParser(description=__doc__.split('\n\n')[0])
    parser.add_argument('evidence', type=Path)
    parser.add_argument('--matrix', required=True, choices=sorted(set(MATRICES) - {'refusal-control'}))
    parser.add_argument('--bypass', action='store_true')
    parser.add_argument('--release-artifacts', action='store_true')
    parser.add_argument('--case', action='append', help='KIND/ORDER; default all six')
    args = parser.parse_args()
    cases = [tuple(case.split('/')) for case in args.case] if args.case else [(k, o) for k in ROUTES for o in ORDERS]
    origins, outcomes = set(), set()
    for kind, order in cases:
        try:
            origin = verify(args.evidence / kind / order, kind, order, args.bypass, args.matrix, args.release_artifacts)
            require(origin not in origins, 'one origin was reused across cases')
            origins.add(origin)
            print(f'PASS {kind}/{order}: {origin}')
            outcomes.add('PASS')
        except Unknown as err:
            print(f'UNKNOWN {kind}/{order}: {err}')
            outcomes.add('UNKNOWN')
        except (KeyError, ValueError, TypeError, IndexError) as err:
            print(f'FAIL {kind}/{order}: {err!s}' if isinstance(err, ValueError) else f'FAIL {kind}/{order}: malformed evidence: {err!r}')
            outcomes.add('FAIL')
    sys.exit(1 if 'FAIL' in outcomes else 3 if 'UNKNOWN' in outcomes else 0)


if __name__ == '__main__':
    main()
