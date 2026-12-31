import { parseArgs } from "node:util";
import {
  dispatchRequestLine,
  paneWriteCredential,
  requestNumber,
} from "./lib/dispatch-request-line";
import {
  architectSessions,
  type Capture,
  type CheckBlock,
  checksRead,
  closeRead,
  daemonIssues,
  issue,
  issueEvents,
  issueTasks,
  isText,
  type Operation,
  openCapture,
  operationReceipts,
  type Pull,
  planBlocks,
  planTasks,
  receiptKinds,
  records,
  requireEvidence,
  type Snapshot,
  type StepRecord,
  servingTask,
  textList,
  timestamp,
  workflowPulls,
  workflowRead,
} from "./workflow-production-capture";
import { changeSubsetAttempt, subsetBindings } from "./workflow-production-subset";

type Control = "missing-claim" | "new-attempt" | "unrelated-pass";

function sameTasks(capture: Capture, snapshot: Snapshot, key: string): string[] {
  const tasks = planTasks(capture, snapshot, key).map((task) => task.task);
  const blocks = planBlocks(capture, snapshot, key).map((block) => block.id);
  requireEvidence(
    new Set(tasks).size === tasks.length &&
      tasks.length === blocks.length &&
      blocks.every((id) => tasks.includes(id)),
    `${snapshot}/${key}: Dispatch's plan in force has tasks [${tasks}], but its plan document has [${blocks}]`
  );
  return tasks;
}

function operationReceipt(capture: Capture): string {
  const { adopted, enclosing, operation, claimed } = capture.run;
  const source = operation === "subset" ? "subset-receipts.json" : `${adopted}/events.json`;
  const receipts = operationReceipts(capture, "end");
  const first = receipts[0];
  requireEvidence(first, `end/${source} has no ${receiptKinds[operation]} receipt`);
  requireEvidence(
    !operationReceipts(capture, "before").length,
    `before/${source} already has a receipt`
  );
  const architects = architectSessions(capture, "end", enclosing);
  for (const { issue_key, receipt } of receipts) {
    if (operation !== "subset") {
      requireEvidence(
        issue_key === adopted && receipt?.kind === receiptKinds[operation],
        `a receipt in end/${source} names the wrong issue or operation kind`
      );
    }
    requireEvidence(
      isText(first.receipt.operation) && receipt.operation === first.receipt.operation,
      "the receipts do not name one operation ID"
    );
    requireEvidence(
      architects.includes(receipt.session),
      `receipt session ${receipt.session} did not architect ${enclosing}`
    );
    requireEvidence(receipt.tree === enclosing, `receipt tree ${receipt.tree} is not ${enclosing}`);
    if (operation === "takeover") {
      requireEvidence(
        textList(receipt.issues) && receipt.issues.includes(adopted),
        `takeover receipt does not list ${adopted}`
      );
    }
    if (operation === "subset") {
      requireEvidence(
        textList(receipt.block_ids) && receipt.block_ids.length > 0,
        "subset receipt names no plan blocks"
      );
      requireEvidence(Number.isSafeInteger(receipt.generation), "subset receipt has no generation");
    }
  }
  if (operation === "subset") {
    const end = records(capture, "end");
    for (const task of claimed) {
      const steps = end.filter((step) => step.task === task);
      requireEvidence(steps.length > 0, `claimed task ${task} has no step record`);
      requireEvidence(
        steps.every((step) =>
          receipts.every(({ receipt }) => step.generation === receipt.generation)
        ),
        `claimed task ${task} ran in a generation other than the receipt's generation`
      );
    }
  }
  return `${receipts.length} receipt(s) name ${first.receipt.operation} and tree ${enclosing}`;
}

function ownership(capture: Capture): string {
  const { adopted, enclosing, operation } = capture.run;
  const end = issue(capture, "end", adopted);
  requireEvidence(end.parent === enclosing, `${adopted} does not end with parent ${enclosing}`);
  if (operation === "take-in") {
    requireEvidence(
      issue(capture, "before", adopted).parent === null,
      `${adopted} did not start without a parent`
    );
    return `${adopted} changed from no parent to ${enclosing}`;
  }
  if (operation === "subset") {
    requireEvidence(
      issue(capture, "before", adopted).parent === enclosing,
      `${adopted} did not start under ${enclosing}`
    );
    const parentArchitects = architectSessions(capture, "transition", enclosing);
    requireEvidence(
      parentArchitects.length > 0,
      `${enclosing} has no architect sessions at transition`
    );
    const source = architectSessions(capture, "transition", adopted).find(
      (session) => !parentArchitects.includes(session)
    );
    requireEvidence(source, `${adopted} has no distinct architect at transition`);
    return `${adopted} kept parent ${enclosing} and source architect ${source}`;
  }

  const previous = architectSessions(capture, "before", adopted);
  requireEvidence(previous.length > 0, `${adopted} had no architect session before takeover`);
  type Claim = { issue: string; role: string; state: string; session: string; locator?: unknown };
  const operationId = operationReceipts(capture, "end")[0]?.receipt.operation;
  requireEvidence(isText(operationId), "the takeover receipt has no operation ID");
  const { claims } = capture.read<{ claims: Claim[] }>("end/claims.json");
  requireEvidence(Array.isArray(claims), "end/claims.json has no claim list");
  for (const claim of claims) {
    if (claim.issue !== adopted || claim.role !== "architect" || !previous.includes(claim.session))
      continue;
    requireEvidence(
      claim.state === "failed to start" ||
        (claim.state === "queued" && claim.locator === undefined),
      `old architect ${claim.session} retains a ${claim.state} claim of ${adopted}` +
        (claim.locator === undefined ? "" : " with a process")
    );
  }
  type Call = {
    session: string;
    arguments?: { issue?: string; operation?: string };
    op: string;
    result: string;
  };
  const calls = capture.read<Call[]>("end/operations.json", "array");
  const accepted = calls.find((call) => {
    if (
      call.op !== "acknowledge_takeover" ||
      call.arguments?.issue !== adopted ||
      call.arguments.operation !== operationId ||
      !previous.includes(call.session)
    )
      return false;
    try {
      const answer = JSON.parse(call.result);
      return answer?.state === "acknowledged" && answer.operation === operationId;
    } catch {
      return false;
    }
  });
  requireEvidence(
    accepted,
    `end/operations.json has no accepted acknowledgment from an old architect of ${adopted}`
  );
  const takeovers = capture.read<
    {
      operation: string;
      issue: string;
      tree: string;
      session: string;
      state: string;
      acknowledged: string[];
    }[]
  >("end/takeover-records.json", "array");
  const stored = takeovers.find((row) => row.operation === operationId);
  requireEvidence(
    stored?.state === "taken" &&
      stored.issue === adopted &&
      stored.tree === enclosing &&
      stored.session === operationReceipts(capture, "end")[0]?.receipt.session &&
      textList(stored.acknowledged) &&
      stored.acknowledged.includes(accepted.session),
    `the daemon's settled takeover ${operationId} does not record ${accepted.session}'s acknowledgment`
  );
  return `${accepted.session} acknowledged the takeover and no old architect keeps a live claim`;
}

function noCopy(capture: Capture): string {
  const { adopted, filed } = capture.run;
  const issues = capture.read<{ key: string; title: string }[]>("end/issues.json", "array");
  const source = issues.find((entry) => entry.key === adopted);
  requireEvidence(isText(source?.title), `end/issues.json has no title for ${adopted}`);
  const duplicate = issues.find((entry) => entry.key !== adopted && entry.title === source.title);
  requireEvidence(!duplicate, `${duplicate?.key} has the same title as ${adopted}`);
  const plan = issueTasks(capture, "end", adopted);
  const ids = new Set(plan.map((task) => task.task));
  for (const key of filed) {
    requireEvidence(
      issues.some((entry) => entry.key === key),
      `end/issues.json does not list filed issue ${key}`
    );
    if (key === adopted) continue;
    const copied = issueTasks(capture, "end", key).find((task) => ids.has(task.task));
    requireEvidence(!copied, `${key} holds ${adopted}'s task ${copied?.task}`);
  }
  for (const task of plan) {
    for (const step of task.steps) {
      requireEvidence(
        step.issue === adopted,
        `step ${step.id} names ${step.issue}, not ${adopted}`
      );
      requireEvidence(
        step.task === task.task,
        `step ${step.id} names task ${step.task}, not its listed task ${task.task}`
      );
    }
  }
  return `${adopted} is the only issue with its title and the only filed issue with its tasks`;
}

function workerSession(capture: Capture, snapshot: Snapshot, step: StepRecord): string {
  if (isText(step.session)) return step.session;
  requireEvidence(step.ended_at === null, `ended step ${step.id} has no session`);
  const { claims } = capture.read<{ claims: { token: string; issue: string; session: string }[] }>(
    `${snapshot}/claims.json`
  );
  requireEvidence(Array.isArray(claims), `${snapshot}/claims.json has no claim list`);
  const claim = claims.find(
    (candidate) => candidate.token === step.agent && candidate.issue === step.issue
  );
  requireEvidence(
    isText(claim?.session),
    `open step ${step.id} has no registered worker session at ${snapshot}`
  );
  return claim.session;
}

function attemptsRetained(capture: Capture): string {
  const before = records(capture, "before");
  const end = records(capture, "end");
  const { operation } = capture.run;
  if (operation === "take-in") {
    requireEvidence(!before.length, "the adopted issue already had step records before take-in");
    const generation = end[0]?.generation;
    requireEvidence(
      Number.isSafeInteger(generation) && end.every((step) => step.generation === generation),
      "the adopted issue does not have one recorded generation"
    );
    return `${end.length} step record(s) use generation ${generation}, with none before take-in`;
  }
  if (operation === "takeover") {
    requireEvidence(
      before.some((step) => step.ended_at === null),
      "no open attempt was captured before takeover"
    );
  }
  const byId = new Map(end.map((step) => [step.id, step]));
  requireEvidence(byId.size === end.length, "the end capture repeats a step record ID");
  for (const earlier of before) {
    const kept = byId.get(earlier.id);
    requireEvidence(
      isText(earlier.id) &&
        kept &&
        earlier.task === kept.task &&
        earlier.step === kept.step &&
        earlier.kind === kept.kind &&
        workerSession(capture, "before", earlier) === workerSession(capture, "end", kept) &&
        earlier.attempt === kept.attempt &&
        earlier.generation === kept.generation,
      `step ${earlier.id} was not retained with the same task, step, kind, session, attempt and generation`
    );
    if (earlier.ended_at !== null) continue;
    timestamp(kept.ended_at, `end of retained step ${earlier.id}`);
    const later = end.find(
      (step) =>
        step.task === earlier.task &&
        step.step === earlier.step &&
        step.kind === earlier.kind &&
        step.attempt > earlier.attempt
    );
    requireEvidence(!later, `retained step ${earlier.id} restarted as ${later?.id}`);
    requireEvidence(
      kept.result === "passed",
      `retained step ${earlier.id} ended with result ${JSON.stringify(kept.result)}, not "passed"`
    );
  }
  return `${before.length} prior step record(s) retain their original attempts and sessions`;
}

function executesOnce(capture: Capture): string {
  const attempts = new Set<string>();
  const passed = new Set<string>();
  for (const step of records(capture, "end")) {
    requireEvidence(
      isText(step.task) &&
        Number.isSafeInteger(step.step) &&
        isText(step.kind) &&
        Number.isSafeInteger(step.attempt) &&
        typeof step.result === "string",
      `step ${step.id} has no complete attempt identity`
    );
    const identity = [step.task, step.step, step.kind];
    const attempt = JSON.stringify([...identity, step.attempt]);
    requireEvidence(!attempts.has(attempt), `more than one record for attempt ${attempt}`);
    attempts.add(attempt);
    if (step.result === "passed") {
      const key = JSON.stringify(identity);
      requireEvidence(!passed.has(key), `more than one passing record for step ${key}`);
      passed.add(key);
    }
  }
  return `${attempts.size} distinct attempts, with at most one pass per step`;
}

function whoRanIt(capture: Capture): string {
  const { adopted, operation } = capture.run;
  const tasks = issueTasks(capture, "end", adopted);
  const end = tasks.flatMap((task) => task.steps);
  const first = operationReceipts(capture, "end")[0];
  requireEvidence(first, `${adopted} has no captured operation receipt`);
  const receiptTime = timestamp(first.created_at, "the first receipt");
  if (operation === "take-in") {
    requireEvidence(end.length > 0, `${adopted} has no end step records`);
    for (const step of end) {
      requireEvidence(
        timestamp(step.started_at, `start of step ${step.id}`) > receiptTime,
        `step ${step.id} did not start after the receipt`
      );
      requireEvidence(step.role !== "planner", `step ${step.id} ran a planner`);
    }
    const planned = new Set(planTasks(capture, "end", adopted).map((task) => task.task));
    const taskOf = servingTask(capture, "end", adopted);
    for (const task of tasks) {
      requireEvidence(task.task !== "default", "the take-in plan holds the default task");
      requireEvidence(
        task.steps.length === 0 || planned.has(taskOf(task.task)),
        `task ${task.task} ran ${task.steps.length} step(s) but serves no task of ${adopted}'s plan [${[...planned]}]`
      );
    }
    for (const block of planBlocks(capture, "end", adopted)) {
      requireEvidence(
        block.role !== "planner",
        `the take-in plan gives task ${block.id} the planner role`
      );
    }
    const held = sameTasks(capture, "transition", adopted);
    const kept = sameTasks(capture, "end", adopted);
    requireEvidence(
      held.length === kept.length && held.every((id) => kept.includes(id)),
      `${adopted}'s plan had tasks [${held}] at transition and [${kept}] at end`
    );
    return `all ${end.length} steps started after the receipt, on the adopted plan's tasks`;
  }
  if (operation === "takeover") {
    const before = issueTasks(capture, "before", adopted);
    const ids = new Set(tasks.map((task) => task.task));
    const byId = new Map(end.map((step) => [step.id, step]));
    for (const task of before) {
      requireEvidence(ids.has(task.task), `the end plan lost task ${task.task}`);
      for (const step of task.steps) {
        if (
          step.started_at === null ||
          timestamp(step.started_at, `start of step ${step.id}`) >= receiptTime
        )
          continue;
        const kept = byId.get(step.id);
        requireEvidence(
          isText(step.agent) &&
            kept?.agent === step.agent &&
            workerSession(capture, "end", kept) === workerSession(capture, "before", step),
          `step ${step.id} did not keep its agent and session through takeover`
        );
      }
    }
    return `${before.length} prior task(s) and the agents of their pre-receipt steps were retained`;
  }

  return subsetBindings(capture, first.receipt, receiptTime, end);
}

function merged(capture: Capture): string {
  const { adopted, operation, claimed } = capture.run;
  const pulls = capture.read<Pull[]>("end/pulls.json", "array");
  const end = records(capture, "end");
  requireEvidence(
    end.some((step) => step.issue === adopted && step.kind === "merge" && step.result === "passed"),
    `${adopted} has no passed merge record`
  );
  const branch = `legion/${adopted}`;
  const candidates = pulls.filter(
    (pull) =>
      pull.merged === true &&
      pull.base === "main" &&
      (pull.head === branch || pull.head?.startsWith(`${branch}.`))
  );
  requireEvidence(candidates.length > 0, `no merged pull request from ${branch} into main`);
  if (operation !== "subset")
    return `pull request #${candidates[0].number} merged ${adopted}'s work into main`;

  const commits = new Set<string>();
  for (const task of claimed) {
    let latest: bigint | undefined;
    let finalSteps: StepRecord[] = [];
    for (const step of end) {
      if (step.task !== task || step.role !== "implementer" || step.result !== "passed") continue;
      const ended = timestamp(step.ended_at, `end of implementer step ${step.id}`);
      if (latest === undefined || ended > latest) {
        latest = ended;
        finalSteps = [step];
      } else if (ended === latest) finalSteps.push(step);
    }
    requireEvidence(finalSteps.length > 0, `claimed task ${task} has no passed implementer record`);
    for (const step of finalSteps) {
      requireEvidence(isText(step.end_commit), `implementer step ${step.id} has no end commit`);
      commits.add(step.end_commit);
    }
  }
  const pull = candidates.find(
    (candidate) =>
      textList(candidate.commits) &&
      [...commits].every((commit) => candidate.commits?.includes(commit))
  );
  requireEvidence(
    pull,
    `no single merged pull request contains all claimed end commits: ${[...commits]}`
  );
  return `pull request #${pull.number} merged all ${commits.size} claimed end commit(s) into main`;
}

function adoptedChecks(capture: Capture): CheckBlock[] {
  const { adopted } = capture.run;
  const name = `end/${adopted}/results.json`;
  const { issue: owner, checks } = capture.read<{ issue: string; checks: CheckBlock[] }>(name);
  requireEvidence(
    owner === adopted && Array.isArray(checks),
    `${name} has no check list for ${adopted}`
  );
  const own = checks.filter((block) => block.issue_key === adopted);
  requireEvidence(own.length > 0, `${name} has no check of ${adopted}`);
  return own;
}

function standingResultIds(block: CheckBlock): Set<string> {
  const { results = [], subjects = [] } = block.pass_stands ?? {};
  requireEvidence(
    textList(results) && Array.isArray(subjects),
    `check ${block.block_id} has an invalid standing result list`
  );
  const ids = new Set(results);
  for (const subject of subjects) {
    const named = subject.results ?? [];
    requireEvidence(textList(named), `check ${block.block_id} has an invalid subject result list`);
    for (const id of named) ids.add(id);
  }
  return ids;
}

function verified(capture: Capture): string {
  const checks = adoptedChecks(capture);
  let count = 0;
  for (const block of checks) {
    requireEvidence(
      block.pass_stands?.answer === "yes",
      `check ${block.block_id} does not have a standing pass`
    );
    const named = standingResultIds(block);
    requireEvidence(named.size > 0, `check ${block.block_id} names no standing result`);
    requireEvidence(Array.isArray(block.results), `check ${block.block_id} has no result list`);
    for (const id of named) {
      const matching = block.results.filter((result) => result.id === id);
      const result = matching[0];
      requireEvidence(
        matching.length === 1 &&
          result.issue_key === capture.run.adopted &&
          result.verdict === "pass" &&
          result.commit_stands?.answer === "at_basis",
        `check ${block.block_id} result ${id} is not a unique passing result of ${capture.run.adopted} at the basis commit`
      );
      count++;
    }
  }
  return `${checks.length} check(s) name ${count} standing pass(es) on ${capture.run.adopted}`;
}

function statusChanges(capture: Capture, key: string, snapshot: Snapshot = "end") {
  return issueEvents(capture, snapshot, key).flatMap((event) => {
    if (
      event.type !== "issue.closed" &&
      !(event.type === "issue.updated" && event.payload?.changed?.includes("status"))
    )
      return [];
    const status = event.payload?.status;
    requireEvidence(
      event.issue_key === key && isText(status),
      `end/${key}/events.json has a status event without the issue or status`
    );
    return [
      {
        status,
        actor: event.actor?.id,
        time: timestamp(event.created_at, `status change of ${key}`),
      },
    ];
  });
}

function enclosingWaited(capture: Capture): string {
  const { adopted, enclosing } = capture.run;
  requireEvidence(
    issue(capture, "end", enclosing).status === "done",
    `${enclosing} is not done at end`
  );
  const closed = statusChanges(capture, enclosing).find((change) => change.status === "done");
  const child = statusChanges(capture, adopted).at(-1);
  requireEvidence(closed, `end/${enclosing}/events.json names no close`);
  requireEvidence(
    child?.status === "done",
    `end/${adopted}/events.json does not end with a change to done`
  );
  requireEvidence(
    closed.time > child.time,
    `${enclosing} first closed at or before ${adopted} closed`
  );
  let count = 0;
  for (const block of adoptedChecks(capture)) {
    requireEvidence(Array.isArray(block.results), `check ${block.block_id} has no result list`);
    for (const result of block.results) {
      if (result.verdict !== "pass") continue;
      requireEvidence(
        closed.time > timestamp(result.created_at, `passing result ${result.id}`),
        `${enclosing} first closed at or before passing result ${result.id}`
      );
      count++;
    }
  }
  requireEvidence(count > 0, `${adopted} has no passing check result`);
  return `${enclosing} first closed after ${adopted} closed and after all ${count} passing result(s)`;
}

function views(capture: Capture, snapshot: "transition" | "end" = "transition"): string {
  const { adopted, enclosing } = capture.run;
  const child = issue(capture, "end", adopted);
  const parent = issue(capture, "end", enclosing);
  requireEvidence(
    child.parent === enclosing,
    `${adopted}'s end view does not name ${enclosing} as parent`
  );
  const childView =
    Array.isArray(parent.children) && parent.children.find((entry) => entry.key === adopted);
  requireEvidence(
    childView && isText(child.status) && childView.status === child.status,
    `${enclosing}'s end view does not show ${adopted} with status ${child.status}`
  );
  const issues = daemonIssues(capture, snapshot);
  const parentState = issues[enclosing];
  const childState = issues[adopted];
  requireEvidence(
    parentState && childState,
    `${snapshot}/state.json must list both ${enclosing} and ${adopted}`
  );
  requireEvidence(
    capture.run.operation === "subset"
      ? childState.tree === adopted
      : childState.tree === enclosing,
    `${snapshot}/state.json: ${adopted} is not in its expected tree`
  );
  const held = sameTasks(capture, snapshot, adopted);
  const kept = planTasks(capture, "end", adopted).map((task) => task.task);
  requireEvidence(
    held.length === kept.length && held.every((id) => kept.includes(id)),
    `${adopted}'s plan had tasks [${held}] at ${snapshot} and [${kept}] at end`
  );
  return `Dispatch shows the parent and child on both issues, and the ${snapshot} plan agrees on the work`;
}

function sourceOpen(capture: Capture, closed = true): string {
  const { adopted, claimed } = capture.run;
  const end = records(capture, "end");
  const taskOf = servingTask(capture, "end", adopted);
  let latest: bigint | undefined;
  for (const step of end) {
    if (!claimed.includes(taskOf(step.task)) || step.ended_at === null) continue;
    const ended = timestamp(step.ended_at, `end of claimed step ${step.id}`);
    if (latest === undefined || ended > latest) latest = ended;
  }
  requireEvidence(latest !== undefined, "no claimed step has an end time");
  const finished = latest;
  const changes = statusChanges(capture, adopted);
  const prior = changes.findLast((change) => change.time < finished);
  requireEvidence(
    prior && prior.status !== "done",
    `no status change shows ${adopted} was open before the claimed work ended`
  );
  requireEvidence(
    !changes.some((change) => change.time === finished && change.status === "done"),
    `${adopted} closed at the same time as the claimed work ended`
  );
  const later = end.find(
    (step) =>
      !claimed.includes(taskOf(step.task)) &&
      step.ended_at !== null &&
      timestamp(step.ended_at, `end of unclaimed step ${step.id}`) > finished
  );
  requireEvidence(later, "no unclaimed step ended after the claimed work");
  requireEvidence(
    (issue(capture, "end", adopted).status === "done") === closed,
    `${adopted} is ${closed ? "still open" : "already done"} at end`
  );
  return `${adopted} was ${prior.status} when the claimed work ended, before task ${later.task} ended its step`;
}

// The take-in transition's child release, as the driver captured it (transition/child-release.json): the session of
// the managing architect that wrote it, Dispatch's answers to that session's writes of the child on its pane
// credential, and either the child's todo event that session wrote (permitted) or the architect's tool call that named
// the child and todo with Dispatch's refusal of that status write as its result, the 403 logged between them (refused).
// The issue route also carries title and parent writes, and Dispatch refuses a parent write with the same code, so the
// request line alone names no status write.
function childReleaseTransition(capture: Capture) {
  const { adopted, enclosing } = capture.run;
  const before = issue(capture, "before", adopted);
  const planned = issue(capture, "transition", adopted);
  requireEvidence(
    before.status === "triage" &&
      !before.plan_artifact_id &&
      !issueTasks(capture, "before", adopted).length,
    `${adopted} was not unplanned in triage before take-in`
  );
  const { session, outcome, responses, call, refusal } = capture.read<{
    session: string;
    outcome: string;
    responses: unknown;
    call?: { arguments?: unknown; at?: unknown } | null;
    refusal?: { text?: unknown; at?: unknown } | null;
  }>("transition/child-release.json");
  requireEvidence(
    outcome === "refused" || outcome === "permitted",
    `transition/child-release.json gives the outcome ${outcome}, not refused or permitted`
  );
  const requests = (Array.isArray(responses) ? responses : []).map((line) =>
    typeof line === "string" ? dispatchRequestLine(line) : undefined
  );
  const [entry, ...others] = operationReceipts(capture, "transition");
  requireEvidence(
    entry &&
      others.length === 0 &&
      entry.issue_key === adopted &&
      entry.receipt.tree === enclosing &&
      isText(entry.receipt.operation) &&
      architectSessions(capture, "transition", enclosing).includes(session) &&
      requests.length > 0 &&
      (outcome === "permitted" || requests.length === 1) &&
      requests.every((request) => {
        const status = requestNumber(request?.status);
        return (
          request?.method === "PATCH" &&
          request.route === "/api/v1/issues/{key}" &&
          request.path === `/api/v1/issues/${adopted}` &&
          request.caller === session &&
          paneWriteCredential(request.credential) &&
          typeof request.time === "string" &&
          (outcome === "refused"
            ? status === 403 && request.code === "STATUS_WRITE_NOT_PERMITTED"
            : status !== undefined && status >= 200 && status < 300)
        );
      }),
    outcome === "refused"
      ? "no 403 STATUS_WRITE_NOT_PERMITTED on the taking architect's pane credential records its refused child write"
      : "no 2xx on the taking architect's pane credential records its child writes"
  );
  const answered = requests.map((request) =>
    timestamp(
      typeof request?.time === "string" ? request.time : undefined,
      "the architect's child write"
    )
  );
  const released = statusChanges(capture, adopted, "transition").filter(
    (change) => change.status === "todo"
  );
  // The architect's write: the answer to its refused write, or the todo event of its permitted one.
  let releasedAt: bigint;
  if (outcome === "refused") {
    const called =
      typeof call?.at === "number" ? BigInt(Math.trunc(call.at)) * 1_000_000n : undefined;
    const result =
      typeof refusal?.at === "number" ? BigInt(Math.trunc(refusal.at)) * 1_000_000n : undefined;
    requireEvidence(
      typeof call?.arguments === "string" &&
        call.arguments.includes(adopted) &&
        /(^|[^A-Za-z_])todo([^A-Za-z_]|$)/.test(call.arguments) &&
        typeof refusal?.text === "string" &&
        refusal.text.includes(`${adopted} stays triage:`) &&
        called !== undefined &&
        result !== undefined &&
        called <= answered[0] &&
        answered[0] <= result,
      `transition/child-release.json holds no tool call of the architect's that names ${adopted} and todo, answered with Dispatch's refusal of that status write ("${adopted} stays triage: ...") around its 403, so the 403 may refuse another write`
    );
    requireEvidence(
      released.length === 0,
      `${adopted} was moved to todo by ${released[0]?.actor} before the transition, while the architect's write was refused`
    );
    releasedAt = answered[0];
  } else {
    requireEvidence(
      released.length === 1 &&
        released[0].actor === session &&
        answered.some((at) => at >= released[0].time),
      `${adopted}'s todo events at the transition [${released.map((change) => change.actor)}] are not one release by ${session} that Dispatch answered on its pane credential`
    );
    releasedAt = released[0].time;
  }
  // Dispatch's plan.recorded event of the plan in force at the transition: the release must come after it.
  const plan = workflowRead(capture, "transition", adopted).plan;
  const recorded = issueEvents(capture, "transition", adopted).filter(
    (event) =>
      event.type === "plan.recorded" &&
      event.issue_key === adopted &&
      isText(plan?.artifact_id) &&
      event.payload?.artifact_id === plan.artifact_id &&
      event.payload?.version === plan.version
  );
  requireEvidence(
    recorded.length > 0,
    `transition/${adopted}/events.json has no plan.recorded event of the plan in force, ${plan?.artifact_id}@${plan?.version}`
  );
  const plannedAt = timestamp(recorded[0].created_at, `the plan.recorded event of ${adopted}`);
  requireEvidence(
    outcome === "refused" || plannedAt < releasedAt,
    `${session} released ${adopted} before Dispatch recorded its plan ${plan?.artifact_id}@${plan?.version}`
  );
  const state = daemonIssues(capture, "transition")[adopted];
  const tasks = issueTasks(capture, "transition", adopted);
  const held = planTasks(capture, "transition", adopted).map((task) => task.task);
  requireEvidence(
    planned.parent === enclosing &&
      isText(planned.plan_artifact_id) &&
      state?.tree === enclosing &&
      held.length === 2 &&
      held.includes("readers") &&
      held.includes("readers-test") &&
      (outcome === "refused" ? planned.status === "triage" : planned.status !== "triage") &&
      tasks.every((task) =>
        task.steps.every(
          (step) =>
            step.started_at === null ||
            (outcome === "permitted" &&
              timestamp(step.started_at, `start of step ${step.id}`) > releasedAt)
        )
      ),
    `${adopted} did not hold its registered readers and readers-test tasks under ${enclosing}, unstarted until its release: [${held}]`
  );
  return { person: before.created_by?.id, entry, session, outcome, releasedAt, plannedAt };
}

function childRelease(capture: Capture): string {
  const { adopted } = capture.run;
  const { person, entry, session, outcome, releasedAt, plannedAt } =
    childReleaseTransition(capture);
  requireEvidence(
    operationReceipts(capture, "end").some(
      ({ issue_key, created_at, receipt }) =>
        issue_key === adopted &&
        created_at === entry.created_at &&
        receipt.operation === entry.receipt.operation &&
        receipt.session === entry.receipt.session &&
        receipt.tree === entry.receipt.tree
    ),
    "the take-in receipt observed at the transition is missing at the end"
  );
  const released = statusChanges(capture, adopted).filter((change) => change.status === "todo");
  const receiptAt = timestamp(entry.created_at, "take-in receipt");
  requireEvidence(
    isText(person) &&
      released.length === 1 &&
      receiptAt < releasedAt &&
      plannedAt < released[0].time &&
      (outcome === "permitted"
        ? released[0].actor === session && released[0].time === releasedAt
        : released[0].actor === person && releasedAt < released[0].time),
    outcome === "permitted"
      ? `the release ${session} wrote at the transition is not the one release of ${adopted}, after the take-in receipt`
      : `the person who filed ${adopted} did not release it once, after the architect's refused write`
  );
  const early = issueTasks(capture, "end", adopted)
    .flatMap((task) => task.steps)
    .filter(
      (step) =>
        step.started_at !== null &&
        timestamp(step.started_at, `start of step ${step.id}`) <= released[0].time
    );
  requireEvidence(
    early.length === 0,
    `step(s) [${early.map((step) => step.id)}] of ${adopted} started before its release at ${new Date(Number(released[0].time / 1_000_000n)).toISOString()}`
  );
  return outcome === "permitted"
    ? `${adopted} stayed in triage with its own plan until ${session} released it, on its pane's credential`
    : `${adopted} stayed in triage with its own plan until ${person} released it after ${session}'s refusal`;
}

function openBeforeVerification(capture: Capture): void {
  const { adopted, enclosing } = capture.run;
  requireEvidence(
    [adopted, enclosing].every(
      (key) =>
        isText(issue(capture, "end", key).status) &&
        issue(capture, "end", key).status !== "done" &&
        statusChanges(capture, key).every((change) => change.status !== "done")
    ),
    "an issue closed before its verification stood"
  );
}

function closeWaitsOnChild(
  capture: Capture,
  snapshot: Snapshot,
  parent: string,
  child: string
): boolean {
  const read = closeRead(capture, snapshot, parent);
  return (
    read.state === "open" &&
    read.blockers.some(
      (blocker) => blocker.rule === "CLOSE_CHILD_OPEN" && blocker.keys.includes(child)
    )
  );
}

function noGitHubReader(capture: Capture): string {
  const { adopted, enclosing, repo } = capture.run;
  requireEvidence(
    isText(repo),
    "run.json names no repository for the run, so its merges cannot be read"
  );
  openBeforeVerification(capture);
  const checkIds =
    capture.run.operation === "take-in"
      ? ["third-reader-named"]
      : ["rule-13-numbered", "third-reader-named"];
  const branch = `legion/${adopted}`;
  const sameRepository = (left: string | undefined, right: string | undefined) =>
    isText(left) && isText(right) && left.toLowerCase() === right.toLowerCase();
  const github = capture
    .read<Pull[]>("end/pulls.json", "array")
    .filter(
      (pull) =>
        pull.merged &&
        sameRepository(pull.repository, repo) &&
        pull.base === "main" &&
        (pull.head === branch || pull.head?.startsWith(`${branch}.`))
    );
  const recorded = workflowPulls(capture, "end", adopted).filter(
    (pull) => pull.state === "merged" && isText(pull.merge)
  );
  requireEvidence(
    recorded.length > 0,
    `Dispatch's workflow read of ${adopted} records no merged pull request`
  );
  for (const merge of github) {
    requireEvidence(
      recorded.some(
        (entry) =>
          sameRepository(entry.repository, merge.repository) && entry.number === merge.number
      ),
      `GitHub merged ${repo}#${merge.number} from ${merge.head} into main, and Dispatch's workflow read of ${adopted} does not record it as merged`
    );
  }
  const merges = recorded.map((entry) => {
    const pull = github.find(
      (candidate) =>
        sameRepository(candidate.repository, entry.repository) && candidate.number === entry.number
    );
    requireEvidence(
      pull &&
        pull.base === entry.base &&
        pull.head_sha === entry.head &&
        pull.merge_commit_sha === entry.merge,
      `Dispatch records ${entry.repository}#${entry.number} of ${adopted} merged into ${entry.base} at ${entry.merge} from head ${entry.head}, and GitHub merged no such pull request of ${repo} from ${branch} into main`
    );
    return { pull, at: timestamp(pull.merged_at, `merge of #${pull.number}`) };
  });
  const newestAt = merges.reduce((at, merge) => (merge.at > at ? merge.at : at), merges[0].at);
  const newest = merges.filter((merge) => merge.at === newestAt);
  requireEvidence(
    new Set(newest.map((merge) => merge.pull.head_sha)).size === 1,
    `${newest.map((merge) => `#${merge.pull.number}`).join(", ")} of ${adopted} merged at the same time from different heads, so which merge is newest is unknown`
  );
  const { pull } = newest[0];
  const checks = adoptedChecks(capture);
  const unpassed = checkIds.filter(
    (id) =>
      !checks.some(
        (check) =>
          check.block_id === id &&
          check.results.some(
            (result) =>
              result.issue_key === adopted &&
              result.role === "tester" &&
              result.verdict === "pass" &&
              result.commit_sha === pull.head_sha
          )
      )
  );
  requireEvidence(
    unpassed.length === 0,
    `${adopted} has no tester pass of ${unpassed.join(", ")} at ${pull.head_sha}, the head of #${pull.number}, the newest merge Dispatch records`
  );
  const unread = new Set(
    checksRead(capture, "end", adopted)
      .filter(
        (check) =>
          check.issue_key === adopted &&
          check.compared_nothing === "no_github_reader" &&
          check.pass_stands?.answer === "unknown"
      )
      .map((check) => check.block_id)
  );
  const compared = checkIds.filter((id) => !unread.has(id));
  requireEvidence(
    compared.length === 0,
    `Dispatch's checks of ${adopted} do not hold ${compared.join(", ")} compared with nothing for no_github_reader with no standing answer`
  );
  const close = closeRead(capture, "end", adopted);
  const pending = close.blockers.find((blocker) => blocker.rule === "CLOSE_CHECK_PENDING");
  requireEvidence(
    close.state === "open" && pending && checkIds.every((id) => pending.keys.includes(id)),
    `Dispatch's close read of ${adopted} does not hold ${checkIds.join(", ")} pending: ${JSON.stringify(close.blockers)}`
  );
  requireEvidence(
    closeWaitsOnChild(capture, "end", enclosing, adopted),
    `Dispatch's close read of ${enclosing} does not wait on its open child ${adopted}`
  );
  return `${adopted} merged as #${pull.number} at ${pull.merge_commit_sha}, the newest merge Dispatch records, with ${checkIds.length} tester pass(es) at its head; Dispatch compares ${checkIds.join(", ")} with nothing for no_github_reader, holds them pending in the close read of ${adopted}, and holds ${enclosing} open on its child, so neither issue can close here`;
}

function observedRefusal(check: () => unknown, expected: string): string {
  try {
    check();
  } catch (error) {
    if (error instanceof Error && error.message === expected) return error.message;
    throw error;
  }
  throw new Error(`identity mutation passed instead of refusing: ${expected}`);
}

function identityReceipt(capture: Capture) {
  const { adopted } = capture.run;
  issue(capture, "before", adopted);
  noCopy(capture);
  merged(capture);
  openBeforeVerification(capture);
  requireEvidence(
    adoptedChecks(capture).every((block) => block.pass_stands?.answer !== "yes"),
    "the identity control needs a capture before the production checks stand"
  );

  const step = records(capture, "end").find(
    (row) => row.kind === "step" && row.result === "passed"
  );
  requireEvidence(step, "the identity control needs a passed task step");
  const keys = new Set(
    capture.read<{ key: string }[]>("end/issues.json", "array").map((row) => row.key)
  );
  let copy = `${adopted}0`;
  while (keys.has(copy)) copy += "0";
  step.issue = copy;
  const copiedWork = observedRefusal(
    () => noCopy(capture),
    `step ${step.id} names ${copy}, not ${adopted}`
  );
  step.issue = adopted;

  issue(capture, "end", adopted).status = "done";
  const unverifiedClose = observedRefusal(
    () => openBeforeVerification(capture),
    "an issue closed before its verification stood"
  );
  return {
    control: "identity",
    assertion: "copied work and unverified close were refused",
    complete: true,
    mutations: { "copied-work": copiedWork, "unverified-close": unverifiedClose },
  };
}

function dropClaims(capture: Capture): void {
  for (const snapshot of ["before", "transition", "end"]) {
    const path = `${snapshot}/operations.json`;
    try {
      capture.read(path, "array");
      capture.files.set(path, []);
    } catch {}
  }
  for (const snapshot of ["transition", "end"] as const) {
    try {
      if (capture.run.operation === "subset") {
        const path = `${snapshot}/subset-receipts.json`;
        capture.read(path, "array");
        capture.files.set(path, []);
        continue;
      }
      const { adopted } = capture.run;
      const events = issueEvents(capture, snapshot, adopted);
      capture.files.set(
        `${snapshot}/${adopted}/events.json`,
        events.filter((event) => !Object.hasOwn(event.payload ?? {}, "taken_in"))
      );
    } catch {}
  }
}

function changeAttempt(capture: Capture): void {
  const { adopted, operation } = capture.run;
  const end = issueTasks(capture, "end", adopted);
  if (operation === "subset") {
    changeSubsetAttempt(capture, end);
    return;
  }
  const open =
    operation === "takeover"
      ? records(capture, "before").find((step) => step.ended_at === null)
      : undefined;
  if (operation === "takeover")
    requireEvidence(open, "cannot restart a takeover attempt without a prior open record");
  for (const task of end) {
    const step = task.steps.find((step) => (open ? step.id === open.id : step.result === "passed"));
    if (!step) continue;
    const changed = {
      ...step,
      id: `${step.id}-control`,
      attempt: step.attempt + 1,
      session: `${step.session}-control`,
      result: "passed",
    };
    if (open) {
      const ended = step.ended_at;
      requireEvidence(ended, `cannot restart step ${step.id} without its end time`);
      changed.started_at = ended;
      changed.ended_at = new Date(Date.parse(ended) + 1).toISOString();
      step.result = "cancelled";
      step.end_commit = null;
    }
    task.steps.push(changed);
    return;
  }
  throw new Error("no end record matches the attempt selected by the new-attempt control");
}

function applyControl(capture: Capture, control: Control, rehearsal: boolean): void {
  switch (control) {
    case "missing-claim":
      dropClaims(capture);
      break;
    case "new-attempt":
      changeAttempt(capture);
      break;
    case "unrelated-pass": {
      const { adopted, enclosing } = capture.run;
      let moved = 0;
      for (const block of adoptedChecks(capture)) {
        const ids = rehearsal ? undefined : standingResultIds(block);
        for (const result of block.results) {
          if (
            result.issue_key === adopted &&
            (ids ? ids.has(result.id) : result.role === "tester" && result.verdict === "pass")
          ) {
            result.issue_key = enclosing;
            moved++;
          }
        }
      }
      requireEvidence(moved > 0, "no adopted issue pass to move to an unrelated issue");
      break;
    }
  }
}

const transitionChecks = [
  ["operation-receipt", operationReceipt],
  ["ownership", ownership],
  ["no-copy", noCopy],
] as const;
const executionChecks = [
  ["attempts-retained", attemptsRetained],
  ["executes-once", executesOnce],
  ["who-ran-it", whoRanIt],
  ["merged", merged],
] as const;
const commonChecks = [
  ...transitionChecks,
  ...executionChecks,
  ["verified", verified],
  ["enclosing-waited", enclosingWaited],
  ["views", views],
] as const;

function checksFor(
  operation: Operation,
  rehearsal: boolean
): readonly (readonly [string, (capture: Capture) => string])[] {
  if (!rehearsal)
    return operation === "subset" ? [...commonChecks, ["source-open", sourceOpen]] : commonChecks;
  return [
    ...transitionChecks,
    ...(operation === "take-in" ? [["child-release", childRelease] as const] : []),
    ...executionChecks,
    ["views", (capture) => views(capture, operation === "takeover" ? "end" : "transition")],
    ...(operation === "subset"
      ? [["source-open", (capture: Capture) => sourceOpen(capture, false)] as const]
      : []),
    ["no-github-reader", noGitHubReader],
  ];
}

function judge(capture: Capture, rehearsal: boolean, control?: Control): number {
  if (control) {
    try {
      applyControl(capture, control, rehearsal);
    } catch (error) {
      console.error(
        `cannot apply ${control}: ${error instanceof Error ? error.message : String(error)}`
      );
      return 2;
    }
  }
  const checks = checksFor(capture.run.operation, rehearsal);
  const failed: string[] = [];
  for (const [name, check] of checks) {
    console.log(`== ${name}`);
    try {
      console.log(`  ${check(capture)}`);
      console.log(`ok ${name}`);
    } catch (error) {
      console.log(`FAIL ${name}: ${error instanceof Error ? error.message : String(error)}`);
      failed.push(name);
    }
  }
  console.log(failed.length ? `judge: FAIL (${failed.join(" ")})` : "judge: PASS");
  return failed.length ? 1 : 0;
}

if (import.meta.main) {
  try {
    const { values } = parseArgs({
      args: process.argv.slice(2),
      options: {
        capture: { type: "string" },
        control: { type: "string" },
        rehearsal: { type: "boolean" },
        "take-in-transition": { type: "boolean" },
        "identity-control": { type: "boolean" },
      },
    });
    requireEvidence(
      isText(values.capture),
      "usage: workflow-production-judge.ts --capture DIR [--identity-control | --take-in-transition | [--rehearsal] [--control missing-claim|new-attempt|unrelated-pass]]"
    );
    const { control } = values;
    requireEvidence(
      control === undefined ||
        control === "missing-claim" ||
        control === "new-attempt" ||
        control === "unrelated-pass",
      `unknown control: ${JSON.stringify(control)}`
    );
    const capture = openCapture(values.capture);
    if (values["identity-control"]) {
      requireEvidence(
        !values["take-in-transition"] && !values.rehearsal && control === undefined,
        "--identity-control cannot be combined with another judge mode"
      );
      console.log(JSON.stringify(identityReceipt(capture)));
    } else if (values["take-in-transition"]) {
      requireEvidence(
        capture.run.operation === "take-in" && !values.rehearsal && control === undefined,
        "--take-in-transition needs a take-in capture and no other mode or control"
      );
      try {
        childReleaseTransition(capture);
        console.log("ok child-release-transition");
      } catch (error) {
        console.log(
          `FAIL child-release-transition: ${error instanceof Error ? error.message : String(error)}`
        );
        process.exitCode = 1;
      }
    } else {
      process.exitCode = judge(capture, values.rehearsal ?? false, control);
    }
  } catch (error) {
    console.error(`judge: ${error instanceof Error ? error.message : String(error)}`);
    process.exitCode = 2;
  }
}
