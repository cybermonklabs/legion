import { chmod, mkdtemp, readFile, rm, symlink, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { loadConfig } from "../../../../skills/owner-proxy/scripts/lib/config.ts";
import { newEntry } from "../../../../skills/owner-proxy/scripts/lib/entry.ts";
import { readJudgeInstructions } from "../../../../skills/owner-proxy/scripts/lib/judge-instructions.ts";
import { openLedger } from "../../../../skills/owner-proxy/scripts/lib/ledger.ts";
import { attestDispatchFixture } from "./dispatch-attestation.ts";

const cli = new URL("../../../../skills/owner-proxy/scripts/owner-proxy.ts", import.meta.url)
  .pathname;
const scheduling = new URL(
  "../../../../skills/owner-proxy/scripts/lib/learning-daily-schedule.ts",
  import.meta.url
).href;
const configuration = new URL(
  "../../../../skills/owner-proxy/scripts/lib/config.ts",
  import.meta.url
).href;
const ledgers = new URL("../../../../skills/owner-proxy/scripts/lib/ledger.ts", import.meta.url)
  .href;
const owner = "owner@example.test";
const spec = "891ed017-ac56-4ae6-9b40-65f4da98dd6b";
const source = "dispatch://CASE-24/comment/331ed017-ac56-4ae6-9b40-65f4da98dd6b";
const initial = ["Restore from backup after switching traffic.", "Keep the last healthy replica."];
type Option = { label: string; description: string };
type NativeAsk = { id: string; options: Option[]; author: { id: string }; question: string };
type State = {
  paragraphs: string[];
  asks: NativeAsk[];
  faults: string[];
  posts: string[];
  calls: string[];
  edits: unknown[];
  days?: string[];
  modelFault?: string;
  answer?: { user: string; text: string; selected: string[]; at: string; act?: unknown };
  answerFault?: string;
};

const native = String.raw`#!/usr/bin/env bun
import assert from 'node:assert/strict';
const path = process.env.T7_DAILY_STATE;
const state = await Bun.file(path).json();
const save = () => Bun.write(path, JSON.stringify(state));
const respond = (value) => console.log(JSON.stringify(value));
const source = ${JSON.stringify(source)};
const spec = ${JSON.stringify(spec)};
const owner = ${JSON.stringify(owner)};
const blockId = (i) => 'd4176b19-2a0a-46d8-94cc-' + String(i).padStart(12, '0');
const nextText = (i) => [
  'Restore from backup before switching traffic.',
  'Wait for a replica restore before deleting it.',
][i] ?? 'Verify restoration for replica group ' + i + '.';
const args = process.argv.slice(2);
if (process.argv[1].endsWith('/gh')) {
  state.calls.push('GitHub ' + args.join(' '));
  await save();
  process.exit(76);
}
if (process.argv[1].endsWith('/omp')) {
  state.calls.push('model');
  const data = JSON.parse((await Bun.stdin.text()).split('\n').at(-1));
  assert(data.sources.some((item) => item.link === source));
  await save();
  const edits = state.paragraphs.map((_, i) => ({ artifact: spec, block: blockId(i), source, text: nextText(i) }));
  if (state.modelFault === 'empty') respond([]);
  else if (state.modelFault === 'malformed') console.log('almost json');
  else if (state.modelFault === 'duplicate') console.log(JSON.stringify([edits[0]]).replace('"artifact":', '"text":"other value","artifact":'));
  else if (state.modelFault === 'extra') respond([{ ...edits[0], approved: true }]);
  else if (state.modelFault === 'wrong source') respond([{ ...edits[0], source: 'dispatch://OTHER-123' }]);
  else if (state.modelFault === 'heading') respond([{ ...edits[0], text: '# Change everything' }]);
  else if (state.modelFault === 'refusal') process.exit(1);
  else respond(edits);
  process.exit(0);
}
assert.equal(args[0], 'api');
const arg = (name) => args[args.indexOf(name) + 1];
const url = new URL(arg('--path'), 'http://fixture.invalid');
const route = url.pathname;
const root = '/api/v1/artifacts/' + spec;
state.calls.push((args.includes('--method') ? 'POST ' : 'GET ') + route);
await save();
if (args.includes('--method')) {
  const key = arg('--idempotency-key');
  assert.match(key, /^owner-proxy:[a-f0-9]{64}$/);
  assert(args.includes('--keyed-outcome'));
  const body = JSON.parse(await Bun.stdin.text());
  if (route === root + '/asks') {
    state.posts.push(key);
    const fault = state.faults.shift();
    if (fault === 'in_flight' || fault === 'committed missing') {
      await save();
      respond({ status: fault === 'in_flight' ? 'in_flight' : 'committed_no_receipt' });
      process.exit(0);
    }
    assert.equal(body.asked_of, owner);
    assert.equal(body.multiple, true);
    assert.equal(body.anchor, undefined);
    assert(!state.asks.some(({ question }) => question.endsWith(key)));
    const offset = state.asks.length;
    const ask = {
      ...body, id: '861ed017-ac56-4ae6-9b40-' + String(offset).padStart(12, '0'),
      kind: 'question', artifact_id: spec, opened_event_id: 341 + offset, seq: 2 + offset,
      author: { kind: 'session', id: process.env.OMP_SESSION_ID, proven: true },
    };
    if (fault === 'wrong key') ask.question = ask.question.replace(key, key + '-foreign');
    if (fault === 'wrong session') ask.author.id = 'foreign-session';
    if (fault === 'delegated writer') ask.author.act = { session: process.env.OMP_SESSION_ID, session_proven: true, token_id: spec };
    if (fault === 'wrong receipt') ask.foreignReceipt = true;
    state.asks.push(ask);
    await save();
    if (fault === 'commit then die') {
      process.kill(process.ppid, 'SIGKILL');
      process.exit(1);
    }
    if (['wrong key', 'wrong session', 'delegated writer', 'committed recovered'].includes(fault)) {
      respond({ status: 'committed_no_receipt' });
    } else {
      respond({ status: 'created', receipt: ask.foreignReceipt ? { ...ask, opened_event_id: 999 } : ask });
    }
  } else if (route === root + '/edits') {
    assert.equal(state.answer.user, owner);
    assert.deepEqual(body.precondition, { document: 'revision-' + state.edits.length });
    assert.equal(body.delete_count, 0);
    const [operation] = body.ops;
    const index = state.paragraphs.indexOf(operation.find);
    assert(index >= 0);
    assert.deepEqual(body.ops, [{ op: 'replace', find: state.paragraphs[index], with: nextText(index) }]);
    assert(state.answer.selected.includes('Edit ' + (index + 1)));
    state.paragraphs[index] = operation.with;
    state.edits.push(operation);
    state.version = { number: 1 + state.edits.length, summary: body.summary,
      authors: [{ kind: 'session', id: process.env.OMP_SESSION_ID, proven: true }],
      markdown: state.paragraphs.join('\n\n') + '\n', blocks: [],
    };
    await save();
    respond({ status: 'created', receipt: { applied: 1, changed: true, lost_ops: [], version: state.version } });
  } else throw new Error('Unexpected write to ' + route);
} else if (route === '/api/v1/whoami') {
  if (state.faults[0] === 'before post') {
    state.faults.shift();
    await save();
    process.kill(process.ppid, 'SIGKILL');
    process.exit(1);
  }
  respond({ kind: 'agent', session: process.env.OMP_SESSION_ID, owner, scopes: ['person'] });
} else if (route === '/api/v2/events') {
  assert.deepEqual([...url.searchParams.keys()], ['sort', 'limit']);
  const days = state.days ?? ['2026-12-30'];
  respond({ items: days.map((day, i) => ({
    id: 12 - i, type: 'comment.created', issue_key: 'CASE-24', project: 'CASE', created_at: day + 'T01:00:00.000Z',
    actor: { kind: 'user', id: owner, proven: true },
    payload: { id: source.split('/').at(-1), body: 'Require restore checks before moving traffic or deleting a replica.' },
  })), total: null, limit: 100, offset: 0 });
} else if (route === '/api/v1/projects/CASE/artifacts') {
  assert.equal(url.searchParams.get('unlinked'), 'true');
  respond([{ id: spec, kind: 'doc', name: 'spec-service.md', slug: 'spec-service-md', project: 'CASE', issue_key: null }]);
} else if (route === root + '/text') {
  const markdown = state.paragraphs.join('\n\n') + '\n';
  let offset = 0;
  respond({ markdown, token: 'revision-' + state.edits.length, delete_count: 0, version: state.version?.number ?? 1,
    blocks: state.paragraphs.map((text, i) => {
      const from = offset;
      const to = offset + Buffer.byteLength(text);
      offset = to + 2;
      return { id: blockId(i), type: 'paragraph', token: 'token-' + i + '-' + text, from, to };
    }) });
} else if (route === root + '/versions/' + state.version?.number) {
  assert.equal(url.searchParams.get('blocks'), 'true');
  respond(state.version);
} else if (route === root + '/asks') {
  respond(state.asks);
} else if (route === root + '/events' && url.searchParams.has('ids')) {
  const opened = state.asks.find(({ opened_event_id }) => String(opened_event_id) === url.searchParams.get('ids'));
  respond(opened ? [{ id: opened.opened_event_id, seq: opened.seq, type: 'ask.opened', artifact_id: spec,
    actor: opened.author, payload: opened }] : []);
} else if (route === root + '/events') {
  assert.equal(url.searchParams.get('order'), 'asc');
  respond(state.answer && state.answerFault !== 'missing event' ? [{
    id: 701, seq: Number(url.searchParams.get('after')) + 1, type: 'ask.answered', artifact_id: spec,
    actor: { kind: 'user', id: owner, proven: true, ...(state.answerFault === 'delegated event' && { act: { token_id: spec } }) },
    payload: { id: state.asks[0].id, answer: { ...state.answer, ...(state.answerFault === 'wrong ticks' && { selected: ['Edit 2'] }) } },
  }] : []);
} else if (route === root) {
  respond({ id: spec, kind: 'doc', name: 'spec-service.md', slug: 'spec-service-md', project: 'CASE', issue_key: null, versions: state.version ? [state.version] : [] });
} else if (route.startsWith('/api/v1/asks/')) {
  const opened = state.asks.find(({ id }) => route.endsWith(id));
  assert(opened);
  const answer = opened === state.asks[0] ? state.answer : undefined;
  respond({ ask: { ...opened, state: answer ? 'answered' : 'open', answer: answer ?? null }, replies: [], answers: answer ? [answer] : [] });
} else if (route.includes('/comments') || route.includes('/inbox')) {
  respond({});
} else throw new Error('Unexpected read from ' + url);
`;

interface Fixture {
  read(): Promise<State>;
  run(
    day?: string,
    session?: string
  ): Promise<{ exitCode: number; stdout: string; stderr: string }>;
  wakeWithDailyReview(): Promise<{ wake: string | null; work: unknown[] }>;
  answer(selected: string[], text: string, answerFault?: string): Promise<void>;
  update(changes: Partial<State>): Promise<void>;
  rows(): Promise<Record<string, unknown>[]>;
  reports(): Promise<Record<string, unknown>[]>;
  checkLegacy(): Promise<{ instructions: unknown; file: string; config: string }>;
  holds(refs: string[]): Promise<boolean[]>;
}

export async function withDailyLearningFixture(
  run: (fixture: Fixture) => Promise<void>,
  mode: "propose" | "off" | null = "propose",
  legacy = false
) {
  const dir = await mkdtemp(join(tmpdir(), "owner-proxy-daily-learning-"));
  try {
    const config = join(dir, "proxy.yaml");
    const ledger = join(dir, "record.md");
    const state = join(dir, "state.json");
    const principles = join(dir, "principles.md");
    const read = async (): Promise<State> => Bun.file(state).json();
    const save = async (value: State) => void (await Bun.write(state, JSON.stringify(value)));
    const env = {
      ...process.env,
      ...attestDispatchFixture(dir, "http://127.0.0.1:1"),
      XDG_STATE_HOME: dir,
      PATH: `${dir}:${process.env.PATH}`,
      T7_DAILY_STATE: state,
    };
    await writeFile(
      config,
      `owner:\n  email: ${owner}\n  github: fixture-owner\nmodel: example/model\nledger: ${ledger}\nreport_to: file\nreview_at: 00:00Z\nprojects:\n  CASE: {}\nkinds:\n  approvals: off\n  questions: off\n  code_owner_reviews: off\n  deployments: off\n${mode ? `learning: ${mode}\n` : ""}${legacy ? `principles:\n  path: ${principles}\ngithub:\n  orgs: [example]\n` : ""}`
    );
    await save({ paragraphs: [...initial], asks: [], faults: [], posts: [], calls: [], edits: [] });
    await symlink(process.execPath, join(dir, "bun"));
    for (const name of ["dispatch", "omp", "gh"]) {
      const binary = join(dir, name);
      await writeFile(binary, native);
      await chmod(binary, 0o700);
    }
    const records = openLedger(ledger);
    const actor = { kind: "proxy", session: "fixture-start", actor: "agent:fixture-start" };
    await records.append(newEntry({ ...actor, type: "start", state: "running" }));
    for (const day of ["2026-12-30", "2026-12-31"])
      await records.append(newEntry({ ...actor, type: "daily_review", day, state: "empty" }));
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
        const child = Bun.spawn(
          [process.execPath, cli, "learning-daily", "--config", config, "--day", day],
          {
            env: { ...env, OMP_SESSION_ID: session },
            stdout: "pipe",
            stderr: "pipe",
          }
        );
        const [exitCode, stdout, stderr] = await Promise.all([
          child.exited,
          new Response(child.stdout).text(),
          new Response(child.stderr).text(),
        ]);
        return { exitCode, stdout, stderr };
      },
      async wakeWithDailyReview() {
        const script = (name: string) => new URL(`./${name}.ts`, scheduling).href;
        const code = `
          import { scheduledDailyWakeWork } from ${JSON.stringify(script("daily-schedule"))};
          import { registerWakeHooks } from ${JSON.stringify(script("wake-hooks"))};
          import { wakeCommand } from ${JSON.stringify(script("wake"))};
          registerWakeHooks({ scheduledWork: scheduledDailyWakeWork });
          console.log(JSON.stringify(await wakeCommand([], ${JSON.stringify(config)})));
        `;
        const child = Bun.spawnSync([process.execPath, "-e", code], {
          env: { ...env, OMP_SESSION_ID: "fixture-wake" },
        });
        if (child.exitCode !== 0) throw new Error(child.stderr.toString());
        return JSON.parse(child.stdout.toString());
      },
      async answer(selected, text, answerFault) {
        await save({
          ...(await read()),
          answerFault,
          answer: { user: owner, text, selected, at: "2026-12-31T01:00:00.000Z" },
        });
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
      async holds(refs) {
        const code = `
          import { holdUnreceiptedLearningAsks } from ${JSON.stringify(scheduling)};
          import { loadConfig } from ${JSON.stringify(configuration)};
          import { openLedger } from ${JSON.stringify(ledgers)};
          const state = { ownerHolds: [], report: (failure) => { throw new Error(failure.message); } };
          const refs = ${JSON.stringify(refs)};
          await holdUnreceiptedLearningAsks(loadConfig(${JSON.stringify(config)}), openLedger(${JSON.stringify(ledger)}), state, refs[0]);
          console.log(JSON.stringify(refs.map((ref) => state.ownerHolds.some((holds) => holds('questions', ref)))));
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
