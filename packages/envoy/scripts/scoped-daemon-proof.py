#!/usr/bin/env python3
"""Check a running release on a disposable hub before its broker entry switches."""

import argparse
import ipaddress
import json
import os
import re
import subprocess
import sys
import time
import urllib.parse
import urllib.request
import uuid
from pathlib import Path

STREAM = 'ENVOY_NOTIFICATIONS'
API = '$JS.API.'
COMMAND_TIMEOUT = 4
ACK_TIMEOUT = 15


class CheckFailed(Exception):
    pass


class Unreadable(Exception):
    pass


class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        return None


def loopback(raw, scheme):
    match = re.fullmatch(rf'{scheme}://(\[[0-9a-fA-F:]+\]|[0-9.]+):([0-9]{{1,5}})/?', raw)
    if match and 0 < int(match[2]) <= 65535:
        try:
            if ipaddress.ip_address(match[1].strip('[]')).is_loopback:
                return raw.rstrip('/')
        except ValueError:
            pass
    raise ValueError(f'expected a bare loopback {scheme} URL')


def inbox(account):
    allowed = b'ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-'
    return '_INBOX.' + ''.join(chr(b) if b in allowed else f'_{b:02x}' for b in account.encode())


def wake(project, private):
    if private:
        return f'private.{project}.notifications.legion.wake'
    return f'notifications.legion.{project.lower()}.wake'


def wake_reader(project, private):
    return f'legion-go-{project}-' + ('private-wake' if private else 'wake-project')


def run(args, env, argv):
    cmd = ['nats', '--no-context', '--server', args.server, '--timeout', '2s', *argv]
    try:
        return subprocess.run(cmd, env=env, check=False, capture_output=True, text=True,
                              errors='replace', timeout=COMMAND_TIMEOUT)
    except subprocess.TimeoutExpired as err:
        return subprocess.CompletedProcess(cmd, 124, err.stdout or b'', err.stderr or b'')


def request(args, env, options, subject, body=''):
    result = run(args, env, [*options, 'request', '--raw', subject, body])
    if result.returncode == 124:
        raise TimeoutError(f'timed out waiting for a reply to {subject}')
    if result.returncode:
        raise Unreadable(f'no successful reply to {subject}')
    try:
        reply = json.loads(result.stdout)
    except ValueError:
        raise Unreadable(f'invalid JSON reply to {subject}') from None
    if not isinstance(reply, dict) or reply.get('error'):
        raise Unreadable(f'the hub did not return a successful object for {subject}')
    return reply


def refused(args, env, options, subject, action, argv):
    completed = False
    for first in (True, False):
        result = run(args, env, [*options, *argv])
        stderr = result.stderr if isinstance(result.stderr, str) else result.stderr.decode(errors='replace')
        if f'Permissions Violation for {action} to "{subject}"'.casefold() in stderr.casefold():
            if first:
                return
            raise Unreadable(f'the hub refused {action} to {subject} at the second try alone; run the proof again on a new scratch hub')
        completed = completed or result.returncode == 0
        request(args, env, options, API + 'CONSUMER.INFO.' + STREAM + '.' + args.consumer)
    if not completed:
        raise CheckFailed(f'neither try of {action} to {subject} completed, so whether the broker refuses it is not known')
    raise CheckFailed(f'no broker permission refusal for {action} to {subject}')


def publish_wake(args, env, admin, subject, event):
    now = time.time_ns() // 1_000_000
    body = json.dumps({'event_id': event, 'source': 'envoy', 'source_event_id': event,
                       'topic': subject, 'dedupe_key': event, 'issued_at': now,
                       'payload_summary': 'scratch daemon project wake proof', 'trace_id': event[-32:],
                       'payload': json.dumps({'kind': 'agent_message', 'session': 'scratch-proof', 'at': now})})
    reply = request(args, env, admin, subject, body)
    seq = reply.get('seq')
    if reply.get('stream') != STREAM or type(seq) is not int or seq <= 0 or reply.get('duplicate'):
        raise CheckFailed('the scratch notification stream did not store the proof wake')
    return seq


def prove(args):
    opener = urllib.request.build_opener(urllib.request.ProxyHandler({}), NoRedirect())

    def monitoring(path):
        with opener.open(args.monitor + path, timeout=3) as response:
            try:
                return json.load(response)
            except ValueError:
                raise Unreadable(f'the monitor answered {path} with no JSON') from None

    varz = monitoring('/varz')
    if varz['server_name'] != args.scratch_name or varz['port'] != urllib.parse.urlsplit(args.server).port:
        raise Unreadable('the monitor and client port do not identify the requested scratch hub')
    connections = monitoring('/connz?auth=true&subs=1&limit=1024')
    rows = connections.get('connections') or []
    if len(rows) != connections['total']:
        raise Unreadable('the scratch connection census is incomplete')
    name = f'legion-daemon {args.project} legion@{args.revision}'
    daemon = [row for row in rows if row.get('name') == name]
    if len(daemon) != 1:
        raise Unreadable(f'the scratch hub holds {len(daemon)} connections of the requested daemon release, not one')
    prefix = inbox(args.account)
    if (daemon[0].get('authorized_user') != 'daemon/' + args.account
            or (daemon[0].get('account') or '$G') != args.nats_account):
        raise CheckFailed('the requested daemon release is not running with its own service identity on the scratch hub')
    if any(row is not daemon[0] and row.get('authorized_user') == daemon[0]['authorized_user'] for row in rows):
        raise Unreadable('another client of the daemon\'s account is connected to the scratch hub, and it could acknowledge the proof wake')
    if not any(sub.startswith(prefix + '.') for sub in daemon[0].get('subscriptions_list', [])):
        raise CheckFailed('the daemon did not subscribe for replies under its scoped inbox')

    env = {'PATH': os.environ['PATH']} if 'PATH' in os.environ else {}
    admin = ['--nkey', str(args.scratch_admin_seed)]
    try:
        token = args.scratch_token_file.read_text().strip()
    except (OSError, UnicodeError):
        raise Unreadable('could not read the scratch service token file') from None
    if not token:
        raise Unreadable('the scratch service token file is empty')
    daemon_env = {**env, 'NATS_USER': 'service', 'NATS_PASSWORD': token}
    own_inbox = ['--inbox-prefix', prefix]
    own = wake(args.project, args.private)
    peer = wake(args.peer, args.peer_private)
    info = request(args, env, admin, API + 'STREAM.INFO.' + STREAM)
    if info.get('state', {}).get('messages') != 0:
        raise CheckFailed('use a new scratch notification stream, with no messages from another run')
    consumer = API + 'CONSUMER.INFO.' + STREAM + '.' + args.consumer
    config = request(args, env, admin, consumer).get('config', {})
    if config.get('filter_subject') != own or config.get('ack_policy') != 'explicit':
        raise CheckFailed('the project wake consumer needs its own filter and explicit acknowledgements')
    ack = f'$JS.ACK.{STREAM}.{args.consumer}.1.1.1.0.0'
    refused(args, env, admin, ack, 'Publish', ['request', '--raw', ack, '+ACK'])
    peer_event = 'scoped-proof-' + uuid.uuid4().hex
    peer_seq = publish_wake(args, env, admin, peer, peer_event)
    seq = publish_wake(args, env, admin, own, 'scoped-proof-' + uuid.uuid4().hex)
    stored = API + 'DIRECT.GET.' + STREAM + '.' + peer
    if request(args, env, admin, stored).get('event_id') != peer_event:
        raise CheckFailed('the scratch admin could not read the stored foreign wake through the same API')
    foreign_reply = '_INBOX.scoped-proof-peer.' + uuid.uuid4().hex
    refused(args, daemon_env, own_inbox, stored, 'Publish', ['request', '--raw', stored, ''])
    unrestricted_get = API + 'STREAM.MSG.GET.' + STREAM
    refused(args, daemon_env, own_inbox, unrestricted_get, 'Publish',
            ['request', '--raw', unrestricted_get, json.dumps({'seq': peer_seq})])
    peer_name = wake_reader(args.peer, args.peer_private)
    peer_create = API + f'CONSUMER.CREATE.{STREAM}.{peer_name}.{peer}'
    peer_config = json.dumps({'stream_name': STREAM, 'config': {
        'durable_name': peer_name, 'filter_subject': peer, 'ack_policy': 'explicit'}})
    refused(args, daemon_env, own_inbox, peer_create, 'Publish',
            ['request', '--raw', peer_create, peer_config])
    refused(args, daemon_env, own_inbox, foreign_reply, 'Subscription',
            ['subscribe', '--count', '1', '--wait', '2s', foreign_reply])
    deadline = time.monotonic() + ACK_TIMEOUT
    while True:
        last = time.monotonic() >= deadline
        floor = request(args, env, admin, consumer).get('ack_floor', {}).get('stream_seq', 0)
        if floor > seq:
            raise CheckFailed('unexpected traffic moved the scratch consumer past the proof wake')
        if last or floor == seq:
            break
        time.sleep(0.1)
    if floor != seq:
        raise CheckFailed('the broker did not acknowledge the proof wake on the project consumer')
    print(json.dumps({'verdict': 'pass', 'project': args.project, 'revision': args.revision,
                      'account': args.account, 'wake_acknowledged_through': seq,
                      'foreign_wake_read': 'refused', 'foreign_reply_subscription': 'refused'}))


def main():
    parser = argparse.ArgumentParser(
        description=__doc__,
        epilog='Without --private, --consumer is legion-go-<KEY>-wake-project, the reader of the project\'s public wakes, '
               'and the candidate is a Legion release whose daemon opens it at each start. '
               'The candidate is the only client of its account on the scratch hub. '
               'With --private, --consumer is legion-go-<KEY>-private-wake. '
               'The scratch NATS admin may publish fixtures, but may not publish $JS.ACK.>. '
               'Give the scratch notification stream the wake subjects of both projects, public and private, '
               'and enable direct reads. '
               'The proof verifies the running build and reply inbox, stores one wake for each project, '
               'and requires that the daemon acknowledges its own project\'s wake on that reader. '
               'The wake names a session that no daemon knows, so the acknowledgement shows that the daemon read it '
               'and not that an agent woke. '
               'Exit codes: 0 every check passed, 1 a check failed or neither try of a refusal check completed, '
               '2 an input is invalid, '
               '3 UNKNOWN: the candidate or the scratch data could not be read, '
               'another client of the daemon\'s account is connected, '
               'or the hub refused a check at the second try alone.')
    for name in ('server', 'monitor', 'scratch-name', 'project', 'peer', 'revision', 'account', 'nats-account', 'consumer'):
        parser.add_argument('--' + name, required=True)
    parser.add_argument('--scratch-admin-seed', required=True, type=Path)
    parser.add_argument('--scratch-token-file', required=True, type=Path)
    parser.add_argument('--private', action='store_true')
    parser.add_argument('--peer-private', action='store_true')
    args = parser.parse_args()
    if (not args.nats_account or not re.fullmatch(r'[0-9a-f]{40}', args.revision)
            or any(not re.fullmatch(r'[A-Z][A-Z0-9]{1,9}', key) for key in (args.project, args.peer))
            or args.project == args.peer or args.consumer != wake_reader(args.project, args.private)
            or not re.fullmatch(r'system:serviceaccount:[a-z0-9-]+:[a-z0-9-]+', args.account)):
        parser.error('invalid full revision, project pair, daemon ServiceAccount, NATS account, or project consumer name')
    if not re.fullmatch(r'legion-scoped-proof-[a-z0-9-]{1,43}', args.scratch_name):
        parser.error('invalid scratch hub name; use legion-scoped-proof-<id> (at most 63 characters)')
    try:
        args.server = loopback(args.server, 'nats')
        args.monitor = loopback(args.monitor, 'http')
    except ValueError as err:
        parser.error(str(err))
    try:
        prove(args)
    except CheckFailed as err:
        print(f'scoped daemon proof failed: {err}', file=sys.stderr)
        return 1
    except Exception as err:
        print(f'UNKNOWN: the scoped daemon proof could not judge the candidate: {err!r}', file=sys.stderr)
        return 3
    return 0


if __name__ == '__main__':
    sys.exit(main())
