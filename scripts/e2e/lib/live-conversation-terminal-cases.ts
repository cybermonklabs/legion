import { randomUUID } from "node:crypto";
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
/** Both terminals' inputs, which `terminalSenderOrigin` starts one of each with. */
export type TerminalInputs = { claude: ClaudeTerminalInputs; pi: PiTerminalInputs };

/**
 * Whether the session answered the input on row `line`: a reply after it that ends the turn,
 * Claude Code's with a stop reason other than a tool call's or its API error row, or Oh My Pi's
 * that stopped other than for a tool call.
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

/** The session's row of `body` past line `after`, once the session answered it. */
function answered(
  journal: Journal,
  scope: (rows: TranscriptRow[]) => TranscriptRow[],
  body: string,
  after: number,
  signal: AbortSignal
): Promise<TranscriptRow> {
  return waitFor(
    "the session's answer to the person's block",
    async () => {
      const rows = scope(await journal.read());
      const row = rows.find(
        (candidate) => candidate.line > after && exactUserText(candidate, body)
      );
      return row !== undefined && turnEnded(rows, row.line) ? row : undefined;
    },
    300_000,
    signal
  );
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
 * command-output block, into each terminal in one bracketed paste, and each must show as the
 * person's own row, with every word, live, after a reload, and in the earlier turns behind padding
 * that asks the model nothing: the Claude Code terminal's `!` commands and Oh My Pi's visible
 * cards. Each terminal's window is judged too (`windowReport`).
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
    ...(await claudeTerminalBlocks(view, pasted, terminals.claude, provider, claudePhase)),
    ...(await piTerminalBlocks(view, pasted, terminals.pi, provider, piPhase)),
  ];
}

async function claudeTerminalBlocks(
  view: ConversationPage,
  pasted: readonly { kind: string; body: string }[],
  inputs: ClaudeTerminalInputs,
  provider: ModelProvider,
  phase: string
): Promise<Report[]> {
  const { signal } = view;
  const startOperation = "start the Claude Code terminal on the served model";
  let terminal: NativeTerminal;
  try {
    terminal = await startNativeTerminal({
      ...inputs,
      fixture: "history",
      modelUrl: provider.url,
      provider: { key: provider.key, model: provider.model },
      signal,
    });
  } catch (error) {
    signal.throwIfAborted();
    return [failedStart(phase, startOperation, error)];
  }
  try {
    const session = terminal;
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
        await session.paste(body);
        await answered(session.journal, scope, body, after, signal);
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
    await terminal.stop();
  }
}

async function piTerminalBlocks(
  view: ConversationPage,
  pasted: readonly { kind: string; body: string }[],
  inputs: PiTerminalInputs,
  provider: ModelProvider,
  phase: string
): Promise<Report[]> {
  const { signal } = view;
  const startOperation = "start the Oh My Pi terminal on the served model";
  let terminal: PiTerminal;
  let session: { id: string; journal: Journal };
  const all = (rows: TranscriptRow[]) => rows;
  try {
    terminal = await startPiTerminal({ ...inputs, provider, signal });
  } catch (error) {
    signal.throwIfAborted();
    return [failedStart(phase, startOperation, error)];
  }
  try {
    try {
      // The terminal writes its session file, and so registers its session, at its first message.
      const ready = `CONVERSATION-PI-TERMINAL-READY-${randomUUID().slice(0, 8)}. Reply OK only.`;
      await terminal.submit(ready);
      session = await terminal.session();
      await answered(session.journal, all, ready, 0, signal);
    } catch (error) {
      signal.throwIfAborted();
      return [failedStart(phase, startOperation, error)];
    }
    await view.open(session.id);
    const failures = new Map<string, string>();
    const cases: Check[] = [];
    for (const { kind, body } of pasted) {
      const operation = `person's ${kind} pasted in the Oh My Pi terminal`;
      const after = (await session.journal.read()).length;
      try {
        if (body === "") throw new Error(`No ${kind} to paste`);
        await terminal.paste(body);
        await answered(session.journal, all, body, after, signal);
      } catch (error) {
        signal.throwIfAborted();
        failures.set(operation, failureStatus(error));
      }
      cases.push(typedBlockCase("pi", kind, operation, body, after));
    }
    const ceiling = (await session.journal.read()).length;
    const reports = judged(
      await checkPhase({
        baseline: false,
        cases,
        journal: session.journal,
        mode: "frame",
        phase,
        scope: all,
        view,
      }),
      failures
    );
    const piTerminal = terminal;
    const journal = session.journal;
    reports.push(
      ...(await earlierTurnsPhase({
        view,
        id: session.id,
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
      windowReport(phase, `Oh My Pi terminal ${session.id}`, await journal.read())
    );
    return reports;
  } finally {
    await terminal.stop();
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
 * c-shown-local step 1's question kind: in the driver's Claude Code terminal, an interactive
 * session on the served stack's model, the person asks the model to call `AskUserQuestion` with two
 * questions and answers both through Claude Code's own form in the terminal, Return on each
 * question's first choice and on its Submit answers, as a person does. The call and its answer
 * must each show in place, the call headed by its first question with every question in its form,
 * live, after a reload and in the earlier turns behind `!` commands (`questionCases`); with
 * `reference`, as `main` drew them. A session that answers without the tool fails the case with
 * the prompt it was given, its answer and the line of Claude Code that decides the tool's offer.
 */
export async function claudeQuestionScenario(
  view: ConversationPage,
  baseline: boolean,
  inputs: ClaudeTerminalInputs,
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
  try {
    const session = terminal;
    const scope = (rows: TranscriptRow[]) =>
      rows.filter((row) => row.sessionId === session.id && row.isSidechain !== true);
    await view.open(session.id);
    const tag = randomUUID().slice(0, 8);
    const { questions, options } = questionWords(tag);
    const prompt = `Call the AskUserQuestion tool once, with exactly two single-choice questions: first "${questions[0]}" with the header "Color" and the options "${options[0]?.join('" and "')}"; then "${questions[1]}" with the header "Size" and the options "${options[1]?.join('" and "')}". Call no other tool. Once I answer, reply only CONVERSATION-QUESTION-DONE.`;
    const after = (await session.journal.read()).length;
    const failures = new Map<string, string>();
    try {
      await session.submit(prompt);
      let pressed = 0;
      const outcome = await waitFor(
        "the question form answered in the terminal",
        async () => {
          const rows = scope(await session.journal.read());
          const asked = rows.find((row) => row.line > after && questionCall(row) !== undefined);
          const id = asked === undefined ? undefined : questionCall(asked)?.id;
          if (asked !== undefined && id !== undefined) {
            if (rows.some((row) => row.line > asked.line && toolResult(row, id) !== undefined)) {
              return { asked: true as const };
            }
            // The form takes Return on a question's highlighted first choice, then on Submit
            // answers; a Return the form has not drawn yet falls on the empty composer.
            if (performance.now() - pressed > 2_000) {
              session.keys("\r");
              pressed = performance.now();
            }
            return undefined;
          }
          const promptRow = rows.find((row) => row.line > after && exactUserText(row, prompt));
          if (promptRow === undefined || !turnEnded(rows, promptRow.line)) return undefined;
          const answer = rows
            .filter((row) => row.line > promptRow.line && row.type === "assistant")
            .flatMap((row) => blocks(fields(row.message).content))
            .flatMap((part) => (part.type === "text" ? [text(part.text)] : []))
            .join(" ");
          return { asked: false as const, answer };
        },
        300_000,
        signal
      );
      if (!outcome.asked) {
        throw new Error(
          `Claude Code offered no AskUserQuestion: asked ${JSON.stringify(prompt)}, it answered ${JSON.stringify(outcome.answer)}; Claude Code 2.1.310 decides the tool's offer by ${questionGate}`
        );
      }
    } catch (error) {
      signal.throwIfAborted();
      failures.set(
        operation,
        `${failureStatus(error)}; the terminal last drew: ${session.screen().replaceAll(/\s+/g, " ").slice(-400)}`
      );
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
    await terminal.stop();
  }
}
