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
    subject = f'notifications.legion.{project.lower()}.wake'
    return f'private.{project}.{subject}' if private else subject


def wake_reader(project, private):
    # The project's public wake reader, or its fixed alternate %2 for the private subject.
    return f'legion-go-{project}-wake-project' + ('%2' if private else '')


def run(args, env, argv, *, timeout=COMMAND_TIMEOUT):
    cmd = ['nats', '--no-context', '--server', args.server, '--timeout', '2s', *argv]
    try:
        return subprocess.run(cmd, env=env, check=False, capture_output=True, text=True,
                              errors='replace', timeout=timeout)
    except subprocess.TimeoutExpired as err:
        return subprocess.CompletedProcess(cmd, 124, err.stdout or b'', err.stderr or b'')


def request(args, env, options, subject, body='', *, timeout=COMMAND_TIMEOUT):
    result = run(args, env, [*options, 'request', '--raw', subject, body], timeout=timeout)
    if result.returncode == 124:
        raise TimeoutError(f'timed out waiting for a reply to {subject}')
    if result.returncode:
        raise Unreadable(f'no successful reply to {subject}')
    try:
        reply = json.loads(result.stdout)
    except ValueError:
        raise Unreadable(f'invalid JSON reply to {subject}') from None
    if not isinstance(reply, dict):
        raise Unreadable(f'the hub did not return a successful object for {subject}')
    if (reply.get('error') or {}).get('err_code') == 10014:
        raise CheckFailed(f'{subject} names no consumer on the scratch hub')
    if reply.get('error'):
        raise Unreadable(f'the hub did not return a successful object for {subject}')
    return reply


def refused(args, env, options, subject, action, argv):
    result = run(args, env, [*options, *argv])
    stderr = result.stderr if isinstance(result.stderr, str) else result.stderr.decode(errors='replace')
    if f'Permissions Violation for {action} to "{subject}"'.casefold() not in stderr.casefold():
        request(args, env, options, API + 'STREAM.INFO.' + STREAM)
        raise CheckFailed(f'no broker permission refusal for {action} to {subject}')


def applied(args, event, *, timeout=COMMAND_TIMEOUT):
    env = {'PGCONNECT_TIMEOUT': '2', 'PGSSLMODE': 'disable', 'PGGSSENCMODE': 'disable',
           'PGPASSFILE': str(args.scratch_db_passfile or '/dev/null'),
           'PGOPTIONS': '-c default_transaction_read_only=on -c statement_timeout=2000'}
    if 'PATH' in os.environ:
        env['PATH'] = os.environ['PATH']
    db = args.scratch_name.replace('-', '_')
    cmd = ['psql', '-X', '-w', '-qAt', '-v', 'ON_ERROR_STOP=1', '-h', '127.0.0.1',
           '-p', str(args.scratch_db_port), '-U', args.scratch_db_user, '-d', db, '-v', f'event_id={event}']
    sql = "select exists (select 1 from public.processed_events where source = 'envoy' and event_id = :'event_id');\n"
    try:
        result = subprocess.run(cmd, input=sql, env=env, check=False, capture_output=True, text=True, timeout=timeout)
    except subprocess.TimeoutExpired:
        raise TimeoutError('timed out reading the candidate scratch database') from None
    except (OSError, UnicodeError):
        raise Unreadable('could not read the candidate scratch database with psql') from None
    answer = result.stdout.strip()
    if result.returncode or answer not in ('t', 'f'):
        raise Unreadable('could not read processed_events in the candidate scratch database')
    return answer == 't'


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
    peer = wake(args.peer, args.peer_private)
    info = request(args, env, admin, API + 'STREAM.INFO.' + STREAM)
    if info.get('state', {}).get('messages') != 0:
        raise CheckFailed('use a new scratch notification stream, with no messages from another run')
    readers = []
    for private in (False, True):
        name, own = wake_reader(args.project, private), wake(args.project, private)
        consumer = API + 'CONSUMER.INFO.' + STREAM + '.' + name
        config = request(args, env, admin, consumer).get('config', {})
        if config.get('filter_subject') != own or config.get('ack_policy') != 'explicit':
            raise CheckFailed(f'the project wake consumer {name} needs its own filter {own} and explicit acknowledgements')
        ack = f'$JS.ACK.{STREAM}.{name}.1.1.1.0.0'
        refused(args, env, admin, ack, 'Publish', ['request', '--raw', ack, '+ACK'])
        readers.append({'name': name, 'info': consumer, 'subject': own, 'event': 'scoped-proof-' + uuid.uuid4().hex})
    for reader in readers:
        if applied(args, reader['event']):
            raise CheckFailed('the candidate scratch database already contains the proof event')
    peer_event = 'scoped-proof-' + uuid.uuid4().hex
    peer_seq = publish_wake(args, env, admin, peer, peer_event)
    for reader in readers:
        reader['seq'] = publish_wake(args, env, admin, reader['subject'], reader['event'])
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
    for reader in readers:
        reader['floor'], reader['recorded'] = 0, False
    while (remaining := deadline - time.monotonic()) > 0:
        try:
            for reader in readers:
                if (remaining := deadline - time.monotonic()) <= 0:
                    break
                reader['floor'] = request(args, env, admin, reader['info'], timeout=min(COMMAND_TIMEOUT, remaining)).get(
                    'ack_floor', {}).get('stream_seq', 0)
                if reader['floor'] > reader['seq']:
                    raise CheckFailed(f'unexpected traffic moved {reader["name"]} past the proof wake')
                if not reader['recorded'] and (remaining := deadline - time.monotonic()) > 0:
                    reader['recorded'] = applied(args, reader['event'], timeout=min(COMMAND_TIMEOUT, remaining))
        except TimeoutError:
            if time.monotonic() < deadline:
                raise
            break
        if all(reader['floor'] == reader['seq'] and reader['recorded'] for reader in readers):
            break
        time.sleep(min(0.1, max(0, deadline - time.monotonic())))
    for reader in readers:
        if reader['floor'] != reader['seq']:
            raise CheckFailed(f'the broker did not acknowledge the proof wake on the project consumer {reader["name"]}')
        if not reader['recorded']:
            raise CheckFailed(f'the candidate scratch database did not record the proof wake {reader["name"]} delivered')
    print(json.dumps({'verdict': 'pass', 'project': args.project, 'revision': args.revision,
                      'account': args.account,
                      'wake_acknowledged_through': {reader['name']: reader['seq'] for reader in readers},
                      'wake_applied_event_id': {reader['name']: reader['event'] for reader in readers},
                      'foreign_wake_read': 'refused', 'foreign_reply_subscription': 'refused'}))


def main():
    parser = argparse.ArgumentParser(
        description=__doc__,
        epilog='Use a Legion release with the two project wake consumers from #12670 enabled. '
               'The scratch NATS admin may publish fixtures, but may not publish $JS.ACK.>. '
               'Give only the candidate daemon write access to a disposable PostgreSQL database '
               'named after --scratch-name with underscores in place of hyphens. '
               'Exit codes: 0 every check passed, 1 a check failed, 2 an input is invalid, '
               '3 UNKNOWN: the candidate or the scratch data could not be read.')
    for name in ('server', 'monitor', 'scratch-name', 'project', 'peer', 'revision', 'account', 'nats-account'):
        parser.add_argument('--' + name, required=True)
    parser.add_argument('--scratch-admin-seed', required=True, type=Path)
    parser.add_argument('--scratch-token-file', required=True, type=Path)
    parser.add_argument('--scratch-db-port', required=True, type=int, help='PostgreSQL port on 127.0.0.1')
    parser.add_argument('--scratch-db-user', required=True, help='read-only PostgreSQL role in the candidate database')
    parser.add_argument('--scratch-db-passfile', type=Path, help='private PostgreSQL password file, if needed')
    parser.add_argument('--peer-private', action='store_true')
    args = parser.parse_args()
    if (not args.nats_account or not re.fullmatch(r'[0-9a-f]{40}', args.revision)
            or any(not re.fullmatch(r'[A-Z][A-Z0-9]{1,9}', key) for key in (args.project, args.peer))
            or args.project == args.peer
            or not re.fullmatch(r'system:serviceaccount:[a-z0-9-]+:[a-z0-9-]+', args.account)):
        parser.error('invalid full revision, project pair, daemon ServiceAccount, or NATS account')
    if not re.fullmatch(r'legion-scoped-proof-[a-z0-9-]{1,43}', args.scratch_name):
        parser.error('invalid scratch hub name; use legion-scoped-proof-<id> (at most 63 characters)')
    if not 0 < args.scratch_db_port <= 65535 or not re.fullmatch(r'[a-z_][a-z0-9_]{0,62}', args.scratch_db_user):
        parser.error('invalid scratch PostgreSQL port or read-only role name')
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
        print(f'UNKNOWN: the scoped daemon proof could not read the candidate or its scratch data: {err!r}', file=sys.stderr)
        return 3
    return 0


if __name__ == '__main__':
    sys.exit(main())
