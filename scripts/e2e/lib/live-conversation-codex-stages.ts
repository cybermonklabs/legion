import { existsSync } from "node:fs";
import { appendFile, mkdtemp, readdir, readFile, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { isAgentStreamEventId } from "@legion/contracts";
import { type ConversationPage, type StoredSend, withBrowser } from "./live-conversation-browser";
import {
  type Check,
  checkPhase,
  failureStatus,
  type Report,
  replaySize,
  windowReport,
} from "./live-conversation-check";
import { userMessageOf } from "./live-conversation-codex";
import { hookContextParts, inboxItems, removeTaken } from "./live-conversation-codex-inbox";
import { nativeWords } from "./live-conversation-native-codex";
import {
  blocks,
  type Fields,
  fields,
  Journal,
  readObject,
  type TranscriptRow,
  text,
  waitFor,
} from "./live-conversation-runtime";
import { earlierPresses, user } from "./live-conversation-scenarios";

/**
 * The served `envoy-session-delivery.sh --serve --real-sessions --codex-plugins-from <first parent
 * of #6995's merge>,<#6995's merge>` stack that c-sender-origin step 6 drives, as its banner names
 * it: its evidence directory (`work`), where `codex-next` and `codex-resume` go, Dispatch's
 * address and the person the browser signs in as, the Codex thread, the shared listener's address,
 * the banner's tmux command (its binary and `-S <socket>`) and the Codex executable.
 */
export type ServedCodexStack = {
  work: string;
  dispatch: string;
  person: string;
  thread: string;
  listener: string;
  tmux: string[];
  codex: string;
};

/** A rollout row and the byte its line starts at, which the step's reading names. */
type RolloutLine = { offset: number; row: TranscriptRow };

/** Each complete line of the rollout `journal` reads, with the byte it starts at. */
export async function rolloutLines(journal: Journal): Promise<RolloutLine[]> {
  return (await journal.read()).map((row) => ({ offset: journal.startOf(row.line), row }));
}

// The senders the step's own text gives each line, written out so the check does not read them
// from the plugin it judges: a line no record names, a hook context no record names, and the
// head plugin's own SessionStart contexts, which the head's web heads `Codex hook:`.
const unrecordedLine = "sender not recorded: a person, another session, Dispatch or a notice";
const unrecordedContext =
  "senders not recorded: a hook, a person, another session, Dispatch or a notice";
const pluginHook = "Codex hook";
/** The session every card of the step comes from, which the card's row names as its sender. */
const tester = "live-delivery-tester";
const cardSender = `Envoy message from ${tester}`;

/**
 * One delivery of a step-6 pair to a running turn: an agent's card, named by its listener event
 * id, or a person's Dispatch message, by its Dispatch message id; its words; and, in ms from the
 * pair's prompt, when it was made, when the inbox first held it waiting, and when a hook took it.
 */
export type PairDelivery = {
  path: "card" | "message";
  id: string;
  words: string;
  sent: number;
  waited?: number;
  taken?: number;
};

/** A hook context of the rollout: the byte its row starts at, and its part's index among that
 *  row's content parts. */
export type ContextAt = { offset: number; part: number };

/** A hook context of a pair's turn, with its words: one part of a row, since a row can hold several
 *  and each is a line of its own to the head's host (`stageCase`). */
export type PairContext = ContextAt & { words: string };

/** Each hook context of the rollout's `lines`, one for each part Codex marks as a hook's
 *  `additionalContext`. */
export function pairContexts(lines: readonly RolloutLine[]): PairContext[] {
  return lines.flatMap(({ offset, row }) => {
    const content = blocks(fields(row.payload).content);
    return hookContextParts(row).map((part) => ({
      offset,
      part: content.indexOf(part),
      words: text(part.text),
    }));
  });
}

/** The one hook context of `contexts` that carries `words`, or undefined where none or more
 *  than one does, which fails the delivery of those words (`pairContextProblems`). */
export function soleCarrier(
  contexts: readonly PairContext[],
  words: string
): ContextAt | undefined {
  const [carrier, ...more] = contexts.filter((context) => context.words.includes(words));
  return carrier === undefined || more.length > 0
    ? undefined
    : { offset: carrier.offset, part: carrier.part };
}

/**
 * Why `delivery`'s hook context fails: of the hook contexts Codex recorded in the pair's turn
 * (`contexts`), exactly one must carry the delivery's words, and that one no other delivery's of
 * `pair`, since every plugin writes a line only once a hook took the one before. A failure names
 * the delivery's id and its timings.
 */
export function pairContextProblems(
  delivery: PairDelivery,
  pair: readonly PairDelivery[],
  contexts: readonly PairContext[]
): string[] {
  const named = `the ${delivery.path} ${delivery.id}`;
  const timings = `made at ${delivery.sent} ms, waiting at ${delivery.waited ?? "never"} ms, taken at ${delivery.taken ?? "never"} ms`;
  const carrying = contexts.filter(({ words }) => words.includes(delivery.words));
  const [context] = carrying;
  if (context === undefined || carrying.length > 1) {
    return [`${named}: ${carrying.length} hook contexts carry it, not one (${timings})`];
  }
  const others = pair.filter((other) => other !== delivery && context.words.includes(other.words));
  if (others.length === 0) return [];
  const also = others.map((other) => `the ${other.path} ${other.id}`).join(", ");
  return [
    `${named}: its hook context, at byte ${context.offset} part ${context.part}, also carries ${also} (${timings})`,
  ];
}

/**
 * What a pair made: the agent's card, by its listener event id and its words, and the person's
 * message, each with the one hook context that carried it, where one alone did; and the hook
 * contexts Codex wrote at the pair's prompt, ahead of it, as it writes a plugin's SessionStart
 * contexts at the first prompt after the plugin starts.
 */
export type PairFacts = {
  card: { id: string; words: string; context?: ContextAt };
  message: { stored: StoredSend; context?: ContextAt };
  starts: ContextAt[];
};

/**
 * What step 6's operations know of the lines they made, each by the byte its rollout row starts
 * at: on `main`'s plugin, the card it queued, by its listener event id, the hand-run line of words
 * W, the person's message of W, by its stored Send, and the two pairs; on #6995's, a hand-run line
 * and a card; on the head's, a pair, a typed line, a hand-run line, a card with its words, a
 * person's message, and the hand-run lines of that message's words before and after it. An
 * operation that failed leaves its part out.
 */
export type StageFacts = {
  main?: {
    card: { id: string; offset: number };
    handRun: number;
    person: { stored: StoredSend; offset: number };
  };
  main1?: PairFacts;
  main2?: PairFacts;
  p2?: { handRun: number; card: { id: string; offset: number } };
  headPair?: PairFacts;
  head?: {
    typed: number;
    handRun: number;
    card: { id: string; words: string; offset: number };
    person: { stored: StoredSend; offset: number };
  };
  same?: { before: number; person: { stored: StoredSend; offset: number }; after: number };
};

/** Step 6's operations, which name each case's operation in its report. */
const operations = {
  main: "main's plugin: an agent's card, then words W hand-run and sent",
  main1: "main's plugin: the first pair",
  main2: "main's plugin: the second pair",
  p2: "#6995's plugin: a hand-run line, and a card put in while idle",
  headPair: "the head's plugin: a pair, its taken files removed before the reading",
  head: "the head's plugin: typed, hand-run, card and person's message",
  same: "the head's plugin: a person's words hand-run before and after it",
} as const;

/** The sender step 6 expects of a line: one of its labels, an agent's card under its sender with
 *  the card's words, the person's Send, or the person's own row of the line's words. */
type Expected =
  | { sender: "label"; source: string }
  | { sender: "card"; words: string }
  | { sender: "send"; stored: StoredSend }
  | { sender: "person" };

/**
 * The case of the line at `at` of `rows`, as the head's host publishes it: a user message, where
 * `at` names no part, under its item's id; else a hook context's part, under its row's id and,
 * where the row holds more parts, the part's index; each delivery a context carries under that
 * id and the delivery's index in it (`hookContext` in lib/live-conversation-native-sender.ts),
 * and the context itself, where no record names what it carries, under the context's id.
 */
function stageCase(
  kind: string,
  operation: string,
  at: { offset: number; part?: number },
  expected: Expected,
  rows: readonly RolloutLine[]
): Check {
  const found = rows.find(({ offset }) => offset === at.offset)?.row;
  if (found === undefined)
    throw new Error(`${kind}: the rollout holds no line at byte ${at.offset}`);
  const queued = at.part === undefined;
  let own: string;
  let words: string;
  if (at.part === undefined) {
    const item = userMessageOf(found);
    if (item === undefined) throw new Error(`${kind}: byte ${at.offset} starts no user message`);
    own = text(item.id);
    words = nativeWords(item);
  } else {
    const payload = fields(found.payload);
    const parts = blocks(payload.content);
    const part = parts[at.part];
    if (part === undefined || !hookContextParts(found).includes(part)) {
      throw new Error(`${kind}: byte ${at.offset} starts no hook context of part ${at.part}`);
    }
    own = parts.length === 1 ? text(payload.id) : `${text(payload.id)}:${at.part}`;
    words = text(part.text);
  }
  const base = {
    baseline: "missing" as const,
    kind,
    operation,
    select: (all: TranscriptRow[]) => all.find((row) => row.line === found.line),
    testId: user,
  };
  switch (expected.sender) {
    case "label":
      return { ...base, eventBody: () => [words], id: `e:${own}`, source: expected.source };
    case "card":
      return {
        ...base,
        eventBody: () => [expected.words],
        id: queued ? `e:${own}` : `e:${own}:0`,
        source: cardSender,
      };
    case "send":
      return { ...base, dispatch: expected.stored, id: queued ? own : `${own}:0`, role: "user" };
    case "person":
      return { ...base, id: own, marker: words, personText: words, role: "user" };
  }
}

/**
 * A case for each line step 6 names, from what its operations know (`facts`) and the rollout
 * (`rows`), each under the sender the step expects. A line no record names, which a plugin before
 * the head's queued or a person hand-ran under it, shows its whole event under the step's label
 * for it, and so does each hook context of `main`'s second pair, whose `taken/` files are gone,
 * under the label for a hook's. Every other delivery shows under its own sender: a card under its
 * session, a person's message as the person's Send. Under the head's plugin, the typed line and
 * each hand-run line show as the person's own, and each SessionStart context as the plugin's
 * hook's. A pair's delivery that no one hook context carries has no line to build its case on, so
 * a failed report (`unbuilt`) stands for that case.
 */
export function stepSixCases(
  facts: StageFacts,
  rows: readonly RolloutLine[]
): { cases: Check[]; unbuilt: Report[] } {
  const cases: Check[] = [];
  const unbuilt: Report[] = [];
  const add = (
    kind: string,
    operation: string,
    at: { offset: number; part?: number },
    expected: Expected
  ) => {
    cases.push(stageCase(kind, operation, at, expected, rows));
  };
  const unrecorded = { sender: "label", source: unrecordedLine } as const;
  const delivered = (
    kind: string,
    operation: string,
    at: ContextAt | undefined,
    expected: Expected
  ) => {
    if (at !== undefined) return add(kind, operation, at, expected);
    unbuilt.push({
      baseline: "shown",
      failures: [
        "no one hook context of the pair's turn carries it, so the step built no case of its sender",
      ],
      kind,
      operation,
      phase: stepSix,
    });
  };
  const pair = (label: string, operation: string, made: PairFacts, recorded: boolean) => {
    const { card, message } = made;
    const context = { sender: "label", source: unrecordedContext } as const;
    delivered(
      `${label} card ${card.id}'s hook context`,
      operation,
      card.context,
      recorded ? { sender: "card", words: card.words } : context
    );
    delivered(
      `${label} person's message ${message.stored.id}'s hook context`,
      operation,
      message.context,
      recorded ? { sender: "send", stored: message.stored } : context
    );
  };
  const { main, main1, main2, p2, headPair, head, same } = facts;
  if (main !== undefined) {
    add(
      `main's plugin: the card ${main.card.id} it queued`,
      operations.main,
      main.card,
      unrecorded
    );
    add(
      "main's plugin: the hand-run line of words W",
      operations.main,
      { offset: main.handRun },
      unrecorded
    );
    add(
      `main's plugin: the person's message ${main.person.stored.id} of words W`,
      operations.main,
      main.person,
      { sender: "send", stored: main.person.stored }
    );
  }
  if (main1 !== undefined) pair("MAIN-1", operations.main1, main1, true);
  if (main2 !== undefined) pair("MAIN-2", operations.main2, main2, false);
  if (p2 !== undefined) {
    add("#6995's plugin: the hand-run line", operations.p2, { offset: p2.handRun }, unrecorded);
    add(`#6995's plugin: the card ${p2.card.id} it put in`, operations.p2, p2.card, unrecorded);
  }
  if (headPair !== undefined) {
    for (const [index, start] of headPair.starts.entries()) {
      add(`the head plugin's SessionStart context ${index + 1}`, operations.headPair, start, {
        sender: "label",
        source: pluginHook,
      });
    }
    pair("HEAD", operations.headPair, headPair, true);
  }
  if (head !== undefined) {
    const person = { sender: "person" } as const;
    add("the head's plugin: the typed line", operations.head, { offset: head.typed }, person);
    add("the head's plugin: the hand-run line", operations.head, { offset: head.handRun }, person);
    add(`the head's plugin: the card ${head.card.id}`, operations.head, head.card, {
      sender: "card",
      words: head.card.words,
    });
    add(
      `the head's plugin: the person's message ${head.person.stored.id}`,
      operations.head,
      head.person,
      { sender: "send", stored: head.person.stored }
    );
  }
  if (same !== undefined) {
    const person = { sender: "person" } as const;
    add(
      "the hand-run line of words X before the person's message",
      operations.same,
      { offset: same.before },
      person
    );
    add(`the person's message ${same.person.stored.id} of words X`, operations.same, same.person, {
      sender: "send",
      stored: same.person.stored,
    });
    add(
      "the hand-run line of words X after the person's message",
      operations.same,
      { offset: same.after },
      person
    );
  }
  return { cases, unbuilt };
}

/**
 * Why the plugin installed now is not stage `stage`'s (the first is 0), by `record`, the
 * `codex-plugins.json` the stack writes after each install (`real_codex_record_installed` in
 * lib/session-delivery-codex.sh): each stage's commit and label; `installed`, the commit of the
 * stage whose build the installed copy is, empty where it is no stage's; and `problem`, why that
 * install failed, empty where it did not. Undefined where the stage's own build is installed and
 * its install did not fail.
 */
export function installedPluginProblem(record: Fields, stage: number): string | undefined {
  const stages = blocks(record.stages);
  const expected = stages[stage];
  if (expected === undefined) {
    return `the stack built ${stages.length} plugins, no plugin ${stage + 1}`;
  }
  const commit = text(expected.commit);
  if (commit === "") return `the stack recorded no commit of plugin ${stage + 1}`;
  const installed = text(record.installed);
  const problem = text(record.problem);
  if (installed !== commit) {
    const copy =
      installed === "" ? "a copy of no stage's build" : `the plugin built from ${installed}`;
    const failed = problem === "" ? "" : `: ${problem}`;
    return `${copy} is installed, not the one built from ${commit} (${text(expected.label)})${failed}`;
  }
  return problem === ""
    ? undefined
    : `the plugin built from ${commit} is installed, but its install failed: ${problem}`;
}

const stepSix = "c-sender-origin step 6";

/**
 * Step 6's `cases` judged on `view` as it draws the thread now, live and then after a reload. The
 * live view draws the lines the earlier plugins made from the replay the head's host sent once it
 * started, beside the live frames of the lines made since (`liveReplay`).
 */
export function judgeLive(view: ConversationPage, journal: Journal, cases: Check[]) {
  return checkPhase({
    baseline: false,
    cases,
    journal,
    liveReplay: true,
    mode: "frame",
    phase: stepSix,
    scope: (rows) => rows,
    view,
  });
}

/**
 * Step 6's `cases` judged on `view` just opened, once every line is older than the replay: each
 * absent from the opening replay, a press of "Load earlier turns" read, the presses back to the
 * session's start, and each line drawn from those pages above every row the replay drew; and again
 * after a reload.
 */
export function judgeEarlier(view: ConversationPage, journal: Journal, cases: Check[]) {
  return checkPhase({
    baseline: false,
    cases,
    journal,
    mode: "replay",
    pages: earlierPresses,
    phase: `${stepSix}, Load earlier turns`,
    scope: (rows) => rows,
    view,
  });
}

/** Codex's terminal in the stack's tmux, as a person meets it: `send-keys` of `keys` to it, and
 *  what its screen shows. */
export type CodexPane = { keys(...keys: string[]): Promise<unknown>; capture(): Promise<string> };

/**
 * A person's prompt typed at Codex's terminal `pane`: its words, then Return once the screen shows
 * them, since a terminal can take a Return that comes with the words into its composer as one more
 * line of them. The screen is read by its letters and digits alone, as the composer wraps the
 * prompt and draws marks of its own around it.
 */
export async function typePrompt(
  pane: CodexPane,
  words: string,
  signal: AbortSignal
): Promise<void> {
  const letters = (value: string) => value.replaceAll(/[^\p{L}\p{N}]/gu, "");
  await pane.keys("-l", words);
  await waitFor(
    "Codex's terminal to show the typed prompt",
    async () => (letters(await pane.capture()).includes(letters(words)) ? true : undefined),
    35_000,
    signal
  );
  await pane.keys("Enter");
}

/**
 * c-sender-origin step 6 on `stack`: one native Codex thread, with one state directory, on the
 * three plugins the stack installs in turn, each move held to the build it names
 * (`installedPluginProblem`). On `main`'s: an agent's card, a hand-run `codex queue` of words W
 * and, once that line's turn ended, a person's Dispatch message of W; then two pairs of an agent's
 * card and a person's message while a turn runs, each delivery in a hook context of its own
 * (`deliverPair`), and the second pair's `taken/` files removed (`removeTaken`). On #6995's: a
 * hand-run `codex queue` and a card put in while idle. On the head's: a pair, its `taken/` files
 * removed before the reading, a typed message, a hand-run `codex queue`, a card, a person's
 * message, and that message's words hand-run before and after it within 30 s. Each line the step
 * names is a case (`stepSixCases`), judged live and after a reload (`judgeLive`), and, once
 * padding past one replay has pushed every one of them out of it, in the earlier turns
 * (`judgeEarlier`); each pair's hook contexts (`pairContextProblems`) and each operation are
 * judged too. Snapshots of the rows along the way are kept for the step's reading.
 */
async function codexStages(
  view: ConversationPage,
  stack: ServedCodexStack,
  evidence: string
): Promise<Report[]> {
  const { signal } = view;
  const reports: Report[] = [];
  const codexBase = join(stack.work, "sessions/codex");
  const codexHome = join(codexBase, "codex-home");
  const log = async (what: string, data: Fields = {}) => {
    await appendFile(
      join(evidence, "step6.jsonl"),
      `${JSON.stringify({ at: new Date().toISOString(), what, ...data })}\n`
    );
  };
  const operation = async (name: string, action: () => Promise<unknown>) => {
    signal.throwIfAborted();
    try {
      await action();
    } catch (error) {
      signal.throwIfAborted();
      const status = failureStatus(error);
      await log("failed", { operation: name, status });
      reports.push({
        baseline: "shown",
        failures: [status],
        kind: name,
        operation: name,
        phase: stepSix,
      });
    }
  };
  const rollouts = await Array.fromAsync(
    new Bun.Glob(`**/*${stack.thread}.jsonl`).scan({ cwd: join(codexHome, "sessions") })
  );
  const [found] = rollouts;
  if (found === undefined || rollouts.length !== 1) {
    throw new Error(`${codexHome} holds ${rollouts.length} rollouts of thread ${stack.thread}`);
  }
  const journal = new Journal(join(codexHome, "sessions", found));
  const [state] = (await readdir(join(codexHome, "plugins/data"))).filter((name) =>
    name.startsWith("codex-envoy-")
  );
  if (state === undefined) throw new Error(`${codexHome} holds no codex-envoy state directory`);
  const stateDir = join(codexHome, "plugins/data", state);
  const inbox = join(stateDir, "codex-inbox", encodeURIComponent(stack.thread));
  const lines = () => rolloutLines(journal);
  const end = async () => (await lines()).at(-1)?.offset ?? -1;
  const payloadType = ({ row }: RolloutLine) => text(fields(row.payload).type);
  const turnEvents = ["task_started", "task_complete", "turn_aborted"];
  // No turn runs: the rollout's last turn event is no start.
  const idle = async () => {
    const last = (await lines()).filter((line) => turnEvents.includes(payloadType(line))).at(-1);
    return last === undefined || payloadType(last) !== "task_started";
  };
  /** The first user message past byte `floor`, once a turn after it ended and none runs. */
  const idleAfter = (what: string, floor: number, ms = 240_000) =>
    waitFor(
      `the turn of ${what} to end`,
      async () => {
        const all = await lines();
        const line = all.find(
          (other) => other.offset > floor && userMessageOf(other.row) !== undefined
        );
        if (line === undefined) return undefined;
        const ended = all.some(
          (other) =>
            other.offset > line.offset &&
            turnEvents.includes(payloadType(other)) &&
            payloadType(other) !== "task_started"
        );
        return ended && (await idle()) ? line : undefined;
      },
      ms,
      signal
    );
  /** What `make` answers, and the byte of the line it put in while no turn ran, once that line's
   *  turn ended: the first user message past the rollout's end before it. */
  const putIn = async <T>(what: string, make: () => Promise<T>): Promise<[T, number]> => {
    const floor = await end();
    const made = await make();
    return [made, (await idleAfter(what, floor)).offset];
  };
  const whenIdle = () =>
    waitFor("no turn running", async () => ((await idle()) ? true : undefined), 300_000, signal);
  const run = async (command: string[], env: Record<string, string> = {}) => {
    const child = Bun.spawn(command, {
      env: { ...process.env, ...env },
      stdin: "ignore",
      stdout: "pipe",
      stderr: "pipe",
    });
    const [status, out, err] = await Promise.all([
      child.exited,
      new Response(child.stdout).text(),
      new Response(child.stderr).text(),
    ]);
    if (status !== 0) throw new Error(`${command[0]} exited ${status}: ${err.trim()}`);
    return out.trim();
  };
  const queue = async (words: string) => {
    const answer = await run(
      [stack.codex, "queue", "--thread", stack.thread, `--message=${words}`],
      {
        HOME: join(codexBase, "home"),
        CODEX_HOME: codexHome,
        TMPDIR: join(codexBase, "tmp"),
      }
    );
    await log("queue", { words, answer });
  };
  const card = async (words: string) => {
    const response = await fetch(`${stack.listener}/v1/messages/send`, {
      body: JSON.stringify({
        message: words,
        source: "agent",
        source_session: tester,
        target_session: stack.thread,
      }),
      headers: { "Content-Type": "application/json" },
      method: "POST",
      signal,
    });
    const id = text(readObject(await response.text()).event_id);
    await log("card", { words, status: response.status, eventId: id });
    if (!response.ok || id === "") throw new Error(`The listener answered ${response.status}`);
    return id;
  };
  const type = async (words: string) => {
    await typePrompt(
      {
        keys: (...keys) => run([...stack.tmux, "send-keys", "-t", "codex", ...keys]),
        capture: () => run([...stack.tmux, "capture-pane", "-p", "-t", "codex"]),
      },
      words,
      signal
    );
    await log("typed", { words });
  };
  const send = async (words: string): Promise<StoredSend> => {
    const stored = await view.send(words, "history", { mode: "steer" });
    await view.endSendWatch();
    await log("send", { words, id: stored.id });
    return { id: stored.id, body: stored.body };
  };
  const snapshot = async (name: string) => {
    const events = new Set(
      view.frames.flatMap(({ frame }) => {
        const id = text(fields(frame.message).id);
        return frame.kind === "message" && isAgentStreamEventId(id) ? [id] : [];
      })
    );
    const until = performance.now() + 180_000;
    const rows = await view.rows(
      { signal, remaining: () => Math.max(0, Math.ceil(until - performance.now())) },
      false,
      events
    );
    const replay = replaySize(view.frames);
    await writeFile(
      join(evidence, `${name}.json`),
      JSON.stringify({ rows, frames: view.frames, pages: view.pages, errors: view.errors, replay })
    );
    await view.page.screenshot({ path: join(evidence, `${name}.png`) });
    await log("snapshot", { name, rows: rows.length, replay });
  };
  // The stack stops Codex and installs the next plugin, and only then resumes the thread, taking
  // one file at a time (`real_codex_next_plugin` and `real_codex_resume` in
  // lib/session-delivery-codex.sh), so the install's record is written by the time it takes
  // `codex-resume`.
  const nextPlugin = async (label: string, stage: number) => {
    for (const file of ["codex-next", "codex-resume"]) {
      await writeFile(join(stack.work, file), "");
      await waitFor(
        `the stack to take ${file}`,
        async () => (existsSync(join(stack.work, file)) ? undefined : true),
        600_000,
        signal
      );
    }
    const record = readObject(await readFile(join(stack.work, "codex-plugins.json"), "utf8"));
    await log("plugin installed", { to: label, record });
    const problem = installedPluginProblem(record, stage);
    if (problem !== undefined) throw new Error(problem);
    await waitFor(
      "Codex's terminal to take a prompt again",
      async () => {
        const screen = await run([...stack.tmux, "capture-pane", "-p", "-t", "codex"]).catch(
          () => ""
        );
        return screen.includes("Ask Codex to do anything") ? true : undefined;
      },
      300_000,
      signal
    );
    await log("plugin moved", { to: label });
  };
  // A pair: while a turn runs commands that each end inside their call's yield, so that each one's
  // PostToolUse hook runs as it returns, an agent's card and then, once a hook took the card's
  // line, a person's message, each seen waiting before a later return lets a hook take it. Each
  // call asks for `yield_time_ms: 30000`, the most Codex allows: its default is 10 s
  // (`default_exec_yield_time_ms` in core/src/tools/handlers/unified_exec.rs at rust-v0.171.0),
  // at which a `sleep 20` call returns still running, and no hook runs until a `write_stdin` poll.
  const pairCommands = 6;
  const deliverPair = async (label: string): Promise<PairFacts> => {
    await whenIdle();
    const floor = await end();
    const started = performance.now();
    const at = () => Math.round(performance.now() - started);
    const commands = Array.from(
      { length: pairCommands },
      (_, index) => `"sleep 20; echo ${label}-${index + 1}"`
    );
    await type(
      `SO6 ${label}. Run these ${pairCommands} commands one after another, each as its own exec_command call with yield_time_ms set to 30000, waiting for each to finish before the next: ${commands.join(", ")}. Use no other tool. Then reply only ACK-${label}.`
    );
    await waitFor(
      `the ${label} turn's first command`,
      async () =>
        (await lines()).some((line) => line.offset > floor && payloadType(line) === "function_call")
          ? true
          : undefined,
      120_000,
      signal
    );
    const pair: PairDelivery[] = [];
    let stored: StoredSend | undefined;
    let failure: string | undefined;
    for (const path of ["card", "message"] as const) {
      const words = `SO6 ${label} ${path === "card" ? "card" : "person message"}. No reply needed.`;
      const sent = at();
      let id: string;
      if (path === "card") {
        id = await card(words);
      } else {
        stored = await send(words);
        id = stored.id;
      }
      const delivery: PairDelivery = { path, id, words, sent };
      pair.push(delivery);
      const ofIt = (item: Fields) =>
        text(path === "card" ? item.eventId : item.dispatchMessageId) === id;
      try {
        await waitFor(
          `the ${label} ${path} taken by a hook`,
          async () => {
            if (delivery.waited === undefined && (await inboxItems(inbox, "waiting")).some(ofIt)) {
              delivery.waited = at();
            }
            if (!(await inboxItems(inbox, "taken")).some(ofIt)) return undefined;
            delivery.taken = at();
            return true;
          },
          180_000,
          signal
        );
      } catch (error) {
        signal.throwIfAborted();
        failure = `the ${path} ${id}: ${failureStatus(error)}`;
        break;
      }
    }
    await idleAfter(`the ${label} prompt`, floor, 600_000);
    const after = (await lines()).filter((line) => line.offset > floor);
    const contexts = pairContexts(after);
    const placed = contexts.map(({ offset, part }) => ({ offset, part }));
    await log("pair", { label, pair, contexts: placed, failure });
    for (const delivery of pair) {
      const failures = [
        ...(failure !== undefined && delivery === pair.at(-1) ? [failure] : []),
        ...pairContextProblems(delivery, pair, contexts),
      ];
      reports.push({
        baseline: "shown",
        evidence: { delivery, contexts: placed },
        failures,
        kind: `${label} ${delivery.path} ${delivery.id} hook context`,
        operation: pairOperation(label),
        phase: stepSix,
        ...(failures.length === 0 && { verdict: "shown" as const }),
      });
    }
    const [cardDelivery, messageDelivery] = pair;
    if (cardDelivery === undefined || messageDelivery === undefined || stored === undefined) {
      throw new Error(`the ${label} pair stopped at its card: ${failure}`);
    }
    const prompt = after.find((line) => userMessageOf(line.row) !== undefined);
    return {
      card: {
        id: cardDelivery.id,
        words: cardDelivery.words,
        context: soleCarrier(contexts, cardDelivery.words),
      },
      message: { stored, context: soleCarrier(contexts, messageDelivery.words) },
      starts: pairContexts(
        after.filter((line) => prompt !== undefined && line.offset < prompt.offset)
      ).map(({ offset, part }) => ({ offset, part })),
    };
  };

  const facts: StageFacts = {};
  await view.open(stack.thread);
  await operation(operations.main, async () => {
    const [cardId, cardAt] = await putIn("main's card", () =>
      card("SO6 main card A. Do not call a tool. Reply only ACK-A.")
    );
    const w = "SO6 words W. Do not call a tool. Reply only ACK-W.";
    const [, handRun] = await putIn("the hand-run line of words W", () => queue(w));
    const [person, personAt] = await putIn("the person's message of words W", () => send(w));
    facts.main = {
      card: { id: cardId, offset: cardAt },
      handRun,
      person: { stored: person, offset: personAt },
    };
    const queuedDir = join(stateDir, "turns", `${encodeURIComponent(stack.thread)}.queued`);
    const queued = await Promise.all(
      (await readdir(queuedDir)).map(async (name) =>
        readObject(await readFile(join(queuedDir, name), "utf8"))
      )
    );
    await log("main W", {
      handRunOffset: handRun,
      personOffset: personAt,
      person: person.id,
      afterBytes: queued.map((record) => record.afterByte ?? null),
      queued,
    });
  });
  await operation(operations.main1, async () => {
    facts.main1 = await deliverPair("MAIN-1");
  });
  await operation(operations.main2, async () => {
    facts.main2 = await deliverPair("MAIN-2");
  });
  await operation("main's plugin: the second pair's taken files removed", async () => {
    const second = facts.main2;
    if (second === undefined) throw new Error("the second pair names no deliveries");
    const moved = await removeTaken(
      inbox,
      { card: second.card.id, message: second.message.stored.id },
      join(evidence, "removed-taken-main")
    );
    await log("removed taken", { pair: "MAIN-2", moved });
  });
  await operation("main's rows", () => snapshot("s1-live"));
  await operation("move to #6995's plugin", () => nextPlugin("#6995", 1));
  await operation(operations.p2, async () => {
    const [, handRun] = await putIn("#6995's hand-run line", () =>
      queue("SO6 P2 hand-run queue. Do not call a tool. Reply only ACK-P2Q.")
    );
    const [cardId, cardAt] = await putIn("#6995's card", () =>
      card("SO6 P2 card put in while idle. Do not call a tool. Reply only ACK-P2C.")
    );
    facts.p2 = { handRun, card: { id: cardId, offset: cardAt } };
    await log("p2 sent", { files: await readdir(join(inbox, "sent")).catch(() => []) });
  });
  await operation("#6995's rows", () => snapshot("s2-live"));
  // The head's host replays the whole thread once it starts, and the live view draws the thread
  // from that replay: the frames the earlier plugins published, under ids of their own, are none
  // of the head's, and a person's message among them would stand beside the head's frame of it.
  view.clearCapture();
  await operation("move to the head's plugin", () => nextPlugin("head", 2));
  await operation(operations.headPair, async () => {
    const pair = await deliverPair("HEAD");
    facts.headPair = pair;
    const moved = await removeTaken(
      inbox,
      { card: pair.card.id, message: pair.message.stored.id },
      join(evidence, "removed-taken-head")
    );
    await log("removed taken", { pair: "HEAD", moved });
    if (pair.starts.length === 0) {
      throw new Error(
        "Codex wrote no SessionStart context of the head's plugin at the pair's prompt"
      );
    }
  });
  await operation(operations.head, async () => {
    const [, typed] = await putIn("the typed line", () =>
      type("SO6 H typed line. Do not call a tool. Reply only ACK-HT.")
    );
    const [, handRun] = await putIn("the hand-run line", () =>
      queue("SO6 H hand-run queue. Do not call a tool. Reply only ACK-HQ.")
    );
    const words = "SO6 H card. Do not call a tool. Reply only ACK-HC.";
    const [cardId, cardAt] = await putIn("the head's card", () => card(words));
    const [person, personAt] = await putIn("the person's message", () =>
      send("SO6 H person message. Do not call a tool. Reply only ACK-HP.")
    );
    facts.head = {
      typed,
      handRun,
      card: { id: cardId, words, offset: cardAt },
      person: { stored: person, offset: personAt },
    };
  });
  await operation(operations.same, async () => {
    const same = "SO6 SAME X. Do not call a tool. Reply only OK.";
    const [, before] = await putIn("the hand-run line before the person's message", () =>
      queue(same)
    );
    const [person, personAt] = await putIn("the person's message of the same words", () =>
      send(same)
    );
    const [, after] = await putIn("the hand-run line after the person's message", () =>
      queue(same)
    );
    facts.same = { before, person: { stored: person, offset: personAt }, after };
    const all = await lines();
    const written = [before, personAt, after].map((offset) => ({
      offset,
      at: Date.parse(text(all.find((line) => line.offset === offset)?.row.timestamp)),
    }));
    await log("same words", { written });
    const [first, second, third] = written.map(({ at }) => at);
    if (
      first === undefined ||
      second === undefined ||
      third === undefined ||
      !(second - first <= 30_000 && third - second <= 30_000)
    ) {
      throw new Error("the hand-run lines were not each within 30 s of the person's message");
    }
  });
  await operation("the head's rows", () => snapshot("s3-live"));
  let cases: Check[] = [];
  await operation("the cases of the lines the step names", async () => {
    await log("facts", { facts });
    const built = stepSixCases(facts, await lines());
    cases = built.cases;
    reports.push(...built.unbuilt);
  });
  await operation("each line's sender, live and after a reload", async () => {
    reports.push(...(await judgeLive(view, journal, cases)));
  });
  await operation("padding past one replay", async () => {
    const floor = await end();
    // Each call's output enters the model's next prompt, so max_output_tokens at 1 keeps the 110
    // calls far under the window.
    await type(
      "SO6 PADDING. Run the shell command `seq 1 1500` 110 times, each time as its own separate exec_command call with max_output_tokens set to 1; you may put several calls in one response, but never combine two runs into one command. Use no other tool. After all 110 runs, reply only DONE."
    );
    await idleAfter("the padding prompt", floor, 1_500_000);
  });
  await operation("the rows live after the padding", () => snapshot("s4-live"));
  await operation("the rows after a reload", async () => {
    await view.reload();
    await snapshot("s5-reload");
  });
  await operation("Load earlier turns back to the session's start", async () => {
    for (let press = 1; press <= 40; press++) {
      const earlier = await view.loadEarlier();
      await log("load earlier", { press, earlier: earlier ?? null, pages: view.pages.length });
      if (earlier === false) return snapshot("s6-earlier");
      if (earlier === undefined) throw new Error("the thread offered no Load earlier turns");
    }
    throw new Error("earlier turns were still offered after 40 presses");
  });
  // Every line the step names is older than the replay now, so a view opened anew must draw none
  // of them from its opening replay, and each from the pages "Load earlier turns" reads.
  await operation("each line's sender in the earlier turns", async () => {
    await view.open(stack.thread);
    reports.push(...(await judgeEarlier(view, journal, cases)));
  });
  // A turn the model refused for its window leaves every line after it unproved.
  reports.push(windowReport(stepSix, join(codexHome, "sessions", found), await journal.read()));
  return reports;
}

/** The words before and after a pair's label in the operation of each report of its deliveries. */
const PAIR_OPERATION = ["deliver the ", " pair while a turn runs"] as const;

function pairOperation(label: string): string {
  return `${PAIR_OPERATION[0]}${label}${PAIR_OPERATION[1]}`;
}

/** The deliveries of step 6's three pairs, a card and a person's message each. */
const PAIR_DELIVERIES = 6;

/**
 * Whether `reports` drove step 6: one report for each delivery of its three pairs, found by the
 * pair's operation, since a sender case of a hook context ends its kind in the same words as a
 * delivery's report does, and no report with a failure.
 */
export function stagesDriven(reports: readonly Report[]): boolean {
  const pairs = reports.filter(
    ({ operation }) =>
      operation.startsWith(PAIR_OPERATION[0]) && operation.endsWith(PAIR_OPERATION[1])
  );
  return (
    pairs.length === PAIR_DELIVERIES && reports.every((report) => report.failures.length === 0)
  );
}

/**
 * The `--codex-stages` mode of `live-conversation.ts`: c-sender-origin step 6 on the served
 * `stack` (`codexStages`), with one Chromium page, its trace and the step's evidence in a fresh
 * directory under `scratch`. Answers the exit status: 0 where each delivery of the three pairs,
 * two on `main`'s plugin and one on the head's, landed in a hook context of its own, each line the
 * step names showed under its expected sender live, after a reload and in the earlier turns,
 * every operation passed and the page logged no error, 2 otherwise.
 */
export async function runCodexStages(
  stack: ServedCodexStack,
  scratch: string,
  chromium: string | undefined
): Promise<number> {
  const evidence = await mkdtemp(join(scratch, "codex-stages."));
  console.log(`Evidence: ${evidence}`);
  const cancel = new AbortController();
  const interrupt = () => cancel.abort(new Error("Codex stages interrupted"));
  process.on("SIGINT", interrupt);
  process.on("SIGTERM", interrupt);
  const failures: string[] = [];
  let reports: Report[] = [];
  let errors: string[] = [];
  try {
    reports = await withBrowser(
      stack.dispatch,
      stack.person,
      chromium,
      join(evidence, "codex-stages-trace.zip"),
      cancel.signal,
      (view) => {
        errors = view.errors;
        return codexStages(view, stack, evidence);
      }
    );
  } catch (error) {
    failures.push(failureStatus(error));
  } finally {
    process.removeListener("SIGINT", interrupt);
    process.removeListener("SIGTERM", interrupt);
  }
  const valid = failures.length === 0 && errors.length === 0 && stagesDriven(reports);
  const verdict = valid ? "step driven" : "invalid proof";
  await writeFile(
    join(evidence, "codex-stages-report.json"),
    `${JSON.stringify({ browserErrors: errors, cases: reports, failures, verdict }, null, 2)}\n`,
    { mode: 0o600 }
  );
  for (const report of reports) {
    console.log(`${report.verdict ?? "FAIL"} ${report.phase} / ${report.kind}`);
    for (const failure of report.failures) console.log(`  ${failure}`);
  }
  for (const failure of [...errors, ...failures]) console.error(failure);
  console.log(`Codex stages: ${verdict}`);
  return valid ? 0 : 2;
}
