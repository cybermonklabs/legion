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
  | "committed"
  | "foreign event"
  | "refused"
  | "unreadable"
  | "unreadable backlink";
type Write = {
  path: string;
  key: string;
  body: { summary?: string; body?: string; mentions?: unknown };
};

const transport = String.raw`import assert from 'node:assert/strict';
export async function nativeFixture(args, input, env) {
const { docs, edges, fault, handback, assigned, advanced } = JSON.parse(env.T7_FOLLOWUP_CONFIG);
const stateFile = env.T7_FOLLOWUP_STATE;
const state = await Bun.file(stateFile).json();
let stdout = '';
const emit = (value) => { stdout = JSON.stringify(value); };
const end = (code) => ({ code, stdout, stderr: '' });
const save = () => Bun.write(stateFile, JSON.stringify(state));
const arg = (name) => args[args.indexOf(name) + 1];
assert.equal(args[0], 'api');
const { pathname: path, searchParams: query } = new URL(arg('--path'), 'http://fixture.invalid');
const root = path.replace(/\/(approval-requests|events|comments)$/, '');
const doc = docs.find(({ artifact }) => root === '/api/v1/artifacts/' + artifact);
const oldWriter = { kind: 'session', id: 'original-review-requester', proven: true };
const writer = { kind: 'session', id: env.OMP_SESSION_ID, proven: true };
const issue = /^\/api\/v1\/issues\/((?:CASE|OTHER)-\d+)$/.exec(root)?.[1];
const spec = '8a333230-80c8-42b2-b9b6-f2b08e0f1973';
const otherSpec = '8a333230-80c8-42b2-b9b6-f2b08e0f1974';
const notes = '8a333230-80c8-42b2-b9b6-f2b08e0f1975';
const documentRef = (doc) => 'dispatch://' + doc.project + '/artifact/' + doc.slug;
const keyMatch = /^owner-proxy:[a-f0-9]{64}$/;
state.reads.push(path + (query.size ? '?' + query : ''));
await save();
if (args.includes('--method')) {
  assert.equal(arg('--method'), 'POST');
  assert.equal(arg('--body-file'), '-');
  assert.match(arg('--idempotency-key'), keyMatch);
  assert(args.includes('--keyed-outcome'));
  const key = arg('--idempotency-key');
  const body = JSON.parse(await input.text());
  state.attempts.push({ path, key, body });
  const existing = state.writes.find(({ key: held }) => held === key);
  if (existing) {
    assert.deepEqual(body, existing.body);
    await save();
    emit({ status: 'committed_no_receipt' });
    return end(0);
  }
  if (fault === 'refused' && doc?.project === 'CASE') {
    await save();
    emit({ status: 'refused', code: 'SPEC_FORM' });
    return end(0);
  }
  const seq = 100 + state.writes.length;
  const id = 'd4176b19-2a0a-46d8-94cc-' + String(seq).padStart(12, '0');
  let receipt, event;
  if (doc && path.endsWith('/approval-requests')) {
    assert.deepEqual(Object.keys(body), ['summary']);
    const version = doc.version;
    const document = { artifact_id: doc.artifact, name: doc.document, version, requested_version: version };
    const ask = {
      id, issue_key: null, artifact_id: doc.artifact, kind: 'approval', state: 'open',
      question: 'Approve ' + doc.document + ' (version ' + version + ')? ' + body.summary,
      opened_event_id: handback ? 30 : seq, author: handback ? oldWriter : writer,
      approval: { ...document, documents: [document], ...(handback && { approved: { version: 1 } }) },
    };
    receipt = { ask, version, artifact_id: doc.artifact,
      approval: { state: 'awaiting', latest_version: version, ask_id: id, waiting_on: 'human' }, coverage: [] };
    event = { id: seq, seq, type: handback ? 'ask.handed_back' : 'ask.opened', issue_key: null,
      artifact_id: doc.artifact, project: doc.project,
      actor: fault === 'foreign event' ? { ...writer, act: { session: writer.id, session_proven: true, token_id: 'delegated' } } : writer,
      payload: { ...ask, opened_event_id: undefined }, root };
  } else {
    assert.equal(path, '/api/v1/issues/CASE-72/comments');
    assert.deepEqual(body.mentions, [{ target: 'person:' + assigned }]);
    receipt = { id, issue_key: issue, artifact_id: null, author: writer, body: body.body, people: [assigned], mentions: [], deliveries: [] };
    event = { id: seq, seq, type: 'comment.created', issue_key: issue, artifact_id: null, project: 'CASE',
      actor: writer, payload: receipt, root };
  }
  state.writes.push({ path, key, body });
  state.events.push(event);
  await save();
  if ((doc?.project === 'CASE' && fault === 'lost') || (!doc && fault === 'lost notice')) return end(1);
  if (doc?.project === 'CASE' && (fault === 'committed' || fault === 'foreign event')) {
    emit({ status: 'committed_no_receipt' });
  } else {
    emit({ status: 'created', receipt });
  }
} else if (path.endsWith('/events')) {
  const events = state.events.filter((event) => event.root === root);
  const ids = query.get('ids');
  const after = Number(query.get('after') ?? 0);
  const limit = Number(query.get('limit') ?? 100);
  const ordered = events.filter(({ id, seq }) => ids ? ids === String(id) : seq > after);
  emit((query.get('order') === 'desc' ? ordered.reverse() : ordered).slice(0, limit));
} else if (doc && path === root) {
  if (fault === 'unreadable' && doc.project === 'CASE') return end(1);
  emit({ id: doc.artifact, project: doc.project, kind: 'doc', issue_key: null, name: doc.document,
    slug: doc.slug, versions: [{ number: doc.version + (advanced ? 1 : 0) }] });
} else if (path === '/api/v1/references') {
  const doc = docs.find((doc) => query.get('to') === documentRef(doc) + '#b-' + doc.block);
  assert(doc);
  const ref = documentRef(doc);
  const node = { kind: 'block', id: ref + '#' + doc.block, block_id: doc.block,
    document: ref, ref: ref + '#b-' + doc.block, project: doc.project, state: 'live',
    parent: { kind: 'artifact', ref, id: doc.artifact } };
  function issuer(key, kind, id, parent) {
    return { direction: 'in', kind: 'mentions', node: { id: key + '#' + id, kind, issue_key: key,
      block_id: id, document: parent.ref, parent, state: 'live', project: key.split('-')[0] } };
  }
  const entry = (id, ref) => ({ kind: 'artifact', id, ref });
  emit({ node, edges: edges ? [
    issuer('CASE-72', 'block', 'r1', entry(spec, 'dispatch://CASE-72/spec')),
    issuer('CASE-72', 'block', 'r2', entry(spec, 'dispatch://CASE-72/spec')),
    issuer('CASE-73', 'block', 'p2', entry(notes, 'dispatch://CASE-73/artifact/notes-md')),
    issuer('CASE-74', 'block', 'p3', { kind: 'comment', id: spec, ref: 'dispatch://CASE-74/comment/' + spec }),
    { direction: 'in', kind: 'related', node: { kind: 'issue', issue_key: 'CASE-75', id: 'CASE-75' } },
    { ...issuer('CASE-76', 'block', 'p4', entry(spec, 'dispatch://CASE-76/spec')), direction: 'out' },
    issuer('OTHER-77', 'block', 'r3', entry(otherSpec, 'dispatch://OTHER-77/spec')),
  ] : [] });
} else if (issue && path === root) {
  assert(['CASE-72', 'CASE-73', 'OTHER-77'].includes(issue));
  if (issue === 'OTHER-77' && fault === 'unreadable backlink' && writer.id === 'first-session') return end(1);
  emit({ key: issue, project: issue.split('-')[0], primary_artifact_id: issue === 'OTHER-77' ? otherSpec : spec,
    assignee: issue === 'CASE-72' ? assigned : issue === 'OTHER-77' ? null : 'unrelated@example.test' });
} else {
  throw new Error('Unexpected fixture route ' + path);
}
return end(0);
}
`;

async function withFixture(
  fn: (fixture: {
    records: ProxyEntry[];
    run: (edits: AppliedSpecEdit[], session?: string) => Promise<number>;
    state: () => Promise<{ attempts: Write[]; writes: Write[]; reads: string[] }>;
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
    await Bun.write(stateFile, JSON.stringify({ reads: [], writes: [], attempts: [], events: [] }));
    Object.assign(process.env, env);
    await fn({
      records,
      failures,
      async run(edits, session = "first-session") {
        process.env.OMP_SESSION_ID = session;
        const journal: LearningJournal = {
          records,
          session,
          owner,
          beforeWrite: async () => {},
          verifyWriter: async () => {},
          async append(fields) {
            const row = newEntry({ ...fields, kind: "proxy", session, actor: `agent:${session}` });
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
  "recovers native %s approval under one durable key",
  async (fault) => {
    await withFixture(
      async ({ run, state, records }) => {
        expect(await run([applied])).toBe(fault === "lost" ? 1 : 0);
        expect(pendingDailySpecFollowups(records, [applied])).toBe(fault === "lost");
        expect(await run([applied], "next-session")).toBe(0);
        expect(pendingDailySpecFollowups(records, [applied])).toBe(false);
        const { attempts, writes } = await state();
        expect(writes).toHaveLength(1);
        expect(attempts).toHaveLength(fault === "lost" ? 2 : 1);
        expect(new Set(attempts.map(({ key }) => key)).size).toBe(1);
      },
      { fault }
    );
  }
);

test("replays an interrupted notice without posting a second comment", async () => {
  await withFixture(
    async ({ run, state }) => {
      expect(await run([applied])).toBe(1);
      expect(await run([applied], "next-session")).toBe(0);
      const { attempts, writes } = await state();
      expect(writes.filter(({ path }) => path.endsWith("/comments"))).toHaveLength(1);
      const notices = attempts.filter(({ path }) => path.endsWith("/comments"));
      expect(notices).toHaveLength(2);
      expect(notices[0]?.key).toBe(notices[1]?.key);
      expect(notices[0]?.key).not.toBe(attempts[0]?.key);
    },
    { fault: "lost notice", edges: true }
  );
});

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
