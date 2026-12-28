import assert from "node:assert/strict";
import { randomUUID } from "node:crypto";
import { readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import type { Relay } from "./host-records-relay-wire";
import { type Json, record, until } from "./host-records-runtime";

export interface CutCommandOptions {
  readonly relay: Relay;
  readonly session: string;
  readonly dir: string;
  /** The text of a message that holds `mark` and makes the host run `shell`; asked for before the upgrade. */
  readonly command: (mark: string, shell: string) => string;
  /** Sends a session's message and waits until the conversation shows it. */
  readonly handle: (label: string) => Promise<unknown>;
  readonly changeBuild: (build: "base" | "head", between?: () => Promise<unknown>) => Promise<void>;
  readonly rows: (words: string) => Promise<number>;
  /** Whether the base release tells the person that the result of a started command is not known. */
  readonly baseTells: boolean;
}

/** A command that the head runs is cut off by a return to the base release, and then the head comes back. */
export async function cutCommand(options: CutCommandOptions): Promise<void> {
  const { relay, session, dir, command, handle, changeBuild, rows, baseTells } = options;
  const mark = randomUUID();
  const runs = join(dir, "command-runs");
  writeFileSync(runs, "");
  const ran = (): number => readFileSync(runs, "utf8").split("\n").length - 1;
  const body = command(mark, `echo ${mark} >> '${runs}' && timeout 100 tail -f /dev/null`);

  await handle("before-the-upgrade");
  await changeBuild("head");
  const { id } = await relay.person(session, body);
  const delivery = await relay.delivery(session, mark);
  await until("the command to run", () => (ran() > 0 ? true : undefined), 120_000);
  relay.assertHeld(delivery);

  let stood = 0;
  let floor = 0;
  await changeBuild("base", async () => {
    stood = await rows(mark);
    floor = relay.deliveries.length;
  });
  await until(
    "the base release to settle the command's message",
    () =>
      relay.deliveries
        .slice(floor)
        .some(
          (row) =>
            row.session === session &&
            row.data.includes(mark) &&
            relay.answers(row).some(({ data }) => data === "done")
        )
        ? true
        : undefined,
    180_000
  );
  const seen = async (build: "base" | "head") => {
    const { replies = [] } = await relay.messageThread(id);
    const counts = {
      ran: ran(),
      rows: await rows(mark),
      told: replies.filter(
        (reply: Json) => reply.in_reply_to === id && /not known|unknown/i.test(reply.body)
      ).length,
    };
    record(join(dir, "cut-command.jsonl"), { build, stood, ...counts });
    return counts;
  };
  await handle("after-the-return");
  const base = await seen("base");
  assert.equal(base.ran, 1, "The base release ran the command again");
  assert.equal(base.rows, stood, "The base release showed the command to the agent as a card");
  assert.equal(
    base.told,
    baseTells ? 1 : 0,
    "What the base release says of a command whose result is not known has changed"
  );

  await changeBuild("head");
  await handle("after-the-second-upgrade");
  assert.deepEqual(
    await seen("head"),
    { ran: 1, rows: stood, told: base.told },
    "The second upgrade alone ran the command, showed it, or told of it"
  );
  for (const label of ["after-a-repeat", "after-another-repeat"]) {
    await relay.done(await relay.deliverDirectly(session, delivery.data));
    await handle(label);
    assert.deepEqual(
      await seen("head"),
      { ran: 1, rows: stood, told: 1 },
      "After a repeat the command ran, showed, or was not told of exactly once"
    );
  }
}
