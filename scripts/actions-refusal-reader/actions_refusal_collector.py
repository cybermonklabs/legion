import argparse
from collections import Counter, defaultdict, deque
from concurrent.futures import ThreadPoolExecutor
from contextlib import ExitStack, closing, suppress
import datetime as dt
import errno
import fcntl
import json
import os
from pathlib import Path
import re
import shutil
import signal
import sqlite3
import subprocess
import sys
import tempfile
import time
from uuid import uuid4

import actions_refusal_inputs as base
from actions_refusal_inputs import actions_credential, matching_lines

ROOT = None
SCANNER = None
USED_CEILING = 9000
SHARED_RESERVE = 5000
JOB_API_TIMEOUT_SECONDS = 20
PACED_INSTALLATION = None
PACED_OWNER = None
HOURLY_REQUEST_CAP = None
ROLLOVER_HOLD = 'GitHub log request deferred at the UTC hour boundary'
HOURLY_CAP_HOLD = None
PROJECTION_ALLOWANCE = dt.timedelta(minutes=45)
# A workflow-job projection with no receipt in the hour after the hour end can lack the hour's last jobs. In watch mode
# the final pass is read again until the projection passes the hour end, for at most six hours after the hour.
PROJECTION_RECHECK = dt.timedelta(minutes=10)
PROJECTION_WAIT = dt.timedelta(hours=6)
SIGNED_DOWNLOADS = 4
APP_NAMES = {15368: 'GitHub Actions'}
HEADERS = {'resource': 'x-ratelimit-resource', 'used': 'x-ratelimit-used', 'limit': 'x-ratelimit-limit',
           'remaining': 'x-ratelimit-remaining', 'reset': 'x-ratelimit-reset', 'retry_after': 'retry-after'}
UNSETTLED_LOG = 'request began but recorded no log outcome'
LEGACY_UNSETTLED_LOG = 'previous log request did not record an outcome'
UNRECEIVED_BUDGET = 'charged log request has no recorded GitHub rate-limit receipt'


def clock_utc():
    return dt.datetime.now(base.UTC)


def ledger():
    return sqlite3.connect(ROOT / 'actions-log-requests.sqlite3', timeout=10)


def initialize():
    with closing(ledger()) as db, db:
        db.execute('BEGIN IMMEDIATE')
        db.execute('CREATE TABLE IF NOT EXISTS requests (report_hour TEXT, request_hour TEXT, '
                   'repository TEXT, job_id INTEGER, installation INTEGER, outcome TEXT, '
                   'PRIMARY KEY (report_hour, repository, job_id))')
        # The running Dispatch watcher must stay up. Only this collector may reserve new Actions requests.
        db.execute('CREATE TRIGGER IF NOT EXISTS collector_owns_actions_requests BEFORE INSERT ON requests '
                   "BEGIN SELECT RAISE(ABORT, 'Actions collector owns requests'); END")
        db.execute('CREATE INDEX IF NOT EXISTS legacy_request_job_id ON requests (job_id)')
        db.execute('CREATE TABLE IF NOT EXISTS collector_requests (job_id INTEGER PRIMARY KEY, '
                   'report_hour TEXT NOT NULL, request_hour TEXT NOT NULL, repository TEXT NOT NULL, '
                   'installation INTEGER NOT NULL, outcome TEXT NOT NULL)')
        db.execute('CREATE INDEX IF NOT EXISTS collector_requests_hour ON collector_requests (report_hour)')
        db.execute('CREATE INDEX IF NOT EXISTS collector_requests_installation_utc_hour '
                   'ON collector_requests (installation, request_hour)')
        db.execute('CREATE TABLE IF NOT EXISTS installation_budget (installation INTEGER PRIMARY KEY, receipt TEXT NOT NULL)')
        if 'rate_receipt' not in {field[1] for field in db.execute('PRAGMA table_info(collector_requests)')}:
            db.execute('ALTER TABLE collector_requests ADD COLUMN rate_receipt TEXT')
            now = clock_utc()
            pending = db.execute(
                "SELECT installation, max(request_hour) FROM collector_requests "
                "WHERE json_extract(outcome, '$.reason')=? GROUP BY installation", (UNSETTLED_LOG,)).fetchall()
            for installation, request_hour in pending:
                if dt.datetime.fromisoformat(request_hour) + 2 * base.HOUR <= now:
                    continue
                prior = installation_budget(db, installation)
                hold = budget_receipt(None, {}, '', now, prior)
                hold['reason'] = UNRECEIVED_BUDGET
                save_budget(db, installation, hold)
        db.execute('CREATE INDEX IF NOT EXISTS collector_receipt_installation_utc_hour ON collector_requests '
                   "(installation, substr(json_extract(rate_receipt, '$.read_at_utc'), 1, 13))")
        db.execute("CREATE INDEX IF NOT EXISTS collector_open_request_hour ON collector_requests (installation, request_hour) "
                   "WHERE rate_receipt IS NULL AND json_extract(outcome, '$.reason')='request began but recorded no log outcome'")
        db.execute('CREATE TABLE IF NOT EXISTS report_jobs (report_hour TEXT NOT NULL, job_id INTEGER NOT NULL, '
                   'repository TEXT NOT NULL, run_id INTEGER, failed_at_ms INTEGER NOT NULL, '
                   'PRIMARY KEY (report_hour, job_id))')
        db.execute('CREATE TABLE IF NOT EXISTS deferred_reports (report_hour TEXT PRIMARY KEY)')
        if 'capture_id' not in {field[1] for field in db.execute('PRAGMA table_info(deferred_reports)')}:
            db.execute('ALTER TABLE deferred_reports ADD COLUMN capture_id TEXT')
        db.execute('CREATE INDEX IF NOT EXISTS report_jobs_identity ON report_jobs (job_id, report_hour)')
        # Each repository a pass saw in the event projections, also one with no failed job, so a later pass that
        # cannot read them still takes a line that names it for a refusal.
        db.execute('CREATE TABLE IF NOT EXISTS observed_repositories (report_hour TEXT NOT NULL, '
                   'repository TEXT NOT NULL, PRIMARY KEY (report_hour, repository))')


def event_inputs(end):
    rows, errors = {}, {}
    for name, reader in [('pr_check_settlements', base.read_pr_settlements),
                         ('workflow_job_completions', base.read_actions_events)]:
        try:
            rows[name] = reader(end)
        except base.READ_ERRORS + (TypeError, AttributeError) as exc:
            errors[name] = str(exc) if type(exc) is RuntimeError else type(exc).__name__
    # The visibility policy hides even the inventory's aggregate from this pod.
    return rows, errors, 'UNKNOWN'


def candidates(end, result, rows, errors, failed_at=None):
    rows = {name: [{**row, 'repository': row['repository'].casefold()} for row in source]
            for name, source in rows.items()}
    def observed(name):
        def read(_):
            if name in errors:
                raise RuntimeError(errors[name])
            return rows.get(name, [])
        return read

    pending = base.prepare_actions_jobs(end, result, {name: observed(name) for name in base.ACTIONS_SOURCES})
    # The wait for the workflow-job projection ends on a receipt in the hour after the hour end, not on latest_receipt.
    workflow = result['sources'].get('workflow_job_completions')
    if workflow is not None:
        receipts = [row['receipt_after_hour_end'] for row in rows.get('workflow_job_completions', [])
                    if row.get('receipt_after_hour_end')]
        workflow['receipt_after_hour_end_utc'] = max(receipts, key=dt.datetime.fromisoformat, default=None)
    # Prefer GitHub's completion time. For a PR-only job, use its first settlement in the hour.
    timestamps = {}
    out_of_scope = defaultdict(set)
    for name in ('pr_check_settlements', 'workflow_job_completions'):
        source_times = {}
        for row in rows.get(name, []):
            repository = row['repository']
            for job, timestamp in row.get('failure_times', ()):
                source_times[job] = min(source_times.get(job, timestamp), timestamp)
            for pr, check, app in row.get('out_of_scope', ()):
                out_of_scope[app].add((repository, pr, check))
        timestamps.update(source_times)

    jobs = {}
    for _, repository, run, job in pending:
        identity = (repository, run, job)
        if job in jobs and jobs[job] != identity:
            raise ValueError(f'conflicting repository or run for GitHub Actions job {job}')
        jobs[job] = identity
    for cell in result['repositories'].values():
        cell.pop('unmapped_failed_checks', None)
    result['out_of_scope_checks_by_app'] = sorted(
        (dict(app_id=app or None, name=APP_NAMES.get(app, f'GitHub App {app} (name unavailable)' if app
                                                   else 'Publisher identity unavailable'), count=len(checks),
              checks=[dict(check_name=check, pull_request_url=f'https://github.com/{repo}/pull/{pr}')
                      for repo, pr, check in sorted(checks)]) for app, checks in out_of_scope.items()),
        key=lambda entry: entry['name'])
    if failed_at is not None:
        failed_at.update(timestamps)
    return sorted(jobs.values(), key=lambda item: (timestamps.get(item[2], 0), item[2]), reverse=True)


def request_job_log(repository, job_id, token):
    tail = ''.join(f'%header{{{name}}}\n' for name in HEADERS.values())
    result = subprocess.run([
        'curl', '-q', '--silent', '--show-error', '--proto', '=https', '--max-time', '15',
        '--max-filesize', '65536', '--write-out', f'\n%{{http_code}}\n{tail}%{{redirect_url}}\n',
        '--header', '@-', f'https://api.github.com/repos/{repository}/actions/jobs/{job_id}/logs',
    ], input=f'Authorization: Bearer {token}\nAccept: application/vnd.github+json\n'
             'X-GitHub-Api-Version: 2022-11-28\n', capture_output=True, text=True, timeout=JOB_API_TIMEOUT_SECONDS)
    if result.returncode:
        raise RuntimeError(f'GitHub log API transport failed (curl exit {result.returncode})')
    body, status, *tail = result.stdout.rsplit('\n', len(HEADERS) + 3)
    if len(tail) != len(HEADERS) + 2 or not status.isdecimal() or len(status) != 3:
        raise ValueError('could not read GitHub log API response headers')
    return int(status), body, dict(zip(HEADERS, tail[:-2], strict=True)), tail[-2]


def budget_receipt(status, headers, body, now, prior=None):
    if not isinstance(headers, dict):
        headers = {}
    previous_reset = dt.datetime.fromisoformat(prior['reset_utc']) if prior else now
    fallback = previous_reset if previous_reset > now else now + base.HOUR
    retry_after = headers.get('retry_after', '')
    valid_retry_after = retry_after.isdecimal() and int(retry_after) <= 24 * 60 * 60
    try:
        if headers.get('resource') != 'core':
            raise ValueError('not a core rate header')
        limit = int(headers['limit'])
        remaining = int(headers['remaining'])
        used = max(int(headers.get('used') or 0), limit - remaining)
        reset = dt.datetime.fromtimestamp(int(headers['reset']), base.UTC)
        if not (0 <= remaining <= limit and 0 <= used <= limit and now < reset <= now + 2 * base.HOUR):
            raise ValueError('invalid GitHub core rate values')
    except (KeyError, ValueError, TypeError, OverflowError, OSError):
        limit = remaining = used = None
        reset = fallback
        if now < previous_reset <= now + dt.timedelta(seconds=JOB_API_TIMEOUT_SECONDS):
            # The uncertain request may have reached GitHub after the earlier window reset.
            reset = previous_reset + base.HOUR
    reason = None
    if status == 429 or (status == 403 and (valid_retry_after or remaining == 0 or base.REFUSAL_WORDING.search(body))):
        reason = f'GitHub refused the collector with HTTP {status} rate-limit wording or headers'
        reset = max(reset, now + dt.timedelta(seconds=int(retry_after)) if valid_retry_after else fallback)
    elif used is None:
        reason = 'current GitHub core rate headers unavailable for this installation'
    elif used >= USED_CEILING:
        reason = 'installation core usage reached the 9,000-request ceiling'
    elif remaining <= SHARED_RESERVE:
        reason = 'installation has reached the shared reserve of 5,000 core requests'
    return dict(core_used=used, core_limit=limit, core_remaining=remaining, reset_utc=base.iso(reset),
                read_at_utc=base.iso(now), reason=reason)


def installation_budget(db, installation):
    row = db.execute('SELECT receipt FROM installation_budget WHERE installation=?', (installation,)).fetchone()
    return json.loads(row[0]) if row else None


def save_budget(db, installation, receipt):
    db.execute('INSERT INTO installation_budget VALUES (?, ?) '
               'ON CONFLICT(installation) DO UPDATE SET receipt=excluded.receipt',
               (installation, json.dumps(receipt)))


def utc_hour_start(now):
    return now.replace(minute=0, second=0, microsecond=0)


def near_rollover(now):
    return utc_hour_start(now) + base.HOUR - now <= dt.timedelta(seconds=JOB_API_TIMEOUT_SECONDS)


def target_hourly_requests(db, now):
    hour = base.iso(utc_hour_start(now))
    scope = PACED_INSTALLATION, hour
    # A request may cross the boundary if the process is paused after the clock check.
    # Charge every UTC bucket in which an earlier reservation could have reached GitHub.
    return db.execute(
        'SELECT (SELECT count(*) FROM collector_requests WHERE installation=? AND request_hour=?) + '
        '(SELECT count(*) FROM requests WHERE installation=? AND request_hour=?) + '
        '(SELECT count(*) FROM collector_requests WHERE installation=? AND request_hour<? '
        " AND substr(json_extract(rate_receipt, '$.read_at_utc'), 1, 13)>=?) + "
        '(SELECT count(*) FROM collector_requests WHERE installation=? AND request_hour<? '
        " AND rate_receipt IS NULL AND json_extract(outcome, '$.reason')=?)",
        scope + scope + scope + (hour[:13],) + scope + (UNSETTLED_LOG,)).fetchone()[0]


def cancel_unsent_request(db, job, installation, prior, reserved_at, started_at):
    if installation != PACED_INSTALLATION:
        return False
    if utc_hour_start(reserved_at) == utc_hour_start(started_at) and not near_rollover(started_at):
        return False
    with db:
        db.execute('DELETE FROM collector_requests WHERE job_id=?', (job,))
        if prior is None:
            db.execute('DELETE FROM installation_budget WHERE installation=?', (installation,))
        else:
            save_budget(db, installation, prior)
    return True


def reserve_job_log(db, end, repository, job, installation, now):
    with db:
        db.execute('BEGIN IMMEDIATE')
        if installation == PACED_INSTALLATION:
            if near_rollover(now):
                return ROLLOVER_HOLD, None
            if target_hourly_requests(db, now) >= HOURLY_REQUEST_CAP:
                return HOURLY_CAP_HOLD, None
        pending_legacy = db.execute(
            "SELECT 1 FROM requests WHERE installation=? AND json_extract(outcome, '$.reason')=? LIMIT 1",
            (installation, LEGACY_UNSETTLED_LOG)).fetchone()
        if pending_legacy:
            return 'legacy log request has no recorded outcome', None
        prior = installation_budget(db, installation)
        if prior and prior['reason'] and dt.datetime.fromisoformat(prior['reset_utc']) > now:
            return prior['reason'], None
        request_hour = base.iso(utc_hour_start(now))
        db.execute('INSERT INTO collector_requests (job_id, report_hour, request_hour, repository, installation, outcome) '
                   'VALUES (?, ?, ?, ?, ?, ?)',
                   (job, base.iso(end), request_hour, repository, installation, json.dumps(dict(reason=UNSETTLED_LOG))))
        hold = budget_receipt(None, {}, '', now, prior)
        hold['reason'] = UNRECEIVED_BUDGET
        save_budget(db, installation, hold)
        return None, prior


def cached_outcome(db, repository, job):
    row = db.execute('SELECT repository, outcome, report_hour FROM collector_requests WHERE job_id=?', (job,)).fetchone()
    if row is None:
        row = db.execute('SELECT repository, outcome, report_hour FROM requests WHERE job_id=? '
                         'ORDER BY report_hour LIMIT 1', (job,)).fetchone()
    if row is None:
        return None
    if row[0].casefold() != repository.casefold():
        return dict(reason='job ID is already recorded under another repository'), row[2]
    return json.loads(row[1]), row[2]


def persist_outcome(db, job, outcome):
    with db:
        db.execute('UPDATE collector_requests SET outcome=? WHERE job_id=?', (json.dumps(outcome), job))


def job_url(repository, run, job):
    if run is None:
        return f'https://api.github.com/repos/{repository}/actions/jobs/{job}'
    return f'https://github.com/{repository}/actions/runs/{run}/job/{job}'


LOG_TIMESTAMP = re.compile(r'^(\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2})(?:\.\d+)?Z\s+(.*)$')
SHELL_FIXTURE_RATE_ERROR = re.compile(
    r'^run 424[234] could not be read: GitHub API rate limit exceeded, reset 2030-01-01T00:00:00Z$')
SHELL_FIXTURE_SUMMARY = re.compile(
    r"^(?:ok|not ok)\s+first-page '.*' preserves the confirmed broker result and holds the ambiguous select point\b")
FIXTURE_OWNER = re.compile(r'\bacme/[A-Za-z0-9_.-]+|\bowner["\']?\s*[:=]\s*["\']?acme\b', re.I)
REPOSITORY_FIELD = re.compile(
    rf"""(?<![\w.-])(?:repo|repository)["']?\s*[:=]\s*["']?({base.REPOSITORY.pattern})(?=$|[\s"',;:)])""", re.I)
# A repository a GitHub URL names: github.com/OWNER/NAME, github.com:OWNER/NAME (a git remote), github.com:443/OWNER/NAME
# and api.github.com/repos/OWNER/NAME.
REPOSITORY_URL = re.compile(rf'\b(?:api\.)?github\.com(?::443)?[/:](?:repos/)?({base.REPOSITORY.pattern})', re.I)
REAL_OWNERS = set()
# A match whose second group holds " of M" names no installation: "installation 2 of 3" counts them.
INSTALLATION_ID = re.compile(r'\binstallation(?:[ _-]id)?["\']?\s*[:=]?\s*["\']?([1-9]\d*)\b( of \d+\b)?', re.I)
# Real installation IDs have nine digits (161692015, 170684165, 177587978). An ID below 1,000,000 on a rate-limit
# line is a test value: 1, 12345, or 7 in a unittest diff. The pattern gives no leading zero.
REAL_INSTALLATION_DIGITS = 7
FIXTURE_OBJECT_ID = re.compile(r'\b(?:commit|merge|sha|head|base)=0{36}[0-9a-f]{4}\b', re.I)
PYTHON_RATE_MESSAGE = re.compile(
    r"""^(?:RATE_MESSAGES\s*=\s*\{\s*)?['"][^'"]+['"]\s*:\s*['"](?:primary|secondary)['"]\s*,""")
GO_TEST_OK_RESPONSE = re.compile(r'^[\w./-]+_test\.go:\d+:\s+.*?\bGET /api/v2 answered OK \{')
BROKER_POLICY_RATE_LIMIT = re.compile(
    r'^(?:\d{4}/\d{2}/\d{2} \d{2}:\d{2}:\d{2}\s+)?'
    r'INFO broker: policy request completed route="[^"]+" outcome=refused code=RATE_LIMITED\b')
# Bazel prints a failed test's own output from the first line to the second. The Go reader skips it too.
BAZEL_TEST_OUTPUT_START = '==================== Test output for '
BAZEL_TEST_OUTPUT_END = '=' * 80
# Two shapes of a test's output that the Go reader has no rule for: a pytest result line whose test ID holds the
# words, and a line a script prints indented under its header "NAME: fixture FILE:".
LOG_STAMP = re.compile(r'\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?Z ', re.ASCII)
LOG_ANNOTATIONS = ('##[error]', '##[warning]')
# A test ID's parameters may hold a URL whose query the collector redacts to "?[redacted]" in the line it keeps.
PYTEST_NODE = r'[\w./-]+\.py(?:::[\w.]+)+(?:\[(?:\[redacted\]|[^\]])*\])?'
PYTEST_RESULT = r'(?:PASSED|FAILED|ERROR|SKIPPED|XFAIL|XPASS)'
PYTEST_LINE = re.compile(rf'(?:\[\d+\] |[\w.+-]+> )? *(?:{PYTEST_RESULT} {PYTEST_NODE}'
                         rf'|{PYTEST_NODE} {PYTEST_RESULT}(?: +\[ *\d+%\])?)', re.ASCII)
FIXTURE_DUMP_HEADER = re.compile(r'[\w.-]+: fixture [^\s:]+:', re.ASCII)
# The Go reader's pattern for an installation ID (scan.go installationID), read the same way.
TEST_INSTALLATION = re.compile(r'''\binstallation(?:[ _-]id)?["']?\s*[:=]?\s*["']?([1-9]\d*)\b( of \d+\b)?''',
                               re.ASCII | re.I)
# A log read keeps at most 16 MiB of rate-limit lines, the limit main had for a whole log. A log with more is UNKNOWN.
MATCHED_LINES_LIMIT = 16 * 1024**2


def shape_text(line):
    """The line's text past its time, one space and an annotation, without trailing blanks."""
    line = line.removeprefix('\ufeff')
    stamp = LOG_STAMP.match(line)
    text = (line[stamp.end():] if stamp else line).rstrip(' \t\r')
    for annotation in LOG_ANNOTATIONS:
        text = text.removeprefix(annotation)
    return text


def installation_ids(pattern, text):
    """The installation IDs that pattern finds in the text. "installation 2 of 3" counts installations and names
    none, as the Go reader's installations reads it."""
    return [number for number, count in pattern.findall(text) if not count]


def names_test_installation(text):
    """Whether the text names an installation ID below 1,000,000 and none above, as the Go reader's installations
    reads it. The Go reader drops a JSON body that names such an ID on a line and a real one on none."""
    lengths = [len(number) for number in installation_ids(TEST_INSTALLATION, text)]
    return any(length < REAL_INSTALLATION_DIGITS for length in lengths) and all(
        length < REAL_INSTALLATION_DIGITS for length in lengths)


def known_repositories(db, observed):
    stored = db.execute('SELECT repository FROM report_jobs UNION SELECT repository FROM collector_requests '
                        'UNION SELECT repository FROM requests UNION SELECT repository FROM observed_repositories')
    return {repo.casefold() for repo in observed} | {repo.casefold() for (repo,) in stored}


def rate_line_text(line):
    """A selected line's text past its time and indent."""
    entry = LOG_TIMESTAMP.fullmatch(line)
    return (entry[2] if entry else line).strip().lstrip('\x0f \t')


def names_real_evidence(text, repositories):
    """Whether a selected line names an observed owner, an installation ID of seven or more digits, or a known
    repository, as a repo or repository field or in a GitHub URL."""
    named = {repo.casefold() for repo in REPOSITORY_FIELD.findall(text)}
    linked = {repo.casefold().removesuffix('.git') for repo in REPOSITORY_URL.findall(text)}
    return bool(any(re.search(rf'(?<![\w-]){re.escape(owner)}(?![\w-])', text, re.I) for owner in REAL_OWNERS)
                or any(len(number) >= REAL_INSTALLATION_DIGITS for number in installation_ids(INSTALLATION_ID, text))
                or (named | linked) & repositories)


def classify_rate_limit_lines(matches, repositories, test_output_at=(), fixture_dump_at=()):
    """Yield the index in matches, the bucket and the line of each rate-limit line. test_output_at and fixture_dump_at
    hold the indexes of the lines in a Bazel test-output section and in a fixture dump, so each line is read in its
    own place: the same text elsewhere in the log is read apart."""
    in_context = set(test_output_at) | set(fixture_dump_at)
    rows = []
    for index, match in enumerate(matches):
        for line in matching_lines(match):
            entry = LOG_TIMESTAMP.fullmatch(line)
            text = rate_line_text(line)
            if PYTHON_RATE_MESSAGE.match(text) or GO_TEST_OK_RESPONSE.match(text):
                continue
            # The broker's policy code alone does not identify an upstream refusal.
            policy = BROKER_POLICY_RATE_LIMIT.match(text)
            if policy and not any(matching_lines(text[policy.end():])):
                continue
            rows.append((index, line, entry[1] if entry else None, text))
    fixture_seconds = {second for _, _, second, text in rows if second
                       and FIXTURE_OWNER.search(text) and 'stopped completing partial pull request' in text}
    for position, (index, line, second, text) in enumerate(rows):
        installations = set(installation_ids(INSTALLATION_ID, text))
        named_repositories = {repo.casefold() for repo in REPOSITORY_FIELD.findall(text)}
        if names_real_evidence(text, repositories):
            yield index, 'refusals', line
            continue
        shell_fixture = (
            text == 'gh: API rate limit exceeded (HTTP 403)' and second and position + 1 < len(rows)
            and rows[position + 1][2] == second and SHELL_FIXTURE_RATE_ERROR.fullmatch(rows[position + 1][3]))
        go_fixture = second in fixture_seconds and 'reconcile partial pull requests error=' in text
        fixture_summary = text.startswith('PASS: a RATE_LIMITED answer ') and text.endswith(': passes')
        # A line that named a real owner, installation or repository was a refusal above, whatever its shape.
        if (named_repositories or FIXTURE_OWNER.search(text) or FIXTURE_OBJECT_ID.search(text) or installations
                or shell_fixture or go_fixture or fixture_summary or SHELL_FIXTURE_RATE_ERROR.fullmatch(text)
                or SHELL_FIXTURE_SUMMARY.match(text) or index in in_context or PYTEST_LINE.fullmatch(shape_text(line))):
            yield index, 'fixture_rate_limit_lines', line
        else:
            yield index, 'refusals', line


def record_rate_limit_lines(cell, url, matches, report_hour, original_hour, repositories, test_output_at=(),
                            fixture_dump_at=()):
    for _, bucket, line in classify_rate_limit_lines(matches, repositories, test_output_at, fixture_dump_at):
        entry = dict(job_url=url, matched_line=line)
        if original_hour and original_hour != report_hour:
            entry['report_hour_utc'] = original_hour
            if bucket == 'refusals':
                bucket = 'previous_refusal_evidence'
        cell[bucket].append(entry)


def dumped_lines(lines):
    """Yield each line, which may keep its line end, with whether a script printed it indented under its header
    "NAME: fixture FILE:" at the left margin; the dump ends at the next line at the left margin."""
    in_dump = False
    for line in lines:
        raw = line.splitlines()[0] if line else line
        entry = LOG_TIMESTAMP.fullmatch(raw)
        text = (entry[2] if entry else raw).rstrip(' \t\r')
        # LOG_TIMESTAMP takes every blank after the time; the indent is what follows its one space.
        stamp = LOG_STAMP.match(raw)
        indented = raw[stamp.end() if stamp else 0:][:1] in (' ', '\t')
        dumped = in_dump and indented
        in_dump = dumped or (not indented and bool(FIXTURE_DUMP_HEADER.fullmatch(text)))
        yield line, dumped


def log_outcome(lines):
    """The log's rate-limit lines (matches), with the indexes in matches of those in a Bazel test-output section
    (test_output_at) and of those a script prints indented under its header "NAME: fixture FILE:" (fixture_dump_at).
    Raise once the rate-limit lines pass MATCHED_LINES_LIMIT bytes, before the read keeps more of them."""
    matches, test_output_at, fixture_dump_at, in_section, kept = [], [], [], False, 0
    for raw, dumped in dumped_lines(lines):
        entry = LOG_TIMESTAMP.fullmatch(raw)
        text = (entry[2] if entry else raw).rstrip(' \t\r')
        inside = in_section or text.startswith(BAZEL_TEST_OUTPUT_START)
        in_section = inside and not (in_section and text == BAZEL_TEST_OUTPUT_END)
        for line in matching_lines(raw):
            kept += len(line.encode())
            if kept > MATCHED_LINES_LIMIT:
                raise RuntimeError('signed job log has over 16 MiB of rate-limit lines')
            if inside:
                test_output_at.append(len(matches))
            if dumped:
                fixture_dump_at.append(len(matches))
            matches.append(line)
    outcome = dict(matches=matches)
    if test_output_at:
        outcome['test_output_at'] = test_output_at
    if fixture_dump_at:
        outcome['fixture_dump_at'] = fixture_dump_at
    return outcome


def blanked_for_scanner(line, dumped, fixture=False, real=False):
    """Whether the collector blanks the line, which may keep its line end, before the Go reader reads the log: each
    line of a fixture dump and each pytest result line, rate-limit words or not, since the Go reader has neither
    rule; and each other fixture line but one that names a test's installation, since the Go reader judges a JSON body
    when it ends and drops it whole where a line names a test's installation and none a real one, so with that line
    blanked it would count the body's other lines. A refusal that names an observed owner, a real installation or a
    known repository (real) reaches the Go reader as the log holds it."""
    if real:
        return False
    shape = shape_text(line.splitlines()[0])
    return bool(dumped or PYTEST_LINE.fullmatch(shape) or (fixture and not names_test_installation(shape)))


def scanner_lines(lines, outcome, repositories):
    """Yield each line of the log, which keeps its line end, as the Go reader reads it: a line the collector blanks
    is a line end alone. lines split as the lines log_outcome read did, so each rate-limit line is blanked or kept by
    the classifier's decision for that line in its own place, not for the same text elsewhere."""
    matches = outcome['matches']
    refusals = {index for index, kind, _ in classify_rate_limit_lines(
        matches, repositories, outcome.get('test_output_at', ()), outcome.get('fixture_dump_at', ()))
        if kind == 'refusals'}
    real_at = {index for index in refusals if names_real_evidence(rate_line_text(matches[index]), repositories)}
    index = 0
    for line, dumped in dumped_lines(lines):
        fixture = real = False
        # A line of the log is one rate-limit line or none.
        for _ in matching_lines(line):
            fixture, real = index not in refusals, index in real_at
            index += 1
        yield '\n' if blanked_for_scanner(line, dumped, fixture, real) else line


def mount_id(fd):
    """The ID of the mount that holds the open directory fd, or None where /proc does not say. A bind mount has an ID
    of its own, though it has the device of its source."""
    try:
        with open(f'/proc/self/fdinfo/{fd}', encoding='ascii') as info:
            for line in info:
                if line.startswith('mnt_id:'):
                    return int(line.split()[1])
    except (OSError, ValueError):
        pass
    return None


def directory_mount(fd):
    return os.fstat(fd).st_dev, mount_id(fd)


def remove_within(parent, name, mount):
    """Remove name in the open directory parent, and return whether it went. A link or a file goes as itself, never
    what a link points to. A directory goes with what it holds, but a directory on a mount other than mount (a bind
    mount too) stays with all it holds, and so do the directories above it."""
    try:
        fd = os.open(name, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW, dir_fd=parent)
    except OSError as exc:
        if exc.errno not in (errno.ENOTDIR, errno.ELOOP):
            raise
        os.unlink(name, dir_fd=parent)
        return True
    try:
        if directory_mount(fd) != mount:
            return False
        with os.scandir(fd) as entries:
            names = [entry.name for entry in entries]
        kept = [entry for entry in names if not remove_within(fd, entry, mount)]
    finally:
        os.close(fd)
    if not kept:
        os.rmdir(name, dir_fd=parent)
    return not kept


def sweep_scratch():
    """Remove what a killed run left in ROOT/scratch, on ROOT's mount only."""
    root = os.open(ROOT, os.O_RDONLY | os.O_DIRECTORY)
    try:
        with suppress(FileNotFoundError):
            remove_within(root, 'scratch', directory_mount(root))
    finally:
        os.close(root)


def scan_seconds(size):
    # The scanner had 15 seconds for a log of up to 16 MiB. A log of any size gets one more second per MiB.
    return 15 + size // 2**20


# The Go scanner reads its input with a 64 KiB buffer (scan.go scanBuffer, bufio ReadLine). A line whose bytes before
# its LF fill the buffer, a CR at its end included, it judges by that part alone.
SCANNER_LINE_BYTES = 64 * 1024
SCANNER_CUT_LINE = 'scanner input has a line of 64 KiB or more, which the scanner reads only in part'


def write_scanner_input(path, lines):
    """Write the lines, which keep their line ends, to path as UTF-8, and return whether the scanner reads a line of
    them only in part. The count is of the bytes written from one LF to the next, so lines that only Python splits,
    at a bare CR for one, count as the one line the scanner reads."""
    cut, open_bytes = False, 0
    with path.open('wb') as out:
        for line in lines:
            data = line.encode()
            out.write(data)
            open_bytes += len(data)
            # A line holds an LF only at its end.
            ended = data.endswith(b'\n')
            cut = cut or open_bytes - ended >= SCANNER_LINE_BYTES
            if ended:
                open_bytes = 0
    return cut



def read_signed_outcome(location, repositories):
    # Only the lock holder reads logs, so what a killed run left in scratch is removed when the next one starts.
    (ROOT / 'scratch').mkdir(exist_ok=True)
    with tempfile.TemporaryDirectory(prefix='actions-log-', dir=ROOT / 'scratch') as scratch:
        log, scan_input = Path(scratch, 'log'), Path(scratch, 'scan-input')
        try:
            base.download_signed_actions_log(location, log)
            outcome = log_outcome(base.signed_log_lines(log))
        except base.READ_ERRORS as exc:
            reason = str(exc) if type(exc) is RuntimeError else f'signed job log failed ({type(exc).__name__})'
            return dict(reason=reason)
        outcome.update(dispatch_refusals=None, dispatch_scan_complete=False)
        try:
            # The scanner reads the log one line at a time from a file.
            cut = write_scanner_input(scan_input, scanner_lines(base.signed_log_lines(log, keepends=True), outcome,
                                                                repositories))
            with scan_input.open('rb') as scanned:
                scan = subprocess.run([SCANNER, 'scan-actions-log'], stdin=scanned, capture_output=True,
                                      timeout=scan_seconds(scan_input.stat().st_size), check=True)
            answer = json.loads(scan.stdout)
            if not isinstance(answer['records'], list) or type(answer['complete']) is not bool:
                raise ValueError('scanner answer has no records list and complete flag')
            # A scan that read a line only in part is incomplete, whatever the scanner says.
            outcome.update(dispatch_refusals=answer['records'], dispatch_scan_complete=answer['complete'] and not cut)
            if cut:
                outcome['dispatch_scan_reason'] = SCANNER_CUT_LINE
        except (OSError, subprocess.SubprocessError, ValueError, KeyError, TypeError) as exc:
            outcome['dispatch_scan_reason'] = f'structured scan failed ({type(exc).__name__})'
        return outcome


# GitHub's log API answers 404 for a job that ran no step. The event store shows whether the job ran one.
NO_LOG_REASON = 'GitHub API HTTP 404'


def job_step_facts(jobs):
    """The event store's completed record of each job, where all its completed rows agree. A row whose field is not of
    its column's type (an ID that is not a positive integer, a count that is no integer, a steps_present that is not 0,
    1 or null, a start or end that is neither text nor null) makes the whole answer malformed."""
    ids = ', '.join(str(int(job)) for job in sorted(jobs))
    rows = base.event_rows(f"""
        SELECT job_id, repository, runner_name, length(steps) AS steps, steps_read, steps_present,
               toString(started_at) AS started_at, toString(completed_at) AS completed_at
        FROM events.ci_jobs_public
        WHERE job_id IN ({ids}) AND action = 'completed' AND status = 'completed'
    """)
    found, facts = defaultdict(list), {}
    try:
        for row in rows:
            job, steps, steps_read, present = row['job_id'], row['steps'], row['steps_read'], row['steps_present']
            times = (row['started_at'], row['completed_at'])
            if (any(type(number) is not int for number in (job, steps, steps_read)) or job <= 0 or steps < 0
                    or steps_read < 0 or type(row['repository']) is not str or type(row['runner_name']) is not str
                    or not (present is None or type(present) is int and present in (0, 1))
                    or any(time is not None and (type(time) is not str or not time) for time in times)):
                raise ValueError('job row field of the wrong type')
            found[job].append((row['repository'].casefold(), row['runner_name'], steps, steps_read, present, *times))
        for job, records in found.items():
            if len(set(records)) == 1:
                repository, runner, steps, steps_read, present, started, completed = records[0]
                facts[job] = dict(repository=repository, event_rows=len(records), runner_name=runner, steps=steps,
                                  steps_read=steps_read, steps_present=present, started_at=started,
                                  completed_at=completed)
    except (TypeError, KeyError, AttributeError, ValueError) as exc:
        raise RuntimeError('event store returned a malformed job row') from exc
    return facts


def ran_no_step(fact, repository):
    """The job ran no step: GitHub's delivery held a step array (steps_present 1) and it was empty. A delivery that
    omitted the array (0), or a row written before the store kept that column (null), shows no step list at all."""
    return (fact.get('repository') == repository.casefold() and fact.get('runner_name') == ''
            and fact.get('steps') == 0 and fact.get('steps_read') == 1 and fact.get('steps_present') == 1
            and fact.get('started_at') is not None and fact.get('started_at') == fact.get('completed_at'))


def settle_no_log_jobs(result):
    """Move each API 404 of a job that ran no step from the unread logs to no_log_jobs, with its evidence."""
    asked = {}
    for repository, cell in result['repositories'].items():
        cell['no_log_jobs'] = []
        for log in cell['unknown_logs']:
            if log['reason'] == NO_LOG_REASON:
                asked[int(re.search(r'/jobs?/(\d+)$', log['job_url'])[1])] = repository
    result.pop('no_log_check_error', None)
    facts = {}
    if asked:
        try:
            facts = job_step_facts(asked)
        except base.READ_ERRORS as exc:
            result['no_log_check_error'] = str(exc) if type(exc) is RuntimeError else type(exc).__name__
    for repository, cell in result['repositories'].items():
        unread = []
        for log in cell['unknown_logs']:
            job = int(re.search(r'/jobs?/(\d+)$', log['job_url'])[1])
            if log['reason'] == NO_LOG_REASON and ran_no_step(facts.get(job, {}), repository):
                cell['no_log_jobs'].append(dict(job_url=log['job_url'], status='NO_LOG', reason=log['reason'],
                                                evidence=facts[job]))
            else:
                unread.append(log)
        cell['unknown_logs'] = unread
    result['no_log_jobs'] = sum(len(cell['no_log_jobs']) for cell in result['repositories'].values())


def track_report(db, hour, capture_id):
    db.execute('INSERT INTO deferred_reports (report_hour, capture_id) VALUES (?, ?) '
               'ON CONFLICT(report_hour) DO UPDATE SET capture_id=excluded.capture_id', (hour, capture_id))


def queued_in_earlier_report(db, job, repository, hour):
    return db.execute('SELECT 1 FROM report_jobs JOIN deferred_reports USING (report_hour) '
                      'WHERE job_id=? AND repository=? AND report_hour<? LIMIT 1', (job, repository, hour)).fetchone()


def collect_logs(db, end, jobs, result, repositories, carried_unknown=None):
    credentials, unavailable = {}, {}
    inflight = deque()
    hour = base.iso(end)
    deferred = 0

    def defer_job():
        nonlocal deferred
        if deferred == 0:
            with db:
                track_report(db, hour, result['capture_id'])
        deferred += 1

    def record(repository, run, job, outcome, original_hour=None):
        cell = result['repositories'][repository]
        url = job_url(repository, run, job)
        scan = dict(job_id=job, run_id=run, job_url=url, report_hour_utc=original_hour or hour,
                    records=outcome.get('dispatch_refusals'),
                    scan_complete=outcome.get('dispatch_scan_complete', False))
        if scan['records'] is None:
            scan['reason'] = outcome.get('reason', outcome.get('dispatch_scan_reason', 'no structured scan was saved'))
        elif not scan['scan_complete'] and 'dispatch_scan_reason' in outcome:
            scan['reason'] = outcome['dispatch_scan_reason']
        cell['job_log_scans'].append(scan)
        if 'matches' in outcome:
            cell['logs_read'] += 1
            cell['logs_reused'] += int(original_hour is not None)
            # A reused log's scan counts in its original hour, as its refusal lines do.
            if not original_hour or original_hour == hour:
                cell['job_log_scans_unavailable'] += int(scan['records'] is None or not scan['scan_complete'])
                cell['job_log_scan_refusals'] += len(scan['records'] or ())
            record_rate_limit_lines(cell, url, outcome['matches'], base.iso(end), original_hour, repositories,
                                    outcome.get('test_output_at', ()), outcome.get('fixture_dump_at', ()))
        else:
            cell['unknown_logs'].append(dict(job_url=url, status='UNKNOWN', reason=outcome['reason']))

    def settle_download():
        repo, run, job, future = inflight[0]
        outcome = future.result()
        persist_outcome(db, job, outcome)
        # A download leaves the queue once the ledger holds its outcome, so a stop before then still keeps it.
        inflight.popleft()
        record(repo, run, job, outcome)

    def keep_finished_downloads():
        # A stop request or an error leaves the loop with downloads that finished, also while the executor waited
        # for them, and that no one recorded. Their outcomes go to the ledger, so the next run reuses them and sends
        # no second request for their jobs.
        for _, _, job, future in inflight:
            if future.done() and not future.cancelled() and future.exception() is None:
                persist_outcome(db, job, future.result())

    with ExitStack() as stack:
        # The stack waits for the running downloads before it keeps their outcomes.
        stack.callback(keep_finished_downloads)
        workers = stack.enter_context(ThreadPoolExecutor(max_workers=SIGNED_DOWNLOADS))
        for repo, run, job in jobs:
            if len(inflight) >= SIGNED_DOWNLOADS:
                settle_download()
            cached = cached_outcome(db, repo, job)
            if cached is not None:
                outcome, original_hour = cached
                record(repo, run, job, outcome, original_hour)
                continue
            owner = repo.split('/')[0]
            if carried_unknown is not None and owner != PACED_OWNER:
                reason = carried_unknown.get(job_url(repo, run, job), 'job log was unread in the final report')
                record(repo, run, job, dict(reason=reason))
                continue
            if owner == PACED_OWNER and owner not in credentials and owner not in unavailable:
                # The paced owner's credential must name the paced installation, so its hourly cap is known before the
                # broker is asked. While the cap is full, the job waits for the reason the reservation would give, and
                # the broker mints no token for it.
                now = clock_utc()
                if target_hourly_requests(db, now) >= HOURLY_REQUEST_CAP:
                    defer_job()
                    reason = ('job log is queued in an earlier Actions report'
                              if queued_in_earlier_report(db, job, repo, hour)
                              else ROLLOVER_HOLD if near_rollover(now) else HOURLY_CAP_HOLD)
                    record(repo, run, job, dict(reason=reason))
                    continue
            if owner not in credentials and owner not in unavailable:
                try:
                    installation, token = actions_credential(owner)
                    if owner == PACED_OWNER and installation != PACED_INSTALLATION:
                        raise RuntimeError(f'broker returned an unexpected installation for {owner}')
                    credentials[owner] = installation, token
                except base.READ_ERRORS + (TypeError,) as exc:
                    unavailable[owner] = str(exc) if type(exc) is RuntimeError else (
                        f'GitHub App credential unavailable for {owner} ({type(exc).__name__})')
            if owner in unavailable:
                if owner == PACED_OWNER:
                    defer_job()
                record(repo, run, job, dict(reason=unavailable[owner]))
                continue
            installation, token = credentials[owner]
            if installation == PACED_INSTALLATION and queued_in_earlier_report(db, job, repo, hour):
                defer_job()
                record(repo, run, job, dict(reason='job log is queued in an earlier Actions report'))
                continue
            reserved_at = clock_utc()
            blocked, prior = reserve_job_log(db, end, repo, job, installation, reserved_at)
            if blocked:
                if installation == PACED_INSTALLATION:
                    defer_job()
                record(repo, run, job, dict(reason=blocked))
                continue
            if cancel_unsent_request(db, job, installation, prior, reserved_at, clock_utc()):
                defer_job()
                record(repo, run, job, dict(reason=ROLLOVER_HOLD))
                continue
            try:
                status, body, headers, location = request_job_log(repo, job, token)
                receipt = budget_receipt(status, headers, body, clock_utc(), prior)
            except base.READ_ERRORS as exc:
                status, location = None, None
                receipt = budget_receipt(None, {}, '', clock_utc(), prior)
                outcome = dict(reason=str(exc) if type(exc) is RuntimeError else
                               f'GitHub log API failed ({type(exc).__name__})')
            with db:
                save_budget(db, installation, receipt)
                db.execute('UPDATE collector_requests SET rate_receipt=? WHERE job_id=?', (json.dumps(receipt), job))
            if status == 302:
                inflight.append((repo, run, job, workers.submit(read_signed_outcome, location, repositories)))
            else:
                if status is not None:
                    reason = receipt['reason'] if status in (403, 429) and (receipt['reason'] or '').startswith('GitHub refused') else None
                    outcome = dict(reason=reason or f'GitHub API HTTP {status}')
                persist_outcome(db, job, outcome)
                record(repo, run, job, outcome)
        while inflight:
            settle_download()
    return deferred


def previous_actions(end):
    path = ROOT / 'hourly' / end.strftime('%Y%m%dT%H%MZ') / 'actions-report.json'
    return json.loads(path.read_text())['actions_job_tokens'] if path.exists() else {}


def retain_out_of_scope(result, previous):
    groups = {group['app_id']: group for group in result['out_of_scope_checks_by_app']}
    seen = {(check['pull_request_url'], check['check_name'])
            for group in groups.values() for check in group['checks']}
    for old in previous.get('out_of_scope_checks_by_app', []):
        for check in old['checks']:
            identity = check['pull_request_url'], check['check_name']
            if identity not in seen:
                group = groups.setdefault(old['app_id'], {**old, 'count': 0, 'checks': []})
                group['checks'].append(check)
                group['count'] += 1
                seen.add(identity)
    result['out_of_scope_checks_by_app'] = sorted(groups.values(), key=lambda group: group['name'])


def remember_jobs(db, end, pending, failed_at, result):
    hour = base.iso(end)
    previous = previous_actions(end)
    retain_out_of_scope(result, previous)
    saved = {job: (repo, run, timestamp) for job, repo, run, timestamp in
             db.execute('SELECT job_id, repository, run_id, failed_at_ms FROM report_jobs WHERE report_hour=?', (hour,))}
    if not saved and previous:
        # Before this table existed, only unread logs and refusal lines carried job URLs in the report.
        for cell in previous['repositories'].values():
            for entry in cell['refusals'] + cell['unknown_logs']:
                match = base.JOB_URL.fullmatch(entry['job_url'])
                if match:
                    saved[int(match[3])] = (match[1].casefold(), int(match[2]), 0)
        for table in ('requests', 'collector_requests'):
            for job, repository in db.execute(
                    f'SELECT job_id, repository FROM {table} WHERE report_hour=?', (hour,)):
                saved.setdefault(job, (repository.casefold(), None, 0))
    for repo, run, job in pending:
        old_repo, old_run, old_timestamp = saved.get(job, (repo, run, 0))
        if old_repo != repo or old_run not in (run, None):
            raise ValueError(f'conflicting repository or run for saved GitHub Actions job {job}')
        saved[job] = (repo, run, failed_at.get(job, old_timestamp))
    with db:
        db.executemany('INSERT INTO report_jobs VALUES (?, ?, ?, ?, ?) '
                       'ON CONFLICT(report_hour, job_id) DO UPDATE SET '
                       'run_id=excluded.run_id, failed_at_ms=excluded.failed_at_ms',
                       [(hour, job, repo, run, timestamp) for job, (repo, run, timestamp) in saved.items()])
        if any(repo.partition('/')[0] == PACED_OWNER for repo, _, _ in saved.values()):
            track_report(db, hour, result['capture_id'])
    counts = Counter(repo for repo, _, _ in saved.values())
    for repository, count in counts.items():
        cell = result['repositories'].setdefault(repository, dict(settled_jobs_seen=0, logs_read=0, logs_reused=0,
                                                                  refusals=[], unknown_logs=[], sources={}))
        cell['failed_jobs_seen'] = count
    for cell in result['repositories'].values():
        cell['previous_refusal_evidence'] = []
        cell['fixture_rate_limit_lines'] = []
        cell['job_log_scans'] = []
        cell['job_log_scans_unavailable'] = 0
        cell['job_log_scan_refusals'] = 0
    return [(repo, run, job) for job, (repo, run, _) in
            sorted(saved.items(), key=lambda item: (item[1][2], item[0]), reverse=True)]


def observed_result(found, unknown):
    return 'OBSERVED' if found else 'UNKNOWN' if unknown else 'NO_OBSERVED'


def summarize_refusals(result):
    cells = result['repositories'].values()
    # An hour with no failed job to read has UNKNOWN coverage, and so an UNKNOWN result in every repository: an empty
    # selection is no pass.
    unselected = result['identifiable_job_log_coverage_percent'] == 'UNKNOWN'
    for cell in cells:
        cell['refusals_found'] = len(cell['refusals'])
        cell['fixture_rate_limit_lines_found'] = len(cell['fixture_rate_limit_lines'])
        cell['coverage_status'] = 'UNKNOWN'
        cell['observed_result'] = observed_result(
            cell['refusals_found'] + cell['job_log_scan_refusals'],
            cell['unknown_logs'] or result['unknown_reasons'] or cell['job_log_scans_unavailable'] or unselected)
    result['refusals_found'] = sum(cell['refusals_found'] for cell in cells)
    result['fixture_rate_limit_lines_found'] = sum(cell['fixture_rate_limit_lines_found'] for cell in cells)
    result['observed_result'] = observed_result(
        result['refusals_found'] + result['job_log_scan_refusals'],
        result['unknown_by_reason'] or result['unknown_reasons'] or result['job_log_scans_unavailable'] or unselected)


def capture(end, stored=None):
    initialize()
    rows, pending, failed_at = {}, [], {}
    carried_unknown = None
    if stored is None:
        result = base.actions_result()
        result.pop('charged_request_cap_per_utc_hour')
        rows, errors, private_count = event_inputs(end)
        result['private_project_repositories']['repository_count'] = private_count
        pending = candidates(end, result, rows, errors, failed_at)
        observed_repositories = [row['repository'] for source in rows.values() for row in source]
    else:
        result = stored
        observed_repositories = result['repositories']
        carried_unknown = {log['job_url']: log['reason'] for cell in result['repositories'].values()
                           for log in cell['unknown_logs']}
        for cell in result['repositories'].values():
            cell.update(logs_read=0, logs_reused=0, refusals=[], unknown_logs=[])
    result['capture_id'] = uuid4().hex
    result['budget_policy'] = dict(core_requests_used_ceiling=USED_CEILING, reserve_core_requests=SHARED_RESERVE,
                                   source='X-RateLimit headers from log API responses', max_parallel_api_requests=1,
                                   paced_installation=PACED_INSTALLATION, max_requests_per_utc_hour=HOURLY_REQUEST_CAP)
    with closing(ledger()) as db:
        pending = remember_jobs(db, end, pending, failed_at, result)
        # A later pass of the hour can fail to read the projections; the repositories this pass saw stay known.
        seen = sorted({repo.casefold() for repo in observed_repositories})
        with db:
            db.executemany('INSERT OR IGNORE INTO observed_repositories (report_hour, repository) VALUES (?, ?)',
                           [(base.iso(end), repo) for repo in seen])
        repositories = known_repositories(db, observed_repositories)
        result['deferred_job_logs'] = collect_logs(db, end, pending, result, repositories, carried_unknown)
        counts = db.execute('SELECT installation, count(*) FROM ('
                            'SELECT installation, report_hour FROM requests UNION ALL '
                            'SELECT installation, report_hour FROM collector_requests) '
                            'WHERE report_hour=? GROUP BY installation', (base.iso(end),)).fetchall()
        result['charged_requests_by_installation'] = {str(i): count for i, count in counts}
        result['charged_requests'] = sum(count for _, count in counts)
        result['installation_budget_readings'] = {str(i): json.loads(receipt) for i, receipt in
                                                  db.execute('SELECT installation, receipt FROM installation_budget')}
    settle_no_log_jobs(result)
    cells = result['repositories'].values()
    result['failed_jobs_seen'] = len(pending)
    result['jobs_with_log'] = len(pending) - result['no_log_jobs']
    result['logs_read'] = sum(cell['logs_read'] for cell in cells)
    result['logs_reused'] = sum(cell['logs_reused'] for cell in cells)
    result['job_log_scans_unavailable'] = sum(cell['job_log_scans_unavailable'] for cell in cells)
    result['job_log_scan_refusals'] = sum(cell['job_log_scan_refusals'] for cell in cells)
    result['unknown_by_reason'] = dict(Counter(log['reason'] for cell in cells for log in cell['unknown_logs']))
    result['identifiable_job_log_coverage_percent'] = (
        round(100 * result['logs_read'] / result['jobs_with_log'], 2) if result['jobs_with_log'] else 'UNKNOWN')
    summarize_refusals(result)
    # A pass that read the projections and found the workflow-job projection behind carries the wait's end; the watch
    # reads it again. A replay of a stored pass reads no projection and keeps the stored pass's end.
    if stored is None and workflow_projection_behind(result, end):
        result['projection_wait_until_utc'] = base.iso(end + PROJECTION_WAIT)
    elif stored is None:
        result.pop('projection_wait_until_utc', None)
    return result


def workflow_projection_behind(result, end):
    """The workflow-job projection has no receipt in the hour after the hour end: it was unread, holds no event of that
    hour, or lags. A receipt in that hour of any job shows the projection passed the hour end; a later receipt of a job
    of the hour does not."""
    receipt = result['sources'].get('workflow_job_completions', {}).get('receipt_after_hour_end_utc')
    return receipt is None or not end <= dt.datetime.fromisoformat(receipt) < end + base.HOUR


def low_coverage(result):
    """Whether under 90% of the failed jobs that have a log were read."""
    failed, read = result['failed_jobs_seen'] - result.get('no_log_jobs', 0), result['logs_read']
    return failed > 0 and 100 * read < 90 * failed


def is_exception(result):
    return (result['refusals_found'] > 0 or result.get('job_log_scan_refusals', 0) > 0
            or result.get('job_log_scans_unavailable', 0) > 0 or low_coverage(result))


def write_json(path, data):
    with tempfile.NamedTemporaryFile(mode='w', encoding='utf-8', prefix=f'.{path.name}.', dir=path.parent,
                                     delete=False) as out:
        out.write(json.dumps(data, indent=2) + '\n')
        out.flush()
        Path(out.name).replace(path)


def store_hour(end, phase, stored=None):
    slot = ROOT / 'hourly' / end.strftime('%Y%m%dT%H%MZ')
    slot.mkdir(parents=True, exist_ok=True)
    projection_read_started = (stored['projection_read_started_at_utc'] if stored is not None
                               else base.iso(clock_utc()))
    result = capture(end, stored)
    result['projection_read_started_at_utc'] = projection_read_started
    result['read_at_utc'] = base.iso(clock_utc())
    own_report = slot / 'actions-report.json'
    write_json(own_report, dict(hour_end_utc=base.iso(end), phase=phase, actions_job_tokens=result))
    consolidate(slot)
    return slot, result


def consolidate(slot):
    own_file = slot / 'actions-report.json'
    report_file = slot / 'report.json'
    if not own_file.exists() or not report_file.exists():
        return False
    own = json.loads(own_file.read_text())
    report = json.loads(report_file.read_text())
    if own['hour_end_utc'] != report['hour_end_utc']:
        raise ValueError('Dispatch report and Actions report cover different hours')
    before = slot / 'report.before-core-ceiling.json'
    if not before.exists():
        os.link(report_file, before)
    if report.get('actions_job_tokens') == own['actions_job_tokens']:
        return True
    report['actions_job_tokens'] = own['actions_job_tokens']
    write_json(report_file, report)
    return True


def notified_refusals(notified):
    if 'refusals_found' in notified:
        return notified['refusals_found']
    try:
        payload = json.loads(notified.get('receipt', '')).get('payload', '')
    except (AttributeError, TypeError, ValueError):
        return None
    match = re.search(r'\b(\d+) refusal lines?\.', payload)
    return int(match[1]) if match else None


NOTICE_COUNTS = ('refusals_found', 'job_log_scan_refusals', 'job_log_scans_unavailable')


def notify_exception(slot, recipient, evidence_prefix):
    path = slot / 'actions-report.json'
    stamped = slot / 'actions-notified.json'
    notified = json.loads(stamped.read_text()) if stamped.exists() else None
    report = json.loads(path.read_text())
    if report['phase'] != 'final':
        return
    result = report['actions_job_tokens']
    if not is_exception(result):
        return
    counts = {name: result.get(name, 0) for name in NOTICE_COUNTS}
    low = low_coverage(result)
    # Coverage can fall after a notice, as when a later pass loses the evidence that a job ran no step. A stamp from
    # before the stamp recorded low coverage does not say it was told, so that shortfall is told once more.
    told_low = notified is not None and notified.get('low_coverage') is True
    told = dict.fromkeys(NOTICE_COUNTS, 0)
    suffix = ''
    if notified is not None:
        # A notice from before the scan counts existed told none of them.
        told = {name: notified.get(name, 0) for name in NOTICE_COUNTS}
        told['refusals_found'] = notified_refusals(notified)
        breach = low and not told_low
        if not breach and not any(told[name] is not None and counts[name] > told[name] for name in NOTICE_COUNTS):
            return
        suffix = (f"-{counts['refusals_found']}-refusal-lines-{counts['job_log_scan_refusals']}-records"
                  f"-{counts['job_log_scans_unavailable']}-unscanned" + ('-low-coverage' if breach else ''))
    destination = f'{evidence_prefix.rstrip("/")}/{slot.name}-actions-report{suffix}.json'
    upload = subprocess.run(['gcloud', 'storage', 'cp', '--no-clobber', str(path), destination],
                            capture_output=True, text=True, timeout=60)
    if upload.returncode:
        raise RuntimeError(f'Actions exception report upload exited {upload.returncode}')
    failed, read, no_log = result['failed_jobs_seen'], result['logs_read'], result.get('no_log_jobs', 0)
    link = destination.replace('gs://', 'https://storage.cloud.google.com/', 1)
    message = (f"Actions hour ending {report['hour_end_utc']}: {result['observed_result']}. "
               f"Read {read} of {failed - no_log} identifiable failed-job logs "
               f"({result['identifiable_job_log_coverage_percent']}%). "
               + (f"{no_log} failed jobs ran no step and have no log. " if no_log else '')
               + (f"The no-log check failed ({result['no_log_check_error']}), so its API 404s stay unread. "
                  if result.get('no_log_check_error') else '')
               + f"{counts['refusals_found']} refusal lines. "
               f"{counts['job_log_scan_refusals']} structured refusal records. "
               f"{counts['job_log_scans_unavailable']} job-log scans unavailable. "
               f"{result['charged_requests']} charged requests. Report {link}\n")
    sent = subprocess.run(['envoy', 'send', '--message-file', '-', recipient],
                          input=message, capture_output=True, text=True, timeout=30)
    if sent.returncode:
        raise RuntimeError(f'Actions exception notification exited {sent.returncode}')
    # The stamp keeps the highest count of each kind sent for the hour, and whether low coverage was told, so only a
    # rise above a count or a first low coverage sends again.
    write_json(stamped, dict(sent_at_utc=base.iso(clock_utc()), report=destination, receipt=sent.stdout.strip(),
                             low_coverage=low or told_low,
                             **{name: max(counts[name], told[name] or 0) for name in NOTICE_COUNTS}))


def finish_slot(slot, recipient, prefix):
    if not consolidate(slot):
        print(f'{slot.name} Actions consolidation pending the Dispatch report', flush=True)
        return False
    if recipient:
        notify_exception(slot, recipient, prefix)
    report = json.loads((slot / 'actions-report.json').read_text())
    result = report['actions_job_tokens']
    capture_id = result.get('capture_id')
    if report['phase'] == 'final' and result.get('deferred_job_logs') == 0 and capture_id:
        with closing(ledger()) as db, db:
            db.execute('DELETE FROM deferred_reports WHERE report_hour=? AND capture_id=?',
                       (report['hour_end_utc'], capture_id))
    return True


def deliver_waiting(slot, recipient, prefix):
    """Deliver a pass the wait reads again, and say whether it went out. A failure leaves the pass as written, and the
    wait tries its delivery again before the next read."""
    try:
        return finish_slot(slot, recipient, prefix)
    except base.READ_ERRORS + (sqlite3.Error,) as exc:
        print(f'{slot.name} Actions report delivery pending ({type(exc).__name__}): {exc}', flush=True)
        return False


def resume_deferred(before, recipient, prefix):
    with closing(ledger()) as db:
        hours = db.execute('SELECT report_hour, capture_id FROM deferred_reports WHERE report_hour<? ORDER BY report_hour',
                           (base.iso(before),)).fetchall()
    for hour, queued_capture in hours:
        end = dt.datetime.fromisoformat(hour)
        slot = ROOT / 'hourly' / end.strftime('%Y%m%dT%H%MZ')
        path = slot / 'actions-report.json'
        report = json.loads(path.read_text()) if path.exists() else None
        if report is None or report['phase'] != 'final':
            slot = run_hour(end, on_wait=lambda waiting: deliver_waiting(waiting, recipient, prefix))
            finish_slot(slot, recipient, prefix)
            continue
        finish_slot(slot, recipient, prefix)
        stored = report['actions_job_tokens']
        if stored.get('deferred_job_logs') == 0 and queued_capture and queued_capture == stored.get('capture_id'):
            continue
        now = clock_utc()
        with closing(ledger()) as db:
            if near_rollover(now) or target_hourly_requests(db, now) >= HOURLY_REQUEST_CAP:
                continue
            budget = installation_budget(db, PACED_INSTALLATION)
            if budget and budget['reason'] and dt.datetime.fromisoformat(budget['reset_utc']) > now:
                continue
        slot, result = store_hour(end, 'final', stored)
        print_result(end, result)
        finish_slot(slot, recipient, prefix)


def next_reread(result):
    """When the wait reads the hour again: ten minutes after the pass, or None when that is after the wait ends."""
    until = result.get('projection_wait_until_utc')
    if not until:
        return None
    read_at = result.get('read_at_utc')
    at = dt.datetime.fromisoformat(read_at) + PROJECTION_RECHECK if read_at else clock_utc()
    return at if at <= dt.datetime.fromisoformat(until) else None


def run_hour(end, refresh=False, on_wait=None):
    slot = ROOT / 'hourly' / end.strftime('%Y%m%dT%H%MZ')
    path = slot / 'actions-report.json'
    previous = json.loads(path.read_text()) if path.exists() else None
    due = end + PROJECTION_ALLOWANCE
    projection_read_started = (previous or {}).get('actions_job_tokens', {}).get('projection_read_started_at_utc')
    if (previous and previous['phase'] == 'final' and not refresh and projection_read_started
            and dt.datetime.fromisoformat(projection_read_started) >= due):
        # A restart resumes the hour's wait from its saved final pass, with the same delivery, due time and end.
        result = previous['actions_job_tokens']
    else:
        if clock_utc() < due and (previous is None or refresh):
            slot, result = store_hour(end, 'initial')
            print_result(end, result)
        print(f'Actions collector will re-read the event projections after {base.iso(due)} for {base.iso(end)}',
              flush=True)
        time.sleep(max(0, (due - clock_utc()).total_seconds()))
        slot, result = store_hour(end, 'final')
        print_result(end, result)
    while not refresh and (at := next_reread(result)) is not None:
        until = dt.datetime.fromisoformat(result['projection_wait_until_utc'])
        # The pass's report and notice go out before the next read; the stamp lets a later pass notify only when a
        # count rises. While the delivery is pending (no Dispatch report yet, or a failed upload or send), the pass
        # stays as written and its delivery is tried again at each recheck: no read replaces it, and none starts
        # after the wait ends.
        while on_wait is not None and not on_wait(slot):
            retry = clock_utc() + PROJECTION_RECHECK
            if retry > until:
                return slot
            print(f'{base.iso(end)} Actions report delivery pending; trying it again at {base.iso(retry)}', flush=True)
            time.sleep(max(0, (retry - clock_utc()).total_seconds()))
        print(f'{base.iso(end)} workflow-job projection is behind the hour end; reading again at {base.iso(at)}',
              flush=True)
        time.sleep(max(0, (at - clock_utc()).total_seconds()))
        # A slow delivery, or a restart, can pass the wait's end, after which the wait reads nothing.
        if clock_utc() > until:
            break
        slot, result = store_hour(end, 'final')
        print_result(end, result)
    return slot


def print_result(end, result):
    print(json.dumps(dict(hour_end=base.iso(end), failed=result['failed_jobs_seen'],
                          read=result['logs_read'], charged=result['charged_requests'],
                          refusal_lines=result['refusals_found'], scan_refusals=result['job_log_scan_refusals'],
                          scans_unavailable=result['job_log_scans_unavailable'], observed=result['observed_result'],
                          unknown=result['unknown_by_reason'], no_log=result.get('no_log_jobs', 0),
                          **({'no_log_check_error': result['no_log_check_error']}
                             if result.get('no_log_check_error') else {}))),
          flush=True)


def main():
    global ROOT, SCANNER, PACED_OWNER, PACED_INSTALLATION, HOURLY_REQUEST_CAP, HOURLY_CAP_HOLD, REAL_OWNERS
    parser = argparse.ArgumentParser()
    parser.add_argument('command', choices=['once', 'watch'])
    parser.add_argument('end', type=base.utc_hour)
    parser.add_argument('--state-dir', type=Path, required=True)
    parser.add_argument('--scanner', default='event-jobs')
    parser.add_argument('--broker-profile', required=True)
    parser.add_argument('--broker-reason', default=base.BROKER_REASON)
    parser.add_argument('--paced-owner', required=True)
    parser.add_argument('--paced-installation', required=True, type=int)
    parser.add_argument('--hourly-request-cap', required=True, type=int)
    parser.add_argument('--observed-owner', action='append', default=[])
    parser.add_argument('--publisher-app', action='append', default=[], metavar='ID=NAME')
    parser.add_argument('--recipient')
    parser.add_argument('--evidence-prefix')
    args = parser.parse_args()
    if bool(args.recipient) != bool(args.evidence_prefix):
        parser.error('--recipient and --evidence-prefix are used together')
    if args.paced_installation <= 0:
        parser.error('--paced-installation must be positive')
    if args.hourly_request_cap <= 0:
        parser.error('--hourly-request-cap must be positive')
    if not all(owner.strip() for owner in args.observed_owner):
        parser.error('--observed-owner must name an owner')
    for binding in args.publisher_app:
        app, _, name = binding.partition('=')
        if not app.isdecimal() or not name:
            parser.error('--publisher-app must be ID=NAME')
        APP_NAMES[int(app)] = name
    ROOT = args.state_dir.resolve(strict=True)
    SCANNER = shutil.which(args.scanner)
    if SCANNER is None:
        parser.error(f'--scanner {args.scanner} is not an executable')
    PACED_OWNER = args.paced_owner.casefold()
    PACED_INSTALLATION = args.paced_installation
    HOURLY_REQUEST_CAP = args.hourly_request_cap
    HOURLY_CAP_HOLD = f'installation {PACED_INSTALLATION} reached the {HOURLY_REQUEST_CAP}-request UTC hourly cap'
    REAL_OWNERS = set(args.observed_owner)
    base.BROKER_PROFILE = args.broker_profile
    base.BROKER_REASON = args.broker_reason
    end = args.end
    if args.command == 'once' and clock_utc() < end + base.INGESTION_ALLOWANCE:
        parser.error('live reads wait 15 minutes after the hour closes')
    with (ROOT / 'actions-collector.lock').open('r+') as lock:
        fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        uri = (ROOT / 'actions-log-requests.sqlite3').as_uri() + '?mode=rw'
        with closing(sqlite3.connect(uri, uri=True)) as db:
            db.execute('SELECT job_id FROM collector_requests LIMIT 1').fetchone()
        initialize()
        # A run killed during a download left its files in scratch. This run holds the lock, so none is in use.
        sweep_scratch()
        while True:
            due = end + base.INGESTION_ALLOWANCE
            now = clock_utc()
            print(f'Actions collector scheduled {base.iso(due)} for hour ending {base.iso(end)}', flush=True)
            time.sleep(max(0, (due - now).total_seconds()))
            previous = ROOT / 'hourly' / (end - base.HOUR).strftime('%Y%m%dT%H%MZ')
            try:
                if (previous / 'actions-report.json').exists():
                    finish_slot(previous, args.recipient, args.evidence_prefix)
            except base.READ_ERRORS as exc:
                print(f'Previous Actions report delivery pending ({type(exc).__name__}): {exc}', flush=True)
            if args.command == 'watch':
                try:
                    resume_deferred(end, args.recipient, args.evidence_prefix)
                except base.READ_ERRORS + (sqlite3.Error,) as exc:
                    print(f'Deferred Actions reads pending ({type(exc).__name__}): {exc}', flush=True)
            slot = ROOT / 'hourly' / end.strftime('%Y%m%dT%H%MZ')
            try:
                slot = run_hour(end, refresh=args.command == 'once', on_wait=lambda slot: deliver_waiting(
                    slot, args.recipient, args.evidence_prefix))
                merged = finish_slot(slot, args.recipient, args.evidence_prefix)
                if args.command == 'once' and not merged:
                    return 1
            except base.READ_ERRORS + (sqlite3.Error,) as exc:
                print(f'{base.iso(end)} Actions collector UNKNOWN ({type(exc).__name__}): {exc}', flush=True)
                if args.command == 'once':
                    raise
            if args.command == 'once':
                return
            end += base.HOUR


def stop(signum, frame):
    # A stop request unwinds like an error: running downloads finish, remove their scratch files and leave their
    # outcomes in the ledger. A second request waits with the first, so the lock stays held until they finish.
    signal.signal(signum, signal.SIG_IGN)
    sys.exit(128 + signum)


if __name__ == '__main__':
    signal.signal(signal.SIGTERM, stop)
    raise SystemExit(main())
