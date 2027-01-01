import { onTestFinished } from "bun:test";
import { mkdtempSync } from "node:fs";
import { mkdir, open, readFile, rm, symlink, writeFile } from "node:fs/promises";
import { dirname, join } from "node:path";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import { EVENT_TYPE_MEMBERS } from "../../../../packages/contracts/src/dispatch-api-event-members.ts";
import { loadConfig } from "../../../../skills/owner-proxy/scripts/lib/config.ts";
import {
  entrySection,
  newEntry,
  renderEntry,
} from "../../../../skills/owner-proxy/scripts/lib/entry.ts";
import { insertInDay } from "../../../../skills/owner-proxy/scripts/lib/entry-format.ts";
import { acquireExclusiveFlock } from "../../../../skills/owner-proxy/scripts/lib/file-flock.ts";
import { readJudgeInstructions } from "../../../../skills/owner-proxy/scripts/lib/judge-instructions.ts";
import { DISPATCH_QUESTION_SUBJECT } from "../../../../skills/owner-proxy/scripts/lib/judge-packet.ts";
import {
  type JudgeJob,
  judgeFields,
} from "../../../../skills/owner-proxy/scripts/lib/judge-work.ts";
import { openLedger } from "../../../../skills/owner-proxy/scripts/lib/ledger.ts";
import { attestDispatchFixture } from "./dispatch-attestation.ts";
import { runInPrivateJudgeWorker } from "./private-judge-environment.ts";

const cli = new URL("../../../../skills/owner-proxy/scripts/owner-proxy.ts", import.meta.url)
  .pathname;
const dailyWorker = new URL(
  "../../../../skills/owner-proxy/scripts/lib/learning-daily-command.ts",
  import.meta.url
).pathname;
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
  type?:
    | "comment.answered"
    | "message.answered"
    | "artifact.version"
    | "artifact.changes_requested"
    | "ask.answered";
  issue?: string | null;
  artifact?: string;
  ask?: string;
  commentAt?: string;
  privateProject?: boolean;
  excerpt?: string;
  version?: number;
  payload?: Record<string, unknown>;
};
type NativeAnswer = { user: string; text: string; selected: string[]; at: string; act?: unknown };
type FixtureVersion = {
  number: number;
  markdown: string;
  paragraphIds?: string[];
  summary?: string;
  created_at?: string;
  authors?: { kind: string; id: string; proven: boolean }[];
};
type State = {
  paragraphs: string[];
  asks: NativeAsk[];
  faults: string[];
  posts: string[];
  questionPostAsking?: { key: string; timestamps: string[] }[];
  calls: string[];
  requests?: { argv: string[]; stdin?: string }[];
  edits: unknown[];
  days?: string[];
  otherSpecInCase?: boolean;
  modelFault?: string;
  modelPhases?: string[];
  keysExpired?: boolean;
  editFaults?: string[];
  approvalFaults?: string[];
  noticeFaults?: string[];
  noticeIssue?: string;
  noticeIssues?: string[];
  noticeBlock?: string;
  notices?: { id: string; body: string }[];
  missingProposalCreator?: boolean;
  proposalSlugMoves?: boolean;
  events?: SourceEvent[];
  eventsAfterHead?: SourceEvent[];
  truncateAscendingPage?: boolean;
  unreadableProject?: string;
  unreadableAsks?: string;
  unavailableIssueEventHead?: string;
  modelInputs?: string[][];
  modelLinks?: string[][];
  searchResults?: { kind: string; id: string; author?: unknown; ask?: unknown }[];
  answers?: Record<string, { answer: NativeAnswer; fault?: string }>;
  changeAskMetadataOnRead?: boolean;
  missingRead?: { path: string; after?: number; once?: boolean; status?: number };
  interruptModelPhase?: "find" | "check";
  previousAnswers?: Record<string, NativeAnswer[]>;
  replaceAnswerOnHistoryRead?: { path: string; askId: string; answer: NativeAnswer };
  withdrawAfterFirstEdit?: string[];
  insertParagraph?: string;
  commentReadStatus?: 404 | 503;
  laterOwnerText?: string;
  wrongHistoricalBlock?: boolean;
  wrongHistoricalVersion?: boolean;
  wrongHistoricalMarkdown?: string;
  historyReads?: string[];
  versions?: FixtureVersion[];
  proposalFaults?: string[];
  proposalPosts?: string[];
  proposals?: Proposal[];
  issueEventGap?: number;
  draft?: boolean;
  approveOnEdit?: number;
  racedApproval?: number;
  truncateStore?: boolean;
  omitStoreProject?: string;
  approvalRequests?: { summary: string; ask: NativeAsk }[];
  crossSpecFromOwner?: boolean;
};

const nativePreload = String.raw`import assert from 'node:assert/strict';
import { fstatSync, readFileSync, statSync, writeFileSync } from 'node:fs';
import { openLedger } from ${JSON.stringify(ledgers)};
const source = ${JSON.stringify(source)};
const eventTypes = new Set(${JSON.stringify(Object.keys(EVENT_TYPE_MEMBERS))});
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

export async function runNative(command, args, input, env, interrupt) {
const stdin = input instanceof Blob ? await input.text() : undefined;
const path = env.T7_DAILY_STATE;
const state = JSON.parse(readFileSync(path, 'utf8'));
const save = () => writeFileSync(path, JSON.stringify(state));
let stdout = '';
const respond = (value) => { stdout = JSON.stringify(value); };
const finish = (code, status = 200, stderr = '') => ({ code, status, stdout, stderr });
const refuse = (status, code, error = code) => {
  respond({ code, error });
  return finish(1, status, 'dispatch: status: ' + status);
};
const bad = (condition, code = 'INVALID_QUERY') => {
  if (!condition) throw Object.assign(new Error(code), { refusal: code });
};
const timestamp = (value) => Date.parse(value) * 1000 +
  Number((/\.\d{3}(\d{1,3})(?:Z|[+-]\d\d:\d\d)$/.exec(value)?.[1] ?? '').padEnd(3, '0'));
const eventTime = (value, micros = 0) => value.replace(/(?:\.(\d{1,6}))?Z$/, (_, fraction = '') =>
  '.' + (fraction ? fraction.padEnd(6, '0') : String(micros).padStart(6, '0')) + 'Z');
const user = (id = owner) => ({ kind: 'user', id, proven: true });
const actor = () => ({ kind: 'session', id: env.OMP_SESSION_ID, proven: true });
const documentAt = '2026-12-29T21:00:00.000002Z';
const versionAt = '2026-12-29T21:00:00.000001Z';
const markdownNow = () => state.paragraphs.join('\n\n') + '\n';
const paragraphIds = () => state.paragraphIds ?? state.paragraphs.map((_, i) => blockId(i));
const versionPoint = ({ number, summary = null, authors = [], created_at }) => ({
  number, named: false, summary, authors, created_at,
});
const baseline = () => ({ number: 1, created_at: versionAt,
  markdown: state.baselineMarkdown ?? markdownNow(),
  paragraphIds: state.baselineParagraphIds ?? paragraphIds() });
const versions = () => {
  const points = state.versions ?? [];
  return (points.some(({ number }) => number === 1) ? points : [baseline(), ...points])
    .slice().sort((left, right) => left.number - right.number);
};
const blocksFor = (markdown, historical, ids) => {
  let offset = 0;
  return markdown.trimEnd().split('\n\n').map((text, i) => {
    const from = offset;
    const to = offset + Buffer.byteLength(text);
    offset = to + 2;
    const id = historical && state.wrongHistoricalBlock && i === 0 ? blockId(99) : ids?.[i] ?? blockId(i);
    return { id, type: 'paragraph', ...(historical ? {} : { token: 'token-' + i + '-' + text }), from, to };
  });
};
const defaults = (state.days ?? ['2026-12-30']).map((day) => ({
  id: day === '2026-12-31' ? 13 : 12,
  at: eventTime(new Date(Date.parse(day) - 3_600_000).toISOString().replace('.000Z', 'Z'), day === '2026-12-31' ? 13 : 12),
  text: 'Require restore checks before moving traffic or deleting a replica.',
}));
const allSources = () => state.events ?? defaults;
const postOf = (event) => ({
  id: sourceId(event.id), body: event.text, author: user(),
  project: event.project ?? 'CASE',
  issue_key: event.issue === undefined ? (event.project ?? 'CASE') + '-24' : event.issue,
  artifact_id: event.artifact ?? null, created_at: event.commentAt ?? eventTime(event.at),
  ...(event.ask && { ask_id: event.ask }),
});
if (command === 'tq') {
  assert.deepEqual(args.slice(0, 3), ['sql', '--format', 'JSONEachRow']);
  assert.equal(args.at(-1), '-');
  const sql = stdin;
  assert.match(sql, /FROM events\.dispatch_events_public/i);
  const [, upper] = /issued_at (<|<=) \{to:/.exec(sql) ?? [];
  assert(upper, 'Missing event-store cutoff');
  const params = Object.fromEntries(args.filter((_, i) => args[i - 1] === '--param').map((value) => value.split('=')));
  const from = timestamp(params.from.replace(' ', 'T') + 'Z');
  const to = timestamp(params.to.replace(' ', 'T') + 'Z');
  state.calls.push('event store');
  (state.requests ??= []).push({ argv: [command, ...args] });
  save();
  const rows = (state.truncateStore ? [] : allSources()).filter((row) =>
    !row.type && !row.privateProject && (row.project ?? 'CASE') !== state.omitStoreProject &&
    row.id > Number(params.after) && row.id <= Number(params.head) &&
    (Number(params.after) > 0 || timestamp(row.at) >= from) &&
    (upper === '<=' ? timestamp(row.at) <= to : timestamp(row.at) < to))
    .sort((a, b) => timestamp(a.at) - timestamp(b.at) || a.id - b.id)
    .map((row) => ({
      event_id: String(row.id), issued_at: new Date(row.at).toISOString(),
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
  save();
  return finish(76);
}
if (command === 'omp') {
  state.calls.push('model');
  const data = JSON.parse(stdin.split('\n').at(-1));
  (state.modelPhases ??= []).push(data.phase);
  if (state.interruptModelPhase === data.phase) {
    save();
    interrupt();
  }
  assert(data.sources.length > 0);
  if (data.phase === 'find') {
    (state.modelInputs ??= []).push(data.sources.map(({ text }) => text));
    (state.modelLinks ??= []).push(data.sources.map(({ link }) => link));
    save();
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
  save();
  if (state.modelFault === 'check refusal') return finish(7);
  const edits = data.documents.flatMap(({ artifact, project, paragraphs }) => {
    const source = state.crossSpecFromOwner
      ? data.sources.find((source) => source.specEdit)
      : data.sources.find((source) => source.project === project);
    if (!source) return [];
    if (state.insertParagraph)
      return [{ artifact, block: null, source: source.link, text: state.insertParagraph }];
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
const arg = (name) => args.includes(name) ? args[args.indexOf(name) + 1] : undefined;
const method = arg('--method') ?? 'GET';
const pathArg = arg('--path');
if (!pathArg?.startsWith('/') || pathArg.startsWith('//')) return refuse(400, 'INVALID_QUERY');
const url = new URL(pathArg, 'http://fixture.invalid');
const route = url.pathname;
const parts = route.split('/');
const uuid = /^[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}$/i;
const artifact = parts[3] === 'artifacts' ? parts[4] : undefined;
const specArtifact = artifact === spec || artifact === otherSpec;
const artifactProject = artifact === otherSpec && !state.otherSpecInCase ? 'OTHER' : 'CASE';
const root = artifact && '/api/v1/artifacts/' + artifact;
const issue = parts[3] === 'issues' ? parts[4] : undefined;
const issueRoot = issue && '/api/v1/issues/' + issue;
const noticeIssues = state.noticeIssues ?? (state.noticeIssue ? [state.noticeIssue] : []);
const knownIssue = issue && ['CASE-24', 'CASE-88', 'CASE-89', 'CASE-99', 'OTHER-24', ...noticeIssues]
  .includes(issue) || allSources().some((event) => issue && postOf(event).issue_key === issue);
const fitsScope = (ask) => issue ? ask.issue_key === issue : ask.artifact_id === artifact;
const document = (project, id) => {
  const name = id === otherSpec && state.otherSpecInCase ? 'spec-support' : 'spec-service';
  return { id, kind: 'doc', name: name + '.md', slug: name + '-md', project, issue_key: null,
    created_at: documentAt, session_id: null, primary: false, ref_key: project + '/' + name + '-md', created_by: user() };
};
const query = url.searchParams;
const params = (names = '') => {
  const allowed = names.split(' ');
  for (const name of query.keys()) {
    bad(allowed.includes(name));
    if (name !== 'kind') bad(query.getAll(name).length === 1);
  }
  if (query.has('as_of')) bad(/^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(?:\.\d+)?(?:Z|[+-]\d\d:\d\d)$/.test(query.get('as_of')) &&
    Number.isFinite(timestamp(query.get('as_of'))));
  return query.get('as_of');
};
const integer = (name, fallback, min, max, code = 'INVALID_QUERY') => {
  const value = query.get(name);
  if (value === null) return fallback;
  bad(/^\+?\d+$/.test(value) && Number(value) >= min && Number(value) <= max, code);
  return Number(value);
};
const writeKey = /^owner-proxy:[a-f0-9]{64}$/;
const markedKey = (text) => typeof text === 'string' &&
  /(?:^|\n)(?:Owner proxy request key: |Write key: )(owner-proxy:[a-f0-9]{64})(?=\n|$)/.exec(text)?.[1];
if (state.keysExpired) {
  state.receiptCache = {};
  delete state.keysExpired;
}
state.calls.push(method + ' ' + route);
(state.requests ??= []).push({ argv: [command, ...args], stdin });
try {
if (method === 'GET' && state.missingRead?.path === arg('--path')) {
  state.missingRead.after ??= 0;
  if (state.missingRead.after === 0) {
    const status = state.missingRead.status ?? 404;
    if (state.missingRead.once) delete state.missingRead;
    return refuse(status, status === 404 ? 'NOT_FOUND' : 'INTERNAL');
  }
  state.missingRead.after--;
}
if (issue && !knownIssue) return refuse(404, 'ISSUE_NOT_FOUND');
if (artifact && !uuid.test(artifact) && !route.endsWith('/edits'))
  return refuse(404, route.endsWith('/text') ? 'ARTIFACT_TEXT_NOT_FOUND' : 'ARTIFACT_NOT_FOUND');
if (method === 'POST') {
  params();
  assert.equal(arg('--body-file'), '-');
  const key = arg('--idempotency-key');
  if (!writeKey.test(key)) {
    respond({ status: 'refused', code: 'IDEMPOTENCY_KEY_INVALID' });
    return finish(1, 400);
  }
  assert(args.includes('--keyed-outcome'));
  let body;
  try { body = JSON.parse(stdin); } catch { body = null; }
  const rejected = (code, status = 400) => {
    respond({ status: 'refused', code });
    return finish(1, status);
  };
  if (!body || typeof body !== 'object' || Array.isArray(body)) return rejected('INVALID_JSON');
  const isAsk = specArtifact && route === root + '/asks' || issue && route === issueRoot + '/asks';
  const isProposal = issue && route === issueRoot + '/artifacts';
  const isEdit = specArtifact && route === root + '/edits';
  if (!isAsk && !isEdit && !isProposal &&
      !(specArtifact && route === root + '/approval-requests') &&
      !(issue && route === issueRoot + '/comments')) return refuse(404, 'NOT_FOUND');
  if (isAsk) {
    state.posts.push(key);
    if (state.questionPostAsking) {
      const rows = await openLedger(env.T7_DAILY_LEDGER).readDays();
      const timestamps = rows.filter((row) =>
        row.type === 'learning_batch' && row.state === 'asking' && row.request_key === key
      ).map(({ at }) => at);
      state.questionPostAsking.push({ key, timestamps });
    }
  }
  if (isProposal) (state.proposalPosts ??= []).push(key);
  const cached = (state.receiptCache ??= {})[key];
  if (cached) {
    if (route !== cached.route || stdin !== cached.stdin) return rejected('IDEMPOTENCY_KEY_REUSED', 422);
    if (cached.lostReceipt) {
      respond({ status: 'committed_no_receipt' });
      return finish(0, 409);
    }
    respond({ status: 'replayed', receipt: cached.receipt });
    return finish(0, isEdit ? 200 : 201);
  }
  const commit = (receipt, fault, visibleReceipt = receipt) => {
    const lostReceipt = fault === 'committed recovered';
    state.receiptCache[key] = { route, stdin, receipt, lostReceipt };
    if (fault === 'commit then die') {
      save();
      interrupt();
      return finish(1);
    }
    respond(lostReceipt ? { status: 'committed_no_receipt' } : { status: 'created', receipt: visibleReceipt });
    return finish(0, lostReceipt ? 409 : isEdit ? 200 : 201);
  };
  const pending = (status) => {
    respond({ status });
    return finish(0, 409);
  };
  if (isAsk) {
    if (typeof body.question !== 'string') return rejected('INVALID_JSON');
    if (body.question.length > 1000) return rejected('CAP_EXCEEDED');
    if (!body.question.trim()) return rejected('INVALID_ASK');
    const options = body.options ?? [];
    if (!Array.isArray(options) || options.some((option) => !option ||
        (option.label != null && typeof option.label !== 'string') ||
        (option.description != null && typeof option.description !== 'string')))
      return rejected('INVALID_JSON');
    if (options.length > 8) return rejected('CAP_EXCEEDED');
    const labels = options.map(({ label }) => label?.trim() ?? '');
    if (labels.some((label) => !label) || new Set(labels).size !== labels.length)
      return rejected('INVALID_ASK');
    const lineFeeds = (text) => text.replace(/\r\n?/g, '\n');
    const wording = options.reduce((units, option, index) =>
      units + labels[index].length + lineFeeds(option.description ?? '').length, lineFeeds(body.question).length);
    if (wording > 32000) return rejected('CAP_EXCEEDED');
    const logical = markedKey(body.question);
    assert(logical && body.question.endsWith(logical));
    assert.equal(body.asked_of, owner);
    assert.equal(body.multiple, true);
    assert.equal(body.anchor, undefined);
    assert.deepEqual(Object.keys(body).sort(), ['asked_of', 'multiple', 'options', 'question']);
    const fault = state.faults.shift();
    if (fault === 'transport lost') return finish(1, 200, 'dispatch: connection reset');
    if (fault === 'refused') return rejected('ISSUE_CLOSED', 409);
    if (fault === 'in_flight' || fault === 'committed missing')
      return pending(fault === 'in_flight' ? 'in_flight' : 'committed_no_receipt');
    const offset = state.asks.length;
    const ask = {
      ...body, id: '861ed017-ac56-4ae6-9b40-' + String(offset).padStart(12, '0'),
      kind: 'question', issue_key: issue ?? null, artifact_id: issue ? null : artifact,
      opened_event_id: 341 + offset, seq: 2 + offset, state: 'open', answer: null,
      created_at: body.options.some(({ description }) => description.startsWith('Revert this previously applied edit.'))
        ? '2027-01-01T00:10:00.000003Z'
        : '2026-12-30T00:09:00.' + String(100001 + offset) + 'Z',
      project: issue?.split('-')[0] ?? artifactProject, author: actor(),
    };
    if (fault === 'wrong key') ask.question = ask.question.replace(logical, logical + '-foreign');
    if (fault === 'wrong session') ask.author.id = 'foreign-session';
    if (fault === 'delegated writer') ask.author.act = { session: env.OMP_SESSION_ID, session_proven: true, token_id: spec };
    if (fault === 'wrong receipt') ask.foreignReceipt = true;
    state.asks.push(ask);
    const receipt = fault === 'null receipt' ? { ...ask, id: null, opened_event_id: null } :
      ask.foreignReceipt ? { ...ask, opened_event_id: 999 } : ask;
    return commit(ask, ['wrong key', 'wrong session', 'delegated writer'].includes(fault)
      ? 'committed recovered' : fault, receipt);
  } else if (isProposal) {
    if (typeof body.name !== 'string' || !body.name.trim() || typeof body.content !== 'string')
      return rejected('INVALID_ARTIFACT');
    assert.deepEqual(Object.keys(body).sort(), ['content', 'name', 'summary']);
    assert.match(body.summary, writeKey);
    assert.equal(body.name, 'learning-proposal-' + body.summary.slice('owner-proxy:'.length) + '.md');
    const fault = state.proposalFaults?.shift();
    if (fault === 'refused') return rejected('ISSUE_CLOSED', 409);
    if (fault === 'in_flight') return pending('in_flight');
    const proposals = state.proposals ??= [];
    const prior = proposals.findLast(({ issue: where, name }) => where === issue && name === body.name);
    const proposal = {
      id: prior?.id ?? '5a1dd790-448b-42b4-b63c-' + String(proposals.length).padStart(12, '0'),
      slug: body.name.replace('.', '-'), name: body.name, issue,
      version: (prior?.version ?? 0) + 1, summary: body.summary,
      seq: 30 + proposals.length, event: 541 + proposals.length,
      session: env.OMP_SESSION_ID, markdown: body.content,
      created_at: '2026-12-30T00:09:00.' + String(200001 + proposals.length) + 'Z',
    };
    proposals.push(proposal);
    const version = versionPoint({ ...proposal, number: proposal.version, authors: [actor()] });
    const created = { id: proposal.id, kind: 'doc', issue_key: issue, slug: proposal.slug,
      name: proposal.name, project: issue.split('-')[0], created_at: proposal.created_at,
      created_by: actor(), versions: [version] };
    return commit({ artifact: created, version }, fault);
  } else if (specArtifact && route === root + '/edits') {
    if (!Array.isArray(body.ops) || body.ops.length !== 1) return rejected('INVALID_JSON');
    const [operation] = body.ops;
    const fields = {
      replace: ['op', 'find', 'with'],
      insert: ['op', 'after', 'markdown'],
      delete: ['op', 'block'],
    }[operation?.op];
    if (!fields || Object.keys(operation).length !== fields.length ||
        fields.some((field) => typeof operation[field] !== 'string'))
      return rejected('INVALID_OP');
    const fault = state.editFaults?.shift();
    if (fault === 'refused' || body.precondition?.document !== 'revision-' + state.edits.length)
      return rejected('PRECONDITION_FAILED', 409);
    const inFlight = state.inFlightEditWriters ??= {};
    if (fault === 'in_flight') {
      inFlight[body.summary] = env.OMP_SESSION_ID;
      return pending('in_flight');
    }
    const directDraft = state.draft && !state.racedApproval;
    const reversing = state.racedApproval && state.edits.length === state.approveOnEdit &&
      state.asks.some((ask) => ask.options.some(({ label, description }) =>
        description.startsWith('Select to keep this edit.') &&
        state.answers?.[ask.id] && !state.answers[ask.id].answer.selected.includes(label)));
    const selectedRevert = state.asks.some((ask) => ask.options.some(({ label, description }) =>
      description.startsWith('Revert this previously applied edit.') &&
      state.answers?.[ask.id]?.answer.selected.includes(label) &&
      body.summary.startsWith('Learning edit: dispatch://' + ask.issue_key + '/ask/' + ask.id + ' ' + label + '\n')));
    assert(directDraft || [...Object.values(state.answers ?? {})].some(({ answer }) => answer.user === owner && !answer.act));
    assert.deepEqual(body.precondition, { document: 'revision-' + state.edits.length });
    assert.equal(body.delete_count, 0);
    const ids = paragraphIds();
    const index = operation.op === 'insert' ? ids.length :
      operation.op === 'delete' ? ids.indexOf(operation.block) : state.paragraphs.indexOf(operation.find);
    assert(index >= 0);
    const old = operation.op === 'insert' ? null : state.paragraphs[index];
    const text = operation.op === 'insert' ? operation.markdown :
      operation.op === 'delete' ? '' : operation.with;
    if (operation.op === 'replace')
      assert.equal(text, reversing || selectedRevert ? ${JSON.stringify(initial)}[index] : nextText(index));
    if (operation.op === 'insert') assert.equal(operation.after, 'end');
    const logical = directDraft || reversing ? body.summary : markedKey(body.summary);
    assert.match(logical, writeKey);
    if (!directDraft && !reversing) assert(state.asks.some((ask) => ask.options.some(({ label, description }) => {
      if (!state.answers?.[ask.id]?.answer.selected.includes(label) ||
          body.summary !== 'Learning edit: dispatch://' + ask.issue_key + '/ask/' + ask.id + ' ' + label + '\nWrite key: ' + logical)
        return false;
      const change = 'Old: ' + JSON.stringify(old) + '\nNew: ' + JSON.stringify(text);
      if (description.includes(change)) return true;
      return (state.proposals ?? []).some(({ issue, id, slug, markdown }) =>
        (description.includes('/api/v1/artifacts/' + id + '/versions/1?download=true') ||
          description.includes('dispatch://' + issue + '/artifact/' + slug + '@v1')) &&
        markdown.includes(change));
    })));
    state.baselineMarkdown ??= markdownNow();
    state.baselineParagraphIds ??= [...ids];
    const previousNumber = versions().at(-1).number;
    if (directDraft && state.edits.length + 1 === state.approveOnEdit)
      state.racedApproval = previousNumber;
    if (operation.op === 'insert') {
      state.nextBlock ??= ids.length;
      ids.push(blockId(state.nextBlock++));
      state.paragraphs.push(text);
    } else if (operation.op === 'delete') {
      ids.splice(index, 1);
      state.paragraphs.splice(index, 1);
    } else {
      state.paragraphs[index] = text;
    }
    state.paragraphIds = ids;
    state.edits.push(operation);
    const approved = { number: previousNumber + 1, summary: body.summary,
      created_at: env.T7_DAILY_NOW?.startsWith('2027-01-01')
        ? eventTime(env.T7_DAILY_NOW.replace(/\.\d+Z$/, 'Z'), state.edits.length)
        : state.edits.length === 1 ? '2026-12-31T01:01:00.000001Z' : '2026-12-31T01:03:00.000001Z',
      authors: [{ ...actor(), ...(fault === 'commit then refuse' && inFlight[body.summary] &&
        { id: inFlight[body.summary] }) }],
      markdown: markdownNow(),
      paragraphIds: [...ids],
    };
    (state.versions ??= []).push(approved);
    if (state.edits.length === 1 && state.withdrawAfterFirstEdit) {
      const ask = state.asks.find(({ id }) => body.summary.includes('/ask/' + id + ' '));
      const previous = ask && state.answers?.[ask.id]?.answer;
      assert(previous && previous.user === owner);
      (state.previousAnswers ??= {})[ask.id] = [previous];
      state.answers[ask.id] = { answer: { ...previous, selected: state.withdrawAfterFirstEdit,
        at: '2026-12-31T01:02:00.000001Z' } };
    }
    if (state.laterOwnerText && operation.op === 'replace') {
      state.paragraphs[index] = state.laterOwnerText;
      state.versions.push({ number: approved.number + 1, created_at: '2026-12-31T01:02:00.000001Z',
        authors: [user()], markdown: markdownNow(), paragraphIds: [...ids] });
    }
    delete inFlight[body.summary];
    if (fault === 'commit then refuse') return rejected('PRECONDITION_FAILED', 409);
    return commit({ applied: 1, changed: true, lost_ops: [], unchanged_ops: [],
      token: 'revision-' + state.edits.length, version: versionPoint(approved) }, fault);
  } else if (specArtifact && route === root + '/approval-requests') {
    if (typeof body.summary !== 'string') return rejected('INVALID_JSON');
    if (body.summary.length > 1000) return rejected('CAP_EXCEEDED');
    if (!body.summary.trim()) return rejected('SUMMARY_INPUT');
    const logical = markedKey(body.summary);
    assert(logical && body.summary.endsWith(logical));
    assert.deepEqual(Object.keys(body), ['summary']);
    const fault = state.approvalFaults?.shift();
    if (fault === 'refused') return rejected('NO_VERSION', 409);
    if (fault === 'in_flight') return pending('in_flight');
    const version = versions().at(-1).number;
    const requests = state.approvalRequests ??= [];
    const index = requests.length;
    const approvalAsk = {
      id: '7543dbe0-da7a-4414-b86b-' + String(index).padStart(12, '0'),
      opened_event_id: 900 + index,
      kind: 'approval', artifact_id: artifact, issue_key: null,
      question: 'Approve spec-service.md (version ' + version + ')? ' + body.summary,
      project: artifactProject, author: actor(), state: 'open', answer: null,
      approval: { documents: [{ artifact_id: artifact, version, requested_version: version }] },
    };
    requests.push({ summary: body.summary, ask: approvalAsk });
    return commit({ artifact_id: artifact, version, ask: approvalAsk, approval: approvalAsk.approval,
      coverage: [] }, fault);
  } else if (issue && route === issueRoot + '/comments') {
    if (typeof body.body !== 'string' || !body.body.trim()) return rejected('INVALID_COMMENT');
    assert(markedKey(body.body));
    assert.deepEqual(body.mentions, [{ target: 'person:' + owner }]);
    assert.deepEqual(Object.keys(body).sort(), ['body', 'mentions']);
    const fault = state.noticeFaults?.shift();
    if (fault === 'refused') return rejected('ISSUE_CLOSED', 409);
    if (fault === 'in_flight') return pending('in_flight');
    const notices = state.notices ??= [];
    const notice = { id: sourceId(801 + notices.length), body: body.body, issue_key: issue,
      artifact_id: null, author: actor(), created_at: '2026-12-31T01:04:00.' +
        String(100001 + notices.length) + 'Z' };
    notices.push(notice);
    return commit(notice, fault);
  } else return refuse(404, 'NOT_FOUND');
} else if (method !== 'GET') {
  return route.startsWith('/api/v1/') ? refuse(404, 'NOT_FOUND') : refuse(405, 'METHOD_NOT_ALLOWED');
} else if (route === '/api/v1/whoami') {
  params();
  if (state.faults[0] === 'before post') {
    state.faults.shift();
    save();
    interrupt();
    return finish(1);
  }
  respond({ kind: 'agent', session: env.OMP_SESSION_ID, owner, scopes: ['person'],
    cut: null, project: null, service: null, member_kind: 'full', sign_in_required: false });
} else if (/^\/api\/v2\/projects\/[A-Z][A-Z0-9]*\/access$/.test(route)) {
  params();
  const project = route.split('/')[4];
  const event = allSources().find((row) => (row.project ?? 'CASE') === project);
  if (!event && project !== 'CASE') return refuse(404, 'NOT_FOUND');
  respond({ project, owner, visibility: event?.privateProject ? 'private' : 'public', people: [] });
} else if (route === '/api/v2/events') {
  const declared = ['after', 'before', 'limit', 'offset', 'session', 'sort'];
  const unknown = [...query.keys()].sort().find((key) => !declared.includes(key));
  if (unknown) {
    respond({ code: 'QUERY_KEY_UNKNOWN', key: unknown, declared,
      error: 'this route does not declare the query key ' + JSON.stringify(unknown) + '; it declares ' + declared.join(', ') });
    return finish(1, 400);
  }
  params(declared.join(' '));
  const limit = integer('limit', 1000, 1, 1000, 'INVALID_LIMIT');
  const offset = integer('offset', 0, 0, Number.MAX_SAFE_INTEGER, 'INVALID_OFFSET');
  const after = integer('after', 0, 0, Number.MAX_SAFE_INTEGER, 'POSITION_INVALID');
  const before = integer('before', Infinity, 0, Number.MAX_SAFE_INTEGER, 'POSITION_INVALID');
  const sort = query.get('sort') ?? (query.has('before') && !query.has('after') ? '-id' : 'id');
  bad(sort === 'id' || sort === '-id');
  const descending = sort === '-id';
  const sources = allSources();
  bad(after <= sources.reduce((highest, { id }) => Math.max(highest, id), 0), 'POSITION_INVALID');
  const events = sources.filter(({ id }) => id > after && id < before)
    .sort((left, right) => descending ? right.id - left.id : left.id - right.id);
  if (descending && limit === 1 && state.eventsAfterHead) {
    state.events = [...sources, ...state.eventsAfterHead];
    delete state.eventsAfterHead;
  }
  const size = state.truncateAscendingPage && !descending ? 1 : limit;
  const items = events.slice(offset, offset + size).map((event) => {
    const post = postOf(event);
    const point = event.type === 'artifact.version' && versions().find(({ number }) => number === event.version);
    if (event.type === 'artifact.version') assert(point, 'Native event names a stored version');
    return {
      id: event.id, seq: event.id, type: event.type ?? 'comment.created',
      issue_key: post.issue_key, artifact_id: post.artifact_id, project: post.project,
      created_at: eventTime(event.at), actor: user(), notify: false,
      payload: point ? { artifact_id: post.artifact_id, version: versionPoint(point) } :
        event.payload ?? { ...post, ...(event.excerpt !== undefined && { body: event.excerpt, body_truncated: true }) },
    };
  });
  respond({ items, total: null, limit, offset });
} else if (route === '/api/v1/search/results') {
  params('q project number_project status author updated_since keywords_only limit offset kind as_of');
  const q = query.get('q')?.trim() ?? '';
  const kind = query.getAll('kind');
  const filter = (key) => query.get(key) ?? '';
  bad(Array.from(q).length >= 2 || /^\d+$/.test(q));
  if (q.length > 1000) return refuse(400, 'CAP_EXCEEDED');
  bad(kind.every((value) => ['issue', 'document', 'comment', 'ask', 'message'].includes(value)));
  const project = filter('project').trim();
  const numberProject = filter('number_project').trim();
  bad(!project || /^[A-Z][A-Z0-9]{1,9}$/.test(project), 'INVALID_PROJECT');
  bad(!numberProject || /^[A-Z][A-Z0-9]{1,9}$/.test(numberProject), 'INVALID_NUMBER_PROJECT');
  bad(!query.has('keywords_only') || ['true', 'false'].includes(filter('keywords_only')), 'INVALID_KEYWORDS_ONLY');
  bad(!query.has('status') || ['triage', 'icebox', 'backlog', 'todo', 'in_progress',
    'testing', 'needs_review', 'retro', 'done'].includes(filter('status').trim()), 'INVALID_STATUS');
  bad(!query.has('author') || /^\S{1,320}$/.test(filter('author').trim()), 'INVALID_AUTHOR');
  bad(!query.has('updated_since') || Number.isFinite(timestamp(filter('updated_since'))), 'INVALID_UPDATED_SINCE');
  const limit = integer('limit', 20, 1, 50, 'INVALID_LIMIT');
  const offset = integer('offset', 0, 0, Number.MAX_SAFE_INTEGER, 'INVALID_OFFSET');
  const hits = (state.searchResults ?? []).filter((hit) => !kind.length || kind.includes(hit.kind));
  respond({ results: hits.slice(offset, offset + limit), total: hits.length, reachable: hits.length,
    limit, offset, took_ms: 0, query: { text: q }, filters: {} });
} else if (/^\/api\/v1\/(?:comments\/[^/]+|issues\/[^/]+\/messages\/[^/]+)$/.test(route)) {
  const kind = issue ? 'message' : 'comment';
  const cut = params(issue ? 'as_of' : 'as_of delivery_session delivery_target delivery_attempt');
  const id = parts.at(-1);
  bad(uuid.test(id), kind.toUpperCase() + '_ID_INPUT');
  const event = allSources().find((event) => sourceId(event.id) === id &&
    (issue ? event.type === 'message.answered' && postOf(event).issue_key === issue :
      !event.type || event.type === 'comment.answered'));
  const post = event ? postOf(event) : !issue && state.notices?.find((notice) => notice.id === id);
  if (!post || cut && timestamp(post.created_at) > timestamp(cut))
    return refuse(404, kind === 'comment' ? 'COMMENT_NOT_FOUND' : 'MESSAGE_NOT_FOUND');
  if (event?.excerpt !== undefined && cut) assert.equal(cut, post.created_at);
  if (event?.excerpt !== undefined && state.commentReadStatus)
    return refuse(state.commentReadStatus, state.commentReadStatus === 404 ? 'COMMENT_NOT_FOUND' : 'INTERNAL');
  respond({ [kind]: post, replies: [] });
} else if (route === '/api/v1/references') {
  params('to from kind since dependency_kind view');
  const to = query.get('to');
  const from = query.get('from');
  bad(Boolean(to) !== Boolean(from), 'INVALID_REFERENCE');
  const match = /^dispatch:\/\/([A-Z][A-Z0-9]*)\/artifact\/spec-service-md#b-([\w-]+)(?:@v([1-9]\d*))?$/.exec(to ?? from);
  if (!match) return refuse(400, 'INVALID_REFERENCE');
  const [, project, block, pinned] = match;
  integer('since', 0, 0, Number.MAX_SAFE_INTEGER, 'INVALID_SINCE');
  bad(!query.has('dependency_kind') || ['build', 'runtime'].includes(query.get('dependency_kind')));
  bad(!query.has('view') || query.get('view') === 'node');
  if (!['CASE', 'OTHER'].includes(project)) return refuse(404, 'NOT_FOUND');
  const live = paragraphIds().indexOf(block);
  const point = pinned ? versions().find(({ number }) => number === Number(pinned)) : undefined;
  const historical = point && blocksFor(point.markdown, false, point.paragraphIds)
    .findIndex(({ id }) => id === block);
  if (pinned ? !point || historical < 0 : live < 0) return refuse(404, 'NOT_FOUND');
  const pinnedText = point && point.markdown.trimEnd().split('\n\n')[historical];
  const document = 'dispatch://' + project + '/artifact/spec-service-md';
  const pin = point && {
    version: point.number, ref: document + '#b-' + block + '@v' + pinned, text: pinnedText,
    state: live < 0 ? 'removed' : state.paragraphs[live] === pinnedText ? 'unchanged' : 'changed',
    ...(live < 0 && { removed_version: versions().find(({ number, paragraphIds }) =>
      number > point.number && paragraphIds && !paragraphIds.includes(block))?.number }),
  };
  const edges = to && live >= 0 && !query.has('view') &&
    (!state.noticeBlock || state.noticeBlock === block) ? noticeIssues.map((citingIssue) => ({
    direction: 'in', kind: 'mentions', node: {
      kind: 'block', issue_key: citingIssue, document: 'dispatch://' + citingIssue + '/spec',
      parent: { kind: 'artifact', id: otherSpec },
    }
  })) : [];
  respond({ node: { kind: 'block', project, block_id: block, document,
    state: live < 0 ? 'gone' : 'live', visibility: 'project',
    parent: { kind: 'artifact', id: project === 'OTHER' ? otherSpec : spec }, ...(pin && { pin }) },
    edges });
} else if (/^\/api\/v1\/projects\/[^/]+\/artifacts$/.test(route)) {
  const cut = params('unlinked include_deleted as_of');
  const project = parts[4];
  if (!['CASE', 'OTHER'].includes(project)) return refuse(404, 'PROJECT_NOT_FOUND');
  if (state.unreadableProject === project) return finish(75);
  bad(!query.has('include_deleted') || ['true', 'false'].includes(query.get('include_deleted')));
  const ids = project === 'OTHER' ? (state.otherSpecInCase ? [] : [otherSpec]) :
    state.otherSpecInCase ? [spec, otherSpec] : [spec];
  respond(cut && timestamp(cut) < timestamp(documentAt) ? [] : ids.map((id) => ({
    ...document(project, id),
    versions: versions().filter((point) => !cut || timestamp(point.created_at) <= timestamp(cut)).map(versionPoint),
  })));
} else if (specArtifact && route === root + '/text') {
  const cut = params('blocks as_of');
  if (cut && timestamp(cut) < timestamp(documentAt)) return refuse(404, 'NOT_FOUND');
  const point = cut && versions().findLast(({ created_at }) => timestamp(created_at) <= timestamp(cut));
  let markdown = point?.markdown ?? markdownNow();
  let number = point?.number ?? versions().at(-1).number;
  if (cut) {
    (state.historyReads ??= []).push(point && state.versions?.some(({ number }) => number === point.number) ?
      'version:' + point.number : cut);
    if (point && point.number > 1 && timestamp(point.created_at) === timestamp(cut)) {
      if (state.wrongHistoricalVersion) number = Math.max(1, number - 1);
      if (state.wrongHistoricalMarkdown !== undefined) markdown = state.wrongHistoricalMarkdown;
    }
  }
  respond({ markdown, token: 'revision-' + (cut ? Math.max(number - 1, 0) : state.edits.length),
    delete_count: 0, version: number, ...(query.get('blocks') === 'true' &&
      { blocks: blocksFor(markdown, Boolean(cut), point?.paragraphIds ?? (cut ? undefined : paragraphIds())) }) });
} else if (specArtifact && route === root + '/asks') {
  const cut = params('state as_of');
  const filter = query.get('state') ?? 'all';
  bad(['all', 'open', 'answered'].includes(filter), 'INVALID_ASK_STATE');
  if (state.unreadableAsks === artifactProject) return finish(75);
  respond(state.asks.filter(({ artifact_id, created_at }) => artifact_id === artifact &&
    (!cut || timestamp(created_at) <= timestamp(cut))).map((ask) => {
    const answer = state.answers?.[ask.id]?.answer;
    return answer && (!cut || timestamp(answer.at) <= timestamp(cut)) ?
      { ...ask, state: 'answered', answer } : ask;
  }).filter(({ state }) => filter === 'all' || state === filter));
} else if (specArtifact && route === root + '/reviews') {
  params();
  respond(state.draft && !state.racedApproval ? [] : [
    { artifact_id: artifact, version: state.racedApproval ?? 1, state: 'approved', kind: 'person', carries_version: null, actor: user() },
  ]);
} else if (specArtifact && route === root + '/events' || issue && route === issueRoot + '/events') {
  const cut = params('ids after before order limit as_of exclude_types');
  const replacement = state.replaceAnswerOnHistoryRead;
  if (replacement?.path === arg('--path')) {
    const prior = state.answers?.[replacement.askId]?.answer;
    assert(prior && prior.user === owner);
    ((state.previousAnswers ??= {})[replacement.askId] ??= []).push(prior);
    state.answers[replacement.askId] = { answer: replacement.answer };
    delete state.replaceAnswerOnHistoryRead;
  }
  const excludes = query.get('exclude_types')?.trim();
  const kinds = excludes ? excludes.split(',').map((type) => type.trim()) : [];
  bad(kinds.length <= 50 && kinds.every((type) => eventTypes.has(type)));
  const excluded = new Set(kinds);
  const ids = query.get('ids')?.trim();
  const selected = ids ? ids.split(',').map((id) => {
    bad(/^\+?\d+$/.test(id.trim()) && Number(id) > 0 && Number.isSafeInteger(Number(id)));
    return Number(id);
  }) : [];
  bad(selected.length <= 50);
  if (issue && state.unreadableAsks === 'CASE' && (!ids || ids === '341')) return finish(75);
  const after = integer('after', 0, 0, 2147483647);
  const before = integer('before', Infinity, 0, 2147483647);
  const limit = integer('limit', 200, 1, 200);
  const order = query.get('order') ?? 'asc';
  bad(order === 'asc' || order === 'desc');
  bad(!query.has('after') || (!query.has('before') && order !== 'desc'));
  const descending = !selected.length && (order === 'desc' || query.has('before'));
  if (issue && issue === state.unavailableIssueEventHead && descending && limit === 1)
    return refuse(500, 'INTERNAL', 'internal server error');
  const opened = state.asks.filter(fitsScope).map((ask) => {
    const { opened_event_id, seq, foreignReceipt, ...payload } = ask;
    if (state.answers?.[ask.id]?.fault === 'changed opening choices')
      payload.options = ask.options.map((option) => ({ ...option, description: 'Different opening wording' }));
    return { id: opened_event_id, seq, type: 'ask.opened',
      issue_key: ask.issue_key, artifact_id: ask.artifact_id, created_at: ask.created_at, actor: ask.author, payload };
  });
  const docs = (state.proposals ?? []).filter((proposal) => proposal.issue === issue).map((proposal) => {
    const actor = { kind: 'session', id: proposal.session, proven: true };
    const version = versionPoint({ ...proposal, number: proposal.version, authors: [actor] });
    return { id: proposal.event, seq: proposal.seq, created_at: proposal.created_at,
      issue_key: issue, artifact_id: proposal.version === 1 ? null : proposal.id, actor,
      ...(proposal.version === 1 ? { type: 'artifact.created', payload: { artifact: {
        id: proposal.id, name: proposal.name, slug: proposal.slug, kind: 'doc',
        issue_key: issue, ...(!state.missingProposalCreator && { created_by: actor }),
        versions: [version],
      } } } : { type: 'artifact.version', payload: { artifact_id: proposal.id, version } }) };
  });
  const answers = state.asks.flatMap((ask, i) => {
    const entry = state.answers?.[ask.id];
    const seq = 100 + i + (state.issueEventGap ?? 0);
    if (!fitsScope(ask) || !entry || entry.fault === 'missing event') return [];
    const options = entry.fault === 'changed answer choices'
      ? ask.options.map((option, i) => i === 0 ? { ...option, description: 'A differently worded edit' } : option)
      : ask.options;
    const issueKey = entry.fault === 'different issue event' ? 'CASE-89' : ask.issue_key;
    const ballots = [...(state.previousAnswers?.[ask.id] ?? []), entry.answer];
    return ballots.map((answer, revision) => ({
      id: 701 + i + revision * 1000, seq: seq + revision * 1000, type: 'ask.answered',
      issue_key: issueKey, artifact_id: ask.artifact_id, created_at: answer.at,
      actor: { ...user(answer.user), ...(answer.act && { act: answer.act }),
        ...(entry.fault === 'delegated event' && { act: { token_id: spec } }) },
      payload: { ...ask, state: 'answered', options,
        answer: { ...answer, ...(entry.fault === 'wrong ticks' && { selected: ['Edit 2'] }) },
        ...(revision > 0 && { previous_answer: ballots[revision - 1] }),
      },
    })).filter((_, index) => entry.fault !== 'unjoined replacement' || index > 0);
  });
  const intervening = Array.from({ length: issue === 'CASE-88' ? state.issueEventGap ?? 0 : 0 }, (_, i) => ({
    id: 400 + i, seq: 20 + i, type: 'issue.updated', issue_key: issue, artifact_id: null,
    actor: user(), created_at: '2026-12-30T00:09:00.' + String(300001 + i) + 'Z', payload: { key: issue },
  }));
  const actor = user();
  const history = issue ? [] : [
    { id: 111, seq: 1, type: 'artifact.created', artifact_id: artifact, actor, created_at: documentAt,
      payload: { artifact: { ...document(artifactProject, artifact), versions: [versionPoint(versions()[0])] } } },
    ...(state.racedApproval ? [{
      id: 112, seq: state.approveOnEdit + 1, type: 'artifact.approved', artifact_id: artifact, actor,
      created_at: state.approveOnEdit === 1 ? '2026-12-31T01:00:00.999999Z' : '2026-12-31T01:02:00.000001Z',
      payload: { artifact_id: artifact, version: state.racedApproval, kind: 'person', carries_version: null, actor },
    }] : []),
    ...(state.versions ?? []).filter(({ number }) => number > 1).map((version, i) => ({
      id: 113 + i, seq: 2 + i + Number(version.number > (state.racedApproval ?? Infinity)), type: 'artifact.version',
      artifact_id: artifact, actor: version.authors?.[0] ?? actor, created_at: version.created_at,
      payload: { artifact_id: artifact, version: versionPoint(version) },
    })),
  ];
  const approvals = issue ? [] : (state.approvalRequests ?? [])
    .filter(({ ask }) => ask.artifact_id === artifact)
    .map(({ ask }, i) => ({
      id: ask.opened_event_id, seq: 90 + i, type: 'ask.opened', artifact_id: artifact,
      issue_key: null, project: artifactProject, actor: ask.author, payload: ask,
      created_at: '2026-12-31T01:04:00.' + String(200001 + i) + 'Z',
    }));
  const notices = (state.notices ?? []).filter(({ issue_key }) => issue === issue_key).map((post, i) => ({
    id: 801 + i, seq: 10000 + i, type: 'comment.created', issue_key: issue, artifact_id: null,
    actor: post.author, created_at: post.created_at, payload: post,
  }));
  const sourceRecords = allSources().filter((event) => fitsScope(postOf(event)) && event.type !== 'artifact.version')
    .map((event) => {
      const post = postOf(event);
      return { id: event.id, seq: event.id, type: event.type ?? 'comment.created', issue_key: post.issue_key,
        artifact_id: post.artifact_id, actor: post.author, created_at: eventTime(event.at),
        project: post.project,
        payload: event.payload ?? { ...post, ...(event.excerpt !== undefined && { body: event.excerpt, body_truncated: true }) } };
    });
  const events = [...opened, ...docs, ...intervening, ...answers, ...history, ...approvals, ...notices, ...sourceRecords]
    .filter(({ type, created_at, id, seq }) => !excluded.has(type) &&
      (!cut || timestamp(created_at) <= timestamp(cut)) &&
      (selected.length ? selected.includes(id) : seq > after && seq < before));
  events.sort((left, right) => descending ? right.seq - left.seq : left.seq - right.seq);
  respond(selected.length ? events : events.slice(0, limit));
} else if (/^\/api\/v1\/(?:artifacts\/[^/]+|issues\/[^/]+\/artifacts\/[^/]+)(?:\/versions\/[^/]+)?$/.test(route)) {
  const numbered = parts.at(-2) === 'versions';
  const cut = params(numbered ? (issue ? 'blocks download task-identities' : 'blocks download task-identities as_of') : 'as_of');
  const rawNumber = numbered ? decodeURIComponent(parts.at(-1)) : '';
  const number = Number(rawNumber);
  if (numbered) bad(/^\+?\d+$/.test(rawNumber) && number >= 1 && number <= 2147483647,
    'INVALID_VERSION');
  const candidates = specArtifact ? [] : (state.proposals ?? []).filter((proposal) =>
    issue ? proposal.issue === issue && [proposal.slug, proposal.name].includes(parts[6]) : proposal.id === artifact);
  const first = candidates[0];
  const created = specArtifact ? documentAt : first?.created_at;
  if (!created || cut && timestamp(cut) < timestamp(created)) return refuse(404, 'ARTIFACT_NOT_FOUND');
  const points = (specArtifact ? versions() : candidates.map((proposal) => ({
    ...proposal, number: proposal.version, authors: [{ kind: 'session', id: proposal.session, proven: true }],
  }))).filter((point) => !cut || timestamp(point.created_at) <= timestamp(cut));
  if (numbered) {
    const point = points.find((point) => point.number === number);
    if (!point) return refuse(404, 'VERSION_NOT_FOUND');
    if (query.get('download') === 'true') stdout = point.markdown;
    else respond({ ...versionPoint(point), markdown: point.markdown,
      ...(query.get('blocks') === 'true' && { blocks: point.number === 1 ? [] : blocksFor(point.markdown, true, point.paragraphIds) }) });
  } else {
    const metadata = specArtifact ? document(artifactProject, artifact) : {
      id: issue && state.proposalSlugMoves ? '5a1dd790-448b-42b4-b63c-999999999999' : first.id,
      issue_key: first.issue, slug: first.slug, name: first.name, kind: 'doc', project: first.issue.split('-')[0],
      created_by: points[0].authors[0], created_at: first.created_at,
    };
    respond({ ...metadata, versions: points.map(versionPoint) });
  }
} else if (/^\/api\/v1\/asks\/[^/]+$/.test(route)) {
  const cut = params('as_of');
  const id = parts[4];
  bad(uuid.test(id) || /^[a-f0-9-]{8,35}$/i.test(id), 'ASK_ID_INPUT');
  const matches = [...state.asks, ...(state.approvalRequests ?? []).map(({ ask }) => ask)]
    .filter((ask) => ask.id.startsWith(id) && (!cut || !ask.created_at || timestamp(ask.created_at) <= timestamp(cut)));
  const seeded = allSources().filter((event) =>
    event.type === 'ask.answered' && typeof event.payload?.id === 'string' &&
    event.payload.id.startsWith(id) &&
    (!cut || timestamp(eventTime(event.at)) <= timestamp(cut)));
  const fallback = matches.length === 0 && seeded.length === 1 ? seeded[0].payload : undefined;
  if (matches.length !== 1 && !fallback) return refuse(404, 'NOT_FOUND');
  const opened = fallback ?? matches[0];
  const answers = [...(state.previousAnswers?.[opened.id] ?? []),
    fallback?.answer ?? state.answers?.[opened.id]?.answer]
    .filter((answer) => answer && (!cut || timestamp(answer.at) <= timestamp(cut)));
  const answer = answers.at(-1) ?? null;
  respond({ ask: { ...opened, state: answer ? 'answered' : 'open', answer,
    ...(state.changeAskMetadataOnRead && { referenced_by_count: state.requests.length }) },
    replies: [], edits: [], answers, followers: [], claimant: null, route: null,
    route_status: null, route_holder: null, route_status_reason: null });
} else if (issue && route === issueRoot) {
  params('as_of');
  respond({ key: issue, title: 'Fixture issue ' + issue, project: issue.split('-')[0],
    primary_artifact_id: noticeIssues.includes(issue) ? otherSpec : null, assignee: owner,
    asks: [], artifacts: [], children: [], progress: { tasks: null, children: null }, blocks: [] });
} else if (route === '/api/v1/inbox') {
  params('assignee project kind as_of');
  const kind = query.get('kind');
  bad(kind === null || kind === 'question' || kind === 'approval');
  const assignee = query.get('assignee');
  if (assignee && !['me', owner, 'unassigned'].includes(assignee))
    return refuse(400, 'ASSIGNEE_NOT_ALLOWED');
  respond(assignee === 'unassigned' ? [] : [
    ...state.asks, ...(state.approvalRequests ?? []).map(({ ask }) => ask),
  ].filter((ask) => (!kind || ask.kind === kind) && !state.answers?.[ask.id] &&
    (!query.has('project') || ask.project === query.get('project'))));
} else return refuse(404, 'NOT_FOUND');
return finish(0);
} catch (error) {
  if (!error.refusal) throw error;
  return refuse(400, error.refusal);
} finally {
  save();
}
}

export function installNativeFixture(interrupt) {
const actualDate = Date;
if (process.env.T7_DAILY_NOW) {
  const now = actualDate.parse(process.env.T7_DAILY_NOW);
  globalThis.Date = class FixtureDate extends actualDate {
    constructor(...args) { super(...(args.length ? args : [now])); }
    static now() { return now; }
  };
}
const spawn = Bun.spawn;
const fixtureCommands = ['dispatch', 'omp', 'gh', 'tq'];
Bun.spawn = (options, ...rest) => {
  if (Array.isArray(options) && options[0] === 'flock') {
    const fd = rest[0]?.stdin;
    if (typeof fd === 'number') {
      const reportPath = process.env.T7_DAILY_INTERRUPT_REPORT;
      if (reportPath) {
        const report = statSync(reportPath, { throwIfNoEntry: false });
        const input = fstatSync(fd);
        if (report && report.dev === input.dev && report.ino === input.ino)
          interrupt();
      }
    }
  }
  const command = options?.cmd?.[0];
  if (!fixtureCommands.includes(command)) return Reflect.apply(spawn, Bun, [options, ...rest]);
  const completed = runNative(command, options.cmd.slice(1), options.stdin, options.env ?? process.env, interrupt).catch((error) =>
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
}
`;

interface DailyRunResult {
  exitCode: number;
  stdout: string;
  stderr: string;
}

interface Fixture {
  read(): Promise<State>;
  run(
    day?: string,
    session?: string,
    startedAt?: string,
    options?: { interruptReportDelivery?: boolean }
  ): Promise<DailyRunResult>;
  request(
    path: string,
    write?: { key: string; body: Record<string, unknown> }
  ): Promise<{ status: number; exitCode: number; body: unknown }>;
  wakeWithDailyReview(): Promise<{ wake: string | null; work: unknown[] }>;
  stopWake(): Promise<void>;
  recordReview(text: string, answeredAt: string, review: number): Promise<void>;
  answer(selected: string[], text: string, answerFault?: string, askIndex?: number): Promise<void>;
  disableLearning(): Promise<void>;
  setLearningTo(destination: string): Promise<void>;
  useLegacyPendingAsk(): Promise<void>;
  update(changes: Partial<State>): Promise<void>;
  record(fields: Record<string, unknown>): Promise<void>;
  rows(): Promise<Record<string, unknown>[]>;
  reports(): Promise<Record<string, unknown>[]>;
  checkLegacy(): Promise<{ instructions: unknown; file: string; config: string }>;
  replaySameTimeAskStart(askId: string): Promise<void>;
  qualify(item: string): Promise<{
    error?: string;
    unreadable?: string;
    generated?: string[];
    disagreements?: Record<string, unknown>;
  }>;
  qualifyThroughJudge(
    item: string
  ): Promise<{ exitCode: number; stderr: string; decisionRequest: boolean }>;
  holds(
    refs: string[],
    includeGenerated?: boolean,
    stage?: "wake" | "judge"
  ): Promise<{ held: boolean[]; generated: string[] }>;
}

export async function withDailyLearningFixture(
  run: (fixture: Fixture) => Promise<void>,
  mode: "propose" | "off" | null = "propose",
  legacy = false,
  seedReviews = true,
  options?: { learningTo?: string | null; reportTo?: string }
) {
  const dir = mkdtempSync(join(memoryRoot(), "owner-proxy-daily-learning-"));
  onTestFinished(() => rm(dir, { recursive: true, force: true }));
  try {
    const config = join(dir, "proxy.yaml");
    const ledger = join(dir, "record.md");
    const state = join(dir, "state.json");
    const principles = join(dir, "principles.md");
    const reportPath = join(dir, "legion", "owner-proxy", "reports.jsonl");
    const preload = join(dir, "native-preload.mjs");
    const fixtureModule = join(dir, "native-fixture.mjs");
    const read = async (): Promise<State> => Bun.file(state).json();
    const save = async (value: State) => void (await Bun.write(state, JSON.stringify(value)));
    const env = {
      ...process.env,
      ...attestDispatchFixture(dir, "http://127.0.0.1:1"),
      XDG_STATE_HOME: dir,
      PATH: `${dir}:${process.env.PATH}`,
      BUN_OPTIONS: `--preload=${preload}`,
      T7_DAILY_STATE: state,
      T7_DAILY_LEDGER: ledger,
    };
    const learningTo =
      options?.learningTo === undefined ? "dispatch://CASE-88" : options.learningTo;
    await writeFile(
      config,
      `owner:\n  email: ${owner}\n  github: fixture-owner\nmodel: example/model\nledger: ${ledger}\nreport_to: ${options?.reportTo ?? `file:${reportPath}`}\nreview_at: 00:00Z\nprojects:\n  CASE: {}\nkinds:\n  approvals: off\n  questions: off\n  code_owner_reviews: off\n  deployments: off\n${mode ? `learning: ${mode}\n` : ""}${learningTo === null ? "" : `learning_to: ${learningTo}\n`}${legacy ? `principles:\n  path: ${principles}\ngithub:\n  orgs: [example]\n` : ""}`
    );
    await save({ paragraphs: [...initial], asks: [], faults: [], posts: [], calls: [], edits: [] });
    await Promise.all([
      writeFile(fixtureModule, nativePreload),
      writeFile(
        preload,
        'import { installNativeFixture } from "./native-fixture.mjs";\ninstallNativeFixture(() => process.kill(process.pid, "SIGKILL"));\n'
      ),
    ]);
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
    let useProcessForRestarts = false;
    await run({
      read,
      async record(fields) {
        await records.append(newEntry({ ...actor, ...fields }));
      },
      async run(
        day = "2026-12-30",
        session = "first-session",
        startedAt = `${day}T00:10:00.000Z`,
        options
      ) {
        const active = await Bun.file(config).text();
        const enabled =
          /^learning: propose$/m.test(active) && /^learning_to: dispatch:\/\//m.test(active);
        const workerEnv = {
          ...env,
          OMP_SESSION_ID: session,
          T7_DAILY_NOW: startedAt,
          T7_DAILY_INTERRUPT_REPORT: options?.interruptReportDelivery ? reportPath : undefined,
        };
        if (enabled && !useProcessForRestarts) {
          const {
            faults,
            editFaults,
            approvalFaults,
            noticeFaults,
            proposalFaults,
            interruptModelPhase,
          } = await read();
          useProcessForRestarts =
            options?.interruptReportDelivery === true ||
            interruptModelPhase !== undefined ||
            faults.includes("before post") ||
            [faults, editFaults, approvalFaults, noticeFaults, proposalFaults].some((queue) =>
              queue?.includes("commit then die")
            );
        }
        if (enabled && !useProcessForRestarts) {
          const production = (name: string) =>
            JSON.stringify(new URL(`./${name}.ts`, scheduling).href);
          return runInPrivateJudgeWorker<DailyRunResult>(
            `
import { installNativeFixture } from ${JSON.stringify(fixtureModule)};
let interruption;
installNativeFixture(() => {
  interruption = new Error("This run needs an isolated process to interrupt");
  throw interruption;
});
const { loadConfig } = await import(${JSON.stringify(configuration)});
const { openLedger } = await import(${JSON.stringify(ledgers)});
const { requireCurrentLedger, requireReportDestination } = await import(${production("lifecycle-location")});
const { withWakeDeadline } = await import(${production("wake-deadline")});
const { runDailyLearning } = await import(${production("learning-daily")});
let result;
try {
  const startedAt = new Date();
  const day = startedAt.toISOString().slice(0, 10);
  const config = loadConfig(workerData);
  await requireReportDestination(config);
  const ledger = openLedger(requireCurrentLedger(config));
  const response = await withWakeDeadline({}, () =>
    runDailyLearning(config, ledger, day, startedAt)
  );
  result = { exitCode: 0, stdout: JSON.stringify(response) + "\\n", stderr: "" };
} catch (error) {
  result = { exitCode: 1, stdout: "", stderr: (error instanceof Error ? error.message : String(error)) + "\\n" };
}
if (interruption) throw interruption;
parentPort.postMessage(result);
`,
            { ...workerEnv, BUN_OPTIONS: "" },
            config
          );
        }
        const argv = enabled
          ? [
              "flock",
              "-n",
              "-F",
              join(dir, "daily-worker.lock"),
              process.execPath,
              dailyWorker,
              config,
            ]
          : [process.execPath, cli, "daily-run", "--config", config];
        const reportFile = options?.interruptReportDelivery
          ? workerEnv.T7_DAILY_INTERRUPT_REPORT
          : undefined;
        if (reportFile) await mkdir(dirname(reportFile), { recursive: true, mode: 0o700 });
        const held = reportFile ? await open(reportFile, "a", 0o600) : undefined;
        try {
          if (held && !(await acquireExclusiveFlock(held.fd, 0))) {
            throw new Error("The fixture could not hold the report lock before the interruption");
          }
          const child = Bun.spawn(argv, {
            env: workerEnv,
            stdout: "pipe",
            stderr: "pipe",
          });
          const [exitCode, stdout, stderr] = await Promise.all([
            child.exited,
            new Response(child.stdout).text(),
            new Response(child.stderr).text(),
          ]);
          return { exitCode, stdout, stderr };
        } finally {
          await held?.close();
        }
      },
      async request(path, write) {
        const args = ["api", "--path", path];
        if (write)
          args.push(
            "--method",
            "POST",
            "--idempotency-key",
            write.key,
            "--keyed-outcome",
            "--body-file",
            "-"
          );
        const { runNative } = await import(fixtureModule);
        const input = write ? new Blob([JSON.stringify(write.body)]) : undefined;
        const {
          code: exitCode,
          status,
          stdout,
        } = await runNative(
          "dispatch",
          args,
          input,
          { ...env, OMP_SESSION_ID: "fixture-contract" },
          () => {
            throw new Error("This request needs an isolated worker to interrupt");
          }
        );
        return { status, exitCode, body: JSON.parse(stdout) };
      },
      async stopWake() {
        await records.append(newEntry({ ...actor, type: "stop", state: "stopped" }));
      },
      async wakeWithDailyReview() {
        const script = (name: string) => new URL(`./${name}.ts`, scheduling).href;
        const code = `
          import { registerLearningCommands } from ${JSON.stringify(script("learning-command"))};
          import { wakeCommand } from ${JSON.stringify(script("wake"))};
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
        const previous = current.previousAnswers ?? {};
        if (fault === "changed owner answer" || fault === "unjoined replacement") {
          if (!answers[ask.id]) throw new Error("The fixture needs an earlier answer to revise");
          previous[ask.id] ??= [];
          previous[ask.id].push(answers[ask.id].answer);
        }
        answers[ask.id] = {
          answer: {
            user: fault === "other user" ? "other@example.test" : owner,
            text,
            selected,
            at: `${
              ask.options.some(({ description }) =>
                description.startsWith("Revert this previously applied edit.")
              )
                ? "2027-01-01T00:10:00.000004"
                : fault === "changed owner answer" && current.edits.length > 0
                  ? "2026-12-31T01:02:00.000001"
                  : `2026-12-31T01:00:00.${String(100001 + (previous[ask.id]?.length ?? 0)).padStart(6, "0")}`
            }Z`,
            ...(fault === "delegated answer" && { act: { session: "proxy", token_id: spec } }),
          },
          fault,
        };
        await save({ ...current, answers, previousAnswers: previous });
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
        const file = Bun.file(reportPath);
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
          await records.readDays()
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
      async qualify(item) {
        return runInPrivateJudgeWorker<Awaited<ReturnType<Fixture["qualify"]>>>(
          `
          import { installNativeFixture } from ${JSON.stringify(fixtureModule)};
          installNativeFixture(() => {
            throw new Error("The qualification probe cannot interrupt its private worker");
          });
          import { decisionQualification } from ${JSON.stringify(evidence)};
          import { loadConfig } from ${JSON.stringify(configuration)};
          import { openLedger } from ${JSON.stringify(ledgers)};
          const config = loadConfig(${JSON.stringify(config)});
          const ledger = openLedger(config.ledger);
          try {
            const result = await decisionQualification(config, await ledger.readDays(), {
              kind: "questions", item: ${JSON.stringify(item)}, project: "CASE",
              revision: null, arrived: "2026-12-30T00:00:00Z"
            });
            parentPort.postMessage(result);
          } catch (error) {
            parentPort.postMessage({ error: error.message });
          }
          `,
          { ...env, BUN_OPTIONS: "", OMP_SESSION_ID: "qualification-reader" }
        );
      },
      async qualifyThroughJudge(item) {
        const session = crypto.randomUUID();
        const directory = join(dir, "legion", "owner-proxy", "judges", session);
        const packetDir = join(directory, "packet");
        const request = join(directory, "decision-request.json");
        const job: JudgeJob = {
          work: {
            kind: "questions",
            project: "CASE",
            item,
            entry_id: null,
            revision: null,
            arrived: "2026-12-30T00:00:00.000Z",
            free_at: null,
            mode: "shadow",
            packetDir,
          },
          session,
          configPath: config,
          checkout: dir,
          ledger,
          started: new Date().toISOString(),
          standalone: true,
        };
        await mkdir(packetDir, { recursive: true, mode: 0o700 });
        const configText = await Bun.file(config).text();
        await Promise.all([
          writeFile(join(directory, "job.json"), JSON.stringify(job), { mode: 0o600 }),
          writeFile(
            join(packetDir, "facts.json"),
            JSON.stringify({
              item: {
                ...job.work,
                id: item.split("/").at(-1),
                issue: "CASE-24",
                documents: [],
                evidence_at: "2026-12-29T23:59:59.999999Z",
              },
              facts: { subject: DISPATCH_QUESTION_SUBJECT, evidence: [] },
              withheld: [],
            }),
            { mode: 0o600 }
          ),
          records.append(newEntry({ ...judgeFields(job), type: "judging", state: "judging" })),
          writeFile(config, configText.replace(/^ {2}questions: off$/m, "  questions: shadow")),
        ]);
        try {
          const runner = new URL("./judge-run.ts", scheduling).pathname;
          const child = Bun.spawn([process.execPath, runner, session], {
            env: { ...env, OMP_SESSION_ID: session, OWNER_PROXY_OMP: "/bin/false" },
            stdout: "ignore",
            stderr: "pipe",
          });
          const [exitCode, stderr] = await Promise.all([
            child.exited,
            new Response(child.stderr).text(),
          ]);
          return { exitCode, stderr, decisionRequest: await Bun.file(request).exists() };
        } finally {
          await writeFile(config, configText);
        }
      },
      async holds(refs, includeGenerated = false, stage) {
        const code = `
          import { installNativeFixture } from ${JSON.stringify(fixtureModule)};
          installNativeFixture(() => {
            throw new Error("The hold probe cannot interrupt its private worker");
          });
          import { holdDailyLearningCards, holdUnreceiptedLearningAsks, isOwnLearningAsk } from ${JSON.stringify(scheduling)};
          import { decisionQualification } from ${JSON.stringify(evidence)};
          import { loadConfig } from ${JSON.stringify(configuration)};
          import { openLedger } from ${JSON.stringify(ledgers)};
          const refs = ${JSON.stringify(refs)};
          const state = {
            ownerHolds: [],
            latest: new Map(refs.map((ref) => [ref, { kind: 'questions', item: ref }])),
            runtime: { sources: [] },
            report: (failure) => { throw new Error(failure.message); },
          };
          const config = loadConfig(${JSON.stringify(config)});
          const ledger = openLedger(${JSON.stringify(ledger)});
          const held = [];
          if (${stage === "judge"}) {
            const rows = await ledger.readDays();
            for (const ref of refs) held.push(await isOwnLearningAsk(config, rows, ref));
          } else {
            if (${stage === "wake"}) await holdDailyLearningCards(config, ledger, state);
            else await holdUnreceiptedLearningAsks(config, ledger, state, refs[0]);
            held.push(...refs.map((ref) => state.ownerHolds.some((holds) => holds('questions', ref))));
          }
          const generated = ${JSON.stringify(includeGenerated)}
            ? (await decisionQualification(config, await ledger.readDays())).generated
            : [];
          parentPort.postMessage({ held, generated });
        `;
        return runInPrivateJudgeWorker<{ held: boolean[]; generated: string[] }>(code, {
          ...env,
          BUN_OPTIONS: "",
          OMP_SESSION_ID: "next-session",
        });
      },
    });
  } finally {
    await rm(dir, { recursive: true, force: true });
  }
}
