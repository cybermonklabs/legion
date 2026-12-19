import { randomUUID } from "node:crypto";
import { copyFile, mkdir, writeFile } from "node:fs/promises";
import { basename, join } from "node:path";
import type { ConversationPage } from "./live-conversation-browser";
import {
  type Check,
  checkPhase,
  failureStatus,
  type MainReference,
  type Report,
  windowReport,
} from "./live-conversation-check";
import {
  type ModelProvider,
  type NativeTerminal,
  type PersonInputs,
  servedModelProvider,
  startNativeTerminal,
} from "./live-conversation-native-terminal";
import { type PiTerminal, startPiTerminal } from "./live-conversation-pi-terminal";
import {
  blocks,
  fields,
  type Journal,
  type TranscriptRow,
  text,
  WaitTimeout,
  waitFor,
} from "./live-conversation-runtime";
import {
  assistant,
  earlierTurnsPhase,
  exactUserText,
  padWithCards,
  piPersonId,
  terminalEarlierTurns,
  user,
} from "./live-conversation-scenarios";

/** The Claude Code terminal's inputs the driver already starts it with (`startNativeTerminal`). */
export type ClaudeTerminalInputs = {
  scratch: string;
  cli: string;
  plugin: string;
  envoyConfig: string;
};
/** The interactive Oh My Pi terminal's inputs (`startPiTerminal`). */
export type PiTerminalInputs = {
  scratch: string;
  omp: string;
  plugin: string;
  envoyConfig: string;
};
/** Both terminals' inputs, which `terminalSenderOrigin` starts one of each with, and the directory
 *  that keeps each one's evidence (`terminalEvidence`). */
export type TerminalInputs = {
  claude: ClaudeTerminalInputs;
  pi: PiTerminalInputs;
  evidence: string;
};

/** The words of row `row`'s message: its text, or its text parts joined. */
function messageWords(row: TranscriptRow): string {
  const { content } = fields(row.message);
  return typeof content === "string"
    ? content
    : blocks(content)
        .flatMap((part) => (part.type === "text" ? [text(part.text)] : []))
        .join("\n");
}

/** Whether `row` is a person's input: Claude Code's user row that is no meta row and no tool
 *  result, or Oh My Pi's user message. */
function personInput(row: TranscriptRow): boolean {
  const message = fields(row.message);
  if (row.type === "user") {
    return (
      row.isMeta !== true && !blocks(message.content).some((part) => part.type === "tool_result")
    );
  }
  return row.type === "message" && message.role === "user";
}

/**
 * Whether the turn of the input on row `line` ended: a reply after it that ends the turn, Claude
 * Code's with a stop reason other than a tool call's or its API error row, or Oh My Pi's that
 * stopped other than for a tool call, an abort among them; or Claude Code's record that the person
 * interrupted it, `[Request interrupted by user]`, with `for tool use` where it fell on a call.
 */
export function turnEnded(rows: readonly TranscriptRow[], line: number): boolean {
  return rows.some((row) => {
    if (row.line <= line) return false;
    const message = fields(row.message);
    if (row.type === "assistant") {
      return (
        row.isApiErrorMessage === true ||
        (typeof message.stop_reason === "string" && message.stop_reason !== "tool_use")
      );
    }
    if (row.type === "user") {
      return personInput(row) && messageWords(row).startsWith("[Request interrupted by user");
    }
    return (
      row.type === "message" &&
      message.role === "assistant" &&
      typeof message.stopReason === "string" &&
      message.stopReason !== "toolUse"
    );
  });
}

/**
 * The case of a person's whole block `body` typed or pasted at a Claude Code (`cc`) or Oh My Pi
 * (`pi`) terminal: the session's first row of exactly those words past line `after`, drawn as the
 * person's own row under the id its plugin gives it, `u:<uuid>` or `u<time>`, with the block's
 * every word.
 */
export function typedBlockCase(
  runtime: "cc" | "pi",
  kind: string,
  operation: string,
  body: string,
  after: number
): Check {
  return {
    baseline: "missing",
    id: runtime === "cc" ? (row) => `u:${text(row.uuid)}` : piPersonId,
    kind,
    marker: body,
    operation,
    personText: body,
    role: "user",
    select: (rows) => rows.find((row) => row.line > after && exactUserText(row, body)),
    testId: user,
    typed: true,
  };
}

/** `reports` with each case whose operation failed (`failures`) failed with it. */
function judged(reports: Report[], failures: ReadonlyMap<string, string>): Report[] {
  for (const report of reports) {
    const failed = failures.get(report.operation);
    if (failed === undefined) continue;
    report.failures.push(`native operation: ${failed}`);
    delete report.verdict;
  }
  return reports;
}

/** How long a person's input may take: its row to reach the session's transcript, the turn it
 *  opens to end, and a turn the person interrupted to end. */
export type InputBounds = { reach: number; turn: number; interrupt: number };
const inputBounds: InputBounds = { reach: 60_000, turn: 300_000, interrupt: 30_000 };

/**
 * The session's row of exactly `body` past line `after`, once its transcript holds it, within
 * `bounds.reach`. Otherwise the wait fails naming each input that reached the session instead,
 * as a paste joined to a block the composer still held does.
 */
export async function reached(
  journal: Journal,
  scope: (rows: TranscriptRow[]) => TranscriptRow[],
  body: string,
  after: number,
  bounds: InputBounds,
  signal: AbortSignal
): Promise<TranscriptRow> {
  try {
    return await waitFor(
      "the block to reach the session",
      async () =>
        scope(await journal.read()).find((row) => row.line > after && exactUserText(row, body)),
      bounds.reach,
      signal
    );
  } catch (error) {
    if (!(error instanceof WaitTimeout)) throw error;
    const inputs = scope(await journal.read())
      .filter((row) => row.line > after && personInput(row))
      .map((row) => `line ${row.line}: ${JSON.stringify(messageWords(row).slice(0, 120))}`);
    throw new Error(
      `The block did not reach the session as one input of its words within ${bounds.reach / 1000} s; ${inputs.length === 0 ? "no input reached it" : `the inputs that reached it: ${inputs.join("; ")}`}`
    );
  }
}

/**
 * Waits until the turn of the input on row `line` ended (`turnEnded`), within `bounds.turn`, so the
 * terminal takes no input while a turn runs. A turn still running then is interrupted with
 * Escape, as a person stops it, and the wait fails naming it once that turn ended, or once
 * `bounds.interrupt` passed.
 */
export async function turnOver(
  terminal: Pick<PersonInputs, "keys">,
  journal: Journal,
  scope: (rows: TranscriptRow[]) => TranscriptRow[],
  line: number,
  bounds: InputBounds,
  signal: AbortSignal
): Promise<void> {
  const over = async () => (turnEnded(scope(await journal.read()), line) ? true : undefined);
  const ended = (ms: number) =>
    waitFor(`the turn of line ${line} to end`, over, ms, signal).then(
      () => true,
      (error: unknown) => {
        if (error instanceof WaitTimeout) return false;
        throw error;
      }
    );
  if (await ended(bounds.turn)) return;
  terminal.keys("\x1b");
  const stopped = await ended(bounds.interrupt);
  throw new Error(
    `The turn of line ${line} did not end within ${bounds.turn / 1000} s; Escape interrupted it${stopped ? "" : `, and it had not ended ${bounds.interrupt / 1000} s later`}`
  );
}

/**
 * A person's paste of `body` at a terminal, confirmed from the session's own transcript: once the
 * terminal shows the block in its composer and Return goes (`PersonInputs.paste`), the session's
 * row of exactly the block must follow line `after` (`reached`), and the turn it opens must end
 * (`turnOver`) before the terminal takes anything more. `keep` keeps the screen before the paste
 * and after the turn. Answers the block's row.
 */
export async function pasteBlock(
  terminal: Pick<PersonInputs, "paste" | "keys">,
  journal: Journal,
  scope: (rows: TranscriptRow[]) => TranscriptRow[],
  body: string,
  after: number,
  keep: (moment: "before" | "after") => Promise<void>,
  signal: AbortSignal,
  bounds: InputBounds = inputBounds
): Promise<TranscriptRow> {
  await keep("before");
  let failure: unknown;
  let row: TranscriptRow | undefined;
  try {
    await terminal.paste(body);
    row = await reached(journal, scope, body, after, bounds, signal);
    await turnOver(terminal, journal, scope, row.line, bounds, signal);
  } catch (error) {
    failure = error;
  }
  await keep("after");
  if (failure !== undefined || row === undefined) throw failure;
  return row;
}

/**
 * Where a terminal phase keeps its evidence, in `directory`: each screen it captures from
 * `terminal`, numbered in order and named by `label`, and the session's transcript, copied from
 * `journal` before the terminal's own directory is removed at its stop.
 */
export function terminalEvidence(
  directory: string,
  terminal: Pick<PersonInputs, "capture">
): { screen(label: string): Promise<void>; transcript(journal: Journal): Promise<void> } {
  let count = 0;
  return {
    async screen(label) {
      count += 1;
      const name = `${String(count).padStart(2, "0")}-${label.replaceAll(/[^a-zA-Z0-9]+/g, "-")}.txt`;
      const screen = await terminal.capture();
      await mkdir(directory, { recursive: true });
      await writeFile(join(directory, name), `${screen}\n`, { mode: 0o600 });
    },
    async transcript(journal) {
      await mkdir(directory, { recursive: true });
      await copyFile(journal.path, join(directory, basename(journal.path))).catch(
        (error: NodeJS.ErrnoException) => {
          if (error.code !== "ENOENT") throw error;
        }
      );
    },
  };
}

/** A report that `operation` of `phase` failed before any case of it could be made. */
function failedStart(phase: string, operation: string, error: unknown): Report {
  return {
    baseline: "shown",
    failures: [`native operation: ${failureStatus(error)}`],
    kind: "typed blocks",
    operation,
    phase,
  };
}

/**
 * c-sender-origin step 2's typed half on a Claude Code and an interactive Oh My Pi terminal, each
 * on the served stack's model as the stack's own sessions run (`servedModelProvider`): the person
 * pastes each of `pasted`, a whole Envoy card block, a realtime delegation block and a Claude Code
 * command-output block, into each terminal in one bracketed paste (`pasteBlock`), and each must
 * show as the person's own row, with every word, live, after a reload, and in the earlier turns
 * behind padding that asks the model nothing: the Claude Code terminal's `!` commands and Oh My
 * Pi's visible cards. Each terminal's window is judged too (`windowReport`), and its screens and
 * transcript are kept under `terminals.evidence` (`terminalEvidence`).
 */
export async function terminalSenderOrigin(
  view: ConversationPage,
  pasted: readonly { kind: string; body: string }[],
  terminals: TerminalInputs
): Promise<Report[]> {
  const claudePhase = "Claude Code terminal senders from the person";
  const piPhase = "Oh My Pi terminal senders from the person";
  let provider: ModelProvider;
  try {
    provider = await servedModelProvider(process.env);
  } catch (error) {
    view.signal.throwIfAborted();
    return [
      failedStart(claudePhase, "the served model", error),
      failedStart(piPhase, "the served model", error),
    ];
  }
  return [
    ...(await claudeTerminalBlocks(
      view,
      pasted,
      terminals.claude,
      provider,
      claudePhase,
      join(terminals.evidence, "claude-code")
    )),
    ...(await piTerminalBlocks(
      view,
      pasted,
      terminals.pi,
      provider,
      piPhase,
      join(terminals.evidence, "oh-my-pi")
    )),
  ];
}

/** The Claude Code terminal's half of `terminalSenderOrigin`. A call that would ask the person's
 *  permission is refused at once (`dontAsk`), as the card's `envoy_send` reply would otherwise
 *  hold its turn open on a dialog. */
async function claudeTerminalBlocks(
  view: ConversationPage,
  pasted: readonly { kind: string; body: string }[],
  inputs: ClaudeTerminalInputs,
  provider: ModelProvider,
  phase: string,
  evidence: string
): Promise<Report[]> {
  const { signal } = view;
  const startOperation = "start the Claude Code terminal on the served model";
  let terminal: NativeTerminal;
  try {
    terminal = await startNativeTerminal({
      ...inputs,
      fixture: "history",
      dontAsk: true,
      modelUrl: provider.url,
      provider: { key: provider.key, model: provider.model },
      signal,
    });
  } catch (error) {
    signal.throwIfAborted();
    return [failedStart(phase, startOperation, error)];
  }
  const session = terminal;
  const kept = terminalEvidence(evidence, session);
  try {
    const scope = (rows: TranscriptRow[]) =>
      rows.filter((row) => row.sessionId === session.id && row.isSidechain !== true);
    await view.open(session.id);
    const failures = new Map<string, string>();
    const cases: Check[] = [];
    for (const { kind, body } of pasted) {
      const operation = `person's ${kind} pasted in the Claude Code terminal`;
      const after = (await session.journal.read()).length;
      try {
        if (body === "") throw new Error(`No ${kind} to paste`);
        await pasteBlock(
          session,
          session.journal,
          scope,
          body,
          after,
          (moment) => kept.screen(`${kind} ${moment}`),
          signal
        );
      } catch (error) {
        signal.throwIfAborted();
        failures.set(operation, failureStatus(error));
      }
      cases.push(typedBlockCase("cc", kind, operation, body, after));
    }
    const ceiling = (await session.journal.read()).length;
    const reports = judged(
      await checkPhase({
        baseline: false,
        cases,
        journal: session.journal,
        mode: "frame",
        phase,
        scope,
        view,
      }),
      failures
    );
    reports.push(
      ...(await terminalEarlierTurns({
        view,
        terminal: session,
        scope,
        phase,
        phases: [
          {
            cases,
            failed: failures,
            scope: (rows) => scope(rows).filter((row) => row.line <= ceiling),
          },
        ],
        baseline: false,
      })),
      windowReport(phase, `Claude Code terminal ${session.id}`, await session.journal.read())
    );
    return reports;
  } finally {
    try {
      await kept.screen("at stop");
      await kept.transcript(session.journal);
    } finally {
      await terminal.stop();
    }
  }
}

/** The Oh My Pi terminal's half of `terminalSenderOrigin`. */
async function piTerminalBlocks(
  view: ConversationPage,
  pasted: readonly { kind: string; body: string }[],
  inputs: PiTerminalInputs,
  provider: ModelProvider,
  phase: string,
  evidence: string
): Promise<Report[]> {
  const { signal } = view;
  const startOperation = "start the Oh My Pi terminal on the served model";
  let terminal: PiTerminal;
  let session: { id: string; journal: Journal } | undefined;
  const all = (rows: TranscriptRow[]) => rows;
  try {
    terminal = await startPiTerminal({ ...inputs, provider, signal });
  } catch (error) {
    signal.throwIfAborted();
    return [failedStart(phase, startOperation, error)];
  }
  const kept = terminalEvidence(evidence, terminal);
  try {
    let opened: { id: string; journal: Journal };
    try {
      // The terminal writes its session file, and so registers its session, at its first message.
      const ready = `CONVERSATION-PI-TERMINAL-READY-${randomUUID().slice(0, 8)}. Reply OK only.`;
      await terminal.submit(ready);
      opened = await terminal.session();
      session = opened;
      const row = await reached(opened.journal, all, ready, 0, inputBounds, signal);
      await turnOver(terminal, opened.journal, all, row.line, inputBounds, signal);
    } catch (error) {
      signal.throwIfAborted();
      return [failedStart(phase, startOperation, error)];
    }
    await view.open(opened.id);
    const failures = new Map<string, string>();
    const cases: Check[] = [];
    for (const { kind, body } of pasted) {
      const operation = `person's ${kind} pasted in the Oh My Pi terminal`;
      const after = (await opened.journal.read()).length;
      try {
        if (body === "") throw new Error(`No ${kind} to paste`);
        await pasteBlock(
          terminal,
          opened.journal,
          all,
          body,
          after,
          (moment) => kept.screen(`${kind} ${moment}`),
          signal
        );
      } catch (error) {
        signal.throwIfAborted();
        failures.set(operation, failureStatus(error));
      }
      cases.push(typedBlockCase("pi", kind, operation, body, after));
    }
    const ceiling = (await opened.journal.read()).length;
    const reports = judged(
      await checkPhase({
        baseline: false,
        cases,
        journal: opened.journal,
        mode: "frame",
        phase,
        scope: all,
        view,
      }),
      failures
    );
    const piTerminal = terminal;
    const journal = opened.journal;
    reports.push(
      ...(await earlierTurnsPhase({
        view,
        id: opened.id,
        journal,
        scope: all,
        phase: `${phase}, Load earlier turns`,
        phases: [
          { cases, failed: failures, scope: (rows) => rows.filter((row) => row.line <= ceiling) },
        ],
        padOperation: "Oh My Pi terminal visible Envoy cards with no turn",
        pad: () => padWithCards(piTerminal, journal, all, "CONVERSATION-PI-TERMINAL-CARD", signal),
        baseline: false,
      })),
      windowReport(phase, `Oh My Pi terminal ${opened.id}`, await journal.read())
    );
    return reports;
  } finally {
    try {
      await kept.screen("at stop");
      if (session !== undefined) await kept.transcript(session.journal);
    } finally {
      await terminal.stop();
    }
  }
}

/** The questions a question case asks, and what its answer must show of them. */
const questionWords = (tag: string) => ({
  questions: [
    `Which color should CONVERSATION-QUESTION-${tag} use?`,
    `Which size should CONVERSATION-QUESTION-${tag} use?`,
  ],
  options: [
    ["Blue", "Green"],
    ["Small", "Large"],
  ],
});

/** Claude Code's `AskUserQuestion` call on `row`, by its tool use: its id and arguments. */
export function questionCall(
  row: TranscriptRow
): { id: string; input: Record<string, unknown> } | undefined {
  if (row.type !== "assistant") return undefined;
  const part = blocks(fields(row.message).content).find(
    (part) => part.type === "tool_use" && part.name === "AskUserQuestion"
  );
  return part === undefined ? undefined : { id: text(part.id), input: fields(part.input) };
}

/** The words of Claude Code's tool result for call `id` on `row`, or undefined for another row. */
function toolResult(row: TranscriptRow, id: string): string | undefined {
  if (row.type !== "user") return undefined;
  const part = blocks(fields(row.message).content).find(
    (part) => part.type === "tool_result" && part.tool_use_id === id
  );
  if (part === undefined) return undefined;
  const { content } = part;
  return typeof content === "string"
    ? content
    : blocks(content)
        .map((piece) => text(piece.text))
        .join("\n");
}

/**
 * The cases of an `AskUserQuestion` call, the call and its answer, as the session's own record of
 * it names them (`operation`): the call's card is headed by the question kind's words and its
 * first question's first line, its form holds every question it asks, in order, and the answer's
 * card holds the tool result's words.
 */
export function questionCases(operation: string, after: number): Check[] {
  const selectCall = (rows: TranscriptRow[]) =>
    rows.find((row) => row.line > after && questionCall(row) !== undefined);
  return (["call", "result"] as const).map((kind) => ({
    baseline: "shown",
    kind: `question ${kind}`,
    operation,
    select: (rows) => {
      const call = selectCall(rows);
      const id = call === undefined ? undefined : questionCall(call)?.id;
      if (call === undefined || id === undefined || kind === "call") return call;
      return rows.find((row) => row.line > call.line && toolResult(row, id) !== undefined);
    },
    testId: assistant,
    tool: (row, rows) => {
      const call = kind === "call" ? row : selectCall(rows);
      const asked = call === undefined ? undefined : questionCall(call);
      if (asked === undefined) return undefined;
      const questions = blocks(asked.input.questions).map((question) => text(question.question));
      const title =
        (questions[0] ?? "")
          .split("\n")
          .map((line) => line.trim())
          .find((line) => line !== "") ?? "";
      const tool = {
        id: asked.id,
        name: "AskUserQuestion",
        questions,
        title,
        toolKind: "question" as const,
      };
      if (kind === "call") return { ...tool, kind };
      const output = toolResult(row, asked.id);
      return output === undefined ? undefined : { ...tool, kind, output };
    },
  }));
}

// How Claude Code 2.1.310 decides whether a session offers `AskUserQuestion`, read from its
// binary: the tool's `isEnabled` and the function it calls, which is false only in a session that
// is not interactive, as the bridge's stream-json session is.
const questionGate =
  "isEnabled(){return H4()}; function H4(){if(X_().length>0&&ye())return!1;if(ye()&&!JEe(mT()))return!1;return!0}; function ye(){return!n().host.launchOptions.isInteractive()}";

/**
 * Which page of Claude Code 2.1.310's `AskUserQuestion` form the terminal's `screen` shows: the
 * question of `questions` it asks, by its index, where it offers that question's choices ("Enter
 * to select"), or `"submit"` on its review page ("Ready to submit your answers?" over "Submit
 * answers"); undefined where it shows none. Only the form drawn last counts, from its tab bar's
 * `Submit →` on, so a question's words in the prompt above the form are no page.
 */
export function formPage(
  screen: string,
  questions: readonly string[]
): number | "submit" | undefined {
  const drawn = screen.replaceAll(/\s/g, "");
  const bar = drawn.lastIndexOf("Submit→");
  if (bar < 0) return undefined;
  const form = drawn.slice(bar);
  if (form.includes("Readytosubmityouranswers?") && form.includes("Submitanswers")) {
    return "submit";
  }
  if (!form.includes("Entertoselect")) return undefined;
  const index = questions.findIndex((question) => form.includes(question.replaceAll(/\s/g, "")));
  return index < 0 ? undefined : index;
}

/**
 * c-shown-local step 1's question kind: in the driver's Claude Code terminal, an interactive
 * session on the served stack's model, the person asks the model to call `AskUserQuestion` with two
 * questions and answers both through Claude Code's own form in the terminal, as a person does:
 * Return on each question's highlighted first choice and on Submit answers, each once the screen
 * shows that page (`formPage`), and again after 3 s where the page still stands. The call and its
 * answer are then confirmed from the session's transcript, and the turn must end (`turnOver`)
 * before the earlier turns' `!` commands. Each must show in place, the call headed by its first
 * question with every question in its form, live, after a reload and in the earlier turns
 * (`questionCases`); with `reference`, as `main` drew them. A session that answers without the
 * tool fails the case with the prompt it was given, its answer and the line of Claude Code that
 * decides the tool's offer. The screen at each step and the transcript are kept under `evidence`.
 */
export async function claudeQuestionScenario(
  view: ConversationPage,
  baseline: boolean,
  inputs: ClaudeTerminalInputs,
  evidence: string,
  reference?: MainReference
): Promise<Report[]> {
  const { signal } = view;
  const phase = "Claude Code terminal question";
  const operation = "ask the model for an AskUserQuestion form and answer it in the terminal";
  let terminal: NativeTerminal;
  try {
    const provider = await servedModelProvider(process.env);
    terminal = await startNativeTerminal({
      ...inputs,
      fixture: "history",
      modelUrl: provider.url,
      provider: { key: provider.key, model: provider.model },
      signal,
    });
  } catch (error) {
    signal.throwIfAborted();
    return [{ ...failedStart(phase, operation, error), kind: "question call" }];
  }
  const session = terminal;
  const kept = terminalEvidence(evidence, session);
  try {
    const scope = (rows: TranscriptRow[]) =>
      rows.filter((row) => row.sessionId === session.id && row.isSidechain !== true);
    await view.open(session.id);
    const tag = randomUUID().slice(0, 8);
    const { questions, options } = questionWords(tag);
    const prompt = `Call the AskUserQuestion tool once, with exactly two single-choice questions: first "${questions[0]}" with the header "Color" and the options "${options[0]?.join('" and "')}"; then "${questions[1]}" with the header "Size" and the options "${options[1]?.join('" and "')}". Call no other tool. Once I answer, reply only CONVERSATION-QUESTION-DONE.`;
    const after = (await session.journal.read()).length;
    const failures = new Map<string, string>();
    try {
      await kept.screen("before the prompt");
      await session.submit(prompt);
      let pressed: { page: number | "submit"; at: number } | undefined;
      const outcome = await waitFor(
        "the question form answered in the terminal",
        async () => {
          const rows = scope(await session.journal.read());
          const asked = rows.find((row) => row.line > after && questionCall(row) !== undefined);
          const id = asked === undefined ? undefined : questionCall(asked)?.id;
          const result =
            asked === undefined || id === undefined
              ? undefined
              : rows.find((row) => row.line > asked.line && toolResult(row, id) !== undefined);
          if (result !== undefined) return { asked: true as const, result };
          const promptRow = rows.find((row) => row.line > after && exactUserText(row, prompt));
          if (asked === undefined && promptRow !== undefined && turnEnded(rows, promptRow.line)) {
            const answer = rows
              .filter((row) => row.line > promptRow.line && row.type === "assistant")
              .flatMap((row) => blocks(fields(row.message).content))
              .flatMap((part) => (part.type === "text" ? [text(part.text)] : []))
              .join(" ");
            return { asked: false as const, answer };
          }
          // Claude Code writes the call's row to its transcript only once the form is answered,
          // so the form is read from the screen.
          const page = formPage(await session.capture(), questions);
          if (
            page !== undefined &&
            (page !== pressed?.page || performance.now() - pressed.at > 3_000)
          ) {
            await kept.screen(page === "submit" ? "form submit" : `form question ${page + 1}`);
            session.keys("\r");
            pressed = { page, at: performance.now() };
          }
          return undefined;
        },
        300_000,
        signal
      );
      if (!outcome.asked) {
        throw new Error(
          `Claude Code offered no AskUserQuestion: asked ${JSON.stringify(prompt)}, it answered ${JSON.stringify(outcome.answer)}; Claude Code 2.1.310 decides the tool's offer by ${questionGate}`
        );
      }
      await turnOver(session, session.journal, scope, outcome.result.line, inputBounds, signal);
    } catch (error) {
      signal.throwIfAborted();
      const screen = (await session.capture()).replaceAll(/\s+/g, " ").trim();
      failures.set(operation, `${failureStatus(error)}; the terminal shows: ${screen.slice(-600)}`);
    }
    const cases = questionCases(operation, after);
    const ceiling = (await session.journal.read()).length;
    const reports = judged(
      await checkPhase({
        baseline,
        cases,
        journal: session.journal,
        mode: "frame",
        phase,
        reference,
        scope,
        view,
      }),
      failures
    );
    reports.push(
      ...(await terminalEarlierTurns({
        view,
        terminal: session,
        scope,
        phase,
        phases: [
          {
            cases,
            failed: failures,
            scope: (rows) => scope(rows).filter((row) => row.line <= ceiling),
          },
        ],
        baseline,
        reference,
      })),
      windowReport(phase, `Claude Code terminal ${session.id}`, await session.journal.read())
    );
    return reports;
  } finally {
    try {
      await kept.screen("at stop");
      await kept.transcript(session.journal);
    } finally {
      await terminal.stop();
    }
  }
}
