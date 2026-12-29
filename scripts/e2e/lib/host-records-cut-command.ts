import assert from "node:assert/strict";
import { randomUUID } from "node:crypto";
import { join } from "node:path";
import type { Model } from "./host-records-model";
import type { Relay } from "./host-records-relay-wire";
import { type Json, record, until } from "./host-records-runtime";

export interface CutCommandOptions {
  readonly relay: Relay;
  /** Counts the runs of the command, and keeps it from its end. */
  readonly model: Model;
  readonly session: string;
  readonly dir: string;
  /** The text of a message that holds `mark` and makes the host run the model's command for it; asked for before the upgrade. */
  readonly command: (mark: string) => string;
  /** Sends a session's message and waits until the conversation shows it. */
  readonly handle: (label: string) => Promise<unknown>;
  readonly changeBuild: (build: "base" | "head", between?: () => Promise<unknown>) => Promise<void>;
  readonly rows: (words: string) => Promise<number>;
  /** Whether the base release tells the person that the result of a started command is not known. */
  readonly baseTells: boolean;
  /** Whether the base release may show the command to the agent as a card. */
  readonly mayShow: boolean;
  /** Runs before the head first starts; the schedule ends there if it returns true. */
  readonly boundary?: () => Promise<boolean>;
}

/** A command that the head runs is cut off by a return to the base release, and then the head comes back. */
export async function cutCommand(options: CutCommandOptions): Promise<void> {
  const { relay, model, session, dir, command, handle, changeBuild, rows } = options;
  const { baseTells, mayShow } = options;
  const mark = randomUUID();
  const body = command(mark);
  model.holdShell(mark);

  await handle("before-the-upgrade");
  if (await options.boundary?.()) return;
  await changeBuild("head");
  const { id } = await relay.person(session, body);
  const delivery = await relay.delivery(session, mark);
  await until("the command to run", () => (model.ran(mark) > 0 ? true : undefined), 120_000);
  relay.assertHeld(delivery);

  let stood = 0;
  let floor = 0;
  await changeBuild("base", async () => {
    stood = await rows(mark);
    floor = relay.deliveries.length;
  });
  await relay.settled(session, mark, floor, 180_000);
  const seen = async (build: "base" | "head") => {
    const { replies = [] } = await relay.messageThread(id);
    const counts = {
      ran: model.ran(mark),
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
  const isCard = mayShow && base.rows === stood + 1;
  assert(
    base.rows === stood || isCard,
    `The base release showed the command to the agent as a card (${base.rows}, not ${stood})`
  );
  assert.equal(
    base.told,
    baseTells ? 1 : 0,
    "What the base release says of a command whose result is not known has changed"
  );

  await changeBuild("head");
  await handle("after-the-second-upgrade");
  assert.deepEqual(await seen("head"), base, "The second upgrade alone ran, showed or told of it");
  for (const label of ["after-a-repeat", "after-another-repeat"]) {
    await relay.done(await relay.deliverDirectly(session, delivery.data));
    await handle(label);
    const { told, ...after } = await seen("head");
    assert.deepEqual(
      after,
      { ran: 1, rows: base.rows },
      "After a repeat the command ran or showed again"
    );
    assert(
      told === 1 || (isCard && told === 0),
      `After a repeat the person was told ${told} times that the result is not known`
    );
  }
}
