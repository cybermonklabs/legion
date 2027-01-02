import assert from "node:assert/strict";
import { existsSync } from "node:fs";
import { readdir, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { isDeepStrictEqual } from "node:util";
import {
  createDispatchKindSources,
  readDispatchEventIndex,
} from "../../../../skills/owner-proxy/scripts/kinds/dispatch/source.ts";
import type { DispatchRead } from "../../../../skills/owner-proxy/scripts/kinds/dispatch/transport.ts";
import type { WorkItem } from "../../../../skills/owner-proxy/scripts/kinds/registry.ts";
import { loadConfig } from "../../../../skills/owner-proxy/scripts/lib/config.ts";
import { dispatchReadBody } from "../../../../skills/owner-proxy/scripts/lib/dispatch-ask.ts";
import {
  newEntry,
  type ProxyEntry,
  renderEntry,
} from "../../../../skills/owner-proxy/scripts/lib/entry.ts";
import { insertInDay } from "../../../../skills/owner-proxy/scripts/lib/entry-format.ts";
import {
  deliverFailure,
  type ProxyFailure,
} from "../../../../skills/owner-proxy/scripts/lib/failure-report.ts";
import { readJudgeFacts } from "../../../../skills/owner-proxy/scripts/lib/judge-files.ts";
import {
  loadJudgeJob,
  type RunningJudge,
  resumeJudge,
  startJudge,
} from "../../../../skills/owner-proxy/scripts/lib/judge-runtime.ts";
import type { JudgeJob } from "../../../../skills/owner-proxy/scripts/lib/judge-work.ts";
import {
  LedgerConflictError,
  openLedger,
} from "../../../../skills/owner-proxy/scripts/lib/ledger.ts";
import { prepareDispatchPackets } from "../../../../skills/owner-proxy/scripts/lib/prepare-dispatch-packets.ts";
import { runWake, scopeSource } from "../../../../skills/owner-proxy/scripts/lib/wake-engine.ts";

const [kind, directory, scenario] = process.argv.slice(2);
assert(kind === "approvals" || kind === "questions");
assert(directory && process.env.XDG_STATE_HOME === directory);
assert(
  scenario === "bound" ||
    scenario === "unreadable" ||
    scenario === "transport" ||
    scenario === "deadline" ||
    scenario === "owner-wait" ||
    scenario === "resume-owner-wait" ||
    scenario === "stale-owner-wait"
);
const transient = scenario === "transport" || scenario === "deadline";
const isApproval = kind === "approvals";
const arrived = "2026-04-01T01:00:00.123456Z";
const revisionArrived = "2026-04-01T01:00:00.123457Z";
const observed = "2026-04-01T01:00:01.000Z";
const firstFreeAt = "2026-04-01T01:02:00.000Z";
const firstFailureAt = "2026-04-01T01:03:00.000Z";
const lastFailureAt = "2026-04-01T01:33:00.000Z";
const exerciseAt = Date.parse(transient ? lastFailureAt : observed);
const judgeAt = exerciseAt + (scenario === "bound" ? 20 * 60_000 : 2_000);
const clock = join(directory, "clock.ts");
await writeFile(
  clock,
  `let now = ${judgeAt};
let stamp = now;
export function setClock(at) { now = stamp = at; }
Date.now = () => now;
globalThis.Date = new Proxy(Date, {
  construct(target, args) { return Reflect.construct(target, args.length ? args : [stamp++]); },
});\n`
);
const { setClock } = await import(clock);
setClock(exerciseAt + 1_000);
const spawn = Bun.spawn;
let judgeStarts = 0;
Bun.spawn = ((...args: Parameters<typeof spawn>) => {
  const [command, options] = args;
  if (
    Array.isArray(command) &&
    command[0] === process.execPath &&
    command[1]?.endsWith("/judge-run.ts")
  ) {
    judgeStarts++;
    return spawn([command[0], "--no-env-file", "--preload", clock, ...command.slice(1)], options);
  }
  return spawn(...args);
}) as typeof spawn;
const actor = "00000000-0000-0000-0000-000000000001";
const id = "77792ab5-31e7-4756-b431-083bd4530020";
const artifact = "843b4aec-2804-42a5-9459-c60603000003";
const item = "dispatch://EXAMPLE-1/ask/77792ab5-31e7-4756-b431-083bd4530020";
const inboxPath = `/api/v2/asks?state=open&waiting_on=me&kind=${isApproval ? "approval" : "question"}&limit=200`;
const askPath = `/api/v2/asks/${id}`;
const issuePath = "/api/v2/issues/EXAMPLE-1";
const artifactPath = `/api/v2/artifacts/${artifact}/versions/6`;
const commentsPath = "/api/v2/comments?issue=EXAMPLE-1";
const document = { artifact_id: artifact, name: "queue.md", version: 6, requested_version: 6 };
const revision = isApproval
  ? { documents: [{ artifact_id: artifact, version: 6 }] }
  : revisionArrived;
const expected = {
  kind,
  item,
  project: "EXAMPLE",
  revision,
  ...(isApproval && { request_seq: 42 }),
};
const workBinding = { ...expected, arrived, revision_arrived: revisionArrived };
const packetBinding = { ...expected, arrived: revisionArrived };
const nativeKind = isApproval ? "approval" : "question";
const ask = {
  id,
  issue_key: "EXAMPLE-1",
  artifact_id: null,
  project: "EXAMPLE",
  kind: nativeKind,
  created_at: arrived,
  edited_at: isApproval ? null : revisionArrived,
  ...(isApproval && { approval: { ...document, documents: [document] } }),
};
const waitingAsk = { ...ask, state: "open", waiting_on: "human", last_reply: null };
const handBack = {
  id: 42,
  seq: 42,
  type: "ask.handed_back",
  project: ask.project,
  issue_key: ask.issue_key,
  artifact_id: null,
  created_at: revisionArrived,
  actor: { kind: "session", id: actor },
  payload: waitingAsk,
};
const opened = { ...handBack, id: 41, seq: 41, type: "ask.opened", created_at: arrived };
const wording = isApproval ? "Approve the unchanged document?" : "What should the edited queue do?";
const liveWording = "Unrelated live wording.";
const liveOption = "Unrelated live option.";
const unreadable = scenario === "unreadable";
const wordingDiagnostic = `The dated Dispatch ${nativeKind} has no readable wording at ${revisionArrived}`;
const configPath = join(directory, "config.json");
const ledgerPath = join(directory, "ledger.md");
const reportPath = join(directory, "failures.jsonl");
const judges = join(directory, "legion", "owner-proxy", "judges");
await writeFile(
  configPath,
  JSON.stringify({
    owner: { email: "owner@example.org", github: "example" },
    ledger: ledgerPath,
    report_to: `file:${reportPath}`,
    model: "fixture/model",
    kinds: {
      approvals: "off",
      questions: "off",
      code_owner_reviews: "off",
      deployments: "off",
      [kind]: "shadow",
    },
  })
);
const config = loadConfig(configPath);
const start = newEntry({
  type: "start",
  kind: "proxy",
  at: transient ? firstFreeAt : arrived,
  actor,
  session: actor,
  ...(isApproval && { event_cursor: 41 }),
});
const previous = {
  kind,
  item,
  project: "EXAMPLE",
  revision: isApproval ? revision : null,
  arrived,
  revision_arrived: arrived,
  ...(isApproval && { request_seq: 41 }),
  mode: "shadow",
  at: arrived,
  actor,
  session: actor,
};
const previousFound = newEntry({ ...previous, type: "found", state: "waiting" });
const previousVerdict = newEntry({
  ...previous,
  type: "verdict",
  verdict: "cannot_judge",
  cannot_judge_reason: "Earlier request",
});
const history = [start, previousFound, previousVerdict].reduce(
  (markdown, entry) =>
    insertInDay(markdown, (entry.arrived ?? entry.at).slice(0, 10), entry.kind, renderEntry(entry)),
  ""
);
await writeFile(ledgerPath, history);
const readRecords = () => openLedger(ledgerPath).readDays();
const inboxReads: string[] = [];
const askCuts: (string | null)[] = [];
const failedReads: string[] = [];
const read: DispatchRead = async (_config, path, cut) => {
  const { pathname, searchParams } = new URL(path, "http://fixture.invalid");
  assert.deepEqual(searchParams.getAll("as_of"), cut === undefined ? [] : [cut]);
  const answer = (body: unknown) =>
    cut === undefined
      ? body
      : dispatchReadBody(path, {
          code: 0,
          stdout: JSON.stringify(body),
          stderr: `Left out at ${cut}: nothing`,
          timedOut: false,
        });
  switch (pathname) {
    case "/api/v2/asks":
      assert.equal(path, inboxPath);
      inboxReads.push(path);
      return { items: [waitingAsk], total: 1, limit: 200, offset: 0 };
    case "/api/v2/events":
      assert(isApproval);
      if (searchParams.has("issue")) {
        assert.equal(searchParams.get("issue"), ask.issue_key);
        assert.equal(searchParams.get("sort"), "-id");
        assert.equal(
          searchParams.get("types"),
          "ask.opened,ask.handed_back,ask.edited,ask.asked_of"
        );
        assert(cut === undefined || cut === revisionArrived);
        return answer({ items: [handBack, opened], next: null });
      }
      assert(
        path === "/api/v2/events?after=41&limit=1000" ||
          path === "/api/v2/events?after=42&limit=1000"
      );
      return {
        items: path === "/api/v2/events?after=41&limit=1000" ? [handBack] : [],
        next: null,
      };
    case "/api/v2/events/42":
      assert(isApproval);
      assert.equal(path, "/api/v2/events/42?assignee=me&kind=approval");
      return handBack;
    case askPath: {
      askCuts.push(cut ?? null);
      assert(cut === undefined || cut === revisionArrived);
      return answer({
        ...ask,
        state: "open",
        ...(cut === undefined
          ? { question: liveWording, options: [{ label: liveOption }] }
          : unreadable
            ? {}
            : { question: wording }),
      });
    }
    case issuePath:
      assert.equal(cut, arrived);
      if (transient) {
        failedReads.push(path);
        if (scenario === "deadline") throw new Error("Dispatch owner read timed out");
        throw new Error("Dispatch owner read failed (exit 1): 502 Bad Gateway");
      }
      return answer({ key: ask.issue_key, title: "Queue issue" });
    case artifactPath:
      assert(isApproval);
      assert.equal(cut, revisionArrived);
      return answer({ number: 6, markdown: "The exact document version." });
    case "/api/v2/comments":
      assert(cut === undefined || cut === arrived);
      searchParams.delete("as_of");
      assert.equal(`${pathname}?${searchParams}`, commentsPath);
      return answer({ items: [], total: 0, next: null });
    default:
      throw new Error(`Unexpected fixture read ${path}`);
  }
};
const [approvals, questions] = createDispatchKindSources(read);
const adapter = isApproval ? approvals : questions;

async function wake(at: string) {
  const coldLedger = openLedger(ledgerPath);
  const records = await coldLedger.readDays();
  const source = scopeSource(
    adapter,
    config,
    () => records,
    async () => new Set(),
    undefined
  );
  assert(source);
  const result = await runWake({
    records,
    config,
    now: new Date(at),
    alwaysAsk: [],
    sources: [source],
    ...(isApproval && {
      dispatch: {
        head: async () => 42,
        events: (cursor: number) => readDispatchEventIndex(config, cursor, read),
      },
    }),
    session: actor,
    append: (fields) =>
      coldLedger.append(
        newEntry({ ...JSON.parse(JSON.stringify(fields)), at, actor, session: actor })
      ),
    report: (failure, progress) =>
      deliverFailure(
        config,
        failure,
        actor,
        async () => {
          throw new Error("The fixture only reports to its configured file");
        },
        progress
      ),
  });
  assert(result.wake);
  assert.equal(result.deadline_exceeded, undefined);
  return result;
}

async function discover(at: string) {
  const result = await wake(at);
  assert.deepEqual(inboxReads, [inboxPath, inboxPath]);
  assert.equal(result.cursor, isApproval ? 42 : null);
  assert.equal(result.work.length, 1);
  const [work] = result.work;
  const before = await readRecords();
  const found = before.filter(({ type }) => type === "found");
  assert.equal(found.length, 2);
  const current = found.at(-1);
  assert(current);
  assert.partialDeepStrictEqual(current, {
    ...workBinding,
    state: "waiting",
    mode: "shadow",
    found_at: at,
  });
  assert.partialDeepStrictEqual(work, {
    ...workBinding,
    reason: "changed",
    entry_id: current.id,
    slot: 0,
  });
  assert(!isApproval || current.request_seq !== previous.request_seq);
  assert.deepEqual(work.revision, revision);
  return { work, current, before };
}

async function boundPackets(packetDir: string) {
  const facts = await Bun.file(join(packetDir, "facts.json")).json();
  const argument = await Bun.file(join(packetDir, "argument.json")).json();
  assert.partialDeepStrictEqual(facts.item, { ...packetBinding, evidence_at: arrived });
  assert.equal(facts.facts.cannotRead, unreadable ? wordingDiagnostic : undefined);
  assert(!JSON.stringify(facts).includes(wording));
  for (const text of [liveWording, liveOption]) {
    assert(!JSON.stringify(facts).includes(text));
    assert(!JSON.stringify(argument).includes(text));
  }
  if (unreadable) {
    assert.deepEqual(facts.facts.evidence, []);
    assert.deepEqual(facts.withheld, []);
  }
  assert.deepEqual(argument, {
    binding: packetBinding,
    argument: unreadable ? "" : wording,
    entries: unreadable ? [] : [{ source: item, id, field: "question", text: wording }],
    omitted: 0,
    option_labels: [],
    ...(!isApproval && { multiple: false }),
    allowedActions: isApproval ? ["approve", "request_changes"] : ["answer"],
  });
  return { facts, argument };
}

interface JudgeReceipts {
  claim: ProxyEntry;
  completion: { exitCode: number; finished: string };
  saved: JudgeJob;
  after: ProxyEntry[];
}

async function judgeReceipts(work: WorkItem, running: RunningJudge): Promise<JudgeReceipts> {
  setClock(judgeAt + 1_000);
  const completion = await running.completion;
  assert(running.pid > 0);
  const saved = await loadJudgeJob(running.session);
  assert.partialDeepStrictEqual(saved.work, {
    ...workBinding,
    entry_id: work.entry_id,
    mode: "shadow",
    slot: 0,
  });
  const after = await readRecords();
  const [claim, ...otherClaims] = after.filter(({ type }) => type === "judging");
  assert(claim);
  assert.equal(otherClaims.length, 0);
  assert.partialDeepStrictEqual(claim, {
    ...workBinding,
    state: "judging",
    mode: "shadow",
    judge_session: running.session,
    standalone: false,
    slot: 0,
    started: saved.started,
  });
  return { claim, completion, saved, after };
}

function assertJudgeFinishTime(entry: ProxyEntry) {
  assert(typeof entry.finished === "string");
  const finished = Date.parse(entry.finished);
  assert(finished >= judgeAt && finished < judgeAt + 1_000, `Judge finished at ${entry.finished}`);
}

function finalUnreadableVerdict(
  { claim, completion, saved, after }: JudgeReceipts,
  reason: string
) {
  assert.equal(completion.exitCode, 0);
  const elapsed = Date.parse(completion.finished) - Date.parse(saved.started);
  assert(elapsed >= 0 && elapsed < 20 * 60_000);
  const verdicts = after.filter(
    (entry) => entry.type === "verdict" && entry.item === item && entry.id !== previousVerdict.id
  );
  assert.equal(verdicts.length, 1);
  const [verdict] = verdicts;
  assert.partialDeepStrictEqual(verdict, {
    ...workBinding,
    state: "final",
    mode: "shadow",
    judge_session: claim.judge_session,
    verdict: "cannot_judge",
    cannot_judge_reason: reason,
    evidence: [],
  });
  assertJudgeFinishTime(verdict);
  return verdict;
}

async function runBoundJudge() {
  const { work, current, before } = await discover(observed);
  const packetDir = await prepareDispatchPackets(work, config, read);
  assert.deepEqual(askCuts, [null, revisionArrived, null]);
  const { facts, argument } = await boundPackets(packetDir);
  const input = { ...work, packetDir };
  const missing = { ...input };
  if (isApproval) delete missing.request_seq;
  else delete missing.revision_arrived;
  await assert.rejects(
    startJudge(missing, config, undefined, undefined, observed),
    /The work item is no longer current/
  );
  assert.deepEqual(await readRecords(), before);
  assert.equal(existsSync(judges), false);

  let hookCalls = 0;
  const running = await startJudge(
    input,
    config,
    undefined,
    undefined,
    observed,
    undefined,
    async (job) => {
      hookCalls++;
      assert.partialDeepStrictEqual(job.work, workBinding);
      assert.deepEqual(await readJudgeFacts(job), facts);
      return undefined;
    }
  );
  assert("completion" in running);
  const { claim, completion, saved, after } = await judgeReceipts(work, running);
  assert.equal(hookCalls, 1);
  assert.equal(judgeStarts, 1);
  assert.equal(claim.started, observed);
  assert.deepEqual(await readJudgeFacts(saved), facts);
  assert(saved.work.packetDir);
  assert.deepEqual(await Bun.file(join(saved.work.packetDir, "argument.json")).json(), argument);
  const retry = after.find(({ type }) => type === "retry");
  assert(retry);
  assert.equal(retry.reason, "Judgement exceeded its 20-minute time limit");
  assertJudgeFinishTime(retry);
  assert.equal(completion.exitCode, 1);
  return {
    kind,
    found: current.id,
    claim: claim.id,
    judge: running.session,
    work: workBinding,
    facts: facts.item,
    argument: argument.binding,
    refusedWithout: isApproval ? "request_seq" : "revision_arrived",
  };
}

async function runOwnerWait() {
  const { work, before: discovered } = await discover(observed);
  const current = discovered.findLast((entry) => entry.item === item && entry.request_seq === 42);
  assert(current);
  const ledger = openLedger(ledgerPath);
  const resumed = scenario === "resume-owner-wait";
  const predecessor = resumed
    ? await ledger.append(
        newEntry({
          ...workBinding,
          type: "judging",
          state: "judging",
          mode: "shadow",
          judge_session: actor,
          session: actor,
          actor,
          started: observed,
        }),
        { ifLatest: current.id }
      )
    : current;
  const before = await readRecords();
  const prepare = () => prepareDispatchPackets(work, config, read);
  const reason = "The owner reviews this protected document";
  let calls = 0;
  let competing: ProxyEntry | undefined;
  const hook = async (
    job: Readonly<JudgeJob>,
    suppliedConfig: typeof config,
    prior?: ProxyEntry
  ) => {
    calls++;
    assert.equal(suppliedConfig.path, configPath);
    assert.equal(prior?.id, predecessor.id);
    assert.partialDeepStrictEqual(job.work, workBinding);
    assert.partialDeepStrictEqual((await readJudgeFacts(job)).item, packetBinding);
    if (scenario === "stale-owner-wait") {
      competing = await ledger.append(
        newEntry({
          ...workBinding,
          type: "found",
          state: "waiting",
          mode: "shadow",
          session: actor,
          actor,
        }),
        { ifLatest: predecessor.id }
      );
    }
    return reason;
  };
  const launch = () =>
    resumed
      ? resumeJudge(actor, config, prepare, hook)
      : startJudge(work, config, prepare, undefined, observed, undefined, hook);
  if (scenario === "stale-owner-wait") {
    await assert.rejects(async () => {
      const running = await launch();
      if ("completion" in running) await running.completion;
    }, LedgerConflictError);
    assert.equal(calls, 1);
    assert.equal(judgeStarts, 0);
    assert.deepEqual(await readRecords(), [...before, competing]);
    return { kind, stale: true };
  }
  const result = await launch();
  if ("completion" in result) await result.completion;
  assert.equal(calls, 1);
  assert.equal(judgeStarts, 0);
  assert("ownerWait" in result);
  const { ownerWait } = result;
  assert.partialDeepStrictEqual(ownerWait, {
    ...workBinding,
    mode: "shadow",
    type: "owner_wait",
    state: "owner_wait",
    reason,
  });
  assert.deepEqual(await readRecords(), [...before, ownerWait]);
  return { kind, ownerWait: ownerWait.id };
}

async function runUnreadableJudge() {
  const { work, current } = await discover(observed);
  const running = await startJudge(work, config, () => prepareDispatchPackets(work, config, read));
  const receipts = await judgeReceipts(work, running);
  assert.deepEqual(askCuts, [null, revisionArrived]);
  assert(receipts.saved.work.packetDir);
  const { facts, argument } = await boundPackets(receipts.saved.work.packetDir);
  assert.deepEqual(await readJudgeFacts(receipts.saved), facts);
  const verdict = finalUnreadableVerdict(receipts, wordingDiagnostic);
  assert.equal(
    receipts.after.some(({ type }) => type === "retry"),
    false
  );
  return {
    kind,
    found: current.id,
    claim: receipts.claim.id,
    judge: running.session,
    facts: facts.item,
    argument: argument.binding,
    verdict: verdict.id,
    reason: verdict.cannot_judge_reason,
  };
}

async function failureNotices(type: string) {
  const file = Bun.file(reportPath);
  if (!(await file.exists())) return [];
  return (await file.text())
    .trim()
    .split("\n")
    .filter(Boolean)
    .map((line) => JSON.parse(line) as { notice_key: string; failure: ProxyFailure })
    .filter(
      ({ failure }) =>
        failure.type === type &&
        failure.kind === kind &&
        failure.item === item &&
        failure.message !== previousVerdict.cannot_judge_reason
    );
}

async function assertReadState(read: string, at: string) {
  const state = join(directory, "legion", "owner-proxy", "judge-reads");
  const files = (await readdir(state, { withFileTypes: true })).filter(
    (entry) => entry.isFile() && entry.name.endsWith(".json")
  );
  assert.equal(files.length, 1);
  assert.deepEqual(await Bun.file(join(state, files[0].name)).json(), {
    read,
    first_failure_at: firstFailureAt,
    last_failure_at: at,
  });
}

async function runTransientJudge() {
  const original = await discover(firstFailureAt);
  const readPath = `${issuePath}?as_of=2026-04-01T01%3A00%3A00.123456Z`;
  const slotDueAt = "2026-04-01T01:32:00.000Z";
  const reason = `The required read ${readPath} has failed since ${firstFailureAt}, most recently at ${lastFailureAt}.`;
  assert.equal(original.work.free_at, firstFreeAt);
  const slots = (records: ProxyEntry[]) =>
    records.filter(
      (entry) =>
        entry.type === "slot_free" &&
        entry.kind === kind &&
        entry.item === item &&
        entry.project === expected.project &&
        entry.revision_arrived === revisionArrived &&
        isDeepStrictEqual(entry.revision, revision)
    );
  const originalSlots = slots(original.before);
  assert.equal(originalSlots.length, 1);
  assert.equal(originalSlots[0]?.free_at, firstFreeAt);

  for (const [at, notices] of [
    [firstFailureAt, 0],
    ["2026-04-01T01:31:00.000Z", 0],
    [slotDueAt, 1],
  ] as const) {
    const queued = at === firstFailureAt ? [original.work] : (await wake(at)).work;
    assert.equal(queued.length, 1);
    const [work] = queued;
    assert.partialDeepStrictEqual(work, { ...workBinding, free_at: firstFreeAt, slot: 0 });
    const priorReads = askCuts.length;
    const priorFailures = failedReads.length;
    await assert.rejects(async () => {
      const running = await startJudge(work, config, () =>
        prepareDispatchPackets(work, config, read, () => new Date(at))
      );
      await running.completion;
    });
    assert.deepEqual(askCuts.slice(priorReads, priorReads + 2), [null, revisionArrived]);
    assert.deepEqual(failedReads.slice(priorFailures), [readPath]);
    await assertReadState(readPath, at);
    const records = await readRecords();
    assert.deepEqual(slots(records), originalSlots);
    assert.deepEqual(
      records
        .filter(({ type }) => ["judging", "verdict_before", "verdict"].includes(type))
        .map(({ id }) => id),
      [previousVerdict.id]
    );
    assert.equal(existsSync(judges), false);
    assert.equal((await failureNotices("verdict_late")).length, notices);
    assert.deepEqual(await failureNotices("cannot_judge"), []);
  }

  const [slotNotice] = await failureNotices("verdict_late");
  assert(slotNotice?.notice_key);
  assert.partialDeepStrictEqual(slotNotice.failure, {
    type: "verdict_late",
    at: slotDueAt,
    message: `${item} has no verdict at its deadline ${slotDueAt}.`,
  });
  const threshold = await wake(lastFailureAt);
  assert.equal(threshold.work.length, 1);
  const [work] = threshold.work;
  assert.partialDeepStrictEqual(work, { ...workBinding, free_at: firstFreeAt, slot: 0 });
  assert.deepEqual(await failureNotices("verdict_late"), [slotNotice]);
  assert(
    !threshold.reports.some(({ type, item: target }) => type === "verdict_late" && target === item)
  );
  const running = await startJudge(work, config, () =>
    prepareDispatchPackets(work, config, read, () => new Date(lastFailureAt))
  );
  const receipts = await judgeReceipts(work, running);
  const verdict = finalUnreadableVerdict(receipts, reason);
  assert.deepEqual(failedReads, [readPath, readPath, readPath, readPath]);
  await assertReadState(readPath, lastFailureAt);
  assert.deepEqual(slots(receipts.after), originalSlots);
  assert.equal((await readJudgeFacts(receipts.saved)).facts.cannotRead, reason);
  assert.deepEqual(await failureNotices("cannot_judge"), []);

  const reportAt = new Date().toISOString();
  assert.equal((await wake(reportAt)).work.length, 0);
  const verdictNotices = await failureNotices("cannot_judge");
  assert.equal(verdictNotices.length, 1);
  const [verdictNotice] = verdictNotices;
  assert(verdictNotice?.notice_key);
  assert.partialDeepStrictEqual(verdictNotice.failure, { at: reportAt, message: reason });
  const nextWakeAt = new Date(Date.parse(reportAt) + 60_000).toISOString();
  assert.equal((await wake(nextWakeAt)).work.length, 0);
  assert.deepEqual(await failureNotices("cannot_judge"), [verdictNotice]);
  assert.deepEqual(await failureNotices("verdict_late"), [slotNotice]);
  const records = await readRecords();
  assert.deepEqual(slots(records), originalSlots);
  for (const notice of [slotNotice, verdictNotice]) {
    const deliveries = records.filter(
      (entry) =>
        entry.type === "report" &&
        entry.delivery_key === notice.notice_key &&
        entry.delivery_file_written === true
    );
    assert.equal(deliveries.length, 1);
  }
  return {
    kind,
    freeAt: firstFreeAt,
    firstFailureAt,
    lastFailureAt,
    slotNotice: slotNotice.notice_key,
    slotNoticeAt: slotNotice.failure.at,
    verdict: verdict.id,
    verdictNotice: verdictNotice.notice_key,
    verdictNoticeAt: verdictNotice.failure.at,
    reason: verdict.cannot_judge_reason,
  };
}

let result: object;
if (transient) result = await runTransientJudge();
else if (unreadable) result = await runUnreadableJudge();
else if (scenario.endsWith("owner-wait")) result = await runOwnerWait();
else result = await runBoundJudge();
console.log(JSON.stringify(result));
