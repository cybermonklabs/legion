import { expect, test } from "bun:test";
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
import { settled, span } from "@legion/test-fixtures/wait";
import { z } from "zod";
import {
  AssistantEntry,
  createLiveStopFixture,
  stopped,
  UserEntry,
} from "../test/live-stop-omp-fixture";
import { writeLongSession } from "../test/long-session";
import { loopTimerExtension, overlaps } from "../test/loop-timer";

const STOP_LIMIT_MS = 2_000;

const { cleanup, extensionDirectory, openSession, skip } = createLiveStopFixture();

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

async function startLongSession(storedSteps: number, extensions: readonly string[] = []) {
  return await openSession(extensions, {
    profile: ["display:", "  collapseCompacted: false"],
    listsSends: true,
    start(binary, host, failed) {
      const resumed = writeLongSession(host.sessions, host.workspace, storedSteps);
      const terminal = spawnInteractive(binary, { ...host, args: ["--resume", resumed] }, cleanup);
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

const LONG_BLOCK_MS = 1_000;

const LoopBlock = z.object({ at: z.number(), ms: z.number() });

const TURN_END_MS = 400;

const fullWindow = process.env.LEGION_LIVE_STOP_FULL_WINDOW === "1";
const LONG_SESSION_STEPS = fullWindow ? 52_606 : 26_303;
const SEND_WINDOW_MS = fullWindow ? 90_000 : 3_500;
const SEND_INTERVAL_MS = fullWindow ? 4_000 : 100;
const STOP_WATCH_MS = fullWindow ? 10_000 : 2_000;
const MIN_SENDS = 20;

function runningTurn(frames: readonly AgentStreamTurnFrame[]): string | undefined {
  const newest = frames.at(-1);
  return newest?.running === true && newest.stoppable ? newest.turnId : undefined;
}

test.skipIf(skip)(
  "in the terminal UI on a long session with compacted history shown inline, Sends are accepted within 1 s at the 90th percentile through a turn's end, and a Stop is answered within 2 s with no long block after it",
  async () => {
    const timerDirectory = extensionDirectory();
    const blocksFile = join(timerDirectory, "loop-blocks.jsonl");
    const loopTimer = join(timerDirectory, "loop-timer.ts");
    await writeFile(
      loopTimer,
      loopTimerExtension(join(import.meta.dir, "../test/loop-timer.ts"), blocksFile)
    );
    const session = await startLongSession(LONG_SESSION_STEPS, [loopTimer]);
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
      performance.now() < turnEnd + SEND_WINDOW_MS || (!fullWindow && sends.length < MIN_SENDS - 1);
      count++
    ) {
      await span(SEND_INTERVAL_MS, "a person's next Send while the background job runs");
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
    const windowEnd = Date.now() + STOP_WATCH_MS;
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
    const failures: string[] = [];
    if (turnRequests.length < 2) {
      failures.push(`the card's turn made ${turnRequests.length} model request`);
    }
    if (!cardTurnEnded()) failures.push("the card's turn did not end");
    if (ids.length < MIN_SENDS) failures.push(`${ids.length} Sends went, not ${MIN_SENDS}`);
    if (afterTurn < 3) {
      failures.push(`${afterTurn} Sends went in the 2 s after the turn's last response, not 3`);
    }
    if (!(lastSend >= turnEnd + SEND_WINDOW_MS)) {
      failures.push(
        `the last Send went ${Math.round(lastSend - turnEnd)} ms after the turn, not ${SEND_WINDOW_MS}`
      );
    }
    if (!(p90 <= 1_000)) {
      failures.push(`the Sends' 90th percentile wait was ${Math.round(p90)} ms`);
    }
    if (!(longest < 3_000)) failures.push(`a Send waited ${Math.round(longest)} ms`);
    if ("error" in stopOutcome) {
      failures.push(`the Stop had no answer in ${Math.round(stopOutcome.ms)} ms`);
    } else {
      if (!Bun.deepEquals(stopOutcome.answer, stopped)) {
        failures.push(`the Stop's answer was ${JSON.stringify(stopOutcome.answer)}`);
      }
      if (!(stopOutcome.ms <= STOP_LIMIT_MS)) {
        failures.push(`the Stop's answer came after ${Math.round(stopOutcome.ms)} ms`);
      }
    }
    if (!aborted) failures.push("the session file holds no aborted reply");
    for (const block of longAfterStop) {
      failures.push(
        `the session's event loop blocked ${block.ms} ms, ${block.at - pressedAt} ms after the Stop`
      );
    }
    expect(failures).toEqual([]);
  }
);
