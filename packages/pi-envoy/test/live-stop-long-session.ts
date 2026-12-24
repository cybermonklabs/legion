import { open, readdir, readFile, rm, writeFile } from "node:fs/promises";
import { join } from "node:path";
import {
  AGENT_STREAM_INTERRUPT_ANSWER_MS,
  AGENT_STREAM_INTERRUPT_LATE_ANSWER_MS,
  type AgentStreamTurnFrame,
} from "@legion/contracts";
import { SESSION_ANSWERS_MARKER } from "@legion/envoy-client/session-answers";
import {
  call,
  newestMessage,
  ownMessages,
  type Request,
  spawnInteractive,
} from "@legion/pi-shared/test/omp-harness";
import type { TemporaryDirectoryMaker } from "@legion/test-fixtures/temporary-directories";
import { settled, span } from "@legion/test-fixtures/wait";
import { z } from "zod";
import { AssistantEntry, liveStopFixture, stopped, UserEntry } from "./live-stop-omp-fixture";
import { STORED_HISTORY_END, writeLongSession } from "./long-session";
import { loopTimerExtension, overlaps } from "./loop-timer";

export interface LongSessionWindows {
  readonly sendWindowMs: number;
  readonly sendIntervalMs: number;
  readonly stopWatchMs: number;
  readonly fillToMinSends: boolean;
}

export const SHORT_WINDOWS: LongSessionWindows = {
  sendWindowMs: 2_000,
  sendIntervalMs: 25,
  stopWatchMs: 2_000,
  fillToMinSends: true,
};

export const FULL_WINDOWS: LongSessionWindows = {
  sendWindowMs: 90_000,
  sendIntervalMs: 4_000,
  stopWatchMs: 10_000,
  fillToMinSends: false,
};

export interface LongSessionCase {
  readonly skip: boolean;
  readonly close: () => Promise<void>;
  readonly failures: (windows: LongSessionWindows) => Promise<string[]>;
}

const STOP_LIMIT_MS = 2_000;

const LONG_BLOCK_MS = 1_000;

const LoopBlock = z.object({ at: z.number(), ms: z.number() });

const TURN_END_MS = 400;

const LONG_SESSION_STEPS = 52_606;

const MIN_SENDS = 20;

async function newestEntries(sessions: string): Promise<unknown[]> {
  const newest = (await readdir(sessions))
    .filter((name) => name.endsWith(".jsonl"))
    .sort()
    .at(-1);
  if (newest === undefined) throw new Error(`no transcript under ${sessions}`);
  const file = await open(join(sessions, newest), "r");
  try {
    const { size } = await file.stat();
    const length = Math.min(size, 1 << 20);
    const tail = Buffer.alloc(length);
    await file.read(tail, 0, length, size - length);
    const lines = tail.toString("utf8").split("\n");
    if (length < size) lines.shift();
    return lines.filter((line) => line !== "").map((line) => JSON.parse(line));
  } finally {
    await file.close();
  }
}

function runningTurn(frames: readonly AgentStreamTurnFrame[]): string | undefined {
  const newest = frames.at(-1);
  return newest?.running === true && newest.stoppable ? newest.turnId : undefined;
}

export function longSessionCase(extensionDirectory: TemporaryDirectoryMaker): LongSessionCase {
  const { cleanup, close, openSession, skip } = liveStopFixture(extensionDirectory);

  async function startLongSession(storedSteps: number, extensions: readonly string[] = []) {
    return await openSession(extensions, {
      profile: ["display:", "  collapseCompacted: false"],
      listsSends: true,
      start(binary, host, failed) {
        const resumed = writeLongSession(host.sessions, host.workspace, storedSteps);
        const terminal = spawnInteractive(
          binary,
          { ...host, args: ["--resume", resumed] },
          cleanup
        );
        let stopping = false;
        cleanup.push(async () => {
          stopping = true;
        });
        void terminal.exited.then((code) => {
          if (stopping) return;
          failed(
            new Error(
              `omp exited with ${code}; its screen ended:\n${terminal.screen().split("\n").slice(-20).join("\n")}`
            )
          );
        });
        return terminal;
      },
    });
  }

  async function failures({
    sendWindowMs,
    sendIntervalMs,
    stopWatchMs,
    fillToMinSends,
  }: LongSessionWindows): Promise<string[]> {
    const timerDirectory = extensionDirectory();
    const blocksFile = join(timerDirectory, "loop-blocks.jsonl");
    const loopTimer = join(timerDirectory, "loop-timer.ts");
    await writeFile(
      loopTimer,
      loopTimerExtension(join(import.meta.dir, "loop-timer.ts"), blocksFile)
    );
    const startedAt = performance.now();
    const session = await startLongSession(LONG_SESSION_STEPS, [loopTimer]);
    const readyAt = performance.now();
    console.error(`tester-timing startLongSession=${Math.round(readyAt - startedAt)}ms`);
    const changes: string[] = [];
    let polling = true;
    let factAt = 0;
    const poller = (async () => {
      let last = "";
      while (polling) {
        const now = session.host.screen();
        if (now !== last) {
          const rows = now.split("\n");
          const endRow = rows.findIndex((line) => line.includes(STORED_HISTORY_END));
          const nonEmpty = rows.filter((line) => line.trim() !== "").length;
          changes.push(`+${Math.round(performance.now() - readyAt)}ms rows=${rows.length} nonEmpty=${nonEmpty} endRow=${endRow} fact=${factAt === 0 ? "no" : "yes"}`);
          last = now;
        }
        await Bun.sleep(10);
      }
    })();
    await session.observe("the terminal's draw of the stored history to reach its end", () =>
      session.host.screen().includes(STORED_HISTORY_END)
    );
    factAt = performance.now();
    const atFact = session.host.screen().split("\n");
    const endAt = atFact.findIndex((line) => line.includes(STORED_HISTORY_END));
    console.error(`tester-draw fact at +${Math.round(factAt - readyAt)}ms after ready; rows=${atFact.length}; endRow=${endAt}`);
    console.error(`tester-draw rows after the end at the fact: ${JSON.stringify(atFact.slice(endAt).map((line) => line.slice(0, 90)))}`);
    await Bun.sleep(3000);
    polling = false;
    await poller;
    const after = session.host.screen().split("\n");
    console.error(`tester-draw rows after the end 3 s later: ${JSON.stringify(after.slice(after.findIndex((line) => line.includes(STORED_HISTORY_END))).map((line) => line.slice(0, 90)))}`);
    console.error(`tester-draw changes (${changes.length}): ${changes.join(" | ")}`);
    const sends: { readonly body: string; readonly id: Promise<string> }[] = [];
    const sendNow = (body: string) => {
      const id = session.send(body);
      id.catch(() => undefined);
      sends.push({ body, id });
    };
    const read = [{ type: "text", text: "Read." }] as const;

    const background = join(session.root, "background-job");
    await writeFile(background, "");
    await session.card("The nightly build finished; check its result.");
    const opening = await session.nextModel("the request of the turn the card opens");
    const cardTurn = await session.observe("the card's running turn", () =>
      runningTurn(session.frames)
    );
    const cardFrame = session.frames.length - 1;
    const cardTurnEnded = () =>
      session.frames
        .slice(cardFrame + 1)
        .some((frame) => !frame.running || frame.turnId !== cardTurn);
    sendNow("A Send while the card's turn runs.");
    opening.reply([
      call("bash", { command: `while [ -e '${background}' ]; do sleep 1; done`, async: true }),
    ]);
    sendNow("A Send while the background job starts.");
    const inTurn = [...sends];
    const turnRequests: Request[] = [opening.request];
    let request = await session.nextModel("the request after the background job started");
    let lastResponse: number;
    for (;;) {
      turnRequests.push(request.request);
      const ids = await settled("the turn's Sends", Promise.all(inTurn.map(({ id }) => id)));
      await session.observe("the session's accept of each Send of the turn", () =>
        ids.every((id) => session.accepted.has(id))
      );
      const carried = inTurn.every(({ body }) =>
        turnRequests.some((turnRequest) =>
          ownMessages(turnRequest.body).some((message) => {
            const text = JSON.stringify(message);
            return text.includes(body) && !text.includes(SESSION_ANSWERS_MARKER);
          })
        )
      );
      if (carried) session.answerModels(() => read);
      lastResponse = performance.now();
      request.reply([{ type: "text", text: "The job runs in the background; I will report." }]);
      if (carried) break;
      request = await session.nextModel("the request that holds the turn's steered Sends");
    }
    const turnEnd = lastResponse;
    await session.observe(
      "the card's turn to end",
      () => cardTurnEnded() || performance.now() - turnEnd >= TURN_END_MS
    );
    for (let count = 1; count <= 4; count++) {
      if (count > 1) {
        await span(500, "a person's Sends in the 2 s after a turn's last model response");
      }
      sendNow(`A Send after the card's turn, number ${count}.`);
    }
    for (
      let count = 1;
      performance.now() < turnEnd + sendWindowMs ||
      (fillToMinSends && sends.length < MIN_SENDS - 1);
      count++
    ) {
      await span(sendIntervalMs, "a person's next Send while the background job runs");
      sendNow(`A Send while the background job runs, number ${count}.`);
    }

    const opener = "Run the check, then answer at length.";
    const done = "check-done";
    const partial = "This is only the beginning of the answer.";
    session.answerModels((modelRequest) => {
      const newest = newestMessage(modelRequest.body);
      if (newest.includes(done)) return { stream: partial };
      return newest.includes(opener) ? "case" : read;
    });
    const windowIds = await settled("the Sends' frames", Promise.all(sends.map(({ id }) => id)));
    const newestSend = windowIds.at(-1);
    await session.observe("the host to settle after the Sends", async () => {
      if (session.frames.at(-1)?.running !== false) return false;
      const taken = (await newestEntries(session.sessions)).some(
        (entry) => UserEntry.safeParse(entry).data?.message.tag === newestSend
      );
      return taken && session.frames.at(-1)?.running === false;
    });
    await session.card(opener);
    const check = await session.nextModel("the request of the turn the Stop ends");
    const stoppedTurn = await session.observe("the turn's running frame", () =>
      runningTurn(session.frames)
    );
    const started = join(session.root, "check-started");
    const hold = join(session.root, "check-hold");
    await writeFile(hold, "");
    check.reply([
      call("bash", {
        command: `touch '${started}'; while [ -e '${hold}' ]; do sleep 0.05; done; echo ${done}`,
      }),
    ]);
    await session.observe("the check to start", async () => await Bun.file(started).exists());
    const modelRequests = () =>
      session.requests.filter((request) => request.path === "/anthropic/v1/messages").length;
    const requestsBefore = modelRequests();
    await rm(hold);
    await session.observe(
      "the request after the check, whose model streams",
      () => modelRequests() > requestsBefore
    );
    await span(50, "the stream's first part reaches the host before the Stop does");
    const pressed = performance.now();
    const pressedAt = Date.now();
    const stop = session
      .interrupt(
        stoppedTurn,
        AGENT_STREAM_INTERRUPT_ANSWER_MS + AGENT_STREAM_INTERRUPT_LATE_ANSWER_MS
      )
      .then(
        (answer) => ({ answer, ms: performance.now() - pressed }),
        (error: unknown) => ({ error, ms: performance.now() - pressed })
      );
    await span(1_000, "a person's Send 1 s after the Stop");
    sendNow("A Send one second after the Stop.");
    const stopOutcome = await settled("the Stop's answer", stop);
    const ids = await settled("every Send's frame", Promise.all(sends.map(({ id }) => id)));
    await session.observe("the session's accept of every Send", () =>
      ids.every((id) => session.accepted.has(id))
    );
    await session.observe("the host to settle after the Stop", () => !runningTurn(session.frames));
    const windowEnd = Date.now() + stopWatchMs;
    const blocks = await session.observe(
      "the loop timer to run past the observation window after the stopped turn's end",
      async () => {
        const logged = (await readFile(blocksFile, "utf8").catch(() => ""))
          .split("\n")
          .filter((line) => line !== "")
          .map((line) => LoopBlock.parse(JSON.parse(line)));
        return logged.some((block) => block.at > windowEnd) ? logged : undefined;
      }
    );
    const longAfterStop = blocks.filter(
      (block) => block.ms >= LONG_BLOCK_MS && overlaps(block, pressedAt, windowEnd)
    );
    const aborted = (await newestEntries(session.sessions)).some(
      (entry) => AssistantEntry.safeParse(entry).data?.message.stopReason === "aborted"
    );

    const waits = ids.map(
      (id) => (session.accepted.get(id) ?? Number.NaN) - (session.sentAt.get(id) ?? Number.NaN)
    );
    const ordered = waits.toSorted((a, b) => a - b);
    const p90 = ordered[Math.ceil(ordered.length * 0.9) - 1] ?? Number.NaN;
    const longest = ordered.at(-1) ?? Number.NaN;
    const afterTurn = ids.filter((id) => {
      const at = session.sentAt.get(id) ?? Number.NaN;
      return at >= turnEnd && at <= turnEnd + 2_000;
    }).length;
    const lastSend = Math.max(...ids.map((id) => session.sentAt.get(id) ?? Number.NaN));
    const found: string[] = [];
    if (turnRequests.length < 2) {
      found.push(`the card's turn made ${turnRequests.length} model request`);
    }
    if (!cardTurnEnded()) found.push("the card's turn did not end");
    if (ids.length < MIN_SENDS) found.push(`${ids.length} Sends went, not ${MIN_SENDS}`);
    if (afterTurn < 3) {
      found.push(`${afterTurn} Sends went in the 2 s after the turn's last response, not 3`);
    }
    if (!(lastSend >= turnEnd + sendWindowMs)) {
      found.push(
        `the last Send went ${Math.round(lastSend - turnEnd)} ms after the turn, not ${sendWindowMs}`
      );
    }
    if (!(p90 <= 1_000)) {
      found.push(`the Sends' 90th percentile wait was ${Math.round(p90)} ms`);
    }
    if (!(longest < 3_000)) found.push(`a Send waited ${Math.round(longest)} ms`);
    if ("error" in stopOutcome) {
      found.push(`the Stop had no answer in ${Math.round(stopOutcome.ms)} ms`);
    } else {
      if (!Bun.deepEquals(stopOutcome.answer, stopped)) {
        found.push(`the Stop's answer was ${JSON.stringify(stopOutcome.answer)}`);
      }
      if (!(stopOutcome.ms <= STOP_LIMIT_MS)) {
        found.push(`the Stop's answer came after ${Math.round(stopOutcome.ms)} ms`);
      }
    }
    if (!aborted) found.push("the session file holds no aborted reply");
    for (const block of longAfterStop) {
      found.push(
        `the session's event loop blocked ${block.ms} ms, ${block.at - pressedAt} ms after the Stop`
      );
    }
    return found;
  }

  return { close, failures, skip };
}
