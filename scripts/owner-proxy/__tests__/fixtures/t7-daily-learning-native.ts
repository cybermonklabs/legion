import { mkdtemp, readFile, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { loadConfig } from "../../../../skills/owner-proxy/scripts/lib/config.ts";
import { newEntry } from "../../../../skills/owner-proxy/scripts/lib/entry.ts";
import { readJudgeInstructions } from "../../../../skills/owner-proxy/scripts/lib/judge-instructions.ts";
import { dailyLearningWork } from "../../../../skills/owner-proxy/scripts/lib/learning-daily-schedule.ts";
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
type NativeAsk = { id: string; options: Option[]; author: { id: string }; question: string };
type SourceEvent = {
  id: number;
  at: string;
  text: string;
  project?: string;
  type?: "comment.answered" | "message.answered";
  issue?: string | null;
  artifact?: string;
  ask?: string;
  excerpt?: string;
};
type NativeAnswer = { user: string; text: string; selected: string[]; at: string; act?: unknown };
type FixtureVersion = { number: number; markdown: string };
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
};

const nativePreload = String.raw`import assert from 'node:assert/strict';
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
if (command === 'gh') {
  state.calls.push('GitHub ' + args.join(' '));
  await save();
  return finish(76);
}
if (command === 'omp') {
  state.calls.push('model');
  const data = JSON.parse((await input.text()).split('\n').at(-1));
  assert(data.sources.length > 0);
  (state.modelInputs ??= []).push(data.sources.map(({ text }) => text));
  (state.modelLinks ??= []).push(data.sources.map(({ link }) => link));
  await save();
  const edits = data.documents.flatMap(({ artifact, project, paragraphs }) => {
    const source = data.sources.find((source) => source.project === project);
    assert(source);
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
assert.equal(args[0], 'api');
const arg = (name) => args[args.indexOf(name) + 1];
const url = new URL(arg('--path'), 'http://fixture.invalid');
const route = url.pathname;
const artifact = route.startsWith('/api/v1/artifacts/' + otherSpec) ? otherSpec : spec;
const artifactProject = artifact === otherSpec ? 'OTHER' : 'CASE';
const root = '/api/v1/artifacts/' + artifact;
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
  if (route === root + '/asks') {
    state.posts.push(key);
    const replay = state.asks.find((ask) => ask.artifact_id === artifact && ask.question.endsWith(key));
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
    const offset = state.asks.length;
    const ask = {
      ...body, id: '861ed017-ac56-4ae6-9b40-' + String(offset).padStart(12, '0'),
      kind: 'question', artifact_id: artifact, opened_event_id: 341 + offset, seq: 2 + offset,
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
  } else if (route === root + '/edits') {
    assert([...Object.values(state.answers)].some(({ answer }) => answer.user === owner && !answer.act));
    assert.deepEqual(body.precondition, { document: 'revision-' + state.edits.length });
    assert.equal(body.delete_count, 0);
    const [operation] = body.ops;
    const index = state.paragraphs.indexOf(operation.find);
    assert(index >= 0);
    assert.deepEqual(body.ops, [{ op: 'replace', find: state.paragraphs[index], with: nextText(index) }]);
    assert(state.asks.some((ask) => ask.options.some(({ label, description }) =>
      state.answers[ask.id]?.answer.selected.includes(label) &&
      description.includes('Old: ' + operation.find + '\n\nNew: ' + operation.with))));
    state.paragraphs[index] = operation.with;
    state.edits.push(operation);
    const approved = { number: 1 + state.edits.length, summary: body.summary,
      created_at: '2026-12-31T01:01:00Z',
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
  const defaults = (state.days ?? ['2026-12-30']).map((day) => ({
    id: day === '2026-12-31' ? 13 : 12,
    at: new Date(Date.parse(day) - 3_600_000).toISOString(),
    text: 'Require restore checks before moving traffic or deleting a replica.',
  }));
  const events = (state.events ?? defaults)
    .filter(({ id }) => id > after && id < before)
    .sort((left, right) => descending ? right.id - left.id : left.id - right.id);
  if (descending && limit === 1 && state.eventsAfterHead) {
    state.events = [...(state.events ?? defaults), ...state.eventsAfterHead];
    delete state.eventsAfterHead;
    await save();
  }
  const size = state.truncateAscendingPage && !descending ? 1 : limit;
  const items = events.slice(0, size).map(({ id, at, text, project = 'CASE', issue = project + '-24', type = 'comment.created', excerpt, artifact, ask }) => ({
    id, type, issue_key: issue, artifact_id: artifact ?? null, project, created_at: at,
    actor: { kind: 'user', id: owner, proven: true },
    payload: {
      id: sourceId(id), issue_key: issue, created_at: at, body: excerpt ?? text,
      ...(artifact && { artifact_id: artifact }),
      ...(ask && { ask_id: ask }),
      ...(excerpt && { body_truncated: true }),
    },
  }));
  respond({ items, total: null, limit, offset: 0 });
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
} else if (route === '/api/v1/projects/CASE/artifacts' || route === '/api/v1/projects/OTHER/artifacts') {
  const project = route.split('/')[4];
  if (state.unreadableProject === project) return finish(75);
  assert.equal(url.searchParams.get('unlinked'), 'true');
  respond([document(project, project === 'OTHER' ? otherSpec : spec)]);
} else if (route === root + '/text') {
  const cut = url.searchParams.get('as_of');
  const historical = cut && state.versions?.find(({ created_at }) => created_at === cut);
  const markdown = historical?.markdown ?? state.paragraphs.join('\n\n') + '\n';
  const paragraphs = markdown.trimEnd().split('\n\n');
  let offset = 0;
  if (cut) {
    assert(historical, 'Read the approved cut at its own version timestamp');
    (state.historyReads ??= []).push(cut);
    await save();
  }
  respond({ markdown, token: 'revision-' + state.edits.length,
    delete_count: 0, version: historical?.number ?? state.versions?.at(-1)?.number ?? 1,
    blocks: paragraphs.map((text, i) => {
      const from = offset;
      const to = offset + Buffer.byteLength(text);
      offset = to + 2;
      const id = cut && state.wrongHistoricalBlock && i === 0 ? blockId(99) : blockId(i);
      return { id, type: 'paragraph', ...(cut ? {} : { token: 'token-' + i + '-' + text }), from, to };
    }) });
} else if (route.startsWith(root + '/versions/')) {
  const number = Number(route.split('/').at(-1));
  const version = state.versions?.find((version) => version.number === number);
  respond(version ?? { number: 1, created_at: '2026-12-29T21:00:00Z',
    markdown: ${JSON.stringify(`${initial.join("\n\n")}\n`)}, blocks: [] });
} else if (route === root + '/asks') {
  if (state.unreadableAsks === artifactProject) return finish(75);
  respond(state.asks.filter(({ artifact_id }) => artifact_id === artifact));
} else if (route === root + '/events' && url.searchParams.has('ids')) {
  const opened = state.asks.find(({ opened_event_id, artifact_id }) =>
    artifact_id === artifact && String(opened_event_id) === url.searchParams.get('ids'));
  respond(opened ? [{ id: opened.opened_event_id, seq: opened.seq, type: 'ask.opened', artifact_id: artifact,
    actor: opened.author, payload: opened }] : []);
} else if (route === root + '/events') {
  assert.equal(url.searchParams.get('order'), 'asc');
  const after = Number(url.searchParams.get('after'));
  respond(state.asks.flatMap((ask, i) => {
    const entry = state.answers?.[ask.id];
    const seq = 100 + i;
    if (ask.artifact_id !== artifact || !entry || seq <= after || entry.fault === 'missing event') return [];
    const options = entry.fault === 'changed answer choices'
      ? ask.options.map((option, i) => i === 0 ? { ...option, description: 'A differently worded edit' } : option)
      : ask.options;
    return [{ id: 701 + i, seq, type: 'ask.answered', artifact_id: artifact,
      actor: { kind: 'user', id: owner, proven: true, ...(entry.fault === 'delegated event' && { act: { token_id: spec } }) },
      payload: { ...ask, state: 'answered', options,
        answer: { ...entry.answer, ...(entry.fault === 'wrong ticks' && { selected: ['Edit 2'] }) } },
    }];
  }));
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
const fixtureCommands = ['dispatch', 'omp', 'gh'];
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
  scheduledLearning(now: string): Promise<unknown[]>;
  recordReview(text: string, answeredAt: string, review: number): Promise<void>;
  answer(selected: string[], text: string, answerFault?: string, askIndex?: number): Promise<void>;
  disableLearning(): Promise<void>;
  update(changes: Partial<State>): Promise<void>;
  rows(): Promise<Record<string, unknown>[]>;
  reports(): Promise<Record<string, unknown>[]>;
  checkLegacy(): Promise<{ instructions: unknown; file: string; config: string }>;
  holds(
    refs: string[],
    includeGenerated?: boolean
  ): Promise<{ held: boolean[]; generated: string[] }>;
}

export async function withDailyLearningFixture(
  run: (fixture: Fixture) => Promise<void>,
  mode: "propose" | "off" | null = "propose",
  legacy = false,
  seedReviews = true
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
    await writeFile(
      config,
      `owner:\n  email: ${owner}\n  github: fixture-owner\nmodel: example/model\nledger: ${ledger}\nreport_to: file\nreview_at: 00:00Z\nprojects:\n  CASE: {}\nkinds:\n  approvals: off\n  questions: off\n  code_owner_reviews: off\n  deployments: off\n${mode ? `learning: ${mode}\n` : ""}${legacy ? `principles:\n  path: ${principles}\ngithub:\n  orgs: [example]\n` : ""}`
    );
    await save({ paragraphs: [...initial], asks: [], faults: [], posts: [], calls: [], edits: [] });
    await writeFile(preload, nativePreload);
    for (const name of ["dispatch", "omp", "gh"]) {
      const binary = join(dir, name);
      await writeFile(binary, "#!/bin/sh\nexit 97\n", { mode: 0o700 });
    }
    const records = openLedger(ledger);
    const actor = { kind: "proxy", session: "fixture-start", actor: "agent:fixture-start" };
    await records.append(newEntry({ ...actor, type: "start", state: "running" }));
    if (seedReviews) {
      for (const day of ["2026-12-30", "2026-12-31"])
        await records.append(newEntry({ ...actor, type: "daily_review", day, state: "empty" }));
    }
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
      async scheduledLearning(now) {
        return dailyLearningWork(loadConfig(config), await records.readDays(), new Date(now));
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
