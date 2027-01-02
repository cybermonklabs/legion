import { expect, test } from "bun:test";
import { connectExplorerFrame } from "./frame";

function frameRig() {
  const origin = "https://dispatch.example";
  const messages: unknown[] = [];
  const context = new EventTarget();
  const moves: number[] = [];
  const parent = {
    postMessage: (message: unknown, targetOrigin: string) => {
      expect(targetOrigin).toBe(origin);
      messages.push(message);
    },
    location: { href: `${origin}/projects/CORE/architecture?repo=sample#before` },
    history: { go: (step: number) => moves.push(step) },
  };
  const frame = Object.assign(context, { parent, location: { origin } }) as unknown as Window;
  const send = (data: object, from = origin, source: object = parent) => {
    const event = Object.assign(new Event("message"), { origin: from, source, data });
    frame.dispatchEvent(event);
  };
  return { frame, messages, moves, send };
}

test("loads the first payload from the parent and publishes view changes on the parent address", async () => {
  const { frame, messages, moves, send } = frameRig();
  const bridge = connectExplorerFrame(frame);
  expect(messages).toEqual([{ v: 1, type: "explorer-ready" }]);
  const bytes = new ArrayBuffer(8);
  const initial = { v: 1, type: "explorer-data", bytes, hash: "#g=0", generation: 0, entry: 0 };
  send(initial, "https://other.example");
  send(initial, frame.location.origin, {});
  send({ ...initial, v: 0 });
  send({ ...initial, generation: -1 });
  send({ ...initial, entry: "0" });
  expect(bridge.hash).toBe("");
  send(initial);
  expect(await bridge.data).toBe(bytes);
  send({ ...initial, hash: "#duplicate" });
  expect(bridge.hash).toBe("#g=0");

  const restored: string[] = [];
  bridge.onRestore((hash) => restored.push(hash));
  bridge.publishView("#g=0&v=room", true);
  expect(messages.at(-1)).toEqual({
    v: 1,
    type: "explorer-view",
    hash: "#g=0&v=room",
    push: true,
    generation: 0,
    entry: 1,
  });
  expect(bridge.viewURL()).toBe(
    "https://dispatch.example/projects/CORE/architecture?repo=sample#g=0&v=room"
  );
  bridge.moveHistory(-1);
  expect(moves).toEqual([-1]);
  send({ v: 1, type: "explorer-go", hash: "#g=0", generation: 1, entry: 0 });
  expect(restored).toEqual(["#g=0"]);
  expect(bridge.entry).toBe(0);
  expect(messages).toHaveLength(2);
  bridge.publishView("#g=0&v=room", true);
  expect(messages.at(-1)).toEqual({
    v: 1,
    type: "explorer-view",
    hash: "#g=0&v=room",
    push: true,
    generation: 1,
    entry: 2,
  });
  send({ v: 1, type: "explorer-go", hash: "#g=0&v=room", generation: 2, entry: 1 });
  expect(bridge.entry).toBe(1);
  bridge.publishView("#g=0&v=room&flat=1", false);
  expect(messages.at(-1)).toEqual({
    v: 1,
    type: "explorer-view",
    hash: "#g=0&v=room&flat=1",
    push: false,
    generation: 2,
    entry: 1,
  });
});

test("requests source on demand, coalesces callers, and can retry a failed request", async () => {
  const { frame, messages, send } = frameRig();
  const bridge = connectExplorerFrame(frame);
  expect(messages).toHaveLength(1);
  const failed = bridge.requestSource();
  expect(bridge.requestSource()).toBe(failed);
  expect(messages.at(-1)).toEqual({ v: 1, type: "explorer-need-source" });
  expect(messages).toHaveLength(2);
  send({ v: 1, type: "explorer-source", error: "unavailable" });
  await expect(failed).rejects.toThrow("unavailable");

  const retry = bridge.requestSource();
  const bytes = new ArrayBuffer(12);
  send({ v: 1, type: "explorer-source", bytes });
  expect(await retry).toBe(bytes);
  expect(messages).toHaveLength(3);
});
