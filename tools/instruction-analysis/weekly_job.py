"""Entrypoint for the scheduled instruction-analysis container."""

import json
import os
import subprocess
import sys
from datetime import UTC, datetime, timedelta
from pathlib import Path
from tempfile import TemporaryDirectory
from urllib.error import HTTPError, URLError
from urllib.parse import parse_qs, unquote, urlsplit
from urllib.request import ProxyHandler, Request, build_opener

from instruction_analysis import main as cli
from sources import NoRedirect, SourceError
from weekly_store import Store, encode


def _transcript_status(path):
    # The writer must deny a valid weekly token. This test cannot insert even
    # if the gate is misconfigured: both requests contain only a constant SELECT.
    token = Path(os.environ['TRANSCRIPT_STORE_TOKEN_FILE']).read_text().strip()
    if not token:
        raise SourceError('transcript probe token is empty')
    sql = b'SELECT currentUser() FORMAT TSV' if path == '/v2/' else b'SELECT 1'
    gateway = os.environ['ANALYSIS_WEEKLY_PASSAGE_GATEWAY'].rstrip('/')
    if urlsplit(gateway).scheme != 'https':
        raise SourceError('passage probe requires an HTTPS gateway')
    request = Request(gateway + path, data=sql, method='POST',
                      headers={'Authorization': 'Bearer ' + token, 'Content-Type': 'text/plain'})
    try:
        with build_opener(ProxyHandler({}), NoRedirect()).open(request, timeout=30) as reply:
            return reply.status, reply.read(32)
    except HTTPError as err:
        err.close()
        return err.code, b''
    except (OSError, URLError, ValueError):
        raise SourceError('transcript route probe could not reach the front door') from None


def _pg_service(root):
    reply = subprocess.run(['gcloud', 'secrets', 'versions', 'access', 'latest',
                            '--secret', os.environ['ANALYSIS_WEEKLY_PG_SECRET'],
                            '--project', os.environ['ANALYSIS_WEEKLY_PG_PROJECT']],
                           capture_output=True, check=False, timeout=60)
    if reply.returncode:
        raise SourceError(f'read-only Legion database DSN lookup exited {reply.returncode}')
    url = urlsplit(reply.stdout.decode().strip())
    if url.scheme not in {'postgresql', 'postgres'} or not all((url.hostname, url.port, url.username, url.password)):
        raise SourceError('invalid read-only Legion database DSN')
    query = parse_qs(url.query)
    service = {'host': url.hostname, 'port': str(url.port), 'user': unquote(url.username),
               'password': unquote(url.password), 'dbname': url.path.lstrip('/'),
               'sslmode': query.get('sslmode', ['require'])[0], 'connect_timeout': '10'}
    if any('\n' in value or '\r' in value or '\0' in value for value in service.values()):
        raise SourceError('invalid connection setting in read-only Legion database DSN')
    file = root / 'pg_service.conf'
    file.write_text('[infra]\n' + ''.join(f'{key}={value}\n' for key, value in service.items()))
    hosts = root / 'pg-hosts.json'
    hosts.write_text(json.dumps({os.environ['ANALYSIS_WEEKLY_PG_HOST']: 'infra'}))
    os.environ.update(PGSERVICEFILE=str(file), ANALYSIS_LEGION_PG_SERVICES_FILE=str(hosts))


def run(root):
    os.environ['CLOUDSDK_CONFIG'] = str(root / 'gcloud')
    today = datetime.now(UTC).date()
    monday = today - timedelta(days=today.weekday() + 7)
    week = monday.isoformat()
    output = os.environ['ANALYSIS_WEEKLY_OUTPUT'].rstrip('/') + '/' + week
    read_status, role = _transcript_status('/v2/')
    write_status, _ = _transcript_status('/v2/passages-write/')
    print(f'transcript read HTTP {read_status}; passage write path HTTP {write_status}', flush=True)
    role_expected = os.environ['ANALYSIS_WEEKLY_TRANSCRIPT_READER_ROLE'].encode()
    if read_status != 200 or role.strip() != role_expected or write_status != 403:
        raise SourceError('weekly passage gate check needs a successful read and real HTTP 403 on the write route')
    receipt = {'read_http_status': read_status, 'passages_write_http_status': write_status,
               'probe': 'SELECT 1', 'source_commit': os.environ['ANALYSIS_SOURCE_COMMIT'],
               'pod': os.environ['HOSTNAME'], 'observed_at': datetime.now(UTC).isoformat()}
    store = Store(output)
    name = 'access/' + receipt['pod'] + '.json'
    if store.read(name) is None:
        store.seal(name, encode(receipt))
    _pg_service(root)
    runtime = {
        '--codebook': 'ANALYSIS_WEEKLY_CODEBOOK', '--codebook-sha256': 'ANALYSIS_WEEKLY_CODEBOOK_SHA256',
        '--trust': 'ANALYSIS_WEEKLY_TRUST', '--trust-sha256': 'ANALYSIS_WEEKLY_TRUST_SHA256',
        '--audit-reviewer': 'ANALYSIS_LABEL_IDENTITY', '--page-logs': 'ANALYSIS_WEEKLY_PAGE_LOGS',
        '--page-labels': 'ANALYSIS_WEEKLY_PAGE_LABELS', '--review-batches': 'ANALYSIS_WEEKLY_REVIEW_BATCHES',
        '--dispatch-issue': 'ANALYSIS_WEEKLY_DISPATCH_ISSUE',
    }
    dataset = os.environ['ANALYSIS_WEEKLY_DATASET_PREFIX'] + '-' + week
    return cli(['weekly', '--week-start', week, '--dataset', dataset,
                '--seed', str(monday.toordinal()), '--output', output,
                *(value for flag, key in runtime.items() for value in (flag, os.environ[key]))])


def main():
    os.umask(0o077)
    try:
        with TemporaryDirectory(prefix='instruction-analysis-job-') as tmp:
            return run(Path(tmp))
    except (SourceError, OSError, ValueError, KeyError, subprocess.SubprocessError) as exc:
        name = str(exc) if isinstance(exc, SourceError) else type(exc).__name__
        print(f'weekly job: {name}', file=sys.stderr)
        return 2


if __name__ == '__main__':
    raise SystemExit(main())
