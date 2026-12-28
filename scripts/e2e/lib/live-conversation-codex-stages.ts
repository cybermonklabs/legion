import { mkdtemp, readdir, readFile, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { isAgentStreamEventId } from "@legion/contracts";
import { type ConversationPage, withBrowser } from "./live-conversation-browser";
import {
  type Check,
  failureStatus,
  type Report,
  replaySize,
  windowReport,
} from "./live-conversation-check";
import { removeTaken } from "./live-conversation-codex-inbox";
import {
  judgeEarlier,
  judgeLive,
  type StageFacts,
  stageOperations,
  stepSixCases,
} from "./live-conversation-codex-stage-cases";
import { nextPlugin } from "./live-conversation-codex-stage-install";
import { deliverPair, isPairOperation } from "./live-conversation-codex-stage-pairs";
import {
  codexThread,
  type ServedCodexStack,
  stepSix,
} from "./live-conversation-codex-stage-thread";
import { fields, readObject, text } from "./live-conversation-runtime";

async function codexStages(
  view: ConversationPage,
  stack: ServedCodexStack,
  evidence: string
): Promise<Report[]> {
  const { signal } = view;
  const reports: Report[] = [];
  const thread = await codexThread(stack, view, evidence);
  const { journal, log, putIn, queue, card, type, send, lines, end } = thread;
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

  const facts: StageFacts = {};
  await view.open(stack.thread);
  await operation(stageOperations.main, async () => {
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
    const queuedDir = join(thread.stateDir, "turns", `${encodeURIComponent(stack.thread)}.queued`);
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
  await operation(stageOperations.main1, async () => {
    facts.main1 = await deliverPair(thread, "MAIN-1", reports);
  });
  await operation(stageOperations.main2, async () => {
    facts.main2 = await deliverPair(thread, "MAIN-2", reports);
  });
  await operation("main's plugin: the second pair's taken files removed", async () => {
    const second = facts.main2;
    if (second === undefined) throw new Error("the second pair names no deliveries");
    const moved = await removeTaken(
      thread.inbox,
      { card: second.card.id, message: second.message.stored.id },
      join(evidence, "removed-taken-main")
    );
    await log("removed taken", { pair: "MAIN-2", moved });
  });
  await operation("main's rows", () => snapshot("s1-live"));
  await operation("move to #6995's plugin", () => nextPlugin(thread, "#6995", 1));
  await operation(stageOperations.p2, async () => {
    const [, handRun] = await putIn("#6995's hand-run line", () =>
      queue("SO6 P2 hand-run queue. Do not call a tool. Reply only ACK-P2Q.")
    );
    const [cardId, cardAt] = await putIn("#6995's card", () =>
      card("SO6 P2 card put in while idle. Do not call a tool. Reply only ACK-P2C.")
    );
    facts.p2 = { handRun, card: { id: cardId, offset: cardAt } };
    await log("p2 sent", { files: await readdir(join(thread.inbox, "sent")).catch(() => []) });
  });
  await operation("#6995's rows", () => snapshot("s2-live"));
  view.clearCapture();
  await operation("move to the head's plugin", () => nextPlugin(thread, "head", 2));
  await operation(stageOperations.headPair, async () => {
    const pair = await deliverPair(thread, "HEAD", reports);
    facts.headPair = pair;
    const moved = await removeTaken(
      thread.inbox,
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
  await operation(stageOperations.head, async () => {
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
  await operation(stageOperations.same, async () => {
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
    cases = stepSixCases(facts, await lines(), reports);
  });
  await operation("each line's sender, live and after a reload", async () => {
    reports.push(...(await judgeLive(view, journal, cases)));
  });
  await operation("padding past one replay", async () => {
    const floor = await end();
    await type(
      "SO6 PADDING. Run the shell command `seq 1 1500` 110 times, each time as its own separate exec_command call with max_output_tokens set to 1; you may put several calls in one response, but never combine two runs into one command. Use no other tool. After all 110 runs, reply only DONE."
    );
    await thread.idleAfter("the padding prompt", floor, 1_500_000);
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
  await operation("each line's sender in the earlier turns", async () => {
    await view.open(stack.thread);
    reports.push(...(await judgeEarlier(view, journal, cases)));
  });
  reports.push(windowReport(stepSix, thread.rollout, await journal.read()));
  return reports;
}

const PAIR_DELIVERIES = 6;

export function stagesDriven(reports: readonly Report[]): boolean {
  const pairs = reports.filter(({ operation }) => isPairOperation(operation));
  return (
    pairs.length === PAIR_DELIVERIES && reports.every((report) => report.failures.length === 0)
  );
}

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
