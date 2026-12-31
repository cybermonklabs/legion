import argparse
from collections import defaultdict
import datetime as dt
import json
import re
import subprocess
from urllib.parse import urlsplit


BROKER_PROFILE = None
BROKER_REASON = "Read failed and marked GitHub Actions job logs with a capped request budget"

UTC = dt.timezone.utc
HOUR = dt.timedelta(hours=1)
INGESTION_ALLOWANCE = dt.timedelta(minutes=15)
READ_ERRORS = (OSError, KeyError, ValueError, RuntimeError, subprocess.SubprocessError)
ACTIONS_REQUEST_CAP = 60
ACTIONS_LOG_MAX_BYTES = 16 * 1024**2
ACTIONS_SOURCE = ('Envoy ENVOY_NOTIFICATIONS pull-request check settlements and ENVOY_CI_EVENTS '
                  'workflow-job completions, through their public ClickHouse projections')
ACTIONS_SOURCES = {
    'pr_check_settlements': (
        'ENVOY_NOTIFICATIONS', 'notifications.github.*.*.pr.*.checks', 'events.github_deliveries_public',
        'Private-project repositories, non-PR runs, unsettled PR heads, and checks without Actions job URLs. '
        'The timestamp is when Envoy published the settlement. A settlement can repeat an older job.'),
    'workflow_job_completions': (
        'ENVOY_CI_EVENTS', 'notifications.ci.*.*.workflow_job', 'events.ci_jobs_public',
        'Private-project repositories and missing or delayed workflow-job webhooks. Includes push-to-main '
        'and scheduled runs. The timestamp is the job completion time.'),
}
REPOSITORY = re.compile(r'[A-Za-z0-9-]+/[A-Za-z0-9_.-]+')
JOB_URL = re.compile(r'https://github\.com/([A-Za-z0-9-]+/[A-Za-z0-9_.-]+)/actions/runs/([1-9]\d*)/job/([1-9]\d*)/?')
RECEIPT_PREFIX = 'github-rate-refusals'
WHOLE_RECEIPT = re.compile(rf'{RECEIPT_PREFIX} ([0-9]+) whole')
REFUSAL_WORDING = re.compile(
    r'\bAPI rate limit (?:already )?exceeded\b'
    r'|\b(?-i:RATE_LIMITED)\b(?!\s*[:=]\s*(?:0|false)\b)'
    r'|\b(?:received|hit|exceeded|encountered|returned|triggered) (?:a |the )?secondary rate[ -]limit\b'
    r'|\bsecondary rate[ -]limit (?:exceeded|reached|triggered|refusal)\b'
    r'|^\s*secondary rate[ -]limit[.!]?\s*$', re.I)
HTTP_STATUS = r'\bHTTP(?:/\d+(?:\.\d+)?)?\s+(?:403|429)\b'
GITHUB_API_TARGET = r'(?<![\w.-])(?:https?://)?api\.github\.com(?![\w.-])(?::443)?(?:/[^\s<>"\)]*)?'
HTTP_REFUSAL = re.compile(rf'{GITHUB_API_TARGET}(?:[\s:,;-]+(?:returned\s+)?)'
                          rf'{HTTP_STATUS}|{HTTP_STATUS}\s+(?:(?:from|on|for)\s+)?{GITHUB_API_TARGET}', re.I)
GITHUB_API_TARGET_FULL = re.compile(GITHUB_API_TARGET, re.I)
TOKEN_SUFFIX = r'[A-Za-z0-9_.~+/-]+=*'
TOKEN_IN_LOG = re.compile(rf'\b(?:gh[pousr]_|github_pat_){TOKEN_SUFFIX}', re.I)
AUTH_IN_LOG = re.compile(r'(\b(?:Basic|Bearer)\s+)[A-Za-z0-9_.~+/-]+=*', re.I)
QUERY_IN_LOG = re.compile(r'(https?://[^\s<>"?]+)\?[^\s<>"]+', re.I)


def iso(t):
    return t.isoformat().replace('+00:00', 'Z')


def utc_hour(s):
    t = dt.datetime.fromisoformat(s)
    if t.utcoffset() != dt.timedelta() or t.minute or t.second or t.microsecond:
        raise argparse.ArgumentTypeError('expected an exact UTC clock-hour boundary')
    return t


def receipt_owes_read(names):
    for name in names:
        whole = WHOLE_RECEIPT.fullmatch(name)
        if whole is None or whole[1].lstrip('0'):
            return True
    return False


def read_actions_events(end):
    start_time, end_time, high_water_end = map(iso, (end - HOUR, end, end + HOUR))
    in_hour = (f"completed_at >= parseDateTimeBestEffort('{start_time}') "
               f"AND completed_at < parseDateTimeBestEffort('{end_time}')")
    # Include receipts after the hour to tell a lagging projection from a quiet hour.
    sql = f"""
        WITH arrayMap(step -> step.2, arrayFilter(step -> startsWith(step.2, '{RECEIPT_PREFIX}'), steps))
             AS receipt_names
        SELECT repository, uniqExactIf(job_id, {in_hour}) AS settled,
               arraySort(groupUniqArrayIf(tuple(run_id, job_id),
                         ({in_hour}) AND conclusion = 'failure')) AS failed_jobs,
               groupArrayIf(tuple(job_id, toUnixTimestamp64Milli(assumeNotNull(completed_at))),
                            ({in_hour}) AND conclusion = 'failure') AS failure_times,
               groupUniqArrayIf(tuple(run_id, job_id, toUnixTimestamp64Milli(assumeNotNull(completed_at)),
                                      receipt_names),
                                ({in_hour}) AND notEmpty(receipt_names)) AS job_receipts,
               length(arrayExcept(
                   groupUniqArrayIf(job_id, ({in_hour}) AND conclusion != 'failure' AND steps_read = 0),
                   groupUniqArrayIf(job_id, ({in_hour}) AND (steps_read = 1 OR conclusion IN ('failure')))
               )) AS steps_unread_jobs,
               formatDateTime(max(received_at), '%Y-%m-%dT%H:%i:%SZ', 'UTC') AS latest_receipt,
               argMax(dateDiff('second', received_at, written_at), received_at) AS projection_lag_seconds
        FROM events.ci_jobs_public
        WHERE action = 'completed' AND status = 'completed' AND (({in_hour}) OR
              (received_at >= parseDateTimeBestEffort('{end_time}') AND
               received_at < parseDateTimeBestEffort('{high_water_end}')))
        GROUP BY repository
        ORDER BY repository
    """
    rows = event_rows(sql)
    for row in rows:
        if (not REPOSITORY.fullmatch(row['repository'])
                or type(row['settled']) is not int or row['settled'] < 0
                or not isinstance(row['failed_jobs'], list)
                or any(len(pair) != 2 or any(type(i) is not int or i <= 0 for i in pair)
                       for pair in row['failed_jobs'])):
            raise ValueError('invalid workflow-job event identity or count')
        receipts, unread = row.get('job_receipts'), row.get('steps_unread_jobs')
        if not isinstance(receipts, list) or type(unread) is not int or not 0 <= unread <= row['settled']:
            raise ValueError('invalid workflow-job receipt list or unread steps count')
        by_job = {}
        for entry in receipts:
            if (not isinstance(entry, (list, tuple)) or len(entry) != 4
                    or any(type(i) is not int or i <= 0 for i in entry[:3])
                    or not isinstance(entry[3], list) or not entry[3]
                    or any(not isinstance(name, str) or not name.startswith(RECEIPT_PREFIX) for name in entry[3])):
                raise ValueError('invalid workflow-job receipt identity, completion time or names')
            run, job, timestamp, names = entry
            old_run, old_timestamp, old_names = by_job.get(job, (run, timestamp, set()))
            if old_run != run:
                raise ValueError('conflicting run IDs in workflow-job receipts')
            old_names.update(names)
            by_job[job] = (run, min(timestamp, old_timestamp), old_names)
        row['job_receipts'] = [(run, job, timestamp, sorted(names)) for job, (run, timestamp, names) in by_job.items()]
        dt.datetime.fromisoformat(row['latest_receipt'])
    return rows


def event_rows(sql):
    query = subprocess.run(['tq', '--format', 'JSONEachRow', 'sql', sql],
                           capture_output=True, text=True, timeout=45)
    if query.returncode:
        raise RuntimeError(f'event-store query exited {query.returncode}')
    return [json.loads(line) for line in query.stdout.splitlines() if line.strip()]


def read_pr_settlements(end):
    start_time, high_water_end = map(iso, (end - HOUR, end + HOUR))
    rows = event_rows(f"""
        SELECT repository, number,
               concat(replaceOne(toString(received_at), ' ', 'T'), 'Z') AS received_at,
               dateDiff('second', deliveries.received_at, written_at) AS projection_lag_seconds,
               JSONExtract(payload, 'failed', 'checks', 'Array(String)') AS failed_checks,
               arrayMap(run -> tuple(JSONExtractString(run, 'name'), JSONExtractUInt(run, 'app_id')),
                        JSONExtractArrayRaw(payload, 'check_runs')) AS check_apps,
               arrayMap(check -> map('name', JSONExtractString(check, 'name'), 'url', JSONExtractString(check, 'url')),
                        JSONExtractArrayRaw(payload, 'failing_checks')) AS failing_checks
        FROM events.github_deliveries_public AS deliveries
        WHERE kind = 'checks' AND subject LIKE 'notifications.github.%.pr.%.checks'
          AND deliveries.received_at >= parseDateTimeBestEffort('{start_time}')
          AND deliveries.received_at < parseDateTimeBestEffort('{high_water_end}')
    """)
    repos = {}
    for row in rows:
        repo = row['repository']
        pr = row['number']
        receipt = dt.datetime.fromisoformat(row['received_at'])
        if not REPOSITORY.fullmatch(repo) or type(pr) is not int or pr <= 0 or receipt.utcoffset() != dt.timedelta():
            raise ValueError('invalid check settlement repository, PR number or timestamp')
        if not end - HOUR <= receipt < end + HOUR:
            continue
        cell = repos.setdefault(repo, dict(repository=repo, settled=0, failed_jobs=set(), failure_times={},
                                          latest_receipt=receipt, unmapped=set(), out_of_scope=set()))
        if receipt >= cell['latest_receipt']:
            cell['latest_receipt'] = receipt
            cell['projection_lag_seconds'] = row.get('projection_lag_seconds')
        if receipt >= end:
            continue
        cell['settled'] += 1
        failed_names = set(row['failed_checks'])
        matched_names = set()
        for check in row['failing_checks']:
            name = check['name']
            match = JOB_URL.fullmatch(check['url'])
            if name in failed_names and match and match[1].casefold() == repo.casefold():
                cell['failed_jobs'].add((int(match[2]), int(match[3])))
                timestamp = int(receipt.timestamp() * 1000)
                job = int(match[3])
                cell['failure_times'][job] = min(cell['failure_times'].get(job, timestamp), timestamp)
                matched_names.add(name)
        cell['unmapped'].update((pr, name) for name in failed_names - matched_names)
        apps = dict(row.get('check_apps', []))
        cell['out_of_scope'].update((pr, name, apps.get(name, 0)) for name in failed_names - matched_names)
    for cell in repos.values():
        cell['latest_receipt'] = iso(cell['latest_receipt'])
        cell['failure_times'] = list(cell['failure_times'].items())
    return list(repos.values())


def actions_credential(owner):
    result = subprocess.run([
        'agent-secrets', BROKER_PROFILE, '--target', owner, '--wait', '0s', '--reason',
        BROKER_REASON, '--',
        'printenv', BROKER_PROFILE,
    ], capture_output=True, text=True, timeout=45)
    if result.returncode:
        raise RuntimeError(f'GitHub App credential unavailable for {owner} (broker exit {result.returncode})')
    item = json.loads(result.stdout)['installations'][owner]
    installation, token = item['installation_id'], item['token']
    if type(installation) is not int or installation <= 0 or not re.fullmatch(rf'ghs_{TOKEN_SUFFIX}', token):
        raise RuntimeError(f'GitHub App credential unavailable for {owner} (invalid installation release)')
    return installation, token


def read_signed_actions_log(location):
    url = urlsplit(location)
    if (url.scheme != 'https' or url.username is not None or url.password is not None
            or not url.hostname or not url.hostname.endswith(('.actions.githubusercontent.com',
                                                             '.blob.core.windows.net'))
            or url.port not in (None, 443)):
        raise RuntimeError('GitHub log API returned an unexpected download host')
    # The signed log URL goes through stdin and the App credential stays at api.github.com.
    curl = ['curl', '-q', '--silent', '--show-error', '--proto', '=https', '--max-time', '15']
    log = subprocess.run(curl + ['--max-filesize', str(ACTIONS_LOG_MAX_BYTES), '--write-out', '\n%{http_code}',
                                 '--config', '-'],
                         input=f'url = {json.dumps(location)}\n'.encode(), capture_output=True, timeout=20)
    if log.returncode:
        raise RuntimeError(f'signed job log unreadable (curl exit {log.returncode})')
    body, _, status = log.stdout.rpartition(b'\n')
    if not re.fullmatch(rb'\d{3}', status):
        raise RuntimeError('signed job log returned no HTTP status')
    if status != b'200':
        raise RuntimeError(f'signed job log HTTP {status.decode()}')
    if not body.strip():
        raise RuntimeError('signed job log is empty')
    return body.decode('utf-8', errors='replace')


def structured_http_refusal(line):
    start = line.find('{')
    if start < 0:
        return False
    try:
        response, _ = json.JSONDecoder().raw_decode(line[start:])
    except ValueError:
        return False
    if not isinstance(response, dict) or str(response.get('status', response.get('status_code'))) not in ('403', '429'):
        return False
    target = response.get('url') or response.get('host')
    return isinstance(target, str) and GITHUB_API_TARGET_FULL.fullmatch(target) is not None


def matching_lines(log):
    for line in log.splitlines():
        if REFUSAL_WORDING.search(line) or HTTP_REFUSAL.search(line) or structured_http_refusal(line):
            redacted = TOKEN_IN_LOG.sub('[redacted]', line)
            redacted = AUTH_IN_LOG.sub(r'\1[redacted]', redacted)
            yield QUERY_IN_LOG.sub(r'\1?[redacted]', redacted)


def actions_result(reason=None):
    return dict(status='UNKNOWN', event_source=ACTIONS_SOURCE, latest_receipt_utc=None,
                paying_credential=f"{BROKER_PROFILE} owner installation", charged_request_cap_per_utc_hour=ACTIONS_REQUEST_CAP,
                charged_requests=0, charged_requests_by_installation={}, repositories={},
                charged_request_count_basis='One charge reserved per api.github.com job-log attempt, '
                                            'including failures and uncertain requests. Reused logs and signed URLs add no charge.',
                sources={}, observed_result='UNKNOWN', coverage_status='UNKNOWN',
                private_project_repositories=dict(status='UNKNOWN',
                    reason='Both authorized event projections omit private-project repositories. '
                           'This pod cannot read the private repository inventory.'),
                unknown_reasons=[reason] if reason else [])


def prepare_actions_jobs(end, result, readers=None):
    if readers is None:
        readers = {'pr_check_settlements': read_pr_settlements, 'workflow_job_completions': read_actions_events}
    repositories = result['repositories']
    jobs = defaultdict(set)
    now = dt.datetime.now(UTC)
    for name, reader in readers.items():
        stream, subject, view, limits = ACTIONS_SOURCES[name]
        source_info = dict(stream=stream, subject=subject, view=view, limits=limits, status='UNKNOWN',
                           latest_receipt_utc=None, seconds_since_latest_receipt=None, projection_lag_seconds=None,
                           events_seen=0, coverage_status='UNKNOWN')
        result['sources'][name] = source_info
        try:
            rows = reader(end)
        except READ_ERRORS + (TypeError, AttributeError) as exc:
            detail = str(exc) if type(exc) is RuntimeError else type(exc).__name__
            result['unknown_reasons'].append(f'{name} read failed ({detail})')
            continue
        latest_row = max(rows, key=lambda row: dt.datetime.fromisoformat(row['latest_receipt']), default=None)
        count = sum(row['settled'] for row in rows)
        source_info['events_seen'] = count
        if latest_row:
            latest = dt.datetime.fromisoformat(latest_row['latest_receipt'])
            source_info['latest_receipt_utc'] = iso(latest)
            source_info['seconds_since_latest_receipt'] = int((now - latest).total_seconds())
            source_info['projection_lag_seconds'] = latest_row.get('projection_lag_seconds')
        if not count:
            reason = ('no completed workflow-job events' if name == 'workflow_job_completions'
                      else 'no pull-request check settlements')
            result['unknown_reasons'].append(f'{reason} verified in this hour')
        elif latest < end:
            result['unknown_reasons'].append(f'{name} has no receipt through the hour end')
        else:
            source_info['status'] = 'OBSERVED'
        for row in rows:
            if not row['settled']:
                continue
            repo = row['repository']
            cell = repositories.setdefault(repo, dict(settled_jobs_seen=0, steps_unread_jobs=0,
                logs_read=0, logs_reused=0, refusals_found=0, refusals=[], unknown_logs=[],
                unmapped_failed_checks=[], sources={}))
            failed = set(map(tuple, row['failed_jobs']))
            jobs[repo].update(failed)
            if name == 'workflow_job_completions':
                cell['settled_jobs_seen'] = row['settled']
                cell['steps_unread_jobs'] = row.get('steps_unread_jobs', 0)
            last = dt.datetime.fromisoformat(row['latest_receipt'])
            cell['sources'][name] = dict(events_seen=row['settled'], failed_jobs_seen=len(failed),
                latest_receipt_utc=iso(last), seconds_since_latest_receipt=int((now - last).total_seconds()),
                projection_lag_seconds=row.get('projection_lag_seconds'))
            cell['unmapped_failed_checks'].extend(
                dict(check_name=check, pull_request_url=f'https://github.com/{repo}/pull/{pr}', status='UNKNOWN',
                     reason='failed check has no matching GitHub Actions job URL')
                for pr, check in sorted(row.get('unmapped', ())))
    latest = [src['latest_receipt_utc'] for src in result['sources'].values() if src['latest_receipt_utc']]
    result['latest_receipt_utc'] = max(latest, key=dt.datetime.fromisoformat, default=None)
    return [(repo, run, job) for repo, failed in jobs.items() for run, job in failed]
