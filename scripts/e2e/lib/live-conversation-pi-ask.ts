// c-old-clients step 1's interactive Oh My Pi `ask` (`--pi-ask`): in an interactive Oh My Pi on
// `main`'s pi-envoy, with its built-in tools, the agent calls `ask` with a form, and both views are
// read while the form stays open; the session also holds a call that fails. The stack's Oh My Pi
// session runs in RPC mode, not in a terminal, so the scenario starts its own (`startPiTerminal`).
// Beside `main`'s view, `checkPhase` judges the head's view of each phase against `main`'s; the
// head's page is also read for what the card read does not hold: the open ask's question notice,
// and each call's state.
import { randomUUID } from "node:crypto";
import type { ConversationPage, FormQuestion } from "./live-conversation-browser";
import {
  type Check,
  checkPhase,
  type Failure,
  failureStatus,
  type Report,
  windowReport,
} from "./live-conversation-check";
import { servedModelProvider } from "./live-conversation-native-terminal";
import { type PiTerminal, startPiTerminal } from "./live-conversation-pi-terminal";
import { PAGE_ROWS } from "./live-conversation-reference";
import {
  blocks,
  type Fields,
  fields,
  type Journal,
  type TranscriptRow,
  text,
  WaitTimeout,
  waitFor,
} from "./live-conversation-runtime";
import { assistant, bashCall, bashResult, tools } from "./live-conversation-scenarios";
import {
  type InputBounds,
  type PiTerminalInputs,
  reached,
  terminalEvidence,
  turnEnded,
  turnOver,
} from "./live-conversation-terminal-cases";

const phase = "Oh My Pi terminal ask, main's plugin";

/** The phases whose cases `checkPhase` judges: while the ask's form is open, and once the person
 *  answered it. */
export const piAskPhases = {
  open: `${phase}, form open`,
  answered: `${phase}, form answered`,
} as const;

const bounds: InputBounds = { reach: 60_000, turn: 300_000, interrupt: 30_000 };

/** How long a reading of the head's page waits for the page to draw what it judges. */
const pageBound = 30_000;

/** Oh My Pi's `ask` call on `row` whose arguments name `marker`: its part, or undefined. */
function askPart(row: TranscriptRow, marker: string): Fields | undefined {
  if (row.type !== "message" || fields(row.message).role !== "assistant") return undefined;
  return blocks(fields(row.message).content).find(
    (part) =>
      part.type === "toolCall" &&
      part.name === "ask" &&
      JSON.stringify(fields(part.arguments)).includes(marker)
  );
}

/** The cases of the `ask` call whose arguments name `marker`, of each of `kinds`, as `operation`
 *  makes them: the call's card, titled as the session's record titles it, and the result's card,
 *  with its words. */
function askCases(
  operation: string,
  marker: string,
  kinds: readonly ("call" | "result")[]
): Check[] {
  const selectCall = (rows: TranscriptRow[]) =>
    rows.find((row) => askPart(row, marker) !== undefined);
  return kinds.map((kind) => ({
    baseline: "shown",
    kind: `ask ${kind}`,
    operation,
    select: (rows) => {
      const call = selectCall(rows);
      if (call === undefined || kind === "call") return call;
      const id = text(askPart(call, marker)?.id);
      return rows.find((row) => row.line > call.line && bashResult(row, "pi", id));
    },
    testId: assistant,
    tool: (row, rows) => {
      const call = kind === "call" ? row : selectCall(rows);
      const part = call === undefined ? undefined : askPart(call, marker);
      if (part === undefined) return undefined;
      const tool = {
        id: text(part.id),
        name: "ask",
        title: text(part.intent) || "ask",
        toolKind: "question" as const,
      };
      if (kind === "call") return { ...tool, kind };
      const { content } = fields(row.message);
      const output =
        typeof content === "string"
          ? content
          : blocks(content)
              .map((piece) => text(piece.text))
              .join("\n");
      return { ...tool, kind, output };
    },
  }));
}

/** A call's card on the head's page: its `data-status`, the state its body names, and its first
 *  words. */
type DrawnCard = { status: string | null; state: string | null; text: string };

/** What the head's page draws of the scenario's calls: each call's card, by its call's id, or
 *  null where it draws none; the words of each question notice; and the thread's last words. */
export type AskPage = {
  ask: DrawnCard | null;
  fail: DrawnCard | null;
  questions: string[];
  thread: string;
};

/**
 * Why the head's page does not draw the scenario's calls as the session holds them (`session`:
 * whether the failing call's result is an error, and whether the ask is answered): the failing
 * call drawn other than failed; while the ask is open (`askOpen`), no question notice that holds
 * every question and choice of `asked`, or the ask drawn completed or failed; once answered, the
 * ask drawn other than completed. A reading taken while the session does not hold what it reads
 * for fails too, as `unseen`: the session, not the page, failed it.
 */
export function askPageProblems(
  page: AskPage,
  session: { failed: boolean; answered: boolean },
  askOpen: boolean,
  asked: readonly FormQuestion[]
): Failure[] {
  const problems: Failure[] = [];
  const drawn = (text: string) => problems.push({ text });
  if (!session.failed) {
    problems.push({
      text: "the session holds no failed result of the failing bash call",
      class: "unseen",
    });
  }
  if (askOpen && session.answered) {
    problems.push({ text: "the ask's form was answered before this reading", class: "unseen" });
  }
  if (page.fail === null) drawn("the failing bash call has no card on the head's page");
  else if (page.fail.status !== "failed") {
    drawn(`the failing bash call is drawn ${page.fail.status}, not failed`);
  }
  if (page.ask === null) drawn("the ask call has no card on the head's page");
  else if (askOpen) {
    const words = asked.flatMap(({ question, choices }) => [question, ...choices]);
    if (!page.questions.some((notice) => words.every((word) => notice.includes(word)))) {
      drawn("no question notice on the head's page holds the open ask's questions and choices");
    }
    if (page.ask.status === "completed" || page.ask.status === "failed") {
      drawn(`the open ask is drawn ${page.ask.status}`);
    }
  } else if (page.ask.status !== "completed") {
    drawn(`the answered ask is drawn ${page.ask.status}, not completed`);
  }
  return problems;
}

/** The report of a reading of the head's page at `stage`, which failed on `problems`
 *  (`askPageProblems`) and read `read`, each failure's class kept for the verdict. */
export function askPageReport(
  stage: string,
  problems: readonly Failure[],
  read: Record<string, unknown>
): Report {
  const failureClasses = Object.fromEntries(
    problems.flatMap(({ text, class: of }) => (of === undefined ? [] : [[text, of] as const]))
  );
  return {
    baseline: "shown",
    evidence: read,
    failures: problems.map(({ text }) => text),
    ...(Object.keys(failureClasses).length > 0 && { failureClasses }),
    kind: `page reading, ${stage}`,
    operation: "read the head's page for the open ask's question notice and each call's state",
    phase,
    ...(problems.length === 0 && { verdict: "shown" as const }),
  };
}

/** The head's page as `AskPage` reads it, for the calls `failId` and `askId`. */
function readPage(
  view: ConversationPage,
  failId: string | undefined,
  askId: string | undefined
): Promise<AskPage> {
  return view.page.evaluate(
    ({ failId, askId }) => {
      const card = (id: string | undefined) => {
        if (id === undefined) return null;
        const found = document.querySelector(`[data-tool-call-id="${CSS.escape(id)}"]`);
        if (found === null) return null;
        return {
          status: found.getAttribute("data-status"),
          state: found.querySelector("[data-state]")?.getAttribute("data-state") ?? null,
          text: (found.textContent ?? "").slice(0, 1500),
        };
      };
      return {
        ask: card(askId),
        fail: card(failId),
        questions: [...document.querySelectorAll('[data-testid="agent-native-question"]')].map(
          (notice) => notice.textContent ?? ""
        ),
        thread: (document.querySelector('[data-testid="agent-thread"]')?.textContent ?? "").slice(
          -20000
        ),
      };
    },
    { askId, failId }
  );
}

/**
 * The scenario, on the head's view `view` beside `main`'s, in an interactive Oh My Pi started
 * from `inputs` on the served model (`servedModelProvider`) with its built-in tools: a bash call
 * that fails; then `ask` with a form of two questions, whose cases are read while the form stays
 * open, live and after a reload (`piAskPhases.open`); then the person answers the form at the
 * terminal, Return on each page's first choice, and the calls are read again
 * (`piAskPhases.answered`). The head's page is read after each phase and after the reload, each
 * reading waiting for the page to draw what it judges (`askPageProblems`), up to `pageBound`. The
 * terminal's screens and transcript are kept under `evidence`.
 */
export async function piAskScenario(
  view: ConversationPage,
  baseline: boolean,
  inputs: PiTerminalInputs,
  evidence: string
): Promise<Report[]> {
  const { signal } = view;
  const tag = randomUUID().slice(0, 8);
  const marker = `CONVERSATION-PI-ASK-${tag}`;
  const failures = new Map<string, string>();
  const all = (rows: TranscriptRow[]) => rows;
  const startOperation = "start the interactive Oh My Pi on main's plugin, and its hello";
  const startFailed = (error: unknown): Report[] => [
    {
      baseline: "shown",
      failures: [`native operation: ${failureStatus(error)}`],
      kind: "ask call",
      operation: startOperation,
      phase,
    },
  ];
  let terminal: PiTerminal;
  try {
    terminal = await startPiTerminal({
      ...inputs,
      provider: await servedModelProvider(process.env),
      signal,
      tools: true,
    });
  } catch (error) {
    signal.throwIfAborted();
    return startFailed(error);
  }
  const kept = terminalEvidence(evidence, terminal);
  let journal: Journal | undefined;
  try {
    let id: string;
    try {
      const hello = `CONVERSATION-PI-ASK-HELLO-${tag}: hello. Reply OK only and call no tool.`;
      await terminal.submit(hello);
      const opened = await terminal.session();
      journal = opened.journal;
      id = opened.id;
      const row = await reached(opened.journal, all, hello, 0, bounds, signal);
      await turnOver(terminal, opened.journal, all, row.line, bounds, signal);
    } catch (error) {
      signal.throwIfAborted();
      return startFailed(error);
    }
    const session = journal;
    await view.open(id);
    const attempt = async (operation: string, action: () => Promise<void>) => {
      try {
        await action();
      } catch (error) {
        signal.throwIfAborted();
        failures.set(operation, failureStatus(error));
      }
    };

    const failing = `printf CONVERSATION-PI-ASK-FAIL-${tag}; exit 3`;
    const failOperation = "a bash call that fails";
    await attempt(failOperation, async () => {
      const after = (await session.read()).length;
      const prompt = `Call the bash tool once with exactly this command: ${failing} Then reply DONE and call no other tool.`;
      await terminal.submit(prompt);
      const row = await reached(session, all, prompt, after, bounds, signal);
      await turnOver(terminal, session, all, row.line, bounds, signal);
      if (!(await session.read()).some((row) => bashCall(row, "pi", failing) !== "")) {
        throw new Error("The model made no bash call of the failing command");
      }
    });

    const asked: FormQuestion[] = [
      { question: `Which colour should ${marker} use?`, choices: ["Red", "Blue"] },
      { question: `Which size should ${marker} use?`, choices: ["Small", "Large"] },
    ];
    const askOperation = "the agent's ask with a form, which the person leaves open";
    let askRow: TranscriptRow | undefined;
    await attempt(askOperation, async () => {
      const [colour, size] = asked;
      const prompt = `Call the ask tool once with these two questions, each with its own choices: "${colour?.question}" with the choices "${colour?.choices.join('" and "')}"; then "${size?.question}" with the choices "${size?.choices.join('" and "')}". Call no other tool. Once I answer, reply only CONVERSATION-PI-ASK-DONE.`;
      await terminal.submit(prompt);
      askRow = await waitFor(
        "the ask call in the session's transcript",
        async () => (await session.read()).find((row) => askPart(row, marker) !== undefined),
        bounds.turn,
        signal
      );
      await kept.screen("form open");
    });
    const failCases = tools(failOperation, "pi", failing);
    const reports = await checkPhase({
      baseline,
      cases: [...failCases, ...askCases(askOperation, marker, ["call"])],
      journal: session,
      mode: "frame",
      phase: piAskPhases.open,
      scope: all,
      view,
    });

    const reading = async (stage: string, askOpen: boolean): Promise<Report> => {
      const read: Record<string, unknown> = { stage };
      let problems: Failure[] = [];
      try {
        await waitFor(
          `the head's page to draw the calls, ${stage}`,
          async () => {
            const rows = await session.read();
            const failRow = rows.find((row) => bashCall(row, "pi", failing) !== "");
            const failId = failRow === undefined ? undefined : bashCall(failRow, "pi", failing);
            const failResult =
              failId === undefined ? undefined : rows.find((row) => bashResult(row, "pi", failId));
            const failed = failResult !== undefined && fields(failResult.message).isError === true;
            const askId = askRow === undefined ? undefined : text(askPart(askRow, marker)?.id);
            const answered =
              askId !== undefined && rows.some((row) => bashResult(row, "pi", askId));
            const page = await readPage(view, failId, askId);
            const words = asked.flatMap(({ question, choices }) => [question, ...choices]);
            Object.assign(read, {
              failId,
              failedInSession: failed,
              askId,
              askAnswered: answered,
              read: page,
              questionWordsInThread: words.filter((word) => page.thread.includes(word)),
            });
            problems = askPageProblems(page, { failed, answered }, askOpen, asked);
            return problems.length === 0 ? true : undefined;
          },
          pageBound,
          signal
        );
      } catch (error) {
        if (!(error instanceof WaitTimeout)) {
          signal.throwIfAborted();
          problems.push({ text: `page reading: ${failureStatus(error)}` });
        }
      }
      return askPageReport(stage, problems, read);
    };
    reports.push(await reading("form open, as checked", true));
    await view.reload();
    reports.push(await reading("form open, after a reload", true));

    const answerOperation = "the person's answer to the ask form at the terminal";
    await attempt(answerOperation, async () => {
      if (askRow === undefined) throw new Error("No ask call to answer");
      const askId = text(askPart(askRow, marker)?.id);
      let last = "";
      let presses = 0;
      const result = await waitFor(
        "the ask call's result",
        async () => {
          const found = (await session.read()).find((row) => bashResult(row, "pi", askId));
          if (found !== undefined) return found;
          const screen = (await terminal.capture()).replaceAll(/\s+/g, " ");
          const onForm = asked.some(({ question }) => screen.includes(question.slice(0, 40)));
          if (onForm && screen !== last && presses < 8) {
            await kept.screen(`form page ${presses + 1}`);
            terminal.keys("\r");
            presses += 1;
            last = screen;
          }
          return undefined;
        },
        120_000,
        signal
      );
      await waitFor(
        "the turn of the ask to end",
        async () => (turnEnded(await session.read(), result.line) ? true : undefined),
        bounds.turn,
        signal
      );
    });
    reports.push(
      ...(await checkPhase({
        baseline,
        cases: [...failCases, ...askCases(answerOperation, marker, ["call", "result"])],
        journal: session,
        mode: "frame",
        phase: piAskPhases.answered,
        scope: all,
        view,
      })),
      await reading("form answered, as checked", false),
      windowReport(phase, `Oh My Pi terminal ${id}`, await session.read())
    );
    for (const report of reports) {
      const failed = failures.get(report.operation);
      if (failed === undefined) continue;
      report.failures.push(`native operation: ${failed}`);
      delete report.verdict;
    }
    return reports;
  } finally {
    try {
      await kept.screen("at stop");
      if (journal !== undefined) await kept.transcript(journal);
    } finally {
      await terminal.stop();
    }
  }
}

/**
 * Why `main`'s view of a `--pi-ask` run (`recorded`, the reports its phases recorded) cannot stand
 * as the drawing of the ask: it holds no case of the scenario's phases (`piAskPhases`), or a case
 * of them fails there. A head drawn as such a view draws proves nothing of the ask, so each reason
 * leaves the run invalid. The page's own report of those phases (`PAGE_ROWS`) is no case of the
 * ask, and `runVerdict` judges main's view of every other phase as it judges any run's.
 */
export function askMainViewFailures(
  recorded: readonly Pick<Report, "phase" | "kind" | "failures">[]
): string[] {
  const cases = recorded.filter(
    ({ phase, kind }) => Object.values<string>(piAskPhases).includes(phase) && kind !== PAGE_ROWS
  );
  if (cases.length === 0) {
    return [`main's view holds no case of ${phase}, so the run proves nothing of the ask`];
  }
  return cases.flatMap(({ phase, kind, failures }) =>
    failures.map((failure) => `main's view of the ask fails: ${phase} / ${kind}: ${failure}`)
  );
}
