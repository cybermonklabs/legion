#!/usr/bin/env bash
# The stored Dispatch file must also run after its three-line download envelope is removed.
if ! command -v bun >/dev/null 2>&1; then
  printf '%s\n' 'result could-not-run exit=2 stage=runtime (bun is required)' >&2
  exit 2
fi
export BUN_RUNTIME_TRANSPILER_CACHE_PATH=0
exec bun - "$0" "$@" <<'PROBE'
import { createHash } from 'node:crypto';
import { access, appendFile, chmod, mkdir, readFile, readdir, realpath, writeFile } from 'node:fs/promises';
import { createRequire } from 'node:module';
import { dirname, join, resolve } from 'node:path';
import { pathToFileURL } from 'node:url';

const usage = `Usage: bash read-production-probe.sh --url URL --merge FULL_SHA --fixtures JSON_FILE --evidence NEW_DIRECTORY
Run from a Legion checkout with its installed Bun workspace dependencies and Playwright Chromium.
Exit: pass 0; failed assertion 1; invalid input or operational failure 2; older deployment 3.
The URL must use HTTPS, except on 127.0.0.0/8, ::1 or localhost.
The evidence directory must be new or empty; this script sets its mode to 0700.
The fixture JSON names reader (the existing browser login), browser_storage_state (an existing
Playwright storageState file, relative to the manifest), and exactly two issues. Each issue has
key, converted (the independently expected boolean), and samples: [{kind,id,ref,words}]. Samples
name current tree nodes and a literal visible phrase, in their expected tree order. ref is the
node's canonical dispatch:// reference. Each issue needs at least one document block sample.
comment: {issue,id,words} and decision: {issue,kind,id,ref,words} both name the second issue.
old_version: {issue:"INFRA-1098",role:"spec",version:183,file,sha256} names independently retained
UTF-8 bytes and their SHA-256, not bytes fetched by this probe. Paths are manifest-relative.
The API credential resolves exactly as dispatch does. Its person must equal reader.
Credentials with a cut, a project, or any project_scope value are refused, including person,
public and none. Browser sign-in must already exist; this script never signs in, refreshes,
or saves that state.
Only evidence files are written: result.json, fixture-manifest.json (no browser state), probe.sh,
health*.json, requests.jsonl, responses/*, assertions.json, old-version-*.md, screenshots/*,
and the browser's temporary files under tmp/. Missing Git history is fetched into git/ here,
never into the checkout. Evidence contains issue content: keep it private, not in the repository.
HTTP mutations, auth actions, event streams and all WebSockets are blocked before the page loads.
No server, database, login, issue, result, comment, upload, or owner switch is created.`;

class Stop extends Error {
  constructor(code, stage) { super(stage); this.code = code; }
}
let evidence;
let stage = 'input';
const result = { exit: 2, verdict: 'could-not-run', stage, production_proof: false, assertions: [], owner_modes: [] };
let requestNumber = 0;
let browser;
let context;
let commitRepository;
function insist(ok, name) {
  result.assertions.push({ assertion: name, passed: Boolean(ok) });
  if (!ok) throw new Stop(1, name);
}
async function save(name, bytes) {
  await writeFile(join(evidence, name), bytes, { mode: 0o600 });
}
async function git(cwd, args) {
  const child = Bun.spawn(['git', '-C', cwd, '-c', 'gc.auto=0', '-c', 'maintenance.auto=false', ...args], {
    env: { ...process.env, GIT_OPTIONAL_LOCKS: '0', GIT_NO_LAZY_FETCH: '1', GIT_TERMINAL_PROMPT: '0' },
    stdin: 'ignore', stdout: 'pipe', stderr: 'pipe',
  });
  const [out, err, code] = await Promise.all([
    new Response(child.stdout).text(), new Response(child.stderr).text(), child.exited,
  ]);
  if (code > 1) await save(`git-${requestNumber++}.log`, err);
  return { code, text: out.trim() };
}
async function ancestry(repository, required, served) {
  stage = 'deployed-commit';
  let source = commitRepository ?? repository;
  const requiredKnown = await git(source, ['cat-file', '-e', `${required}^{commit}`]);
  const servedKnown = await git(source, ['cat-file', '-e', `${served}^{commit}`]);
  const shallow = await git(source, ['rev-parse', '--is-shallow-repository']);
  if (shallow.code !== 0) throw new Stop(2, 'git-repository');
  if (requiredKnown.code !== 0 || servedKnown.code !== 0 || shallow.text === 'true') {
    const objects = await git(repository, ['rev-parse', '--path-format=absolute', '--git-path', 'objects']);
    const remote = await git(repository, ['remote', 'get-url', 'origin']);
    if (objects.code !== 0 || remote.code !== 0) throw new Stop(2, 'git-history');
    source = join(evidence, 'git');
    await mkdir(source, { recursive: true });
    if ((await git(source, ['init', '--bare', '--template='])).code !== 0) throw new Stop(2, 'git-history');
    await writeFile(join(source, 'objects/info/alternates'), `${objects.text}\n`, { mode: 0o600 });
    if (shallow.text === 'true') {
      const path = await git(repository, ['rev-parse', '--path-format=absolute', '--git-path', 'shallow']);
      await save('git/shallow', await readFile(path.text));
    }
    const fetched = await git(source, ['fetch', '--filter=blob:none', '--no-tags', '--no-write-fetch-head',
      ...(shallow.text === 'true' ? ['--unshallow'] : []), '--', remote.text, required, served]);
    if (fetched.code !== 0) throw new Stop(2, 'git-fetch');
    if ((await git(source, ['rev-parse', '--is-shallow-repository'])).text !== 'false') throw new Stop(2, 'git-history');
    for (const sha of [required, served]) {
      if ((await git(source, ['cat-file', '-e', `${sha}^{commit}`])).code !== 0) throw new Stop(2, 'git-history');
    }
  }
  commitRepository = source;
  const contains = await git(source, ['merge-base', '--is-ancestor', required, served]);
  if (contains.code === 0) { insist(true, 'deployed-commit'); return; }
  if (contains.code !== 1) throw new Stop(2, 'git-ancestry');
  const older = await git(source, ['merge-base', '--is-ancestor', served, required]);
  if (older.code !== 0 && older.code !== 1) throw new Stop(2, 'git-ancestry');
  result.assertions.push({ assertion: 'deployed-commit', passed: false, relation: older.code === 0 ? 'ancestor' : 'diverged' });
  throw new Stop(older.code === 0 ? 3 : 1, 'deployed-commit');
}

try {
  const [script, ...args] = Bun.argv.slice(2);
  const options = {};
  for (let i = 0; i < args.length; i += 2) {
    const key = args[i];
    if (!['--url', '--merge', '--fixtures', '--evidence'].includes(key) || key in options ||
        !args[i + 1] || args[i + 1].startsWith('--')) throw new Stop(2, 'arguments');
    options[key] = args[i + 1];
  }
  if (Object.keys(options).length !== 4 || !/^[0-9a-f]{40}$/.test(options['--merge'])) throw new Stop(2, 'arguments');
  const url = new URL(options['--url']);
  const loopback = url.hostname === 'localhost' || url.hostname === '[::1]' ||
    /^127(?:\.[0-9]{1,3}){3}$/.test(url.hostname);
  if (!['http:', 'https:'].includes(url.protocol) || (url.protocol !== 'https:' && !loopback) ||
      url.username || url.password || url.search || url.hash || url.pathname !== '/' || url.port === '0') throw new Stop(2, 'url');
  const fixturePath = resolve(options['--fixtures']);
  const input = JSON.parse(await readFile(fixturePath, 'utf8'));
  const issueKey = /^[A-Z][A-Z0-9]*-[1-9][0-9]*$/;
  const uuid = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/;
  const sampleValid = (sample, key) => sample && ['block', 'ask', 'comment', 'message'].includes(sample.kind) &&
    typeof sample.id === 'string' && sample.id.length > 0 &&
    typeof sample.ref === 'string' && sample.ref.startsWith(`dispatch://${key}/`) &&
    typeof sample.words === 'string' && sample.words.trim().length > 0;
  if (typeof input.reader !== 'string' || !input.reader || input.reader !== input.reader.toLowerCase() ||
      typeof input.browser_storage_state !== 'string' || !input.browser_storage_state ||
      !Array.isArray(input.issues) || input.issues.length !== 2 || input.issues[0].key !== 'INFRA-1098' ||
      input.issues[0].key === input.issues[1].key ||
      !input.issues.every((issue) => issueKey.test(issue.key) && typeof issue.converted === 'boolean' &&
        Array.isArray(issue.samples) && issue.samples.length > 0 &&
        issue.samples.every((sample) => sampleValid(sample, issue.key)) && issue.samples.some((sample) => sample.kind === 'block')) ||
      input.comment?.issue !== input.issues[1].key || !uuid.test(input.comment.id) || !input.comment.words?.trim() ||
      input.decision?.issue !== input.issues[1].key || !sampleValid(input.decision, input.issues[1].key) ||
      input.old_version?.issue !== 'INFRA-1098' || input.old_version.role !== 'spec' || input.old_version.version !== 183 ||
      typeof input.old_version.file !== 'string' || !/^[0-9a-f]{64}$/.test(input.old_version.sha256)) throw new Stop(2, 'fixtures');
  const old = await readFile(resolve(dirname(fixturePath), input.old_version.file));
  if (createHash('sha256').update(old).digest('hex') !== input.old_version.sha256 ||
      !Buffer.from(new TextDecoder('utf-8', { fatal: true }).decode(old)).equals(old)) throw new Stop(2, 'old-version-fixture');
  const storageState = resolve(dirname(fixturePath), input.browser_storage_state);
  await access(storageState);
  const target = resolve(options['--evidence']);
  await mkdir(target, { recursive: true, mode: 0o700 });
  if ((await readdir(target)).length !== 0) throw new Stop(2, 'evidence-not-empty');
  await chmod(target, 0o700);
  evidence = await realpath(target);
  await mkdir(join(evidence, 'responses'));
  await mkdir(join(evidence, 'screenshots'));
  await mkdir(join(evidence, 'tmp'));
  process.env.TMPDIR = join(evidence, 'tmp');
  process.env.TMP = process.env.TMPDIR;
  process.env.TEMP = process.env.TMPDIR;
  result.merge = options['--merge'];
  result.started_at = new Date().toISOString();
  result.fixture_sha256 = createHash('sha256').update(await readFile(fixturePath)).digest('hex');
  const scriptBytes = await readFile(script);
  result.probe_sha256 = createHash('sha256').update(scriptBytes).digest('hex');
  await save('probe.sh', scriptBytes);
  await save('fixture-manifest.json', JSON.stringify({ reader: input.reader, issues: input.issues,
    comment: input.comment, decision: input.decision, old_version: { ...input.old_version, file: undefined } }, null, 2));
  let config;
  async function get(path, name, authenticated = true) {
    const address = new URL(path, url).href;
    const deadline = AbortSignal.timeout(60_000);
    const headers = authenticated ? await config.credential.headers('GET', address, undefined, deadline) : {};
    const response = await fetch(address, { headers: { Accept: 'application/json', ...headers }, signal: deadline, redirect: 'manual' });
    const bytes = Buffer.from(await response.arrayBuffer());
    await save(`responses/${name}`, bytes);
    await appendFile(join(evidence, 'requests.jsonl'), JSON.stringify({ method: 'GET', path, status: response.status, body: `responses/${name}`,
      sha256: createHash('sha256').update(bytes).digest('hex') }) + '\n', { mode: 0o600 });
    if (response.status === 401 || response.status === 403 || response.status >= 500 || response.status === 408 || response.status === 429 ||
        (response.status >= 300 && response.status < 400)) throw new Stop(2, stage);
    if (response.status !== 200) throw new Stop(1, stage);
    return { bytes, json: () => JSON.parse(bytes.toString('utf8')) };
  }
  stage = 'health';
  const health = (await get('/healthz', 'health.json', false)).json();
  await save('health.json', JSON.stringify(health, null, 2));
  if (health.ok !== true || !/^[0-9a-f]{40}$/.test(health.commit ?? '')) throw new Stop(2, 'health');
  result.health_commit = health.commit;
  const repository = (await git(process.cwd(), ['rev-parse', '--show-toplevel']));
  if (repository.code !== 0 || !repository.text) throw new Stop(2, 'git-repository');
  await ancestry(repository.text, options['--merge'], health.commit);

  stage = 'credential';
  const { sessionConfigFile, sessionDispatchSettings } = await import(pathToFileURL(join(repository.text, 'packages/envoy-client/src/session-settings.ts')).href);
  const env = { ...process.env, DISPATCH_URL: url.origin };
  const resolved = await sessionDispatchSettings(sessionConfigFile('command', env), env, { cwd: repository.text, tokenFiles: true });
  config = resolved.dispatch;
  if (!config.enabled || config.url !== url.origin) throw new Stop(2, 'credential');
  const apiReader = (await get('/api/v1/whoami', 'api-reader.json')).json();
  if ((apiReader.kind === 'user' ? apiReader.login : apiReader.owner) !== input.reader ||
      apiReader.cut != null || apiReader.project != null || apiReader.project_scope != null) throw new Stop(2, 'reader-identity');

  const trees = new Map();
  for (const issue of input.issues) {
    stage = 'reader-capability';
    const nodes = [];
    let first;
    let before;
    const windows = new Set();
    do {
      let cursor;
      const cursors = new Set();
      let nextBefore;
      do {
        const query = new URLSearchParams();
        if (before) query.set('comments_before', before);
        if (cursor) query.set('cursor', cursor);
        const page = (await get(`/api/v1/issues/${issue.key}/tree${query.size ? '?' + query : ''}`, `${issue.key}-tree-${requestNumber++}.json`)).json();
        insist(page.issue === issue.key && typeof page.converted === 'boolean' && Array.isArray(page.nodes) &&
          Array.isArray(page.tuples) && 'cursor' in page && 'comments_before' in page, 'reader-capability');
        if (!first) first = page;
        insist(page.converted === issue.converted, `${issue.key}:owner-mode`);
        nodes.push(...page.nodes);
        nextBefore = page.comments_before;
        cursor = page.cursor;
        if (cursor) { insist(!cursors.has(cursor), 'tree-cursor-progress'); cursors.add(cursor); }
      } while (cursor);
      before = nextBefore;
      if (before) { insist(!windows.has(before), 'comment-cursor-progress'); windows.add(before); }
    } while (before);
    const issueNode = nodes.find((node) => node.kind === 'issue' && node.id === issue.key);
    insist(issueNode?.converted === issue.converted, `${issue.key}:issue-node-mode`);
    const details = (await get(`/api/v1/issues/${issue.key}`, `${issue.key}-issue.json`)).json();
    if (!issue.converted) {
      insist(first.documents && issueNode.documents && JSON.stringify(first.documents) === JSON.stringify(issueNode.documents), `${issue.key}:role-document-ids`);
      for (const role of ['spec', 'verification', 'plan']) {
        const id = first.documents[role];
        // The issue's artifact list excludes retired documents.
        const listed = (details.artifacts ?? []).filter((item) => item.kind === 'doc' &&
          (role === 'spec' ? item.primary === true : item.role === role ||
            ((item.role == null || item.role === '') && item.issue_key != null && item.slug === `${role}-md`)));
        insist(id === null ? listed.length === 0 : uuid.test(id) && listed.length === 1 && listed[0].id === id, `${issue.key}:${role}-id`);
        if (id !== null) {
          const document = (await get(`/api/v1/artifacts/${id}`, `${issue.key}-${role}.json`)).json();
          const text = (await get(`/api/v1/artifacts/${id}/text`, `${issue.key}-${role}-text.json`)).json();
          insist(document.id === id && document.kind === 'doc' && typeof text.markdown === 'string', `${issue.key}:${role}-usable`);
        }
      }
    } else {
      insist(first.documents === null && issueNode.documents == null, `${issue.key}:node-backed-owner`);
    }
    let last = -1;
    for (const sample of issue.samples) {
      const index = nodes.findIndex((node) => node.kind === sample.kind && node.id === sample.id && node.role !== 'context');
      insist(index > last && nodes[index]?.text?.includes(sample.words), `${issue.key}:sample-text-and-order`);
      last = index;
      if (issue.converted) {
        const graph = (await get(`/api/v1/references?from=${encodeURIComponent(sample.ref)}`, `${issue.key}-node-${requestNumber++}.json`)).json();
        insist(graph.node?.id === sample.id && graph.node?.kind === sample.kind && graph.node?.text === nodes[index].text,
          `${issue.key}:node-backed-text`);
      }
    }
    result.owner_modes.push({ issue: issue.key, converted: issue.converted });
    trees.set(issue.key, { first, nodes, details });
  }
  stage = 'strict-comments';
  const { CommentSchema } = await import(pathToFileURL(join(repository.text, 'packages/contracts/src/dispatch-api-comments.ts')).href);
  for (const issue of input.issues) {
    const comments = (await get(`/api/v1/issues/${issue.key}/comments`, `${issue.key}-comments.json`)).json();
    insist(Array.isArray(comments) && comments.every((comment) => CommentSchema.safeParse(comment).success), 'strict-comment-fields');
    if (issue.key === input.comment.issue) {
      const selected = comments.find((comment) => comment.id === input.comment.id);
      insist(selected?.body.includes(input.comment.words) && selected.deleted_at === null, 'visible-comment');
      const single = (await get(`/api/v1/comments/${input.comment.id}`, 'comment.json')).json();
      insist(CommentSchema.safeParse(single.comment).success && Array.isArray(single.replies) &&
        single.replies.every((comment) => CommentSchema.safeParse(comment).success) &&
        single.comment.id === selected.id && single.comment.body === selected.body, 'strict-single-comment-fields');
      insist(trees.get(issue.key).nodes.some((node) => node.kind === 'comment' && node.id === selected.id && node.text === selected.body), 'comment-tree-agreement');
    }
  }
  stage = 'decision';
  const decisions = (await get(`/api/v1/issues/${input.decision.issue}/decisions`, 'decisions.json')).json();
  const entry = decisions.entries?.find((one) => one.node?.kind === input.decision.kind && one.node?.id === input.decision.id);
  const decisionNode = trees.get(input.decision.issue).nodes.find((node) => node.kind === input.decision.kind && node.id === input.decision.id);
  insist(entry && decisionNode && (entry.kind === 'agent' || entry.kind === 'person') &&
    [entry.text, entry.answer, entry.question].some((words) => words?.includes(input.decision.words)) &&
    [decisionNode.text, decisionNode.decision?.text, decisionNode.ask?.answer].some((words) => words?.includes(input.decision.words)), 'decision-tree-agreement');

  stage = 'old-version';
  const spec = trees.get('INFRA-1098').first.documents?.spec ?? trees.get('INFRA-1098').details.primary_artifact_id;
  if (!uuid.test(spec ?? '')) throw new Stop(2, 'old-version-id');
  const versionPath = `/api/v1/artifacts/${spec}/versions/183`;
  for (let read = 1; read <= 2; read++) {
    const version = (await get(versionPath, `old-version-${read}.json`)).json();
    const bytes = Buffer.from(version.markdown ?? '');
    await save(`old-version-${read}.md`, bytes);
    insist(version.number === 183 && bytes.equals(old), 'byte-exact-old-version');
  }
  const download = await get(`${versionPath}?download=true`, 'old-version-download.md');
  insist(download.bytes.equals(old), 'byte-exact-old-download');

  stage = 'browser-runtime';
  const require = createRequire(join(repository.text, 'packages/dispatch/package.json'));
  const { chromium, expect } = require('@playwright/test');
  browser = await chromium.launch({ downloadsPath: join(evidence, 'tmp'), artifactsDir: join(evidence, 'tmp'),
    env: { ...process.env }, args: ['--disable-background-networking'] });
  context = await browser.newContext({ baseURL: url.origin, storageState, serviceWorkers: 'block', acceptDownloads: false,
    viewport: { width: 1440, height: 900 } });
  const browserRequests = [];
  // A document socket can settle writes even though its handshake is GET. Closing every socket
  // before connection also prevents live-view subscriptions from starting server work.
  await context.routeWebSocket('**', (socket) => {
    browserRequests.push({ method: 'WEBSOCKET', path: new URL(socket.url()).pathname, allowed: false });
    socket.close();
  });
  const forbiddenAuth = /^\/auth\/(?!whoami(?:$|\?))/;
  await context.route('**/*', async (route) => {
    const request = route.request();
    const target = new URL(request.url());
    const path = target.pathname + target.search;
    const allowed = target.origin === url.origin && request.method() === 'GET' &&
      !forbiddenAuth.test(path) && !target.pathname.startsWith('/ws/') &&
      !/^\/api\/(v[12]\/)?(events|going)(\/|$)/.test(target.pathname);
    browserRequests.push({ method: request.method(), path: target.origin === url.origin ? target.pathname : '[external]', allowed });
    if (!allowed) { await route.abort('blockedbyclient'); return; }
    await route.continue();
  });
  const identity = await context.request.get('/auth/whoami', { maxRedirects: 0, timeout: 60_000 });
  if (identity.status() !== 200) throw new Stop(2, 'browser-sign-in');
  const who = await identity.json();
  if (who.kind !== 'user' || who.login !== input.reader) throw new Stop(2, 'reader-identity');
  insist(true, 'same-reader-identity');
  result.browser_version = browser.version();
  const page = await context.newPage();
  let browserOperationalFailure = false;
  page.on('response', (response) => {
    const target = new URL(response.url());
    browserRequests.push({ method: response.request().method(), path: target.origin === url.origin ? target.pathname : '[external]',
      status: response.status() });
    if (target.origin === url.origin && [401, 403].includes(response.status())) browserOperationalFailure = true;
    if (target.origin === url.origin && response.status() >= 500) browserOperationalFailure = true;
  });
  page.on('requestfailed', (request) => {
    if (!['net::ERR_BLOCKED_BY_CLIENT', 'net::ERR_ABORTED'].includes(request.failure()?.errorText)) browserOperationalFailure = true;
  });
  try {
    for (const issue of input.issues) {
      stage = 'browser-page-tree-agreement';
      const samples = [...issue.samples];
      if (issue.key === input.comment.issue) samples.push({ kind: 'comment', id: input.comment.id, ref: `dispatch://${issue.key}/comment/${input.comment.id}`, words: input.comment.words });
      if (issue.key === input.decision.issue) samples.push(input.decision);
      for (let index = 0; index < samples.length; index++) {
        const sample = samples[index];
        const node = trees.get(issue.key).nodes.find((one) => one.kind === sample.kind && one.id === sample.id);
        insist(Boolean(node), 'page-sample-in-tree');
        const rowID = node.document && node.block_id ? `${node.document.slug}#b-${node.block_id}` : node.id;
        const path = new URL(`/issues/${issue.key}/conversation`, url);
        // The existing page parameter selects the outline without changing a preference; the
        // conversation's block fragment reveals a row, rather than opening an editable document.
        path.searchParams.set('issue_page', 'new');
        if (node.block_id) path.hash = `b-${encodeURIComponent(node.block_id)}`;
        else if (['ask', 'comment', 'message'].includes(node.kind)) {
          path.pathname = `/issues/${issue.key}/${node.kind}s/${encodeURIComponent(node.id)}`;
        }
        const response = await page.goto(path.href, { waitUntil: 'domcontentloaded', timeout: 60_000 });
        if (!response || response.status() >= 500) throw new Stop(2, 'browser-navigation');
        insist(new URL(page.url()).origin === url.origin, 'browser-origin');
        const row = page.locator(`[data-issue-page] [data-node-row][data-node-id=${JSON.stringify(rowID)}]`).first();
        await expect(row).toBeVisible({ timeout: 60_000 });
        await expect(row).toContainText(sample.words, { timeout: 60_000 });
        if (browserOperationalFailure) throw new Stop(2, 'browser-requests');
        await page.screenshot({ path: join(evidence, 'screenshots', `${issue.key}-${index}.png`), fullPage: true });
        insist(true, `${issue.key}:browser-text-agrees`);
      }
    }
  } catch (error) {
    await page.screenshot({ path: join(evidence, 'screenshots', 'failure.png') }).catch(() => {});
    if (error instanceof Stop) throw error;
    throw new Stop(browserOperationalFailure ? 2 : 1, stage);
  } finally {
    await save('browser-requests.json', JSON.stringify(browserRequests, null, 2));
  }
  await context.close(); context = undefined;
  await browser.close(); browser = undefined;
  stage = 'health-after';
  const after = (await get('/healthz', 'health-after.json', false)).json();
  if (after.ok !== true || !/^[0-9a-f]{40}$/.test(after.commit ?? '')) throw new Stop(2, stage);
  await ancestry(repository.text, options['--merge'], after.commit);
  result.exit = 0;
  result.production_proof = true;
  result.verdict = 'pass';
  result.stage = 'complete';
} catch (error) {
  result.exit = error instanceof Stop ? error.code : 2;
  result.stage = error instanceof Stop ? error.message : stage;
  result.verdict = result.exit === 3 ? 'pending' : result.exit === 1 ? 'fail' : 'could-not-run';
  if (!evidence) console.error(usage);
} finally {
  await context?.close().catch(() => {});
  await browser?.close().catch(() => {});
  result.finished_at = new Date().toISOString();
  if (evidence) {
    try {
      await save('assertions.json', JSON.stringify(result.assertions, null, 2));
      await save('result.json', JSON.stringify(result, null, 2));
    } catch {
      result.exit = 2; result.verdict = 'could-not-run'; result.stage = 'evidence-write'; result.production_proof = false;
    }
  }
}
console.log(`result ${result.verdict} exit=${result.exit} stage=${result.stage}`);
process.exit(result.exit);
PROBE
