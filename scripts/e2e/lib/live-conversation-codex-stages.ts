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
  // The head's host replays the whole thread once it starts, and the live view draws the thread
  // from that replay: the frames the earlier plugins published, under ids of their own, are none
  // of the head's, and a person's message among them would stand beside the head's frame of it.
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
    // Each call's output enters the model's next prompt, so max_output_tokens at 1 keeps the 110
    // calls far under the window.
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
  // Every line the step names is older than the replay now, so a view opened anew must draw none
  // of them from its opening replay, and each from the pages "Load earlier turns" reads.
  await operation("each line's sender in the earlier turns", async () => {
    await view.open(stack.thread);
    reports.push(...(await judgeEarlier(view, journal, cases)));
  });
  // A turn the model refused for its window leaves every line after it unproved.
  reports.push(windowReport(stepSix, thread.rollout, await journal.read()));
  return reports;
}

/** The deliveries of step 6's three pairs, a card and a person's message each. */
const PAIR_DELIVERIES = 6;

/**
 * Whether `reports` drove step 6: one report for each delivery of its three pairs, found by the
 * pair's operation, since a sender case of a hook context ends its kind in the same words as a
 * delivery's report does, and no report with a failure.
 */
export function stagesDriven(reports: readonly Report[]): boolean {
  const pairs = reports.filter(({ operation }) => isPairOperation(operation));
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
