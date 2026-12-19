import { existsSync } from "node:fs";
import { appendFile, mkdtemp, readdir, readFile, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { setTimeout as sleep } from "node:timers/promises";
import { isAgentStreamEventId } from "@legion/contracts";
import { type ConversationPage, withBrowser } from "./live-conversation-browser";
import { failureStatus, type Report, replaySize } from "./live-conversation-check";
import {
  heldCommand,
  holdForOneHook,
  type OneHook,
  removeTaken,
} from "./live-conversation-hook-hold";
import { type Fields, fields, readObject, text, waitFor } from "./live-conversation-runtime";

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
type RolloutLine = { offset: number; row: Fields };

/**
 * Why hook context `context` of step 6 fails, from its hold (`holdForOneHook`): only `one context`
 * lets the step go on; `split` is the defect, and `not reached` proves nothing, so both fail it,
 * the latter with every attempt's timings.
 */
export function holdProblems(context: number, found: OneHook): string[] {
  if (found.verdict === "one context") return [];
  if (found.verdict === "split") {
    return [
      `hook context ${context}: the hook carried ${found.carried} and took ${found.took} of the card and the person's message, not both in one context`,
    ];
  }
  const timings = found.attempts.map(
    ({ gate, card, message, returned }) =>
      `${gate}: the card reached the inbox at ${card.arrived ?? "never"} ms, the message at ${message.arrived ?? "never"} ms, a call returned at ${returned ?? "none"} ms`
  );
  return [
    `hook context ${context}: no attempt had both deliveries waiting before its call returned (${timings.join("; ")})`,
  ];
}

/**
 * c-sender-origin step 6 on `stack`: one native Codex thread, with one state directory, on the
 * three plugins the stack installs in turn. On `main`'s: an agent's card, a hand-run `codex queue`
 * of words W and, once that line's turn ended, a person's Dispatch message of W; then two hook
 * contexts that each carry an agent's card and a person's message (`holdForOneHook`), and the
 * second context's `taken/` files removed (`removeTaken`). On #6995's: a hand-run `codex queue`
 * and a card put in while idle. On the head's: a typed message, a hand-run `codex queue`, a card,
 * a person's message, and that message's words hand-run before and after it within 30 s; then
 * padding past one replay. Each stage's rows are kept for the reading, live, after a reload and
 * from "Load earlier turns" back to the session's start; the hold's verdicts (`holdProblems`) and
 * each operation are judged here.
 */
async function codexStages(
  view: ConversationPage,
  stack: ServedCodexStack,
  evidence: string
): Promise<Report[]> {
  const { signal } = view;
  const phase = "c-sender-origin step 6";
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
      reports.push({ baseline: "shown", failures: [status], kind: name, operation: name, phase });
    }
  };
  const rollouts = await Array.fromAsync(
    new Bun.Glob(`**/*${stack.thread}.jsonl`).scan({ cwd: join(codexHome, "sessions") })
  );
  const [found] = rollouts;
  if (found === undefined || rollouts.length !== 1) {
    throw new Error(`${codexHome} holds ${rollouts.length} rollouts of thread ${stack.thread}`);
  }
  const rollout = join(codexHome, "sessions", found);
  const [state] = (await readdir(join(codexHome, "plugins/data"))).filter((name) =>
    name.startsWith("codex-envoy-")
  );
  if (state === undefined) throw new Error(`${codexHome} holds no codex-envoy state directory`);
  const stateDir = join(codexHome, "plugins/data", state);
  const inbox = join(stateDir, "codex-inbox", encodeURIComponent(stack.thread));
  const lines = async (): Promise<RolloutLine[]> => {
    const out: RolloutLine[] = [];
    let offset = 0;
    for (const raw of (await readFile(rollout, "utf8")).split(/(?<=\n)/)) {
      if (raw.endsWith("\n")) out.push({ offset, row: readObject(raw) });
      offset += Buffer.byteLength(raw);
    }
    return out;
  };
  const payloadType = ({ row }: RolloutLine) => text(fields(row.payload).type);
  const userLines = async (marker: string) =>
    (await lines()).filter((line) => {
      const item = fields(fields(line.row.payload).item);
      return (
        line.row.type === "event_msg" &&
        payloadType(line) === "item_completed" &&
        item.type === "UserMessage" &&
        JSON.stringify(item).includes(marker)
      );
    });
  const turnEvents = ["task_started", "task_complete", "turn_aborted"];
  // No turn runs: the rollout's last turn event is no start.
  const idle = async () => {
    const last = (await lines()).filter((line) => turnEvents.includes(payloadType(line))).at(-1);
    return last === undefined || payloadType(last) !== "task_started";
  };
  /** The `count`th UserMessage of `marker`, once a turn after it ended and none runs. */
  const idleAfter = (marker: string, count = 1, ms = 240_000) =>
    waitFor(
      `the turn after ${marker} #${count} to end`,
      async () => {
        const line = (await userLines(marker))[count - 1];
        if (line === undefined) return undefined;
        const ended = (await lines()).some(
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
        source_session: "live-delivery-tester",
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
    await run([...stack.tmux, "send-keys", "-t", "codex", "-l", words]);
    await sleep(800, undefined, { signal });
    await run([...stack.tmux, "send-keys", "-t", "codex", "Enter"]);
    await log("typed", { words });
  };
  const send = async (words: string) => {
    const stored = await view.send(words, "history", { mode: "steer" });
    await view.endSendWatch();
    await log("send", { words, id: stored.id });
    return stored.id;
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
  // lib/session-delivery-codex.sh).
  const nextPlugin = async (label: string) => {
    for (const file of ["codex-next", "codex-resume"]) {
      await writeFile(join(stack.work, file), "");
      await waitFor(
        `the stack to take ${file}`,
        async () => (existsSync(join(stack.work, file)) ? undefined : true),
        600_000,
        signal
      );
    }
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
  // One hook context: each attempt's held call starts a turn of its own once none runs.
  const contexts: OneHook[] = [];
  const hookContext = async (number: number) => {
    let attempt = 0;
    const words = (what: string) => `SO6 CTX-${number}-${attempt} ${what}. No reply needed.`;
    const held = await holdForOneHook({
      inbox,
      rollout,
      gates: evidence,
      hold: async (gate) => {
        attempt++;
        await whenIdle();
        await type(
          `SO6 HOLD-${number}-${attempt}. Run this shell command as one exec_command call with yield_time_ms 30000 and run no other tool: ${heldCommand(gate)} Then reply only ACK-HOLD.`
        );
      },
      deliver: { card: () => card(words("card")), message: () => send(words("person message")) },
      note: (tried) => {
        void log("hold attempt", { context: number, ...tried });
      },
      signal,
    });
    contexts.push(held);
    await log("hook context", { context: number, held });
    const failures = holdProblems(number, held);
    reports.push({
      baseline: "shown",
      evidence: { hold: held },
      failures,
      kind: `hook context ${number}`,
      operation: "hold an agent's card and a person's message for one hook",
      phase,
      ...(failures.length === 0 && { verdict: "shown" as const }),
    });
    await whenIdle();
  };

  await view.open(stack.thread);
  await operation("main's plugin: an agent's card, then words W hand-run and sent", async () => {
    await card("SO6 main card A. Do not call a tool. Reply only ACK-A.");
    await idleAfter("SO6 main card A");
    const w = "SO6 words W. Do not call a tool. Reply only ACK-W.";
    await queue(w);
    const handRun = await idleAfter("SO6 words W", 1);
    const person = await send(w);
    const sent = await idleAfter("SO6 words W", 2);
    const queuedDir = join(stateDir, "turns", `${encodeURIComponent(stack.thread)}.queued`);
    const queued = await Promise.all(
      (await readdir(queuedDir)).map(async (name) =>
        readObject(await readFile(join(queuedDir, name), "utf8"))
      )
    );
    await log("main W", {
      handRunOffset: handRun.offset,
      personOffset: sent.offset,
      person,
      afterBytes: queued.map((record) => record.afterByte ?? null),
      queued,
    });
  });
  await operation("main's plugin: the first hook context", () => hookContext(1));
  await operation("main's plugin: the second hook context", () => hookContext(2));
  await operation("main's plugin: the second context's taken files removed", async () => {
    const second = contexts[1];
    const reached = second?.verdict === "not reached" ? undefined : second?.attempts.at(-1);
    if (reached === undefined)
      throw new Error("no reached attempt names the second context's files");
    const moved = await removeTaken(
      inbox,
      { card: reached.card.id, message: reached.message.id },
      join(evidence, "removed-taken")
    );
    await log("removed taken", { moved });
  });
  await operation("main's rows", () => snapshot("s1-live"));
  await operation("move to #6995's plugin", () => nextPlugin("#6995"));
  await operation("#6995's plugin: a hand-run line, and a card put in while idle", async () => {
    await queue("SO6 P2 hand-run queue. Do not call a tool. Reply only ACK-P2Q.");
    await idleAfter("SO6 P2 hand-run");
    await card("SO6 P2 card put in while idle. Do not call a tool. Reply only ACK-P2C.");
    await idleAfter("SO6 P2 card put in");
    await log("p2 sent", { files: await readdir(join(inbox, "sent")).catch(() => []) });
  });
  await operation("#6995's rows", () => snapshot("s2-live"));
  await operation("move to the head's plugin", () => nextPlugin("head"));
  await operation("the head's plugin: typed, hand-run, card and person's message", async () => {
    await type("SO6 H typed line. Do not call a tool. Reply only ACK-HT.");
    await idleAfter("SO6 H typed line");
    await queue("SO6 H hand-run queue. Do not call a tool. Reply only ACK-HQ.");
    await idleAfter("SO6 H hand-run");
    await card("SO6 H card. Do not call a tool. Reply only ACK-HC.");
    await idleAfter("SO6 H card");
    await send("SO6 H person message. Do not call a tool. Reply only ACK-HP.");
    await idleAfter("SO6 H person message");
  });
  await operation("the head's plugin: a person's words hand-run before and after it", async () => {
    const same = "SO6 SAME X. Do not call a tool. Reply only OK.";
    await queue(same);
    await idleAfter("SO6 SAME X", 1);
    await send(same);
    await idleAfter("SO6 SAME X", 2);
    await queue(same);
    await idleAfter("SO6 SAME X", 3);
    const written = (await userLines("SO6 SAME X")).map(({ offset, row }) => ({
      offset,
      at: Date.parse(text(row.timestamp)),
    }));
    await log("same words", { written });
    const [before, person, after] = written;
    if (
      before === undefined ||
      person === undefined ||
      after === undefined ||
      !(person.at - before.at <= 30_000 && after.at - person.at <= 30_000)
    ) {
      throw new Error("the hand-run lines were not each within 30 s of the person's message");
    }
  });
  await operation("the head's rows", () => snapshot("s3-live"));
  await operation("padding past one replay", async () => {
    await type(
      "SO6 PADDING. Run the shell command `seq 1 1500` 110 times, each time as its own separate exec_command call; you may put several calls in one response, but never combine two runs into one command. Use no other tool. After all 110 runs, reply only DONE."
    );
    await idleAfter("SO6 PADDING", 1, 1_500_000);
  });
  await operation("the rows live after the padding", () => snapshot("s4-live"));
  await operation("the rows after a reload, and their replay", async () => {
    await view.reload();
    await snapshot("s5-reload");
    const { messages, bytes } = replaySize(view.frames);
    if (messages <= 200 && bytes <= 512 * 1024) {
      throw new Error(
        `the replay holds ${messages} messages and ${bytes} bytes, within one replay`
      );
    }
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
  return reports;
}

/**
 * The `--codex-stages` mode of `live-conversation.ts`: c-sender-origin step 6 on the served
 * `stack` (`codexStages`), with one Chromium page, its trace and the step's evidence in a fresh
 * directory under `scratch`. Answers the exit status: 0 where both hook contexts carried both
 * deliveries, every operation passed and the page logged no error, 2 otherwise.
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
  const valid =
    failures.length === 0 &&
    errors.length === 0 &&
    reports.filter(({ kind }) => kind.startsWith("hook context")).length === 2 &&
    reports.every((report) => report.failures.length === 0);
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
