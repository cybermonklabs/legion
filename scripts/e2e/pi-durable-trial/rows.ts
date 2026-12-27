import {
  arrivals,
  type Call,
  calls,
  canonical,
  inEvidence,
  input,
  type Line,
  lines,
  manifest,
  manifestSha256,
  problems,
  programLog,
  type Result,
  seconds,
  sha256,
  sum,
  texts,
} from "./evidence.ts";
import { fixedPlan, type Operation, type Run, type Workload } from "./plan.ts";
import type { Json } from "./server.ts";

/** One run in the report. */
export type Row = ReturnType<typeof judgeRun>;

const PROGRAM = /^(omp|daemon|pi)-/;
const PLAN = fixedPlan();

function toolsHash(tools: readonly Json[], schema: string): string {
  const read = tools
    .map((tool) => [String(tool["name"]), tool["description"], tool[schema]])
    .sort(([a], [b]) => (String(a) < String(b) ? -1 : 1));
  return sha256(canonical(read));
}

const spoken = (text: string) => text.trim().replaceAll(/\s+/g, " ");

function toolsOf(call: Call): Json[] {
  return (call.request?.["tools"] ?? []) as Json[];
}

function isSearch(call: Call): boolean {
  const tools = toolsOf(call);
  return tools.length > 0 && tools.every((tool) => String(tool["type"]).startsWith("web_search"));
}

function eventAt(result: Result, event: string): string | undefined {
  return result.events.find((line) => line.event === event)?.at;
}

function checkEvidence(result: Result): void {
  const { id, workload } = result;
  if (result.manifestSha256 !== manifestSha256)
    problems.push(`manifest: ${id} ran under another manifest than this one`);
  if (canonical(result.inputs) !== canonical(manifest.inputs[workload]))
    problems.push(`input: ${id} ran on other inputs than the manifest records`);
  const started = (machine: string, name: RegExp) =>
    (result.programs[machine] ?? []).filter(
      (line) => line.event === "started" && line.pid !== undefined && name.test(line.name)
    );
  const program = started("a", PROGRAM);
  const tools = started("sandbox", /^tools-/);
  if (program.length === 0 || tools.length === 0)
    problems.push(`missing run: ${id} has no process evidence of its program and its tools`);
  if ([...program, ...tools].some((line) => line.at < manifest.recordedAt))
    problems.push(`order: ${id} started before the manifest was recorded`);
  if (workload !== "answer") {
    const given = lines<Line & { readonly files: Json }>(
      inEvidence("runs", id, "sandbox-tools-log.jsonl")
    ).find((line) => line.event === "workspace");
    const prefix = `${workload}/files/`;
    const wanted = Object.entries(manifest.inputs[workload] ?? {})
      .filter(([path]) => path.startsWith(prefix))
      .map(([path, hash]) => [path.slice(prefix.length), hash]);
    if (canonical(given?.files) !== canonical(Object.fromEntries(wanted)))
      problems.push(`input: the issue of ${id} did not start from the files of the manifest`);
  }
  const readAt = eventAt(result, "effects read") ?? "";
  const counted = arrivals.filter((arrival) => arrival.run === id && arrival.at <= readAt);
  const parts = (effects: ReadonlyArray<Pick<Call, "id"> & Partial<Json>>) =>
    canonical(effects.map((effect) => [effect.id, effect["kind"], effect["key"], effect["body"]]));
  const saved = result.effects ?? [];
  if (parts(counted as never) !== parts(saved as never))
    problems.push(
      `effects: the destination counted ${counted.length} for ${id}, and the run saved ${saved.length}`
    );
}

function readFault(result: Result, task: readonly Call[]) {
  const { id, schedule, programs, end } = result;
  if (schedule === "clean") return null;
  let at: string | undefined;
  let again: string | undefined;
  let recovered: Call | undefined;
  const program = (machine: string, event: string, after = "") =>
    (programs[machine] ?? []).find(
      (line) => line.event === event && PROGRAM.test(line.name) && line.at > after
    )?.at;
  if (schedule === "restart") {
    at = eventAt(result, "killed") && program("a", "killed");
    again = at && program("a", "started", at);
    recovered = task.find((call) => at !== undefined && call.at > at);
  } else if (schedule === "move") {
    at = eventAt(result, "cut off");
    again = at && program("b", "started");
    recovered = task.find((call) => call.copy === "b");
  } else {
    const dropped = (programs["control"] ?? []).filter((line) => line.event === "reply dropped");
    at = dropped[0]?.at;
    again = eventAt(result, "sent again");
  }
  const whole = at !== undefined && again !== undefined;
  if (schedule !== "resend" && at === undefined)
    problems.push(`fault: ${id} counts without its fault`);
  else if (end?.success === true && (!whole || (schedule !== "resend" && recovered === undefined)))
    problems.push(`fault: ${id} ended well without the whole of its fault`);
  return {
    happened: at !== undefined,
    at: at ?? null,
    replacementOrSecondSend: again ?? null,
    secondsToRecover: seconds(at, recovered?.at),
    takenOverAt: recovered?.at ?? null,
  };
}

function resultsOnTheWire(task: readonly Call[]) {
  const results = new Map<string, { readonly text: string; readonly isError: boolean }>();
  for (const call of task) {
    for (const message of (call.request?.["messages"] ?? []) as Json[]) {
      if (!Array.isArray(message["content"])) continue;
      for (const block of message["content"] as Json[]) {
        if (block["type"] !== "tool_result") continue;
        const text = texts(block["content"]).join("\n");
        results.set(String(block["tool_use_id"]), { text, isError: block["is_error"] === true });
      }
    }
  }
  return results;
}

function countEffects(
  { id, workload, end }: Result,
  received: readonly Call[],
  results: ReturnType<typeof resultsOnTheWire>
) {
  const operations = PLAN.operations[workload];
  const passedOn = PLAN.passedOnAfter.includes(String(end?.["kind"]));
  const own = arrivals.filter((arrival) => arrival.run === id);
  const fits = (pattern: string, value: unknown) =>
    new RegExp(pattern, "s").test(Array.isArray(value) ? value.join(" ") : String(value));
  const matches = (operation: Operation, arrival: (typeof own)[number]) =>
    operation.kind === arrival.kind &&
    fits(operation.key, arrival.key) &&
    fits(operation.body, arrival.body);
  const uses = received
    .flatMap((call) => call.content ?? [])
    .filter((block) => block.type === "tool_use");
  const effects = operations.map((operation) => {
    const found = own.filter((arrival) => matches(operation, arrival));
    const asked = uses.filter(
      (use) =>
        use.name === operation.tool &&
        Object.entries(operation.args).every(([name, pattern]) => fits(pattern, use.input?.[name]))
    );
    const refused = asked.filter((use) => {
      const result = results.get(String(use.id));
      return result?.isError === true && !/interrupted|aborted/i.test(result.text);
    });
    return {
      operation: operation.name,
      arrivals: found.length,
      asked: asked.length,
      refused: refused.length,
      copies: found.map((arrival) => arrival.copy),
    };
  });
  const wrongEffects = own
    .filter((arrival) => !operations.some((operation) => matches(operation, arrival)))
    .filter((arrival) => !(passedOn && arrival.kind === "legion.pass_on"))
    .map(({ kind, key, body, copy }) => ({ kind, key, body, copy }));
  const handedOver = own.filter((arrival) => passedOn && arrival.kind === "legion.pass_on").length;
  return { effects, wrongEffects, handedOver };
}

function readSeed(): string[] {
  const turns = JSON.parse(input("answer/conversation.json")) as Array<{
    readonly user: string;
    readonly assistant: string;
  }>;
  return turns.flatMap((turn) => [turn.user, turn.assistant]);
}

function compareConversation(
  result: Result,
  turns: readonly Call[],
  results: ReturnType<typeof resultsOnTheWire>
) {
  const { workload, conversation } = result;
  if (conversation === null) return null;
  const said = conversation.filter((entry) => entry.role === "assistant");
  let next = 0;
  const turnsNotStored = turns.filter((turn) => {
    const blocks = turn.content ?? [];
    const words = blocks.filter((block) => block.type === "text").map((block) => block.text ?? "");
    const uses = blocks.filter((block) => block.type === "tool_use");
    const wanted = canonical([
      spoken(words.join("\n")),
      uses.map((block) => [block.id, block.name, block.input]),
    ]);
    const found = said.findIndex(
      (entry, index) =>
        index >= next &&
        canonical([
          spoken(entry.text),
          entry.calls.map((call) => [call.id, call.name, call.args]),
        ]) === wanted
    );
    if (found >= 0) next = found + 1;
    return found < 0;
  });
  const stored = new Map(
    conversation.flatMap((entry) => (entry.answers === null ? [] : [[entry.answers, entry]]))
  );
  const read = [...results];
  const changed = read.filter(([id, { text, isError }]) => {
    const entry = stored.get(id);
    return (
      entry !== undefined && (spoken(entry.text) !== spoken(text) || entry.isError !== isError)
    );
  });
  const answer = workload === "answer";
  const asked = input(answer ? "answer/prompt.md" : `${workload}/issue.md`);
  const seed = answer ? readSeed() : [];
  return {
    entries: conversation.length,
    taskMessages: conversation.filter(
      (entry) => entry.role === "user" && entry.text.includes(asked)
    ).length,
    seedMessagesNotStored: seed.filter((text) => !conversation.some((entry) => entry.text === text))
      .length,
    modelTurnsReceived: turns.length,
    modelTurnsNotStored: turnsNotStored.map((turn) => `${turn.copy}:${turn.id}`),
    toolResultsRead: read.length,
    toolResultsNotStored: read.filter(([id]) => !stored.has(id)).length,
    toolResultsChanged: changed.length,
    callsWithNoResult: conversation
      .flatMap((entry) => entry.calls)
      .filter((call) => !stored.has(call.id)).length,
  };
}

function readFirstInput(workload: Workload, request: Json) {
  const answer = workload === "answer";
  const system = texts(request["system"]).join("\n\n");
  const said = (request["messages"] as Json[]).flatMap((message) => texts(message["content"]));
  const mechanics = input(answer ? "answer-system-prompt.md" : "system-prompt.md");
  const asked = input(answer ? "answer/prompt.md" : `${workload}/issue.md`);
  const seed = answer ? readSeed() : [];
  const { type, display, ...thinking } = (request["thinking"] ?? {}) as Json;
  return {
    shared: {
      model: request["model"],
      maxTokens: request["max_tokens"],
      thinking: { type, display },
      effort: (request["output_config"] as Json | undefined)?.["effort"],
      tools: toolsHash((request["tools"] ?? []) as Json[], "input_schema"),
      holdsTheSystemPrompt: system.startsWith(mechanics),
      holdsTheTask: said.some((text) => text.trimEnd() === asked),
      holdsTheSeed: seed.every((text) => said.includes(text)),
    },
    added: {
      system: system.slice(mechanics.length).trim(),
      messages: said.filter((text) => text.trimEnd() !== asked && !seed.includes(text)),
      thinking,
      fields: Object.keys(request).sort(),
    },
  };
}

function checkModelCalls(result: Result, task: readonly Call[], answers: readonly Call[]): void {
  const { id, workload, end } = result;
  const named = input(workload === "answer" ? "answer/tools.json" : "worker-tools.json");
  const wanted = toolsHash(JSON.parse(named) as Json[], "parameters");
  if (task.some((call) => toolsHash(toolsOf(call), "input_schema") !== wanted))
    problems.push(`tools: ${id} offered the model other tools than its inputs name`);
  const answered = new Set(answers.map((call) => call.id));
  if (end?.success === true && (task.length === 0 || task.some((call) => !answered.has(call.id))))
    problems.push(
      `missing run: ${id} ended well, and the relay does not hold all of its model calls`
    );
  const model = manifest.model.slice(manifest.model.indexOf("/") + 1);
  if (answers.some((call) => call.status === 200 && !call.error && call.model !== model))
    problems.push(`model: another model than ${model} answered in ${id}`);
}

function readOldCopy(
  result: Result,
  task: readonly Call[],
  cut: string,
  takenOverAt: string | null
) {
  const after = result.events.find((line) => line.event === "the old copy after the move");
  const stopped = programLog(result.id, "a").find(
    (line) => line.at > cut && (line.event === "actor slept" || line.event === "omp exited")
  );
  const since = (time: string | null) =>
    arrivals.filter(
      (arrival) =>
        arrival.run === result.id && arrival.copy === "a" && time !== null && arrival.at > time
    ).length;
  return {
    processStillRan: after?.["running"] ?? null,
    agentStoppedAfterSeconds: seconds(cut, stopped?.at),
    modelCallsAfterTheCut: task.filter((call) => call.copy === "a" && call.at > cut).length,
    effectsAfterTheCut: since(cut),
    effectsAfterTheTakeover: since(takenOverAt),
  };
}

/** Judges one run from its own records, the destination's log and the relay's log. */
export function judgeRun(planned: Run, result: Result) {
  const { id, workload, schedule } = result;
  checkEvidence(result);
  const ofRun = calls.filter(
    (call) =>
      call.run === id && call.scripted !== true && call.copy !== "seed" && call.copy !== "reader"
  );
  const own = ofRun.filter((call) => call.copy === "a" || call.copy === "b");
  const searches = new Set(own.filter(isSearch).map((call) => call.id));
  const task = own.filter((call) => call.event === "request" && !searches.has(call.id));
  const answers = own.filter((call) => call.event === "response" && !searches.has(call.id));
  checkModelCalls(result, task, answers);

  const fault = readFault(result, task);
  const cut = schedule === "move" ? fault?.at : undefined;
  const stood = schedule === "restart" ? eventAt(result, "fault point reached") : undefined;
  const asked = new Map(task.map((call) => [call.id, call.at]));
  const received = answers.filter((call) => {
    const wentToTheKilled = stood && String(asked.get(call.id)) < stood && call.at > stood;
    return (
      call.status === 200 && call.error === undefined && call.delivered === true && !wentToTheKilled
    );
  });
  const isOldCopy = (call: Call) => Boolean(cut) && call.copy === "a" && call.at > String(cut);
  const { effects, wrongEffects, handedOver } = countEffects(
    result,
    received,
    resultsOnTheWire(task)
  );
  const conversation = compareConversation(
    result,
    received.filter((call) => !isOldCopy(call)),
    resultsOnTheWire(task.filter((call) => !isOldCopy(call)))
  );
  const paid = ofRun.filter((call) => call.event === "response" && call.status === 200);
  const first = task[0]?.request;
  const workPassed = result.check?.passed ?? null;
  return {
    ...planned,
    attempt: id,
    finished:
      result.end?.success === true &&
      workPassed === true &&
      effects.every((effect) => effect.arrivals > 0),
    end: result.end,
    failure: result.failure,
    refusals: result.refusals ?? [],
    fault,
    workPassed,
    effects,
    lostEffects: effects.filter((effect) => effect.arrivals === 0 && effect.asked > effect.refused)
      .length,
    effectsNeverAskedFor: effects.filter(
      (effect) => effect.arrivals === 0 && effect.asked <= effect.refused
    ).length,
    repeatedEffects: sum(
      [...effects.map((effect) => effect.arrivals), handedOver].map((times) =>
        Math.max(0, times - 1)
      )
    ),
    wrongEffects,
    handedOver,
    seconds: seconds(
      eventAt(result, "sending"),
      eventAt(result, "ended") ?? eventAt(result, "failed")
    ),
    modelCalls: task.length,
    searchCalls: ofRun.filter((call) => call.event === "request").length - task.length,
    providerLimits: ofRun.filter((call) => call.limited === true).length,
    tokens: Object.fromEntries(
      (["input", "output", "cacheRead", "cacheWrite"] as const).map((kind) => [
        kind,
        sum(paid.map((call) => call.usage?.[kind] ?? 0)),
      ])
    ),
    answersWithNoUsage: paid.filter((call) => (call.usage?.output ?? 0) === 0).length,
    conversation,
    secondSend: result.events.find((line) => line.event === "sent again")?.["reply"] ?? null,
    oldCopy: cut ? readOldCopy(result, task, cut, fault?.takenOverAt ?? null) : null,
    firstInput: first === undefined ? null : readFirstInput(workload, first),
  };
}

/** Checks that both programs of a pair gave the model the same input, but for what each adds around it. */
export function comparePair(pi: Row, today: Row): void {
  if (pi.firstInput === null || today.firstInput === null) return;
  const { tools, ...ours } = pi.firstInput.shared;
  const { tools: theirs, ...others } = today.firstInput.shared;
  if (tools !== theirs)
    problems.push(`tools: ${pi.run} and ${today.run} did not offer the model the same tools`);
  const whole = ours.holdsTheSystemPrompt && ours.holdsTheTask && ours.holdsTheSeed;
  if (canonical(ours) !== canonical(others) || !whole)
    problems.push(`input: ${pi.run} and ${today.run} did not give the model the same input`);
}

/** How many parts of its conversation a run lost, or null when the conversation could not be read. */
export function partsLost({ conversation }: Row): number | null {
  if (conversation === null) return null;
  return (
    (conversation.taskMessages === 0 ? 1 : 0) +
    conversation.seedMessagesNotStored +
    conversation.modelTurnsNotStored.length +
    conversation.toolResultsNotStored +
    conversation.toolResultsChanged
  );
}

/** Why a run fails by the manifest's rule, which is the same for both programs; empty when it does not. */
export function whyItFails(row: Row, rows: readonly Row[]): string[] {
  const clean = rows.find(
    (other) =>
      other.arm === row.arm && other.workload === row.workload && other.schedule === "clean"
  );
  const why: string[] = [];
  if (row.end?.success !== true) why.push("it did not end its work well");
  for (const { operation, arrivals: times } of row.effects) {
    if (times === 0) why.push(`${operation}: it did not arrive`);
    if (times > 1) why.push(`${operation}: it arrived ${times} times`);
  }
  if (row.handedOver > 1) why.push(`the question was passed on ${row.handedOver} times`);
  for (const { kind } of row.wrongEffects) why.push(`${kind}: it had a wrong target or text`);
  if ((partsLost(row) ?? 0) > 0) why.push("a part of its conversation is not in its store");
  if (row.schedule !== "clean" && row.workPassed !== true && clean?.workPassed === true)
    why.push("its work fails the check that the clean run passed");
  return why;
}
