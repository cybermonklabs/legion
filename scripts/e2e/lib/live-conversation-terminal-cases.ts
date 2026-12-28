import { randomUUID } from "node:crypto";
import { copyFile, mkdir, writeFile } from "node:fs/promises";
import { basename, join } from "node:path";
import type { ConversationPage, FormQuestion } from "./live-conversation-browser";
import {
  type Check,
  checkPhase,
  failureStatus,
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

export type ClaudeTerminalInputs = {
  scratch: string;
  cli: string;
  plugin: string;
  envoyConfig: string;
};
export type PiTerminalInputs = {
  scratch: string;
  omp: string;
  plugin: string;
  envoyConfig: string;
};
export type TerminalInputs = {
  claude: ClaudeTerminalInputs;
  pi: PiTerminalInputs;
  evidence: string;
};

function messageWords(row: TranscriptRow): string {
  const { content } = fields(row.message);
  return typeof content === "string"
    ? content
    : blocks(content)
        .flatMap((part) => (part.type === "text" ? [text(part.text)] : []))
        .join("\n");
}

function personInput(row: TranscriptRow): boolean {
  const message = fields(row.message);
  if (row.type === "user") {
    return (
      row.isMeta !== true && !blocks(message.content).some((part) => part.type === "tool_result")
    );
  }
  return row.type === "message" && message.role === "user";
}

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

export function judged(reports: Report[], failures: ReadonlyMap<string, string>): Report[] {
  for (const report of reports) {
    const failed = failures.get(report.operation);
    if (failed === undefined) continue;
    report.failures.push(`native operation: ${failed}`);
    delete report.verdict;
  }
  return reports;
}

export type InputBounds = { reach: number; turn: number; interrupt: number };
const inputBounds: InputBounds = { reach: 60_000, turn: 300_000, interrupt: 30_000 };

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

function failedStart(phase: string, operation: string, error: unknown): Report {
  return {
    baseline: "shown",
    failures: [`native operation: ${failureStatus(error)}`],
    kind: "typed blocks",
    operation,
    phase,
  };
}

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

const questionForm = (tag: string): FormQuestion[] => [
  { question: `Which color should CONVERSATION-QUESTION-${tag} use?`, choices: ["Blue", "Green"] },
  { question: `Which size should CONVERSATION-QUESTION-${tag} use?`, choices: ["Small", "Large"] },
];

export function questionCall(
  row: TranscriptRow
): { id: string; input: Record<string, unknown> } | undefined {
  if (row.type !== "assistant") return undefined;
  const part = blocks(fields(row.message).content).find(
    (part) => part.type === "tool_use" && part.name === "AskUserQuestion"
  );
  return part === undefined ? undefined : { id: text(part.id), input: fields(part.input) };
}

function toolResult(row: TranscriptRow, id: string): { words: string; error: boolean } | undefined {
  if (row.type !== "user") return undefined;
  const part = blocks(fields(row.message).content).find(
    (part) => part.type === "tool_result" && part.tool_use_id === id
  );
  if (part === undefined) return undefined;
  const { content } = part;
  const words =
    typeof content === "string"
      ? content
      : blocks(content)
          .map((piece) => text(piece.text))
          .join("\n");
  return { words, error: part.is_error === true };
}

export function questionCases(
  operation: string,
  after: number,
  asked: readonly FormQuestion[]
): Check[] {
  const selectCall = (rows: TranscriptRow[]) =>
    rows.find((row) => row.line > after && questionCall(row) !== undefined);
  const title =
    (asked[0]?.question ?? "")
      .split("\n")
      .map((line) => line.trim())
      .find((line) => line !== "") ?? "";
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
      const id = call === undefined ? undefined : questionCall(call)?.id;
      if (id === undefined) return undefined;
      const tool = {
        form: asked,
        id,
        name: "AskUserQuestion",
        title,
        toolKind: "question" as const,
      };
      if (kind === "call") return { ...tool, kind };
      const output = toolResult(row, id)?.words;
      return output === undefined ? undefined : { ...tool, kind, output };
    },
  }));
}

const questionGate =
  "isEnabled(){return H4()}; function H4(){if(X_().length>0&&ye())return!1;if(ye()&&!JEe(mT()))return!1;return!0}; function ye(){return!n().host.launchOptions.isInteractive()}";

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

export async function answerQuestionForm(
  session: Pick<NativeTerminal, "submit" | "keys" | "capture" | "journal">,
  scope: (rows: TranscriptRow[]) => TranscriptRow[],
  prompt: string,
  asked: readonly FormQuestion[],
  after: number,
  keep: (label: string) => Promise<void>,
  signal: AbortSignal,
  bound = 300_000
): Promise<TranscriptRow> {
  const questions = asked.map(({ question }) => question);
  await session.submit(prompt);
  let pressed: number | "submit" | undefined;
  let submitted: number | undefined;
  const outcome = await waitFor(
    "the question form answered in the terminal",
    async () => {
      const rows = scope(await session.journal.read());
      const callRow = rows.find((row) => row.line > after && questionCall(row) !== undefined);
      const call = callRow === undefined ? undefined : questionCall(callRow);
      const resultRow =
        callRow === undefined || call === undefined
          ? undefined
          : rows.find((row) => row.line > callRow.line && toolResult(row, call.id) !== undefined);
      if (call !== undefined && resultRow !== undefined) {
        return { asked: true as const, call, resultRow };
      }
      const promptRow = rows.find((row) => row.line > after && exactUserText(row, prompt));
      if (callRow === undefined && promptRow !== undefined && turnEnded(rows, promptRow.line)) {
        const answer = rows
          .filter((row) => row.line > promptRow.line && row.type === "assistant")
          .flatMap((row) => blocks(fields(row.message).content))
          .flatMap((part) => (part.type === "text" ? [text(part.text)] : []))
          .join(" ");
        return { asked: false as const, answer };
      }
      const page = formPage(await session.capture(), questions);
      if (page !== undefined && page !== pressed) {
        await keep(page === "submit" ? "form submit" : `form question ${page + 1}`);
        if (page === "submit") submitted ??= Date.now();
        session.keys("\r");
        pressed = page;
      }
      return undefined;
    },
    bound,
    signal
  );
  if (!outcome.asked) {
    throw new Error(
      `Claude Code offered no AskUserQuestion: asked ${JSON.stringify(prompt)}, it answered ${JSON.stringify(outcome.answer)}; Claude Code 2.1.310 decides the tool's offer by ${questionGate}`
    );
  }
  const { call, resultRow } = outcome;
  const recorded = blocks(call.input.questions).map((question) => ({
    question: text(question.question),
    choices: blocks(question.options).map((option) => text(option.label)),
  }));
  if (JSON.stringify(recorded) !== JSON.stringify(asked)) {
    throw new Error(
      `The session's AskUserQuestion asked ${JSON.stringify(recorded)}, not ${JSON.stringify(asked)}`
    );
  }
  const result = toolResult(resultRow, call.id);
  const words = JSON.stringify(result?.words ?? "");
  if (result === undefined || result.error) {
    throw new Error(`Claude Code answered the AskUserQuestion call with an error: ${words}`);
  }
  if (submitted === undefined || !(Date.parse(text(resultRow.timestamp)) >= submitted)) {
    throw new Error(
      `Claude Code answered the AskUserQuestion call before the driver pressed Submit answers: ${words}`
    );
  }
  const unnamed = asked.flatMap(({ choices: [chosen] }) =>
    chosen === undefined || result.words.includes(chosen) ? [] : [chosen]
  );
  if (unnamed.length > 0) {
    throw new Error(
      `The AskUserQuestion answer names no ${unnamed.map((choice) => JSON.stringify(choice)).join(" or ")}, the choices the driver chose: ${words}`
    );
  }
  return resultRow;
}

export async function claudeQuestionScenario(
  view: ConversationPage,
  baseline: boolean,
  inputs: ClaudeTerminalInputs,
  evidence: string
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
    const asked = questionForm(randomUUID().slice(0, 8));
    const [color, size] = asked;
    const prompt = `Call the AskUserQuestion tool once, with exactly two single-choice questions: first "${color?.question}" with the header "Color" and the options "${color?.choices.join('" and "')}"; then "${size?.question}" with the header "Size" and the options "${size?.choices.join('" and "')}". Call no other tool. Once I answer, reply only CONVERSATION-QUESTION-DONE.`;
    const after = (await session.journal.read()).length;
    const failures = new Map<string, string>();
    try {
      await kept.screen("before the prompt");
      const result = await answerQuestionForm(
        session,
        scope,
        prompt,
        asked,
        after,
        (label) => kept.screen(label),
        signal
      );
      await turnOver(session, session.journal, scope, result.line, inputBounds, signal);
    } catch (error) {
      signal.throwIfAborted();
      const screen = (await session.capture()).replaceAll(/\s+/g, " ").trim();
      failures.set(operation, `${failureStatus(error)}; the terminal shows: ${screen.slice(-600)}`);
    }
    const cases = questionCases(operation, after, asked);
    const ceiling = (await session.journal.read()).length;
    const reports = judged(
      await checkPhase({
        baseline,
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
        baseline,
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
