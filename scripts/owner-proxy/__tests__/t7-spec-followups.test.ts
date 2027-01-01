import { expect, test } from "bun:test";
import { mkdtemp, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { newEntry, type ProxyEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import type { LearningJournal } from "../../../skills/owner-proxy/scripts/lib/learning-daily-asks.ts";
import {
  type AppliedSpecEdit,
  followUpDailySpecEdits,
  pendingDailySpecFollowups,
} from "../../../skills/owner-proxy/scripts/lib/learning-daily-followups.ts";
import { attestDispatchFixture } from "./fixtures/dispatch-attestation.ts";

const artifact = "891ed017-ac56-4ae6-9b40-65f4da98dd6b";
const block = "d4176b19-2a0a-46d8-94cc-000000000000";
const source = "dispatch://CASE-24/comment/331ed017-ac56-4ae6-9b40-65f4da98dd6b";
const owner = "reviewer@example.test";
const applied: AppliedSpecEdit = {
  artifact,
  project: "CASE",
  document: "spec-service.md",
  slug: "spec-service-md",
  version: 2,
  block,
  old: "Restore after moving traffic.",
  text: "Restore before moving traffic.",
  source,
  editKey: `owner-proxy:${"1".repeat(64)}`,
};
const newest: AppliedSpecEdit = {
  ...applied,
  version: 3,
  old: applied.text,
  text: "Verify restoration before moving traffic.",
  editKey: `owner-proxy:${"2".repeat(64)}`,
};
const other: AppliedSpecEdit = {
  ...applied,
  artifact: "891ed017-ac56-4ae6-9b40-65f4da98dd6c",
  project: "OTHER",
  old: null,
  editKey: `owner-proxy:${"3".repeat(64)}`,
};

type Fault =
  | "lost"
  | "lost notice"
  | "never posted"
  | "committed"
  | "committed notice"
  | "foreign event"
  | "refused"
  | "unreadable"
  | "unreadable backlink";
type Write = {
  path: string;
  key: string;
  body: { summary?: string; body?: string; mentions?: unknown };
};
type ReceiptEvent = {
  id: number;
  type: string;
  actor: { kind: string; id: string; proven: boolean };
  payload: { id: string; author: { kind: string; id: string; proven: boolean } };
};

const transport = String.raw`import assert from 'node:assert/strict';
export async function nativeFixture(args, input, env) {
const { docs, edges, fault, handback, assigned, advanced } = JSON.parse(env.T7_FOLLOWUP_CONFIG);
const stateFile = env.T7_FOLLOWUP_STATE;
const state = await Bun.file(stateFile).json();
let stdout = '';
const emit = (value) => { stdout = JSON.stringify(value); };
const end = (code, stderr = '') => ({ code, stdout, stderr });
const refuse = (status, code) => {
  emit({ code, error: code });
  return end(1, 'dispatch: status: ' + status + '\n');
};
const keyedRefusal = (code) => {
  emit({ status: 'refused', code });
  return end(1);
};
const save = () => Bun.write(stateFile, JSON.stringify(state));
const arg = (name) => args[args.indexOf(name) + 1];
assert.equal(args[0], 'api');
const { pathname: path, searchParams: query } = new URL(arg('--path'), 'http://fixture.invalid');
const root = path.replace(/\/(approval-requests|events|comments)$/, '');
const doc = docs.find(({ artifact }) => root === '/api/v1/artifacts/' + artifact);
const oldWriter = { kind: 'session', id: 'original-review-requester', proven: true };
const writer = { kind: 'session', id: env.OMP_SESSION_ID, proven: true };
const issue = /^\/api\/v1\/issues\/(CASE-72|CASE-73|OTHER-77)$/.exec(root)?.[1];
const spec = '8a333230-80c8-42b2-b9b6-f2b08e0f1973';
const otherSpec = '8a333230-80c8-42b2-b9b6-f2b08e0f1974';
const notes = '8a333230-80c8-42b2-b9b6-f2b08e0f1975';
const documentRef = (doc) => 'dispatch://' + doc.project + '/artifact/' + doc.slug;
const keyMatch = /^owner-proxy:[a-f0-9]{64}$/;
const afterRestart = env.OMP_SESSION_ID === 'next-session';
const now = afterRestart ? '2026-12-31T02:00:00.000173Z' : '2026-12-30T00:00:00.000137Z';
const approvalOptions = [
  { label: 'Approve', description: 'Approve this version of the document.' },
  { label: 'Request changes', description: 'Say what must change before it can be approved.' },
];
if (path !== '/api/v1/references' && !doc && !issue) return refuse(404, 'NOT_FOUND');
state.reads.push(path + (query.size ? '?' + query : ''));
await save();
if (args.includes('--method')) {
  assert.equal(arg('--method'), 'POST');
  assert.equal(arg('--body-file'), '-');
  assert.match(arg('--idempotency-key'), keyMatch);
  assert(args.includes('--keyed-outcome'));
  const key = arg('--idempotency-key');
  if (query.size) return keyedRefusal('INVALID_QUERY');
  let body;
  try { body = JSON.parse(await input.text()); } catch { return keyedRefusal('INVALID_JSON'); }
  if (!body || Array.isArray(body) || typeof body !== 'object') return keyedRefusal('INVALID_JSON');
  state.attempts.push({ path, key, body });
  await save();
  const existing = state.keys[key];
  const retryAt = fault === 'never posted' ? '2026-12-30T01:00:00.000173Z' : now;
  if (existing && Date.parse(retryAt) - Date.parse(existing.at) < 86_400_000) {
    if (path !== existing.path || JSON.stringify(body) !== JSON.stringify(existing.body))
      return keyedRefusal('IDEMPOTENCY_KEY_REUSED');
    emit({ status: 'replayed', receipt: existing.receipt });
    return end(0);
  }
  if (fault === 'never posted' && doc?.project === 'CASE' &&
      state.attempts.filter((attempt) => attempt.path === path).length === 1)
    return end(1);
  const eventId = 100 + state.writes.length;
  const seq = 1 + state.events.filter((event) => event.root === root).length;
  const id = 'd4176b19-2a0a-46d8-94cc-' + String(eventId).padStart(12, '0');
  let receipt, event;
  if (doc && path.endsWith('/approval-requests')) {
    if (body.include_verification === true) return keyedRefusal('NOT_SPEC_DOCUMENT');
    if (body.summary != null && typeof body.summary !== 'string') return keyedRefusal('INVALID_JSON');
    if (body.summary?.length > 1000) return keyedRefusal('CAP_EXCEEDED');
    const summary = body.summary?.replace(/\r\n?/g, '\n').trim();
    if (summary === '') return keyedRefusal('SUMMARY_INPUT');
    if (fault === 'refused' && doc.project === 'CASE') return keyedRefusal('APPROVAL_WAITS_ON_HUMAN');
    const version = doc.version;
    const document = { artifact_id: doc.artifact, name: doc.document, version, requested_version: version };
    const ask = {
      id, issue_key: null, artifact_id: doc.artifact, kind: 'approval', state: 'open',
      question: 'Approve ' + doc.document + ' (version ' + version + ')?' + (summary ? ' ' + summary : ''),
      opened_event_id: handback ? 30 : eventId, author: handback ? oldWriter : writer,
      created_at: handback ? '2026-12-29T00:00:00.000129Z' : now, answer: null,
      options: approvalOptions,
      approval: { ...document, documents: [document], ...(handback && { approved: {
        version: 1, carries_version: null, by: { kind: 'user', id: assigned, proven: true },
        at: '2026-12-29T00:00:00.000130Z',
      } }) },
    };
    receipt = { ask, version, artifact_id: doc.artifact,
      approval: { state: 'awaiting', latest_version: version, ask_id: id, waiting_on: 'human' }, coverage: [] };
    const { opened_event_id: _, ...payload } = ask;
    event = { id: eventId, seq, type: handback ? 'ask.handed_back' : 'ask.opened', issue_key: null,
      artifact_id: doc.artifact, project: doc.project, created_at: now, notify: true,
      actor: fault === 'foreign event' ? { kind: 'user', id: assigned, proven: true, act: { session: writer.id, session_proven: true, token_id: 'delegated' } } : writer,
      payload, root };
  } else {
    if (path !== '/api/v1/issues/CASE-72/comments') return refuse(404, 'NOT_FOUND');
    if (typeof body.body !== 'string' || !body.body.trim()) return keyedRefusal('INVALID_COMMENT');
    if (JSON.stringify(body.mentions) !== JSON.stringify([{ target: 'person:' + assigned }]))
      return keyedRefusal('MENTION_INPUT');
    const comment = {
      id, issue_key: issue, artifact_id: null, author: writer, body: body.body, created_at: now,
      anchor: null, reply_to: null, reply_block: null, ask_id: null, answers: null, turn: null, resolved: false,
      resolved_by: null, resolved_at: null, edited_at: null, deleted_at: null, deleted_by: null,
      suggestion: null, mentions: [], deliveries: [],
    };
    receipt = { ...comment, people: [assigned] };
    event = { id: eventId, seq, type: 'comment.created', issue_key: issue, artifact_id: null, project: 'CASE',
      actor: writer, created_at: now, notify: true, payload: comment, root };
  }
  state.writes.push({ path, key, body });
  state.events.push(event);
  state.keys[key] = { at: now, path, body, receipt };
  await save();
  if ((doc?.project === 'CASE' && fault === 'lost') || (!doc && fault === 'lost notice')) return end(1);
  if ((doc?.project === 'CASE' && (fault === 'committed' || fault === 'foreign event')) ||
      (!doc && fault === 'committed notice')) {
    emit({ status: 'committed_no_receipt' });
  } else {
    emit({ status: 'created', receipt });
  }
} else if (path === root + '/events' && (doc || issue)) {
  const events = state.events.filter((event) => event.root === root);
  const raw = (key) => query.get(key) ?? '';
  const number = (key, fallback) => {
    const value = raw(key);
    if (!value.trim()) return fallback;
    return /^\+?\d+$/.test(value) ? Number(value) : NaN;
  };
  const after = number('after', 0);
  const before = number('before', 0);
  const order = raw('order').trim();
  const limit = number('limit', 200);
  const ids = raw('ids').trim() ? raw('ids').split(',').map((value) => value.trim()) : [];
  if (
    ![after, before].every((value) => Number.isInteger(value) && value <= 2147483647) ||
    (query.has('before') && !raw('before').trim()) || (query.has('after') && (query.has('before') || order === 'desc')) ||
    !['', 'asc', 'desc'].includes(order) || !Number.isInteger(limit) || limit < 1 || limit > 200 ||
    ids.length > 50 || ids.some((id) => !/^\+?\d+$/.test(id) || BigInt(id) < 1n || BigInt(id) > 9223372036854775807n)
  ) return refuse(400, 'INVALID_QUERY');
  if (query.has('as_of') || query.has('exclude_types'))
    throw new Error('Fixture only serves present, unfiltered event pages');
  const selected = ids.length
    ? events.filter(({ id }) => ids.some((value) => BigInt(value) === BigInt(id)))
    : events.filter(({ seq }) => seq > after && (!query.has('before') || seq < before));
  if (!ids.length && (order === 'desc' || query.has('before'))) selected.reverse();
  emit((ids.length ? selected : selected.slice(0, limit)).map(({ root: _, ...event }) => event));
} else if (doc && path === root) {
  if (query.size) throw new Error('Fixture only serves current artifact metadata');
  if (fault === 'unreadable' && doc.project === 'CASE') return refuse(403, 'FORBIDDEN');
  const latest = doc.version + (advanced ? 1 : 0);
  emit({ id: doc.artifact, project: doc.project, kind: 'doc', issue_key: null, name: doc.document,
    slug: doc.slug, ref_key: doc.project + '/artifact/' + doc.slug, primary: false, session_id: null,
    created_by: oldWriter, created_at: '2026-12-29T00:00:00.000126Z',
    versions: Array.from({ length: latest }, (_, index) => ({
      number: index + 1, named: true, summary: null, authors: [oldWriter],
      created_at: '2026-12-29T00:00:00.00012' + index + 'Z', size: 80,
    })),
  });
} else if (path === '/api/v1/references') {
  if (query.has('as_of')) return refuse(400, 'AS_OF_NOT_SERVED');
  if (query.has('to') === query.has('from')) return refuse(400, 'INVALID_REFERENCE');
  if (query.getAll('view').length > 1 || (query.has('view') && query.get('view') !== 'node'))
    return refuse(400, 'INVALID_QUERY');
  if ([...query.keys()].some((key) => !['to', 'view'].includes(key)))
    throw new Error('Fixture only serves unfiltered backlinks to a document block');
  const target = query.get('to');
  if (!target?.startsWith('dispatch://')) return refuse(400, 'INVALID_REFERENCE');
  const doc = docs.find((doc) => target === documentRef(doc) + '#b-' + doc.block);
  if (!doc) return refuse(404, 'NOT_FOUND');
  const ref = documentRef(doc);
  const graphBlock = (parent, id, project) => ({
    kind: 'block', id: parent.kind + '/' + parent.id + '#' + id, block_id: id, project,
    ...(parent.kind === 'artifact' && { document: parent.ref }), ref: parent.ref + '#b-' + id, parent, state: 'live',
    visibility: 'project', parent_version: parent.kind === 'artifact' ? 2 : null,
    made_by: [], made_at: null, changed_by: [], changed_at: null,
  });
  const node = graphBlock({ kind: 'artifact', ref, id: doc.artifact }, doc.block, doc.project);
  function issuer(key, id, parent) {
    return { direction: 'in', kind: 'mentions', created_at: now, source_seq: 94,
      node: { ...graphBlock(parent, id, key.split('-')[0]), issue_key: key } };
  }
  const entry = (id, ref) => ({ kind: 'artifact', id, ref });
  emit({ node, edges: edges && query.get('view') !== 'node' ? [
    issuer('CASE-72', 'r1', entry(spec, 'dispatch://CASE-72/spec')),
    issuer('CASE-72', 'r2', entry(spec, 'dispatch://CASE-72/spec')),
    issuer('CASE-73', 'p2', entry(notes, 'dispatch://CASE-73/artifact/notes-md')),
    issuer('CASE-74', 'p3', { kind: 'comment', id: spec, ref: 'dispatch://CASE-74/comment/' + spec }),
    { direction: 'in', kind: 'related', created_at: now, source_seq: null,
      node: { kind: 'issue', issue_key: 'CASE-75', id: 'CASE-75', state: 'live', visibility: 'project' } },
    { ...issuer('CASE-76', 'p4', entry('8a333230-80c8-42b2-b9b6-f2b08e0f1976', 'dispatch://CASE-76/spec')), direction: 'out' },
    issuer('OTHER-77', 'r3', entry(otherSpec, 'dispatch://OTHER-77/spec')),
  ] : [] });
} else if (issue && path === root) {
  if (query.size) throw new Error('Fixture only serves current issue details');
  if (issue === 'OTHER-77' && fault === 'unreadable backlink' && writer.id === 'first-session')
    return refuse(403, 'FORBIDDEN');
  emit({ key: issue, project: issue.split('-')[0], primary_artifact_id: issue === 'OTHER-77' ? otherSpec : spec,
    assignee: issue === 'CASE-72' ? assigned : issue === 'OTHER-77' ? null : 'unrelated@example.test' });
} else {
  return refuse(404, 'NOT_FOUND');
}
return end(0);
}
`;

async function withFixture(
  fn: (fixture: {
    records: ProxyEntry[];
    run: (edits: AppliedSpecEdit[], session?: string, at?: string) => Promise<number>;
    state: () => Promise<{
      attempts: Write[];
      writes: Write[];
      reads: string[];
      events: ReceiptEvent[];
    }>;
    failures: unknown[];
  }) => Promise<void>,
  options: {
    docs?: AppliedSpecEdit[];
    edges?: boolean;
    fault?: Fault;
    handback?: boolean;
    advanced?: boolean;
  } = {}
) {
  const dir = await mkdtemp(join(tmpdir(), "t7-spec-followups-"));
  const fixtureModule = join(dir, "dispatch.mjs");
  const stateFile = join(dir, "state");
  const records: ProxyEntry[] = [];
  const failures: unknown[] = [];
  const env = {
    ...attestDispatchFixture(dir, "http://127.0.0.1:6754"),
    PATH: `${dir}:${process.env.PATH}`,
    XDG_STATE_HOME: join(dir, "state-home"),
    T7_FOLLOWUP_STATE: stateFile,
    T7_FOLLOWUP_CONFIG: JSON.stringify({ docs: [applied], assigned: owner, ...options }),
  };
  const original = Object.fromEntries(
    [...Object.keys(env), "OMP_SESSION_ID"].map((name) => [name, process.env[name]])
  );
  const spawn = Bun.spawn;
  try {
    await writeFile(join(dir, "dispatch"), "#!/bin/sh\nexit 97\n", { mode: 0o700 });
    await writeFile(fixtureModule, transport);
    const { nativeFixture } = await import(fixtureModule);
    Bun.spawn = ((
      options: {
        cmd?: string[];
        stdin?: Blob;
        env?: Record<string, string | undefined>;
      },
      ...rest: unknown[]
    ) => {
      if (options.cmd?.[0] !== "dispatch") return Reflect.apply(spawn, Bun, [options, ...rest]);
      const completed: Promise<{ code: number; stdout: string; stderr: string }> = nativeFixture(
        options.cmd.slice(1),
        options.stdin,
        options.env ?? process.env
      ).catch((error: Error) => ({ code: 1, stdout: "", stderr: String(error.stack ?? error) }));
      const stream = (channel: "stdout" | "stderr") =>
        new ReadableStream({
          async start(controller) {
            const text = (await completed)[channel];
            if (text) controller.enqueue(Buffer.from(text));
            controller.close();
          },
        });
      return {
        exited: completed.then(({ code }) => code),
        stdout: stream("stdout"),
        stderr: stream("stderr"),
        kill() {},
      };
    }) as typeof Bun.spawn;
    await Bun.write(
      stateFile,
      JSON.stringify({ reads: [], writes: [], attempts: [], events: [], keys: {} })
    );
    Object.assign(process.env, env);
    await fn({
      records,
      failures,
      async run(edits, session = "first-session", at?: string) {
        process.env.OMP_SESSION_ID = session;
        const journal: LearningJournal = {
          records,
          session,
          owner,
          readConfig: {
            path: join(dir, "owner-proxy.json"),
            owner: { email: owner, github: "fixture" },
          },
          beforeWrite: async () => {},
          verifyWriter: async () => {},
          async append(fields) {
            const row = newEntry({
              ...fields,
              ...(at === undefined ? {} : { at }),
              kind: "proxy",
              session,
              actor: `agent:${session}`,
            });
            records.push(row);
            return row;
          },
        };
        return followUpDailySpecEdits(journal, edits, (ref, error) => failures.push([ref, error]));
      },
      state: () => Bun.file(stateFile).json(),
    });
  } finally {
    Bun.spawn = spawn;
    for (const [name, value] of Object.entries(original)) {
      if (value === undefined) delete process.env[name];
      else process.env[name] = value;
    }
    await rm(dir, { recursive: true, force: true });
  }
}

test("empty verified input makes no follow-up calls", async () => {
  await withFixture(async ({ run, state }) => {
    expect(await run([])).toBe(0);
    expect((await state()).reads).toEqual([]);
  });
});

test.each([
  ["new request", false],
  ["hand-back", true],
] as const)("requests only the newest verified version on %s", async (_name, handback) => {
  await withFixture(
    async ({ run, state }) => {
      expect(await run([newest, applied])).toBe(0);
      expect(await run([applied, newest], "next-session")).toBe(0);
      const { attempts, writes } = await state();
      expect(attempts).toHaveLength(1);
      expect(writes).toEqual([
        expect.objectContaining({
          path: `/api/v1/artifacts/${artifact}/approval-requests`,
          body: { summary: expect.stringMatching(/^Verify restoration before moving traffic\./) },
        }),
      ]);
    },
    { docs: [newest], handback }
  );
});

test("notifies the exact issue Spec owner once for direct paragraph backlinks", async () => {
  await withFixture(
    async ({ run, state }) => {
      expect(await run([applied])).toBe(0);
      expect(await run([applied], "next-session")).toBe(0);
      const { writes, reads } = await state();
      const notices = writes.filter(({ path }) => path.endsWith("/comments"));
      expect(notices).toEqual([
        expect.objectContaining({
          path: "/api/v1/issues/CASE-72/comments",
          body: expect.objectContaining({ mentions: [{ target: "person:reviewer@example.test" }] }),
        }),
      ]);
      const body = notices[0]?.body.body ?? "";
      expect(body).toContain("Restore before moving traffic.");
      expect(body).toContain(`dispatch://CASE/artifact/spec-service-md#b-${block}@v2`);
      expect(body).toContain(source);
      expect(reads).not.toContain("/api/v1/issues/CASE-74");
      expect(reads).not.toContain("/api/v1/issues/CASE-75");
      expect(reads).not.toContain("/api/v1/issues/CASE-76");
    },
    { edges: true }
  );
});

test.each(["committed", "lost"] as const)(
  "recovers native %s approval without reposting",
  async (fault) => {
    await withFixture(
      async ({ run, state, records }) => {
        expect(await run([applied])).toBe(fault === "lost" ? 1 : 0);
        expect(pendingDailySpecFollowups(records, [applied])).toBe(fault === "lost");
        expect(await run([applied], "next-session")).toBe(0);
        expect(pendingDailySpecFollowups(records, [applied])).toBe(false);
        const { attempts, writes, events } = await state();
        expect(writes).toHaveLength(1);
        expect(attempts).toHaveLength(1);
        expect(new Set(attempts.map(({ key }) => key)).size).toBe(1);
        expect(writes).toEqual(attempts);
        expect(writes[0]?.body.summary).toBe(
          `Restore before moving traffic.\n\nOwner proxy request key: ${attempts[0]?.key}`
        );
        const requestId = "d4176b19-2a0a-46d8-94cc-000000000100";
        const author = { kind: "session", id: "first-session", proven: true };
        expect(events).toMatchObject([
          { id: 100, type: "ask.opened", actor: author, payload: { id: requestId, author } },
        ]);
        const settled = records.filter(({ type }) => type === "learning_spec_followup");
        if (fault === "committed")
          expect(settled).toContainEqual(
            expect.objectContaining({ state: "receipt", receipt_id: null })
          );
        expect(settled).toContainEqual(
          expect.objectContaining({
            state: "delivered",
            receipt_id: requestId,
            event_id: 100,
            write_operation: "learning_daily_approval",
            artifact_id: artifact,
          })
        );
        expect(records.some(({ type }) => type === "report")).toBe(false);
      },
      { fault }
    );
  }
);

test.each([
  ["an interrupted notice", "lost notice"],
  ["a committed notice with no receipt ID", "committed notice"],
] as const)("recovers %s without reposting", async (_name, fault) => {
  await withFixture(
    async ({ run, state, records }) => {
      expect(await run([applied])).toBe(fault === "lost notice" ? 1 : 0);
      expect(await run([applied], "next-session")).toBe(0);
      const { attempts, writes, events } = await state();
      const notices = attempts.filter(({ path }) => path.endsWith("/comments"));
      expect(notices).toHaveLength(1);
      expect(writes.filter(({ path }) => path.endsWith("/comments"))).toEqual(notices);
      expect(notices[0]?.key).not.toBe(attempts[0]?.key);
      expect(notices[0]?.body.mentions).toEqual([{ target: "person:reviewer@example.test" }]);
      const message = notices[0]?.body.body ?? "";
      expect(message).toContain(`Owner proxy request key: ${notices[0]?.key}`);
      expect(message).toContain("Restore before moving traffic.");
      expect(message).toContain(source);
      const noticeId = "d4176b19-2a0a-46d8-94cc-000000000101";
      const author = { kind: "session", id: "first-session", proven: true };
      expect(events.filter(({ type }) => type === "comment.created")).toMatchObject([
        { id: 101, actor: author, payload: { id: noticeId, author, body: message } },
      ]);
      if (fault === "committed notice")
        expect(records).toContainEqual(
          expect.objectContaining({
            type: "learning_spec_followup",
            followup_key: notices[0]?.key,
            state: "receipt",
            receipt_id: null,
          })
        );
      expect(records).toContainEqual(
        expect.objectContaining({
          type: "learning_spec_followup",
          state: "delivered",
          receipt_id: noticeId,
          event_id: 101,
        })
      );
      expect(records.some(({ type }) => type === "report")).toBe(false);
    },
    { fault, edges: true }
  );
});

test.each(["first-session", "next-session"])(
  "records every approval send after a complete event read proves absence (%s)",
  async (retrySession) => {
    await withFixture(
      async ({ run, state, records }) => {
        const firstAt = "2026-12-30T00:10:00.000Z";
        const retryAt = "2026-12-30T00:30:00.000Z";
        expect(await run([applied], "first-session", firstAt)).toBe(1);
        expect((await state()).writes).toEqual([]);
        expect(await run([applied], retrySession, retryAt)).toBe(0);
        const { attempts, writes, reads, events } = await state();
        expect(attempts).toHaveLength(2);
        expect(attempts[0]).toEqual(attempts[1]);
        expect(writes).toEqual([attempts[1]]);
        const key = attempts[0]?.key;
        expect(
          records.filter(
            ({ state, write_operation }) =>
              state === "sending" && write_operation === "learning_daily_approval"
          )
        ).toEqual([
          expect.objectContaining({ at: firstAt, session: "first-session", request_key: key }),
          expect.objectContaining({ at: retryAt, session: retrySession, request_key: key }),
        ]);
        const path = `/api/v1/artifacts/${artifact}`;
        expect(reads.slice(reads.indexOf(`${path}/approval-requests`) + 1, -1)).toContain(
          `${path}/events?order=desc&limit=1`
        );
        expect(events).toMatchObject([
          {
            type: "ask.opened",
            actor: { id: retrySession },
            payload: { author: { id: retrySession } },
          },
        ]);
        expect(pendingDailySpecFollowups(records, [applied])).toBe(false);
      },
      { fault: "never posted" }
    );
  }
);

test("rejects an approval event written with a delegated token", async () => {
  await withFixture(
    async ({ run, records, state }) => {
      expect(await run([applied])).toBe(1);
      expect(await run([applied], "next-session")).toBe(1);
      expect((await state()).attempts).toHaveLength(1);
      expect(
        records.filter(({ failure_type }) => failure_type === "dispatch_committed_unattributed")
      ).toHaveLength(1);
      expect(
        records.some(
          (record) => record.type === "learning_spec_followup" && record.state === "delivered"
        )
      ).toBe(false);
    },
    { fault: "foreign event" }
  );
});

test.each(["refused", "unreadable"] as const)(
  "settles another project when one project is %s",
  async (fault) => {
    await withFixture(
      async ({ run, state, records, failures }) => {
        expect(await run([applied, other])).toBe(fault === "unreadable" ? 1 : 0);
        expect(await run([applied, other], "next-session")).toBe(fault === "unreadable" ? 1 : 0);
        expect(pendingDailySpecFollowups(records, [applied, other])).toBe(fault === "unreadable");
        const { attempts, writes } = await state();
        expect(failures.length).toBeGreaterThan(0);
        expect(writes.map(({ path }) => path)).toEqual([
          `/api/v1/artifacts/${other.artifact}/approval-requests`,
        ]);
        expect(attempts.filter(({ path }) => path.includes(artifact))).toHaveLength(
          fault === "refused" ? 1 : 0
        );
        if (fault === "refused")
          expect(records).toContainEqual(
            expect.objectContaining({
              type: "learning_spec_followup",
              state: "refused",
              code: "APPROVAL_WAITS_ON_HUMAN",
            })
          );
      },
      { docs: [applied, other], fault }
    );
  }
);

test("sends a known notice while another backlink project's issue is unreadable", async () => {
  await withFixture(
    async ({ run, state, records }) => {
      expect(await run([applied])).toBe(1);
      expect((await state()).writes.filter(({ path }) => path.endsWith("/comments"))).toHaveLength(
        1
      );
      expect(pendingDailySpecFollowups(records, [applied])).toBe(true);
      expect(await run([applied], "next-session")).toBe(0);
      expect(
        (await state()).attempts.filter(({ path }) => path.endsWith("/comments"))
      ).toHaveLength(1);
      expect(pendingDailySpecFollowups(records, [applied])).toBe(false);
    },
    { fault: "unreadable backlink", edges: true }
  );
});

test("does not knowingly request approval of an unverified newer version", async () => {
  await withFixture(
    async ({ run, state, failures }) => {
      await run([applied]);
      expect((await state()).attempts).toEqual([]);
      expect(failures).toHaveLength(1);
    },
    { advanced: true }
  );
});

test("follow-up routes refuse invalid paging, graph queries and write bodies", async () => {
  await withFixture(async ({ state }) => {
    const artifactPath = `/api/v1/artifacts/${artifact}`;
    for (const [path, code] of [
      [`${artifactPath}/events?after=0&order=desc`, "INVALID_QUERY"],
      ["/api/v1/issues/CASE-72/events?limit=201", "INVALID_QUERY"],
      ["/api/v1/references?to=dispatch://CASE&from=dispatch://CASE-72", "INVALID_REFERENCE"],
      ["/api/v1/references?as_of=2026-12-30T00%3A00%3A00Z", "AS_OF_NOT_SERVED"],
      ["/api/v1/issues/CASE-999", "NOT_FOUND"],
    ] as const) {
      const reply = Bun.spawn({
        cmd: ["dispatch", "api", "--path", path],
        stdout: "pipe",
        stderr: "pipe",
      });
      expect(await reply.exited).toBe(1);
      expect(await new Response(reply.stdout).json()).toMatchObject({ code });
    }
    for (const [path, body, code] of [
      [`${artifactPath}/approval-requests`, { summary: " " }, "SUMMARY_INPUT"],
      ["/api/v1/issues/CASE-72/comments", { body: "" }, "INVALID_COMMENT"],
    ] as const) {
      const reply = Bun.spawn({
        cmd: [
          "dispatch",
          "api",
          "--path",
          path,
          "--method",
          "POST",
          "--idempotency-key",
          `owner-proxy:${"d".repeat(64)}`,
          "--keyed-outcome",
          "--body-file",
          "-",
        ],
        stdin: new Blob([JSON.stringify(body)]),
        stdout: "pipe",
        stderr: "pipe",
      });
      expect(await reply.exited).toBe(1);
      expect(await new Response(reply.stdout).json()).toEqual({ status: "refused", code });
    }
    expect((await state()).writes).toEqual([]);
  });
});
