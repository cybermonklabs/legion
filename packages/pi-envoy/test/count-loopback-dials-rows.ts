// The rows extension-harness.test.ts runs in a `bun test` of their own: a file's afterEach that
// throws fails the run it is in. Each describe reads only what its own rows changed, so a case
// that fails fails alone.
import { afterEach, beforeAll, describe, expect, mock, test } from "bun:test";
import { Socket } from "node:net";
import * as refusedPort from "@legion/test-fixtures/refused-port";

const realHold = refusedPort.holdRefusedPort;
const holds: { released: boolean }[] = [];
mock.module("@legion/test-fixtures/refused-port", () => ({
  ...refusedPort,
  holdRefusedPort: () => {
    const held = realHold();
    const hold = { released: false };
    holds.push(hold);
    return {
      ...held,
      release: () => {
        hold.released = true;
        held.release();
      },
    };
  },
}));
// Imported once the mock is in place, so each port the harness holds is one of `holds`.
const { countLoopbackDials, NATS_DEFAULT_PORT } = await import("./extension-harness");

/**
 * Takes the connect and the count of holds at the start of the describe it is called in, and
 * answers the check of the describe's last row.
 */
function undoneSinceStart(): (calls: number) => void {
  let connect = Socket.prototype.connect;
  let since = 0;
  beforeAll(() => {
    connect = Socket.prototype.connect;
    since = holds.length;
  });
  return (calls) => {
    expect(Socket.prototype.connect).toBe(connect);
    expect(holds.slice(since)).toEqual(Array.from({ length: calls }, () => ({ released: true })));
  };
}

describe("a file afterEach that throws", () => {
  const expectUndone = undoneSinceStart();
  describe("after a row that counts dials", () => {
    afterEach(() => {
      throw new Error("the file afterEach threw");
    });
    test("counts dials", () => {
      countLoopbackDials(NATS_DEFAULT_PORT);
    });
  });
  test("leaves the next row the connect of node:net and no port held", () => expectUndone(1));
});

describe("two calls in one row", () => {
  const expectUndone = undoneSinceStart();
  test("count dials", () => {
    countLoopbackDials(NATS_DEFAULT_PORT);
    countLoopbackDials(NATS_DEFAULT_PORT);
  });
  test("leave the next row the connect of node:net and no port held", () => expectUndone(2));
});
