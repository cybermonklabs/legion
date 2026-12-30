import assert from "node:assert/strict";
import { randomUUID } from "node:crypto";
import { statSync } from "node:fs";
import { join } from "node:path";
import type { Relay } from "./host-records-relay-wire";
import { type Json, Process, record, until } from "./host-records-runtime";

const ANSWER_MS = 1_000;

type Sort = "card" | "person";

export interface CutSession {
  readonly relay: Relay;
  readonly id: string;
  readonly dir: string;
  readonly tries: number;
  readonly stopAtTheRow: (words: string, sort: Sort) => Promise<Json>;
  readonly rows: (words: string) => Promise<number>;
  readonly isRecorded: (delivery: Json) => Promise<boolean>;
  readonly kill: () => Promise<void>;
  readonly start: () => Promise<void>;
  readonly capture: (label: string) => Promise<void>;
}

interface RowWatch {
  readonly file: string;
  readonly words: string;
  readonly pid: number;
  readonly evidence: string;
}

export async function watchForRow({
  file,
  words,
  pid,
  evidence,
}: RowWatch): Promise<() => Promise<void>> {
  const watcher = new Process(
    [
      process.execPath,
      join(import.meta.dir, "host-records-row-freeze.ts"),
      file,
      String(statSync(file).size),
      words,
      String(pid),
    ],
    evidence,
    { PATH: process.env.PATH }
  );
  await until("the watcher of the conversation's file", () =>
    watcher.rows.find((row) => row.ready)
  );
  return async () => {
    try {
      await until(
        `process ${pid} to stop at the row of ${words}`,
        () => {
          assert(
            watcher.child.exitCode === null || watcher.child.exitCode === 0,
            "The watcher of the conversation's file failed"
          );
          return watcher.rows.find((row) => row.stopped);
        },
        120_000
      );
    } catch (error) {
      await watcher.kill();
      throw error;
    }
  };
}

async function cutOff(session: CutSession, words: string, sort: Sort): Promise<[Json, boolean]> {
  const { relay, id } = session;
  const delivery = await session.stopAtTheRow(words, sort);
  await Bun.sleep(ANSWER_MS);
  const isRecorded = await session.isRecorded(delivery);
  const answer = relay.answered(id, words);
  record(join(session.dir, "kill-at-the-row.jsonl"), {
    at: Date.now(),
    words,
    isRecorded,
    isAnswered: answer !== undefined,
  });
  assert.equal(await session.rows(words), 1, "The plugin was not stopped at the message's one row");
  assert(
    isRecorded || answer === undefined,
    "The host answered for a message that it had not recorded"
  );
  await session.capture(`${sort}-at-the-row`);
  await session.kill();
  const since = relay.deliveries.length;
  await session.start();
  if (answer === undefined) await relay.settled(id, words, since);
  assert.equal(await session.rows(words), 1, "A message that was cut off at its row showed again");
  return [delivery, isRecorded];
}

export async function killedAtTheRow(session: CutSession): Promise<void> {
  const sent: { words: string; delivery: Json }[] = [];
  for (const sort of ["card", "person"] as const) {
    let isBetween = false;
    for (let count = 1; count <= session.tries && !isBetween; count += 1) {
      const words = `HOST-RECORDS-killed-at-the-row-${sort}-${count}-${randomUUID()}`;
      const [delivery, isRecorded] = await cutOff(session, words, sort);
      sent.push({ words, delivery });
      isBetween = !isRecorded;
    }
    assert(isBetween, `No kill came between the row and the record of a ${sort}`);
  }
  await session.kill();
  await session.start();
  for (const { words, delivery } of sent) {
    await session.relay.done(await session.relay.redeliver(delivery));
    assert.equal(await session.rows(words), 1, "A copy of a message that was cut off showed again");
  }
}
