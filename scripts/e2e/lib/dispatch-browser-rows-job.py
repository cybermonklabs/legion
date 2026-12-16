"""The program a Job of scripts/e2e/dispatch-browser-rows-job.sh runs inside the worker image.

It fetches one commit of a public GitHub repository, merges a second commit into it where the
harness names one, and builds Dispatch's web client, its contracts and the dispatch-e2e server
from that tree. Where the harness names a control commit, it also builds that commit's web
client, to serve as a negative control. Then it starts a PostgreSQL of its own, installs
Playwright's Chromium, and runs each row the harness names, one spec file at a time with
--workers=1 and --retries=0, each on a database of its own. A row of `expect: pass` holds when
Playwright exits 0 with at least one test passed and none failed. A row of `expect: fail`, a
negative control, names a grep and a fail_at, and holds only on the failure fail_at names:
Playwright exits 1 with at least one test failed, the first error of each failed test's report is
an assertion's (`expect(`) whose message's first line or whose stack's first frame under e2e/
fail_at matches, and no test was interrupted, skipped or did not run. So a spec or grep that
matches no test, a server start that fails, a fixture or hook that throws rather than asserts, and
an assertion of the test's setup before the one fail_at names hold no row. Each row's result
names its failed tests.

The Job holds no checkout, so the harness writes this file into the Job's command. Everything it
reads comes from the environment the harness sets:

  DBR_REPO            <owner>/<name> of a public GitHub repository
  DBR_COMMIT          the 40-character commit to build
  DBR_MERGE_WITH      a commit to merge into DBR_COMMIT before building, or empty
  DBR_CONTROL_COMMIT  a commit whose web client the rows with client "control" are served, or empty
  DBR_ROWS            a JSON array of rows: {label, spec, project, grep, client, expect, fail_at}
  DBR_BUCKET          the Cloud Storage bucket the results go to
  DBR_OBJECT_PREFIX   the object prefix under that bucket; the Job writes <prefix>/<job>/...
  DBR_JOB             the Job's name, from the downward API

It writes <prefix>/<job>/results.json after every step and once more at its end, with
`complete: true`, and <prefix>/<job>/logs.tar.gz with every step's log. Its last line on stdout is
`JOB-RESULT pass` or `JOB-RESULT fail`. It exits 0 once it reached a verdict, pass or fail, and
published its logs, so the Job completes, and 1 when it reached none or its logs could not be
published, on which the Job's pod failure policy fails the Job; results.json then carries
`failure` and no `verdict`.

It writes Cloud Storage at https://storage.googleapis.com, with the token the metadata server
gives the Job's pod (at GCE_METADATA_HOST where that is set). Its run is under
`if __name__ == '__main__'`, so a test can load this file as a module and call row_verdict, and the
harness loads it to print results.json through `escape`.
"""

import hashlib, json, os, re, resource, shlex, shutil, subprocess, sys, tarfile, threading, time, urllib.error, urllib.parse, urllib.request
from pathlib import Path

work = Path('/work')
logs = work / 'logs'


def token():
    url = ('http://' + os.environ.get('GCE_METADATA_HOST', 'metadata.google.internal')
           + '/computeMetadata/v1/instance/service-accounts/default/token')
    request = urllib.request.Request(url, headers={'Metadata-Flavor': 'Google'})
    with urllib.request.urlopen(request, timeout=20) as response:
        return json.load(response)['access_token']


def upload(name, data, content_type):
    url = ('https://storage.googleapis.com/upload/storage/v1/b/' + bucket + '/o?'
           + urllib.parse.urlencode({'uploadType': 'media', 'name': name}))
    for attempt in range(6):
        request = urllib.request.Request(url, data=data, method='POST', headers={
            'Authorization': 'Bearer ' + token(), 'Content-Type': content_type})
        try:
            with urllib.request.urlopen(request, timeout=300) as response:
                answer = json.load(response)
            return {'name': answer['name'], 'generation': answer['generation'], 'size': answer['size']}
        except urllib.error.HTTPError as error:
            if error.code not in (429, 503) or attempt == 5:
                raise
            time.sleep(min(30, 2 ** attempt))


def persist():
    data = json.dumps(state, indent=2).encode()
    (logs / 'results.json').write_bytes(data)
    upload(output + '/results.json', data, 'application/json')


def run(name, command, cwd, env=None, ok=(0,)):
    entry = {'name': name, 'command': shlex.join(command), 'cwd': str(cwd), 'exit': None, 'start': time.time()}
    state['commands'].append(entry)
    persist()
    print('RUN ' + name + ': ' + entry['command'], flush=True)
    with (logs / (name + '.log')).open('w') as log:
        child = subprocess.Popen(command, cwd=cwd, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True, env=env)
        for line in child.stdout:
            log.write(line)
            log.flush()
        result = child.wait()
    entry['exit'] = result
    entry['seconds'] = round(time.time() - entry['start'])
    persist()
    print('EXIT ' + name + ': ' + str(result) + ' (' + str(entry['seconds']) + ' s)', flush=True)
    if result not in ok:
        raise RuntimeError(name + ' exited ' + str(result))
    return result


def git_out(*args, cwd):
    return subprocess.run(['git', *args], cwd=cwd, check=True, capture_output=True, text=True).stdout.strip()


# What the Job uses: sampled every 2 s, and read once at the end.
usage = {'samples': 0, 'meminfo_used_max_bytes': 0, 'rss_sum_max_bytes': 0, 'cgroup_memory_current_max_bytes': 0,
         'cpu_busy_max_10s': 0.0}


def read_text(path):
    try:
        return Path(path).read_text()
    except OSError:
        return None


def meminfo_used():
    text = read_text('/proc/meminfo')
    if text is None:
        return 0
    fields = dict(re.findall(r'^(\w+):\s+(\d+) kB', text, re.M))
    return (int(fields.get('MemTotal', 0)) - int(fields.get('MemAvailable', 0))) * 1024


def rss_sum():
    total = 0
    for status in Path('/proc').glob('[0-9]*/status'):
        text = read_text(status)
        if text:
            found = re.search(r'^VmRSS:\s+(\d+) kB', text, re.M)
            if found:
                total += int(found.group(1)) * 1024
    return total


def cpu_busy_jiffies():
    text = read_text('/proc/stat')
    if not text:
        return None
    values = [int(v) for v in text.splitlines()[0].split()[1:]]
    idle = values[3] + (values[4] if len(values) > 4 else 0)
    return sum(values) - idle


def cgroup_current():
    for path in ['/sys/fs/cgroup/memory.current', '/sys/fs/cgroup/memory/memory.usage_in_bytes']:
        text = read_text(path)
        if text and text.strip().isdigit():
            return int(text.strip())
    return 0


def sampler():
    hz = os.sysconf('SC_CLK_TCK')
    window = []
    while True:
        busy = cpu_busy_jiffies()
        now = time.time()
        if busy is not None:
            window.append((now, busy))
            window[:] = [w for w in window if now - w[0] <= 10.5]
            if len(window) > 1 and window[-1][0] - window[0][0] >= 9:
                rate = (window[-1][1] - window[0][1]) / hz / (window[-1][0] - window[0][0])
                usage['cpu_busy_max_10s'] = max(usage['cpu_busy_max_10s'], round(rate, 2))
        usage['meminfo_used_max_bytes'] = max(usage['meminfo_used_max_bytes'], meminfo_used())
        usage['rss_sum_max_bytes'] = max(usage['rss_sum_max_bytes'], rss_sum())
        usage['cgroup_memory_current_max_bytes'] = max(usage['cgroup_memory_current_max_bytes'], cgroup_current())
        usage['samples'] += 1
        time.sleep(2)


def resources():
    hz = os.sysconf('SC_CLK_TCK')
    wall = time.time() - started
    children = resource.getrusage(resource.RUSAGE_CHILDREN)
    end_busy = cpu_busy_jiffies()
    found = {
        'wall_seconds': round(wall, 1),
        'children_cpu_seconds': round(children.ru_utime + children.ru_stime, 1),
        'children_cpu_average': round((children.ru_utime + children.ru_stime) / wall, 2) if wall else None,
        'children_maxrss_bytes': children.ru_maxrss * 1024,
        'proc_stat_cpu_average': round((end_busy - start_busy) / hz / wall, 2) if wall and end_busy is not None and start_busy is not None else None,
        **usage,
    }
    for path in ['/sys/fs/cgroup/memory.peak', '/sys/fs/cgroup/cpu.stat', '/sys/fs/cgroup/memory.max', '/sys/fs/cgroup/cpu.max',
                 '/sys/fs/cgroup/memory/memory.max_usage_in_bytes', '/sys/fs/cgroup/memory/memory.limit_in_bytes',
                 '/sys/fs/cgroup/cpuacct/cpuacct.usage', '/sys/fs/cgroup/cpu/cpu.cfs_quota_us']:
        text = read_text(path)
        found[path] = text.strip() if text is not None else 'unreadable'
    return found


def publish(archive_name, members):
    archive = work / archive_name
    with tarfile.open(archive, 'w:gz') as target:
        for path, arcname in members:
            if path.exists():
                target.add(path, arcname=arcname)
    data = archive.read_bytes()
    digest = hashlib.sha256(data).hexdigest()
    result = upload(output + '/' + archive_name, data, 'application/gzip')
    archive.unlink()
    return {**result, 'sha256': digest}


def common_env():
    for directory in ['tmp', 'home', 'cache/bun', 'cache/go', 'cache/mod']:
        (work / directory).mkdir(parents=True, exist_ok=True)
    os.environ.update({
        'TMPDIR': str(work / 'tmp'), 'HOME': str(work / 'home'), 'BUN_INSTALL_CACHE_DIR': str(work / 'cache/bun'),
        'GOCACHE': str(work / 'cache/go'), 'GOMODCACHE': str(work / 'cache/mod'), 'CGO_ENABLED': '0', 'CI': '1',
        'GOMAXPROCS': '2', 'GOFLAGS': '-p=2', 'NODE_OPTIONS': '--max-old-space-size=4096',
        'GIT_TERMINAL_PROMPT': '0',
    })


def fetch_source(head):
    """Fetch DBR_COMMIT (and DBR_MERGE_WITH) from GitHub without their blobs, deepening the history
    until the two share an ancestor, check DBR_COMMIT out and merge DBR_MERGE_WITH into it."""
    head.mkdir(parents=True)
    run('git-init', ['git', 'init', '--quiet', str(head)], work)
    run('git-remote', ['git', 'remote', 'add', 'origin', 'https://github.com/' + repo + '.git'], head)
    # A partial clone: commits and trees now, each blob when a checkout or the merge reads it.
    run('git-promisor', ['git', 'config', 'remote.origin.promisor', 'true'], head)
    run('git-filter', ['git', 'config', 'remote.origin.partialclonefilter', 'blob:none'], head)
    wanted = [commit] + ([merge_with] if merge_with else [])
    run('fetch', ['git', 'fetch', '--quiet', '--filter=blob:none', '--depth=200', 'origin', *wanted], head)
    if merge_with:
        for attempt in range(10):
            if subprocess.run(['git', 'merge-base', commit, merge_with], cwd=head, capture_output=True).returncode == 0:
                break
            run('deepen-' + str(attempt + 1), ['git', 'fetch', '--quiet', '--filter=blob:none', '--deepen=1000', 'origin', *wanted], head)
        else:
            raise RuntimeError('no common ancestor of ' + commit + ' and ' + merge_with + ' within the fetched history')
    run('checkout', ['git', 'checkout', '--quiet', '--detach', commit], head)
    if git_out('rev-parse', 'HEAD', cwd=head) != commit:
        raise RuntimeError('checkout mismatch')
    if merge_with:
        run('merge', ['git', '-c', 'user.name=dispatch-browser-rows', '-c', 'user.email=dispatch-browser-rows@localhost',
                      'merge', '--no-edit', '--quiet', merge_with], head)
    state['tested_commit'] = git_out('rev-parse', 'HEAD', cwd=head)
    state['tested_tree'] = git_out('rev-parse', 'HEAD^{tree}', cwd=head)
    print('TESTED ' + json.dumps({'commit': state['tested_commit'], 'tree': state['tested_tree']}), flush=True)
    persist()


def build_client(tree, name):
    dispatch = tree / 'packages/dispatch'
    run('install-' + name, ['bun', 'install', '--frozen-lockfile'], tree)
    run('contracts-' + name, ['bun', 'run', 'build:contracts'], dispatch)
    run('web-build-' + name, ['bun', 'run', 'build:web'], dispatch)
    return dispatch / 'web/dist'


def entry_bundle(dist):
    match = re.search(r'assets/(index-[^"]+\.js)', (dist / 'index.html').read_text())
    return match.group(1) if match else None


def postgres_bin():
    found = sorted(Path('/usr/lib/postgresql').glob('*/bin/initdb'), key=lambda path: int(path.parent.parent.name))
    if not found:
        raise RuntimeError('the image holds no /usr/lib/postgresql/<version>/bin/initdb')
    return found[-1].parent


# What Playwright's line reporter prints, as Playwright 1.64.1 writes it (the playwright package's
# lib/runner/index.js: LineReporter, and TerminalReporter's summary and failure reports). It writes
# the cursor-up and erase-line pair `ESC[1A ESC[2K` before each line it rewrites, the summary's
# first line among them, and its colours under FORCE_COLOR or on a terminal. A test's title and
# what a test prints are the tested commit's, and so is results.json, since that commit's code runs
# in the Job's pod: an OSC there, such as OSC 52, which writes the clipboard, acts on the terminal
# that shows it. So the verdict reads, and the harness prints, the text without CSI and OSC
# sequences, each in its 7-bit and its 8-bit form, and without any other control character but a
# tab and a line feed, so that no other sequence can start.
escape = re.compile(r'(?:\x1b\[|\x9b)[0-?]*[ -/]*[@-~]|(?:\x1b\]|\x9d)[^\x07\x1b\x9c\n]*(?:\x07|\x1b\\|\x9c)?'
                    r'|[\x00-\x08\x0b-\x1f\x7f-\x9f]')
# The summary it prints last: a line `  <count> <kind>` at two spaces for each kind of outcome,
# `passed` followed by the run's duration in parentheses, and under `failed`, `interrupted` and
# `flaky` each such test's title at four spaces, padded with a rule of U+2500 to 100 columns.
summary_line = re.compile(r'  (\d+) (passed|failed|interrupted|flaky|skipped|did not run)(?: \(\S+\))?')
# The report it prints as a test fails: `  <n>) <title>`, padded with the rule, where the title
# goes on with ` <U+203A> <step>` when the error was inside a test.step, then each of the test's
# errors in turn, every line at four spaces or more. An error opens with its message. An
# assertion's message opens with the matcher's line `expect(<receiver>).<matcher>(...)` after
# `Error: `, or, where the assertion names a message of its own, with `Error: <message>`, a blank
# line and the matcher's line. A fixture or a hook that throws opens its message with its own
# words, a timeout with `Test timeout of`, and a test the run stopped with `Test was interrupted.`
# The code the report quotes follows the message, `> 23 |`, `  22 |` and the caret's `     |`,
# after `   at <file>:<line>` where that file is not the test's, and then the error's stack, a
# frame to a line, `    at <file>:<line>:<column>` or `    at <function> (<file>:<line>:<column>)`.
report_header = re.compile(r'  \d+\) (.*)')
matcher_line = re.compile(r'(?:Error: )?expect\(')
quoted_line = re.compile(r'[> ] *\d* \||   at \S+:\d+$')
stack_line = re.compile(r'    at ')
e2e_frame = re.compile(r'    at (?:.* \()?(?:.*/)?(e2e/[^\s():]+:\d+:\d+)\)?')


def title_of(line):
    """A test's title from its summary or report line: the line without its indent or rule."""
    return re.sub(r'\s*\u2500*$', '', line.strip())


def first_error(errors):
    """The first error of a failed test, from the lines ERRORS of its report under the header:
    (whether it is an assertion's, its message's first line, and its stack's first frame in a file
    under e2e/ as `e2e/<path>:<line>:<column>`, or '')."""
    lines = [error[4:] for error in errors]
    start = next((index for index, line in enumerate(lines) if line.strip()), len(lines))
    end = start
    while end < len(lines) and not quoted_line.match(lines[end]) and not stack_line.match(lines[end]):
        end += 1
    message = lines[start:end] or ['']
    while end < len(lines) and (not lines[end].strip() or quoted_line.match(lines[end])):
        end += 1
    frames = []
    while end < len(lines) and stack_line.match(lines[end]):
        frames.append(lines[end])
        end += 1
    frame = next((found.group(1) for found in map(e2e_frame.fullmatch, frames) if found), '')
    named = message.index('') + 1 if '' in message else len(message)
    asserted = bool(matcher_line.match(message[0])) or (
        message[0].startswith('Error: ') and named < len(message) and message[named].startswith('expect('))
    return asserted, message[0], frame


def row_verdict(row, code, log_text):
    """Whether ROW held, from Playwright's exit status CODE and its line reporter's output
    LOG_TEXT: {'held', 'totals', 'failed_tests'}, where totals are the summary's (count, kind)
    pairs and failed_tests the titles of the tests it lists as failed.

    An expect-pass row holds on exit 0 with at least one test passed and none failed. An
    expect-fail row holds only on the failure its grep and its fail_at name: exit 1 with at least
    one test failed, the first error of each failed test an assertion's whose message's first line
    or whose stack's first frame under e2e/ fail_at, a Python regular expression, matches, and no
    test interrupted, skipped or left unrun. So no row holds where no test ran: Playwright exits 1
    on `No tests found` with no summary, and a server start that fails fails no test or leaves
    tests unrun. Nor does a control whose failed test's first error is no assertion, as that of a
    fixture or a hook that threw is not, or is an assertion before the one fail_at names, such as
    the setup's check that a box is visible, which a client from before that box fails first."""
    lines = escape.sub('', log_text).splitlines()
    totals, counts, listed, reports = [], {}, {}, []
    for index, line in enumerate(lines):
        summary = summary_line.fullmatch(line)
        if summary:
            count, kind = summary.groups()
            totals.append((count, kind))
            counts[kind] = counts.get(kind, 0) + int(count)
            for title in lines[index + 1:]:
                if not title.startswith('    '):
                    break
                listed.setdefault(kind, []).append(title_of(title))
        report = report_header.fullmatch(line)
        if report:
            errors = []
            for error in lines[index + 1:]:
                if error and not error.startswith('    '):
                    break
                errors.append(error)
            reports.append((title_of(report.group(1)), first_error(errors)))
    failed_tests = listed.get('failed', [])

    def failed_at(title):
        # A report's title is the summary's, or the summary's with ` <U+203A> <step>` after it.
        found = [error for report, error in reports if report == title or report.startswith(title + ' \u203a ')]
        return bool(found) and all(
            asserted and (re.search(row['fail_at'], message) or (frame and re.search(row['fail_at'], frame)))
            for asserted, message, frame in found)

    if row['expect'] == 'pass':
        held = code == 0 and counts.get('passed', 0) > 0 and counts.get('failed', 0) == 0
    else:
        held = (bool(row.get('grep')) and bool(row.get('fail_at')) and code == 1 and counts.get('failed', 0) > 0
                and len(failed_tests) == counts['failed'] and all(map(failed_at, failed_tests))
                and not any(counts.get(kind, 0) for kind in ('interrupted', 'skipped', 'did not run')))
    return {'held': held, 'totals': totals, 'failed_tests': failed_tests}


if __name__ == '__main__':
    logs.mkdir(parents=True, exist_ok=True)
    repo = os.environ['DBR_REPO']
    commit = os.environ['DBR_COMMIT']
    merge_with = os.environ.get('DBR_MERGE_WITH', '')
    control_commit = os.environ.get('DBR_CONTROL_COMMIT', '')
    rows = json.loads(os.environ['DBR_ROWS'])
    bucket = os.environ['DBR_BUCKET']
    output = os.environ['DBR_OBJECT_PREFIX'].rstrip('/') + '/' + os.environ['DBR_JOB']
    state = {
        'complete': False, 'repo': repo, 'commit': commit, 'merge_with': merge_with, 'control_commit': control_commit,
        'pod': os.environ.get('HOSTNAME', ''), 'commands': [], 'rows': {},
    }
    started = time.time()
    start_busy = cpu_busy_jiffies()
    threading.Thread(target=sampler, daemon=True).start()

    rc = 1
    try:
        common_env()
        persist()
        head = work / 'head'
        fetch_source(head)
        dispatch = head / 'packages/dispatch'
        dists = {'head': build_client(head, 'head')}
        run('harness-server', ['go', 'build', '-o', './dispatch-e2e', './cmd/dispatch'], head / 'packages/envoy')
        server = head / 'packages/envoy/dispatch-e2e'
        if control_commit:
            control = work / 'control'
            run('fetch-control', ['git', 'fetch', '--quiet', '--filter=blob:none', '--depth=1', 'origin', control_commit], head)
            run('worktree-control', ['git', 'worktree', 'add', '--quiet', '--detach', str(control), control_commit], head)
            built = build_client(control, 'control')
            dists['control'] = dispatch / 'web/dist-control'
            shutil.copytree(built, dists['control'])
        state['entries'] = {name: entry_bundle(dist) for name, dist in dists.items()}
        print('ENTRIES ' + json.dumps(state['entries']), flush=True)
        persist()
        pgbin = postgres_bin()
        run('initdb', [str(pgbin / 'initdb'), '-D', str(work / 'pg'), '--auth=trust', '-U', 'legion_test'], work)
        options = '-p 5433 -k ' + str(work / 'tmp') + ' -c listen_addresses=127.0.0.1'
        # Dispatch's migrations create pg_textsearch, which works only where the server preloads its
        # library (explainMigrateError in packages/envoy/cmd/dispatch/startup_database.go). An image
        # can ship the library without naming it in its postgresql.conf.sample, as worker-lean does.
        if (pgbin.parent / 'lib' / 'pg_textsearch.so').is_file():
            options += ' -c shared_preload_libraries=pg_textsearch'
        else:
            print('POSTGRES ' + str(pgbin.parent) + ' holds no pg_textsearch: a commit whose migrations create it fails every row',
                  flush=True)
        run('pg-start', [str(pgbin / 'pg_ctl'), '-D', str(work / 'pg'), '-l', str(logs / 'postgres.log'), '-w', '-o', options,
                         'start'], work)
        os.environ['PLAYWRIGHT_BROWSERS_PATH'] = str(work / 'ms-playwright')
        run('playwright-install', ['bunx', 'playwright', 'install', 'chromium'], dispatch)
        pg = dict(os.environ, PGHOST='127.0.0.1', PGPORT='5433', PGUSER='legion_test', PGDATABASE='postgres')
        for row in rows:
            label = row['label']
            db = 'rows_' + re.sub(r'[^a-z0-9]', '_', label.lower())
            subprocess.run([str(pgbin / 'createdb'), db], env=pg, check=True)
            env = dict(os.environ, DATABASE_URL='postgres://legion_test@127.0.0.1:5433/' + db, DISPATCH_E2E_SERVER_BIN=str(server),
                       DISPATCH_E2E_SERVER_WEB_DIST=str(dists[row['client']]), NODE_OPTIONS='--max-old-space-size=1536')
            command = ['bunx', 'playwright', 'test', '--config', 'e2e/playwright.config.ts', '--project=' + row['project'], '--workers=1',
                       '--retries=0', 'e2e/' + row['spec'], '--reporter=line', '--output=' + str(work / 'out' / label)]
            if row.get('grep'):
                command += ['--grep', row['grep']]
            code = run('row-' + label, command, dispatch, env, ok=range(0, 256))
            verdict = row_verdict(row, code, (logs / ('row-' + label + '.log')).read_text(errors='replace'))
            state['rows'][label] = {**row, 'exit': code, **verdict}
            print('ROW ' + label + ' exit=' + str(code) + ' expect=' + row['expect'] + ' held=' + str(verdict['held']).lower()
                  + ' ' + json.dumps(verdict['totals']) + ' failed: ' + json.dumps(verdict['failed_tests']), flush=True)
            persist()
            subprocess.run([str(pgbin / 'dropdb'), '--if-exists', db], env=pg)
            subprocess.run([str(pgbin / 'dropdb'), '--if-exists', db + '_broker'], env=pg)
        state['verdict'] = 'pass' if all(entry['held'] for entry in state['rows'].values()) else 'fail'
        rc = 0
    except Exception as error:
        state['failure'] = str(error)
        print('FAILED: ' + str(error), flush=True)
    finally:
        state['resources'] = resources()
        print('RESOURCES ' + json.dumps(state['resources']), flush=True)
        try:
            state['artifact'] = publish('logs.tar.gz', [(logs, 'logs')])
        except Exception as error:
            # A verdict whose logs are not published is no proof: the run reached none.
            rc = 1
            state['failure'] = 'publishing the logs failed: ' + str(error)
            state.pop('verdict', None)
        state['exit'] = rc
        state['complete'] = True
        persist()
        if rc == 0:
            print('JOB-RESULT ' + state['verdict'], flush=True)
    sys.exit(rc)
