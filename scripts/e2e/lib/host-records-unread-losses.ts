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
  /** The text of each row of the conversation that holds the words. */
  readonly rows: (words: string) => Promise<readonly string[]>;
}

const LOSS = "messages may be missing";
const FURTHER_LOSSES =
  "More messages can be lost in the same way until this session takes its next one or starts again after a stop.";

export async function unreadLosses(options: UnreadLossesOptions): Promise<void> {
  const { relay, session, stackCommand, leave, comeBack, handle, rows } = options;
  const told = (): Promise<readonly string[]> => rows(LOSS);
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
  const toldInAll = async (expected: number): Promise<void> => {
    await until(
      `${expected} told losses`,
      async () => ((await told()).length >= expected ? true : undefined),
      180_000
    );
    await handle(`after-${expected}-told`);
    assert.equal((await told()).length, expected, "A loss is not told exactly once");
  };
  await handle("before-the-losses");
  await lose("first");
  await until(
    "the first loss to be told",
    async () => ((await told()).length > 0 ? true : undefined),
    180_000
  );
  const [first = ""] = await told();
  assert(first.includes(FURTHER_LOSSES), "The notice does not say that more messages can be lost");
  await lose("second");
  await handle("after-the-second-loss");
  await toldInAll(2);
  await lose("third");
  await handle("after-the-third-loss");
  await toldInAll(3);
}
