import assert from "node:assert/strict";
import type { Relay } from "./host-records-relay-wire";
import { until } from "./host-records-runtime";

export interface UnreadLossesOptions {
  readonly relay: Relay;
  readonly session: string;
  readonly stackCommand: (operation: "listeners-pause" | "listeners-resume") => Promise<unknown>;
  readonly leave: () => Promise<void>;
  readonly comeBack: () => Promise<void>;
  readonly handle: (label: string) => Promise<void>;
  readonly told: () => Promise<readonly string[]>;
}

const FURTHER_LOSSES =
  "More messages can be lost in the same way until this session takes its next one or starts again after a stop.";

export async function unreadLosses(options: UnreadLossesOptions): Promise<void> {
  const { relay, session, stackCommand, leave, comeBack, handle, told } = options;
  const lose = async (label: string): Promise<void> => {
    await leave();
    await stackCommand("listeners-pause");
    try {
      const { ack } = await relay.publish(session, `HOST-RECORDS-unread-${label}`);
      await relay.expireUnread(ack.stream, ack.seq);
    } finally {
      await stackCommand("listeners-resume");
    }
    await comeBack();
  };
  const notices = (expected: number) =>
    until(
      `${expected} told losses`,
      async () => ((await told()).length >= expected ? true : undefined),
      180_000
    );
  await handle("before-the-losses");
  await lose("first");
  await notices(1);
  const [first = ""] = await told();
  assert(first.includes(FURTHER_LOSSES), "The notice does not say that more messages can be lost");
  await lose("second");
  await handle("after-the-second-loss");
  assert.equal((await told()).length, 1, "Two losses at one position are told once");
  await lose("third");
  await notices(2);
  await handle("after-the-third-loss");
  assert.equal((await told()).length, 2, "A loss after a handled message is told once");
}
