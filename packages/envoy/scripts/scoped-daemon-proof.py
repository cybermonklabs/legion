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


def loopback(raw, scheme):
    url = urllib.parse.urlsplit(raw)
    if (url.scheme != scheme or not url.hostname or not ipaddress.ip_address(url.hostname).is_loopback
            or not url.port or url.username or url.password or url.path not in ('', '/')
            or url.query or url.fragment):
        raise ValueError(f'expected a bare loopback {scheme} URL')
    return raw.rstrip('/')


def inbox(account):
    allowed = b'ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-'
    return '_INBOX.' + ''.join(chr(b) if b in allowed else f'_{b:02x}' for b in account.encode())


def wake(project, private):
    subject = f'notifications.legion.{project.lower()}.wake'
    return f'private.{project}.{subject}' if private else subject


def member(name, stem):
    return name == stem or re.fullmatch(re.escape(stem) + r'~[A-Za-z0-9]{22}', name) is not None


def run(args, env, argv):
    cmd = ['nats', '--no-context', '--server', args.server, '--timeout', '2s', *argv]
    try:
        return subprocess.run(cmd, env=env, check=False, capture_output=True, text=True, timeout=4)
    except subprocess.TimeoutExpired as err:
        return subprocess.CompletedProcess(cmd, 124, err.stdout or b'', err.stderr or b'')


def request(args, env, options, subject, body=''):
    result = run(args, env, [*options, 'request', '--raw', subject, body])
    if result.returncode:
        raise ValueError(f'no successful reply to {subject}')
    reply = json.loads(result.stdout)
    if reply.get('error'):
        raise ValueError(f'the hub refused {subject}: {reply["error"].get("description", "API error")}')
    return reply


def refused(args, env, subject, action, argv):
    result = run(args, env, argv)
    stderr = result.stderr if isinstance(result.stderr, str) else result.stderr.decode(errors='replace')
    if f'Permissions Violation for {action} to "{subject}"'.casefold() not in stderr.casefold():
        raise ValueError(f'no broker permission refusal for {action} to {subject}')


def prove(args):
    args.server = loopback(args.server, 'nats')
    args.monitor = loopback(args.monitor, 'http')
    opener = urllib.request.build_opener(urllib.request.ProxyHandler({}))

    def monitoring(path):
        with opener.open(args.monitor + path, timeout=3) as response:
            return json.load(response)

    varz = monitoring('/varz')
    if varz['server_name'] != args.scratch_name or varz['port'] != urllib.parse.urlsplit(args.server).port:
        raise ValueError('the monitor and client port do not identify the requested scratch hub')
    connections = monitoring('/connz?auth=true&subs=1&limit=1024')
    rows = connections.get('connections') or []
    if len(rows) != connections['total']:
        raise ValueError('the scratch connection census is incomplete')
    name = f'legion-daemon {args.project} legion@{args.revision}'
    daemon = [row for row in rows if row.get('name') == name]
    prefix = inbox(args.account)
    if (len(daemon) != 1 or daemon[0].get('authorized_user') != 'daemon/' + args.account
            or daemon[0].get('account') != args.nats_account):
        raise ValueError('the requested daemon release is not running with its own service identity on the scratch hub')
    if not any(sub.startswith(prefix + '.') for sub in daemon[0].get('subscriptions_list', [])):
        raise ValueError('the daemon did not subscribe for replies under its scoped inbox')

    env = {key: value for key, value in os.environ.items() if not key.startswith('NATS_')}
    admin = ['--nkey', str(args.scratch_admin_seed)]
    daemon_env = {**env, 'NATS_USER': 'service', 'NATS_PASSWORD': args.scratch_token_file.read_text().strip()}
    own_inbox = ['--inbox-prefix', prefix]
    own = wake(args.project, args.private)
    peer = wake(args.peer, args.peer_private)
    info = request(args, env, admin, API + 'STREAM.INFO.' + STREAM)
    if info.get('state', {}).get('messages') != 0:
        raise ValueError('use a new scratch notification stream, with no messages from another run')
    consumer = API + 'CONSUMER.INFO.' + STREAM + '.' + args.consumer
    if request(args, env, admin, consumer).get('config', {}).get('filter_subject') != own:
        raise ValueError('the release did not provision its own project wake filter')
    # A real stored peer wake makes a successful foreign read distinguishable from an empty store.
    for subject in (peer, own):
        event = 'scoped-proof-' + uuid.uuid4().hex
        body = json.dumps({'event_id': event, 'source': 'envoy', 'source_event_id': event,
                           'topic': subject, 'dedupe_key': event, 'issued_at': time.time_ns() // 1_000_000,
                           'payload': json.dumps({'kind': 'agent_message', 'session': 'scratch-proof',
                                                  'at': time.time_ns() // 1_000_000})})
        seq = request(args, env, admin, subject, body)['seq']
    stored = API + 'DIRECT.GET.' + STREAM + '.' + peer
    if not request(args, env, admin, stored).get('event_id', '').startswith('scoped-proof-'):
        raise ValueError('the scratch admin could not read the stored foreign wake through the same API')
    # A dedicated, live peer inbox is never under the daemon's allowed prefix.
    foreign_reply = '_INBOX.scoped-proof-peer.' + uuid.uuid4().hex
    refused(args, daemon_env, stored, 'Publish', [*own_inbox, 'request', '--raw', stored, ''])
    refused(args, daemon_env, foreign_reply, 'Subscription',
            [*own_inbox, 'subscribe', '--count', '1', '--wait', '2s', foreign_reply])
    deadline = time.monotonic() + 15
    while time.monotonic() < deadline:
        floor = request(args, env, admin, consumer).get('ack_floor', {}).get('stream_seq', 0)
        if floor == seq:
            break
        if floor > seq:
            raise ValueError('unexpected traffic moved the scratch consumer past the proof wake')
        time.sleep(0.1)
    else:
        raise ValueError('the requested release did not acknowledge its own project wake')
    print(json.dumps({'verdict': 'pass', 'project': args.project, 'revision': args.revision,
                      'account': args.account, 'wake_acknowledged_through': seq,
                      'foreign_wake_read': 'refused', 'foreign_reply_subscription': 'refused'}))


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    for name in ('server', 'monitor', 'scratch-name', 'project', 'peer', 'revision', 'account', 'nats-account', 'consumer'):
        parser.add_argument('--' + name, required=True)
    parser.add_argument('--scratch-admin-seed', required=True, type=Path)
    parser.add_argument('--scratch-token-file', required=True, type=Path)
    parser.add_argument('--private', action='store_true')
    parser.add_argument('--peer-private', action='store_true')
    args = parser.parse_args()
    if (not re.fullmatch(r'legion-scoped-proof-[a-z0-9-]+', args.scratch_name)
            or not re.fullmatch(r'[0-9a-f]{40}', args.revision)
            or any(not re.fullmatch(r'[A-Z][A-Z0-9]{1,9}', key) for key in (args.project, args.peer))
            or args.project == args.peer or not member(args.consumer, f'legion-go-{args.project}-wake-project')
            or not re.fullmatch(r'system:serviceaccount:[a-z0-9-]+:[a-z0-9-]+', args.account)):
        parser.error('invalid scratch hub name, full revision, project pair, daemon ServiceAccount, or project consumer name')
    try:
        prove(args)
    except (ValueError, OSError, TypeError, KeyError) as err:
        print(f'scoped daemon proof failed: {err}', file=sys.stderr)
        return 1
    return 0


if __name__ == '__main__':
    sys.exit(main())
