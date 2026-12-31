import { mkdtemp, readFile, rm, symlink, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { loadConfig } from "../../../../skills/owner-proxy/scripts/lib/config.ts";
import {
  entrySection,
  newEntry,
  renderEntry,
} from "../../../../skills/owner-proxy/scripts/lib/entry.ts";
import { insertInDay } from "../../../../skills/owner-proxy/scripts/lib/entry-format.ts";
import { readJudgeInstructions } from "../../../../skills/owner-proxy/scripts/lib/judge-instructions.ts";
import { openLedger } from "../../../../skills/owner-proxy/scripts/lib/ledger.ts";
import { attestDispatchFixture } from "./dispatch-attestation.ts";

const cli = new URL("../../../../skills/owner-proxy/scripts/owner-proxy.ts", import.meta.url)
  .pathname;
const scheduling = new URL(
  "../../../../skills/owner-proxy/scripts/lib/learning-daily-schedule.ts",
  import.meta.url
).href;
const evidence = new URL("./learning-decision-evidence.ts", scheduling).href;
const configuration = new URL(
  "../../../../skills/owner-proxy/scripts/lib/config.ts",
  import.meta.url
).href;
const ledgers = new URL("../../../../skills/owner-proxy/scripts/lib/ledger.ts", import.meta.url)
  .href;
const owner = "owner@example.test";
const spec = "891ed017-ac56-4ae6-9b40-65f4da98dd6b";
const otherSpec = "891ed017-ac56-4ae6-9b40-65f4da98dd6c";
const source = "dispatch://CASE-24/comment/331ed017-ac56-4ae6-9b40-65f4da98dd6b";
const initial = ["Restore from backup after switching traffic.", "Keep the last healthy replica."];
type Option = { label: string; description: string };
type NativeAsk = {
  id: string;
  options: Option[];
  author: { id: string };
  question: string;
  issue_key: string | null;
  artifact_id: string | null;
};
type Proposal = {
  id: string;
  slug: string;
  issue: string;
  session: string;
  version: number;
  markdown: string;
};
type SourceEvent = {
  id: number;
  at: string;
  text: string;
  project?: string;
  type?: "comment.answered" | "message.answered" | "artifact.version";
  issue?: string | null;
  artifact?: string;
  ask?: string;
  excerpt?: string;
  version?: number;
};
type NativeAnswer = { user: string; text: string; selected: string[]; at: string; act?: unknown };
type FixtureVersion = {
  number: number;
  markdown: string;
  created_at?: string;
  authors?: { kind: string; id: string; proven: boolean }[];
};
type State = {
  paragraphs: string[];
  asks: NativeAsk[];
  faults: string[];
  posts: string[];
  calls: string[];
  requests?: { argv: string[]; stdin?: string }[];
  edits: unknown[];
  days?: string[];
  modelFault?: string;
  events?: SourceEvent[];
  eventsAfterHead?: SourceEvent[];
  truncateAscendingPage?: boolean;
  unreadableProject?: string;
  unreadableAsks?: string;
  modelInputs?: string[][];
  modelLinks?: string[][];
  answers?: Record<string, { answer: NativeAnswer; fault?: string }>;
  laterOwnerText?: string;
  wrongHistoricalBlock?: boolean;
  historyReads?: string[];
  versions?: FixtureVersion[];
  proposalFaults?: string[];
  proposalPosts?: string[];
  proposals?: Proposal[];
  issueEventGap?: number;
  draft?: boolean;
  approveOnEdit?: boolean;
  racedApproval?: boolean;
  truncateStore?: boolean;
  approvalRequests?: { summary: string; ask: NativeAsk }[];
  crossSpecFromOwner?: boolean;
};

const nativePreload = String.raw`import assert from 'node:assert/strict';
const actualDate = Date;
if (process.env.T7_DAILY_NOW) {
  const now = actualDate.parse(process.env.T7_DAILY_NOW);
  globalThis.Date = class FixtureDate extends actualDate {
    constructor(...args) { super(...(args.length ? args : [now])); }
    static now() { return now; }
  };
}
const source = ${JSON.stringify(source)};
const spec = ${JSON.stringify(spec)};
const otherSpec = ${JSON.stringify(otherSpec)};
const owner = ${JSON.stringify(owner)};
const sourceId = (id) => id === 12
  ? source.split('/').at(-1)
  : '331ed017-ac56-4ae6-9b40-' + String(id).padStart(12, '0');
const blockId = (i) => 'd4176b19-2a0a-46d8-94cc-' + String(i).padStart(12, '0');
const nextText = (i) => [
  'Restore from backup before switching traffic.',
  'Wait for a replica restore before deleting it.',
][i] ?? 'Verify restoration for replica group ' + i + '.';

async function runNative(command, args, input, env) {
const path = env.T7_DAILY_STATE;
const state = await Bun.file(path).json();
const save = () => Bun.write(path, JSON.stringify(state));
let stdout = '';
const respond = (value) => { stdout = JSON.stringify(value); };
const finish = (code) => ({ code, stdout, stderr: '' });
const blocksFor = (markdown, historical) => {
  let offset = 0;
  return markdown.trimEnd().split('\n\n').map((text, i) => {
    const from = offset;
    const to = offset + Buffer.byteLength(text);
    offset = to + 2;
    const id = historical && state.wrongHistoricalBlock && i === 0 ? blockId(99) : blockId(i);
    return { id, type: 'paragraph', ...(historical ? {} : { token: 'token-' + i + '-' + text }), from, to };
  });
};
const defaults = (state.days ?? ['2026-12-30']).map((day) => ({
  id: day === '2026-12-31' ? 13 : 12,
  at: new Date(Date.parse(day) - 3_600_000).toISOString(),
  text: 'Require restore checks before moving traffic or deleting a replica.',
}));
if (command === 'tq') {
  assert.deepEqual(args.slice(0, 3), ['sql', '--format', 'JSONEachRow']);
  assert.equal(args.at(-1), '-');
  const sql = await input.text();
  assert.match(sql, /FROM events\.dispatch_events_public/i);
  const [, upper] = /issued_at (<|<=) \{to:/.exec(sql) ?? [];
  assert(upper, 'Missing event-store cutoff');
  const params = Object.fromEntries(args.filter((_, i) => args[i - 1] === '--param').map((value) => value.split('=')));
  const from = Date.parse(params.from.replace(' ', 'T') + 'Z');
  const to = Date.parse(params.to.replace(' ', 'T') + 'Z');
  state.calls.push('event store');
  (state.requests ??= []).push({ argv: [command, ...args] });
  await save();
  const rows = (state.truncateStore ? [] : state.events ?? defaults).filter((row) =>
    !row.type && row.id > Number(params.after) && row.id <= Number(params.head) &&
    (Number(params.after) > 0 || Date.parse(row.at) >= from) &&
    (upper === '<=' ? Date.parse(row.at) <= to : Date.parse(row.at) < to))
    .sort((a, b) => Date.parse(a.at) - Date.parse(b.at) || a.id - b.id)
    .map((row) => ({
      event_id: String(row.id), issued_at: new Date(Date.parse(row.at)).toISOString(),
      type: 'comment.created', project: row.project ?? 'CASE',
      issue_key: row.issue === undefined ? (row.project ?? 'CASE') + '-24' : row.issue ?? '',
      artifact_id: row.artifact ?? '', actor_kind: 'user', actor_id: owner, id: sourceId(row.id),
      review_artifact: '',
      body: row.excerpt ?? row.text, question: '', answer: '', chose: [],
    }));
  stdout = rows.map((row) => JSON.stringify(row)).join('\n');
  return finish(0);
}
if (command === 'gh') {
  state.calls.push('GitHub ' + args.join(' '));
  await save();
  return finish(76);
}
if (command === 'omp') {
  state.calls.push('model');
  const data = JSON.parse((await input.text()).split('\n').at(-1));
  assert(data.sources.length > 0);
  if (data.phase === 'find') {
    (state.modelInputs ??= []).push(data.sources.map(({ text }) => text));
    (state.modelLinks ??= []).push(data.sources.map(({ link }) => link));
    await save();
    if (state.modelFault === 'malformed') stdout = 'almost json';
    else if (state.modelFault === 'refusal') return finish(1);
    else respond({
      decisions: state.modelFault === 'empty' ? [] : data.sources.map(({ link }, i) => ({
        decision: 'Check the decision in source ' + i, links: [link], timesSaid: 1, coverage: 'none', line: null,
      })),
      omitted: [],
    });
    return finish(0);
  }
  assert.equal(data.phase, 'check');
  assert(data.citedContext.every(({ record }) => record.length > 0));
  await save();
  const edits = data.documents.flatMap(({ artifact, project, paragraphs }) => {
    const source = state.crossSpecFromOwner
      ? data.sources.find((source) => source.specEdit)
      : data.sources.find((source) => source.project === project);
    if (!source) return [];
    return Object.keys(paragraphs).map((block, i) => ({ artifact, block, source: source.link, text: nextText(i) }));
  });
  if (state.modelFault === 'empty') respond([]);
  else if (state.modelFault === 'malformed') stdout = 'almost json';
  else if (state.modelFault === 'duplicate') stdout = JSON.stringify([edits[0]]).replace('"artifact":', '"text":"other value","artifact":');
  else if (state.modelFault === 'extra') respond([{ ...edits[0], approved: true }]);
  else if (state.modelFault === 'wrong source') respond([{ ...edits[0], source: 'dispatch://OTHER-123' }]);
  else if (state.modelFault === 'heading') respond([{ ...edits[0], text: '# Change everything' }]);
  else if (state.modelFault === 'refusal') return finish(1);
  else respond(edits);
  return finish(0);
}
if (args[0] === 'read') {
  assert.equal(args[1], '--ref');
  assert.match(args[2], /^dispatch:\/\//);
  stdout = 'Saved native thread and its replies for ' + args[2];
  return finish(0);
}
assert.equal(args[0], 'api');
const arg = (name) => args[args.indexOf(name) + 1];
const url = new URL(arg('--path'), 'http://fixture.invalid');
const route = url.pathname;
const artifact = route.startsWith('/api/v1/artifacts/' + otherSpec) ? otherSpec : spec;
const artifactProject = artifact === otherSpec ? 'OTHER' : 'CASE';
const root = '/api/v1/artifacts/' + artifact;
const issue = /^\/api\/v1\/issues\/([A-Z0-9]+-\d+)\/(?:asks|events|artifacts)(?:\/|$)/.exec(route)?.[1];
const issueRoot = issue && '/api/v1/issues/' + issue;
const fitsScope = (ask) => issue ? ask.issue_key === issue && ask.artifact_id === null : ask.artifact_id === artifact;
const document = (project, id) => ({ id, kind: 'doc', name: 'spec-service.md', slug: 'spec-service-md', project, issue_key: null });
const method = arg('--method');
const stdin = input instanceof Blob ? await input.text() : undefined;
state.calls.push((args.includes('--method') ? 'POST ' : 'GET ') + route);
(state.requests ??= []).push({ argv: [command, ...args], stdin });
await save();
if (args.includes('--method')) {
  assert.equal(method, 'POST');
  assert.equal(arg('--body-file'), '-');
  const key = arg('--idempotency-key');
  assert.match(key, /^owner-proxy:[a-f0-9]{64}$/);
  assert(args.includes('--keyed-outcome'));
  const body = JSON.parse(stdin);
  if (route === root + '/asks' || (issue && route === issueRoot + '/asks')) {
    state.posts.push(key);
    const replay = state.asks.find((ask) => fitsScope(ask) && ask.question.endsWith(key));
    if (replay) {
      const { asked_of, question, options, multiple } = replay;
      assert.deepEqual(body, { asked_of, question, options, multiple });
      await save();
      respond({ status: 'replayed', receipt: replay });
      return finish(0);
    }
    const fault = state.faults.shift();
    if (fault === 'in_flight' || fault === 'committed missing') {
      await save();
      respond({ status: fault === 'in_flight' ? 'in_flight' : 'committed_no_receipt' });
      return finish(0);
    }
    assert.equal(body.asked_of, owner);
    assert.equal(body.multiple, true);
    assert.equal(body.anchor, undefined);
    assert(body.question.length <= 1000);
    assert(body.options.length <= 8);
    assert(body.options.reduce((units, option) => units + option.label.length + option.description.length, body.question.length) <= 32000);
    const offset = state.asks.length;
    const ask = {
      ...body, id: '861ed017-ac56-4ae6-9b40-' + String(offset).padStart(12, '0'),
      kind: 'question', issue_key: issue ?? null, artifact_id: issue ? null : artifact,
      opened_event_id: 341 + offset, seq: 2 + offset,
      author: { kind: 'session', id: env.OMP_SESSION_ID, proven: true },
    };
    if (fault === 'wrong key') ask.question = ask.question.replace(key, key + '-foreign');
    if (fault === 'wrong session') ask.author.id = 'foreign-session';
    if (fault === 'delegated writer') ask.author.act = { session: env.OMP_SESSION_ID, session_proven: true, token_id: spec };
    if (fault === 'wrong receipt') ask.foreignReceipt = true;
    state.asks.push(ask);
    await save();
    if (fault === 'commit then die') {
      process.kill(process.pid, 'SIGKILL');
      return finish(1);
    }
    if (['wrong key', 'wrong session', 'delegated writer', 'committed recovered'].includes(fault)) {
      respond({ status: 'committed_no_receipt' });
    } else {
      respond({ status: 'created', receipt: ask.foreignReceipt ? { ...ask, opened_event_id: 999 } : ask });
    }
  } else if (issue && route === issueRoot + '/artifacts') {
    assert.deepEqual(Object.keys(body).sort(), ['content', 'name', 'summary']);
    assert.equal(body.summary, key);
    const proposals = state.proposals ??= [];
    (state.proposalPosts ??= []).push(key);
    const fault = state.proposalFaults?.shift();
    if (fault === 'in_flight') {
      await save();
      respond({ status: 'in_flight' });
      return finish(0);
    }
    let proposal = proposals.find(({ summary }) => summary === key);
    const replayed = !!proposal;
    if (proposal) {
      assert.equal(proposal.name, body.name);
      assert.equal(proposal.markdown, body.content);
    } else {
      const id = '5a1dd790-448b-42b4-b63c-' + String(proposals.length).padStart(12, '0');
      const slug = body.name.replace('.', '-');
      proposal = { id, slug, name: body.name, issue, version: 1, summary: key,
        seq: 30 + proposals.length, event: 541 + proposals.length,
        session: env.OMP_SESSION_ID, markdown: body.content };
      proposals.push(proposal);
    }
    await save();
    if (fault === 'commit then die') {
      process.kill(process.pid, 'SIGKILL');
      return finish(1);
    }
    const version = { number: 1, summary: key, authors: [{ kind: 'session', id: proposal.session, proven: true }] };
    const artifact = { id: proposal.id, kind: 'doc', issue_key: issue, slug: proposal.slug, name: proposal.name };
    respond(fault === 'committed recovered' ? { status: 'committed_no_receipt' } :
      { status: replayed ? 'replayed' : 'created', receipt: { artifact, version } });
  } else if (route === root + '/edits') {
    const directDraft = state.draft && !state.racedApproval;
    const reversing = state.racedApproval && state.edits.length === 1 &&
      state.asks.some((ask) => ask.options.some(({ label, description }) =>
        description.startsWith('Select to keep this edit.') &&
        state.answers?.[ask.id] && !state.answers[ask.id].answer.selected.includes(label)));
    assert(directDraft || [...Object.values(state.answers ?? {})].some(({ answer }) => answer.user === owner && !answer.act));
    assert.deepEqual(body.precondition, { document: 'revision-' + state.edits.length });
    assert.equal(body.delete_count, 0);
    const [operation] = body.ops;
    const index = state.paragraphs.indexOf(operation.find);
    assert(index >= 0);
    assert.deepEqual(body.ops, [{ op: 'replace', find: state.paragraphs[index],
      with: reversing ? ${JSON.stringify(initial)}[index] : nextText(index) }]);
    if (directDraft || reversing) assert.equal(body.summary, key);
    else assert(state.asks.some((ask) => ask.options.some(({ label, description }) => {
      if (!state.answers?.[ask.id]?.answer.selected.includes(label) ||
          body.summary !== 'Learning edit: dispatch://' + ask.issue_key + '/ask/' + ask.id + ' ' + label + '\nWrite key: ' + key)
        return false;
      const change = 'Old: ' + JSON.stringify(operation.find) + '\nNew: ' + JSON.stringify(operation.with);
      if (description.includes(change)) return true;
      return (state.proposals ?? []).some(({ issue, slug, markdown }) =>
        description.includes('dispatch://' + issue + '/artifact/' + slug + '@v1') && markdown.includes(change));
    })));
    if (directDraft && state.approveOnEdit) state.racedApproval = true;
    state.paragraphs[index] = operation.with;
    state.edits.push(operation);
    const approved = { number: 1 + state.edits.length, summary: body.summary,
      created_at: state.edits.length === 1 ? '2026-12-31T01:01:00Z' : '2026-12-31T01:03:00Z',
      authors: [{ kind: 'session', id: env.OMP_SESSION_ID, proven: true }],
      markdown: state.paragraphs.join('\n\n') + '\n', blocks: [],
    };
    (state.versions ??= []).push(approved);
    if (state.laterOwnerText) {
      state.paragraphs[index] = state.laterOwnerText;
      state.versions.push({ number: approved.number + 1, created_at: '2026-12-31T01:02:00Z',
        authors: [{ kind: 'user', id: owner, proven: true }],
        markdown: state.paragraphs.join('\n\n') + '\n', blocks: [] });
    }
    await save();
    respond({ status: 'created', receipt: { applied: 1, changed: true, lost_ops: [], version: approved } });
  } else if (route === root + '/approval-requests') {
    const version = state.versions?.at(-1)?.number;
    assert(version);
    assert(Object.keys(body).length === 1);
    assert(body.summary.endsWith(key));
    const requests = state.approvalRequests ??= [];
    const index = requests.length;
    const approvalAsk = {
      id: '7543dbe0-da7a-4414-b86b-' + String(index).padStart(12, '0'),
      opened_event_id: 900 + index,
      kind: 'approval', artifact_id: artifact, issue_key: null,
      question: 'Approve spec-service.md (version ' + version + ')? ' + body.summary,
      author: { kind: 'session', id: env.OMP_SESSION_ID, proven: true },
      approval: { documents: [{ artifact_id: artifact, version, requested_version: version }] },
    };
    requests.push({ summary: body.summary, ask: approvalAsk });
    await save();
    respond({ status: 'created', receipt: { artifact_id: artifact, version, ask: approvalAsk } });
  } else throw new Error('Unexpected write to ' + route);
} else if (route === '/api/v1/whoami') {
  if (state.faults[0] === 'before post') {
    state.faults.shift();
    await save();
    process.kill(process.pid, 'SIGKILL');
    return finish(1);
  }
  respond({ kind: 'agent', session: env.OMP_SESSION_ID, owner, scopes: ['person'] });
} else if (route === '/api/v2/events') {
  assert(!url.searchParams.has('as_of'));
  const limit = Number(url.searchParams.get('limit') ?? 100);
  const after = Number(url.searchParams.get('after') ?? 0);
  const before = Number(url.searchParams.get('before') ?? Infinity);
  const descending = url.searchParams.get('sort') === '-id';
  const events = (state.events ?? defaults)
    .filter(({ id }) => id > after && id < before)
    .sort((left, right) => descending ? right.id - left.id : left.id - right.id);
  if (descending && limit === 1 && state.eventsAfterHead) {
    state.events = [...(state.events ?? defaults), ...state.eventsAfterHead];
    delete state.eventsAfterHead;
    await save();
  }
  const size = state.truncateAscendingPage && !descending ? 1 : limit;
  const items = events.slice(0, size).map(({ id, at, text, project = 'CASE', issue = project + '-24', type = 'comment.created', excerpt, artifact, ask, version }) => ({
    id, type, issue_key: issue, artifact_id: artifact ?? null, project, created_at: at,
    actor: { kind: 'user', id: owner, proven: true },
    payload: type === 'artifact.version'
      ? { artifact_id: artifact, version: state.versions?.find((point) => point.number === version) }
      : {
      id: sourceId(id), issue_key: issue, created_at: at, body: excerpt ?? text,
      ...(artifact && { artifact_id: artifact }),
      ...(ask && { ask_id: ask }),
      ...(excerpt && { body_truncated: true }),
    },
  }));
  respond({ items, total: null, limit, offset: 0 });
} else if (route === '/api/v1/search' || route === '/api/v1/search/results') {
  assert.deepEqual(url.searchParams.getAll('kind'), ['comment', 'ask']);
  assert(url.searchParams.get('q')?.trim());
  assert.equal(url.searchParams.get('limit'), '20');
  respond({ results: [] });
} else if (route.startsWith('/api/v1/issues/') && route.includes('/messages/')) {
  const reply = state.events?.find(({ id }) => route.endsWith('/' + sourceId(id)));
  assert(reply);
  const issue = reply.issue ?? (reply.project ?? 'CASE') + '-24';
  assert.equal(route, '/api/v1/issues/' + issue + '/messages/' + sourceId(reply.id));
  assert.equal(url.searchParams.get('as_of'), reply.at);
  respond({ message: {
    id: sourceId(reply.id), issue_key: issue, created_at: reply.at, body: reply.text,
    author: { kind: 'user', id: owner, proven: true },
  }, replies: [] });
} else if (route === '/api/v1/references') {
  const match = /^dispatch:\/\/([A-Z]+)\/artifact\/spec-service-md#b-([\w-]+)$/.exec(url.searchParams.get('to'));
  assert(match);
  const [, project, block] = match;
  respond({ node: { kind: 'block', project, block_id: block,
    parent: { kind: 'artifact', id: project === 'OTHER' ? otherSpec : spec } }, edges: [] });
} else if (route === '/api/v1/projects/CASE/artifacts' || route === '/api/v1/projects/OTHER/artifacts') {
  const project = route.split('/')[4];
  if (state.unreadableProject === project) return finish(75);
  assert.equal(url.searchParams.get('unlinked'), 'true');
  respond([document(project, project === 'OTHER' ? otherSpec : spec)]);
} else if (route === root + '/text') {
  const cut = url.searchParams.get('as_of');
  const historical = cut && (state.versions?.find(({ created_at }) => created_at === cut) ??
    state.versions?.filter(({ created_at }) => Date.parse(created_at) <= Date.parse(cut))
      .sort((left, right) => right.number - left.number)[0]);
  const markdown = historical?.markdown ?? state.paragraphs.join('\n\n') + '\n';
  if (cut) {
    assert(historical || cut.endsWith('T00:00:00.000Z'), 'Read the start of the day or an exact edit version');
    (state.historyReads ??= []).push(cut);
    await save();
  }
  respond({ markdown, ...(!cut && { token: 'revision-' + state.edits.length, delete_count: 0 }),
    version: historical?.number ?? (cut ? 1 : state.versions?.at(-1)?.number ?? 1),
    blocks: blocksFor(markdown, Boolean(cut)) });
} else if (route.startsWith(root + '/versions/')) {
  const number = Number(route.split('/').at(-1));
  const version = state.versions?.find((version) => version.number === number) ??
    (number === 1 ? { number: 1, created_at: '2026-12-29T21:00:00Z',
      markdown: ${JSON.stringify(`${initial.join("\n\n")}\n`)} } : undefined);
  assert(version, 'An unknown numbered version was requested');
  if (url.searchParams.get('blocks') === 'true') {
    (state.historyReads ??= []).push('version:' + number);
    await save();
    respond({ ...version, blocks: blocksFor(version.markdown, true) });
  } else {
    respond(version);
  }
} else if (route === root + '/asks') {
  if (state.unreadableAsks === artifactProject) return finish(75);
  respond(state.asks.filter(({ artifact_id }) => artifact_id === artifact));
} else if (route === root + '/reviews') {
  const actor = { kind: 'user', id: owner, proven: true };
  respond(state.draft && !state.racedApproval ? [] : [
    { artifact_id: artifact, version: 1, state: 'approved', kind: 'person', carries_version: null, actor },
  ]);
} else if (route === root + '/events' || (issue && route === issueRoot + '/events')) {
  const ids = url.searchParams.get('ids');
  if (issue && state.unreadableAsks === 'CASE' && (!ids || ids === '341')) return finish(75);
  const after = Number(url.searchParams.get('after') ?? 0);
  const opened = state.asks.filter(fitsScope).map((ask) => {
    const { opened_event_id, seq, foreignReceipt, ...payload } = ask;
    if (state.answers?.[ask.id]?.fault === 'changed opening choices')
      payload.options = ask.options.map((option) => ({ ...option, description: 'Different opening wording' }));
    return { id: opened_event_id, seq, type: 'ask.opened',
      issue_key: ask.issue_key, artifact_id: ask.artifact_id, actor: ask.author, payload };
  });
  const docs = (state.proposals ?? []).filter((proposal) => proposal.issue === issue).map((proposal) => {
    const actor = { kind: 'session', id: proposal.session, proven: true };
    const version = { number: 1, summary: proposal.summary, authors: [actor] };
    return { id: proposal.event, seq: proposal.seq, type: 'artifact.created',
      issue_key: issue, artifact_id: null, actor, payload: { artifact: {
        id: proposal.id, name: proposal.name, slug: proposal.slug, kind: 'doc',
        issue_key: issue, created_by: actor, versions: [version],
      } } };
  });
  const answers = state.asks.flatMap((ask, i) => {
    const entry = state.answers?.[ask.id];
    const seq = 100 + i + (state.issueEventGap ?? 0);
    if (!fitsScope(ask) || !entry || entry.fault === 'missing event') return [];
    const options = entry.fault === 'changed answer choices'
      ? ask.options.map((option, i) => i === 0 ? { ...option, description: 'A differently worded edit' } : option)
      : ask.options;
    const issueKey = entry.fault === 'different issue event' ? 'CASE-89' : ask.issue_key;
    return [{ id: 701 + i, seq, type: 'ask.answered', issue_key: issueKey, artifact_id: ask.artifact_id,
      actor: { kind: 'user', id: owner, proven: true, ...(entry.fault === 'delegated event' && { act: { token_id: spec } }) },
      payload: { ...ask, state: 'answered', options,
        answer: { ...entry.answer, ...(entry.fault === 'wrong ticks' && { selected: ['Edit 2'] }) } },
    }];
  });
  const intervening = Array.from({ length: issue === 'CASE-88' ? state.issueEventGap ?? 0 : 0 }, (_, i) => ({
    id: 400 + i, seq: 20 + i, type: 'issue.updated', issue_key: issue, artifact_id: null,
    actor: { kind: 'user', id: owner, proven: true }, payload: { key: issue },
  }));
  const actor = { kind: 'user', id: owner, proven: true };
  const history = issue ? [] : [
    { id: 111, seq: 1, type: 'artifact.created', artifact_id: artifact, actor, payload: {} },
    ...(state.racedApproval ? [{
      id: 112, seq: 2, type: 'artifact.approved', artifact_id: artifact, actor,
      payload: { artifact_id: artifact, version: 1, kind: 'person', carries_version: null, actor },
    }] : []),
    ...(state.versions ?? []).map((version, i) => ({
      id: 113 + i, seq: 2 + i + Number(!!state.racedApproval), type: 'artifact.version',
      artifact_id: artifact, actor: version.authors[0], payload: { artifact_id: artifact, version },
    })),
  ];
  const approvals = issue ? [] : (state.approvalRequests ?? [])
    .filter(({ ask }) => ask.artifact_id === artifact)
    .map(({ ask }, i) => ({
      id: ask.opened_event_id, seq: 90 + i, type: 'ask.opened', artifact_id: artifact,
      issue_key: null, project: artifactProject, actor: ask.author, payload: ask,
    }));
  const events = [...opened, ...docs, ...intervening, ...answers, ...history, ...approvals];
  if (ids) {
    respond(events.filter(({ id }) => ids.split(',').includes(String(id))));
  } else {
    const order = url.searchParams.get('order');
    const limit = Number(url.searchParams.get('limit') ?? 100);
    assert(order === 'asc' || (order === 'desc' && limit === 1));
    respond(events.sort((left, right) => order === 'desc' ? right.seq - left.seq : left.seq - right.seq)
      .filter(({ seq }) => seq > after).slice(0, limit));
  }
} else if (issue && route.endsWith('/versions/1')) {
  const slug = route.split('/').at(-3);
  const proposal = state.proposals?.find((value) => value.slug === slug && value.issue === issue);
  assert(proposal);
  respond({ number: 1, summary: proposal.summary, markdown: proposal.markdown,
    authors: [{ kind: 'session', id: proposal.session, proven: true }] });
} else if (route === root) {
  respond({ ...document(artifact === otherSpec ? 'OTHER' : 'CASE', artifact), versions: state.versions ?? [] });
} else if (route.startsWith('/api/v1/asks/')) {
  const opened = state.asks.find(({ id }) => route.endsWith(id));
  assert(opened);
  const answer = state.answers?.[opened.id]?.answer;
  respond({ ask: { ...opened, state: answer ? 'answered' : 'open', answer: answer ?? null }, replies: [], answers: answer ? [answer] : [] });
} else if (route.includes('/comments') || route.includes('/inbox')) {
  respond({});
} else throw new Error('Unexpected read from ' + url);
return finish(0);
}

const spawn = Bun.spawn;
const fixtureCommands = ['dispatch', 'omp', 'gh', 'tq'];
Bun.spawn = (options, ...rest) => {
  const command = options?.cmd?.[0];
  if (!fixtureCommands.includes(command)) return Reflect.apply(spawn, Bun, [options, ...rest]);
  const completed = runNative(command, options.cmd.slice(1), options.stdin, options.env ?? process.env).catch((error) =>
    ({ code: 1, stdout: '', stderr: String(error.stack ?? error) }));
  const stream = (channel) => new ReadableStream({
    async start(controller) {
      const text = (await completed)[channel];
      if (text) controller.enqueue(Buffer.from(text));
      controller.close();
    },
  });
  return {
    exited: completed.then(({ code }) => code),
    stdout: stream('stdout'),
    stderr: stream('stderr'),
    kill() {},
  };
};
`;

interface Fixture {
  read(): Promise<State>;
  run(
    day?: string,
    session?: string
  ): Promise<{ exitCode: number; stdout: string; stderr: string }>;
  wakeWithDailyReview(): Promise<{ wake: string | null; work: unknown[] }>;
  stopWake(): Promise<void>;
  recordReview(text: string, answeredAt: string, review: number): Promise<void>;
  answer(selected: string[], text: string, answerFault?: string, askIndex?: number): Promise<void>;
  disableLearning(): Promise<void>;
  setLearningTo(destination: string): Promise<void>;
  useLegacyPendingAsk(): Promise<void>;
  update(changes: Partial<State>): Promise<void>;
  rows(): Promise<Record<string, unknown>[]>;
  reports(): Promise<Record<string, unknown>[]>;
  checkLegacy(): Promise<{ instructions: unknown; file: string; config: string }>;
  replaySameTimeAskStart(askId: string): Promise<void>;
  holds(
    refs: string[],
    includeGenerated?: boolean
  ): Promise<{ held: boolean[]; generated: string[] }>;
}

export async function withDailyLearningFixture(
  run: (fixture: Fixture) => Promise<void>,
  mode: "propose" | "off" | null = "propose",
  legacy = false,
  seedReviews = true,
  options?: { learningTo?: string | null; reportTo?: string }
) {
  const dir = await mkdtemp(join(tmpdir(), "owner-proxy-daily-learning-"));
  try {
    const config = join(dir, "proxy.yaml");
    const ledger = join(dir, "record.md");
    const state = join(dir, "state.json");
    const principles = join(dir, "principles.md");
    const preload = join(dir, "native-preload.mjs");
    const read = async (): Promise<State> => Bun.file(state).json();
    const save = async (value: State) => void (await Bun.write(state, JSON.stringify(value)));
    const env = {
      ...process.env,
      ...attestDispatchFixture(dir, "http://127.0.0.1:1"),
      XDG_STATE_HOME: dir,
      PATH: `${dir}:${process.env.PATH}`,
      BUN_OPTIONS: `--preload=${preload}`,
      T7_DAILY_STATE: state,
    };
    const learningTo =
      options?.learningTo === undefined ? "dispatch://CASE-88" : options.learningTo;
    await writeFile(
      config,
      `owner:\n  email: ${owner}\n  github: fixture-owner\nmodel: example/model\nledger: ${ledger}\nreport_to: ${options?.reportTo ?? "file"}\nreview_at: 00:00Z\nprojects:\n  CASE: {}\nkinds:\n  approvals: off\n  questions: off\n  code_owner_reviews: off\n  deployments: off\n${mode ? `learning: ${mode}\n` : ""}${learningTo === null ? "" : `learning_to: ${learningTo}\n`}${legacy ? `principles:\n  path: ${principles}\ngithub:\n  orgs: [example]\n` : ""}`
    );
    await save({ paragraphs: [...initial], asks: [], faults: [], posts: [], calls: [], edits: [] });
    await writeFile(preload, nativePreload);
    for (const name of ["dispatch", "omp", "gh", "tq"]) {
      const binary = join(dir, name);
      await writeFile(binary, "#!/bin/sh\nexit 97\n", { mode: 0o700 });
    }
    for (const name of ["flock", "sh", "cat"]) {
      const binary = Bun.which(name);
      if (!binary) throw new Error(`Missing fixture command: ${name}`);
      await symlink(binary, join(dir, name));
    }
    const records = openLedger(ledger);
    const actor = { kind: "proxy", session: "fixture-start", actor: "agent:fixture-start" };
    const startupRows = [newEntry({ ...actor, type: "start", state: "running" })];
    if (seedReviews) {
      for (const day of ["2026-12-30", "2026-12-31"])
        startupRows.push(newEntry({ ...actor, type: "daily_review", day, state: "empty" }));
    }
    const startupMarkdown = startupRows.reduce(
      (markdown, row) =>
        insertInDay(markdown, row.at.slice(0, 10), entrySection(row), renderEntry(row)),
      ""
    );
    await writeFile(ledger, startupMarkdown, { mode: 0o600 });
    if (legacy) {
      await writeFile(principles, "Keep deployments reversible.\n");
      const link = "https://github.com/example/service/pull/21";
      const line = await records.append(
        newEntry({
          ...actor,
          type: "principle_line",
          project: "CASE",
          line: "This legacy proposal would change the verdict.",
          destination: "github",
          answer_id: "fixture-earlier-answer",
          answer_link: source,
        })
      );
      await records.append(
        newEntry({
          ...actor,
          type: "principle_update",
          project: "CASE",
          principle_id: line.id,
          destination: "github",
          link,
          receipt: {
            link,
            destination: { kind: "github", repo: "example/service", path: "ARCHITECTURE.md" },
          },
        })
      );
      await records.append(
        newEntry({
          ...actor,
          type: "principle_target",
          project: "CASE",
          principle_id: line.id,
          publication_id: line.id,
          target: { kind: "file", path: principles },
          review_intent: { session: actor.session },
          review_ask: "dispatch://CASE-24/ask/8ed17f20-3b8e-4802-ab3d-1221931aa640",
        })
      );
    }
    await run({
      read,
      async run(day = "2026-12-30", session = "first-session") {
        const child = Bun.spawn([process.execPath, cli, "daily-run", "--config", config], {
          env: { ...env, OMP_SESSION_ID: session, T7_DAILY_NOW: `${day}T00:10:00.000Z` },
          stdout: "pipe",
          stderr: "pipe",
        });
        const [exitCode, stdout, stderr] = await Promise.all([
          child.exited,
          new Response(child.stdout).text(),
          new Response(child.stderr).text(),
        ]);
        return { exitCode, stdout, stderr };
      },
      async stopWake() {
        await records.append(newEntry({ ...actor, type: "stop", state: "stopped" }));
      },
      async wakeWithDailyReview() {
        const script = (name: string) => new URL(`./${name}.ts`, scheduling).href;
        const code = `
          import { scheduledDailyWakeWork } from ${JSON.stringify(script("daily-schedule"))};
          import { registerLearningCommands } from ${JSON.stringify(script("learning-command"))};
          import { registerWakeHooks } from ${JSON.stringify(script("wake-hooks"))};
          import { wakeCommand } from ${JSON.stringify(script("wake"))};
          registerWakeHooks({ scheduledWork: scheduledDailyWakeWork });
          registerLearningCommands();
          console.log(JSON.stringify(await wakeCommand([], ${JSON.stringify(config)})));
        `;
        const child = Bun.spawnSync([process.execPath, "-e", code], {
          env: { ...env, OMP_SESSION_ID: "fixture-wake", T7_DAILY_NOW: "2026-12-30T00:10:00.000Z" },
        });
        if (child.exitCode !== 0) throw new Error(child.stderr.toString());
        return JSON.parse(child.stdout.toString());
      },
      async recordReview(text, answeredAt, review) {
        const item = "https://github.com/example/service/pull/21";
        await records.append(
          newEntry({
            type: "owner_answer",
            kind: "code_owner_reviews",
            actor: `person:${owner}`,
            session: "fixture-review-reader",
            project: "CASE",
            item,
            revision: null,
            mode: "shadow",
            trigger: "direct",
            source: "github",
            link: `${item}#pullrequestreview-${review}`,
            answer: text,
            answered_at: answeredAt,
          })
        );
      },
      async answer(selected, text, fault, askIndex = 0) {
        const current = await read();
        const ask = current.asks[askIndex];
        if (!ask) throw new Error(`No ask at index ${askIndex}`);
        const answers = current.answers ?? {};
        answers[ask.id] = {
          answer: {
            user: owner,
            text,
            selected,
            at: "2026-12-31T01:00:00.000Z",
            ...(fault === "delegated answer" && { act: { session: "proxy", token_id: spec } }),
          },
          fault,
        };
        await save({ ...current, answers });
      },
      async disableLearning() {
        await writeFile(
          config,
          (await readFile(config, "utf8")).replace(/^learning: propose$/m, "learning: off")
        );
      },
      async setLearningTo(destination) {
        await writeFile(
          config,
          (await readFile(config, "utf8")).replace(
            /^learning_to: .*$/m,
            `learning_to: ${destination}`
          )
        );
      },
      async useLegacyPendingAsk() {
        const current = await read();
        const [ask] = current.asks;
        if (!ask?.issue_key) return;
        ask.issue_key = null;
        ask.artifact_id = spec;
        await save(current);
        const rows = (await records.readDays()).map(({ learning_issue: _, ...row }) => row);
        const markdown = rows.reduce(
          (text, row) =>
            insertInDay(text, row.at.slice(0, 10), entrySection(row), renderEntry(row)),
          ""
        );
        await writeFile(ledger, markdown, { mode: 0o600 });
      },
      async update(changes) {
        await save({ ...(await read()), ...changes });
      },
      rows: () => records.readDays(),
      async reports() {
        const file = Bun.file(join(dir, "legion", "owner-proxy", "reports.jsonl"));
        return (await file.exists())
          ? (await file.text())
              .trim()
              .split("\n")
              .filter(Boolean)
              .map((line) => JSON.parse(line))
          : [];
      },
      async checkLegacy() {
        const { instructions } = await readJudgeInstructions(
          loadConfig(config),
          "CASE",
          await records.readDays(),
          undefined,
          "example/service"
        );
        return {
          instructions,
          file: await readFile(principles, "utf8"),
          config: await readFile(config, "utf8"),
        };
      },
      async replaySameTimeAskStart(askId) {
        const rows = (await records.readDays()).filter((row) => row.type === "learning_batch");
        const opened = rows.find((row) => row.state === "open" && row.ask_id === askId);
        const asking = rows.find(
          (row) => row.state === "asking" && row.batch_key === opened?.batch_key
        );
        if (!opened || !asking)
          throw new Error("The fixture needs a recorded ask start and open receipt");
        await records.append({
          ...asking,
          at: opened.at,
          id: `${opened.id.slice(0, 10)}${"Z".repeat(16)}`,
        });
      },
      async holds(refs, includeGenerated = false) {
        const code = `
          import { holdUnreceiptedLearningAsks } from ${JSON.stringify(scheduling)};
          import { decisionQualification } from ${JSON.stringify(evidence)};
          import { loadConfig } from ${JSON.stringify(configuration)};
          import { openLedger } from ${JSON.stringify(ledgers)};
          const state = { ownerHolds: [], report: (failure) => { throw new Error(failure.message); } };
          const refs = ${JSON.stringify(refs)};
          const config = loadConfig(${JSON.stringify(config)});
          const ledger = openLedger(${JSON.stringify(ledger)});
          await holdUnreceiptedLearningAsks(config, ledger, state, refs[0]);
          const held = refs.map((ref) => state.ownerHolds.some((holds) => holds('questions', ref)));
          const generated = ${JSON.stringify(includeGenerated)}
            ? (await decisionQualification(config, await ledger.readDays())).generated
            : [];
          console.log(JSON.stringify({ held, generated }));
        `;
        const child = Bun.spawnSync([process.execPath, "-e", code], {
          env: { ...env, OMP_SESSION_ID: "next-session" },
        });
        if (child.exitCode !== 0) throw new Error(child.stderr.toString());
        return JSON.parse(child.stdout.toString());
      },
    });
  } finally {
    await rm(dir, { recursive: true, force: true });
  }
}
