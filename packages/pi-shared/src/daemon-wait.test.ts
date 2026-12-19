import { expect, test } from "bun:test";
import { daemonWaitBegan, daemonWaitMs } from "./daemon-wait";

const callID = () => crypto.randomUUID();

test("R1 per-call wait unions overlaps and clips to the call and step window", () => {
  const id = callID();
  const first = daemonWaitBegan(id, 10);
  first.paused(30);
  first.resumed(50);
  first.ended(90);
  const second = daemonWaitBegan(id, 20);
  second.ended(60);
  const unrelated = daemonWaitBegan(callID(), 0);
  unrelated.ended(100);
  expect(daemonWaitMs(id, 0, 100)).toBe(80);
  expect(daemonWaitMs(id, 25, 70)).toBe(45);
  expect(daemonWaitMs(id, 80, 100)).toBe(10);
  expect(daemonWaitMs(id, 70, 70)).toBe(0);
});

test("R1 wait end is idempotent and terminal pause and resume cannot change credit", () => {
  const id = callID();
  const wait = daemonWaitBegan(id, 10);
  wait.paused(20);
  wait.paused(25);
  wait.resumed(30);
  wait.resumed(35);
  wait.ended(50);
  wait.ended(90);
  wait.paused(40);
  wait.resumed(45);
  expect(daemonWaitMs(id, 0, 100)).toBe(30);
});

test("R1 completed-record retention never evicts an old open wait", () => {
  const id = callID();
  const open = daemonWaitBegan(id, 0);
  for (let at = 1; at <= 100; at++) daemonWaitBegan(callID(), at).ended(at + 1);
  expect(daemonWaitMs(id, 0, 200)).toBe(200);
  open.ended(200);
});

test("R1 generated pause sequences match a discrete interval-union oracle", () => {
  for (let seed = 0; seed < 32; seed++) {
    const id = callID();
    const covered = new Set<number>();
    for (let index = 0; index < 3; index++) {
      const from = index * 7;
      const pause = from + 2 + ((seed >> index) & 3);
      const resume = pause + 3;
      const to = resume + 5;
      const wait = daemonWaitBegan(id, from);
      wait.paused(pause);
      wait.resumed(resume);
      wait.ended(to);
      wait.ended(to + 20);
      for (let at = from; at < to; at++) {
        if (at < pause || at >= resume) covered.add(at);
      }
    }
    for (const [from, to] of [
      [0, 40],
      [5, 18],
      [20, 30],
      [40, 50],
    ] as const) {
      expect(daemonWaitMs(id, from, to)).toBe(
        [...covered].filter((at) => at >= from && at < to).length
      );
    }
  }
});
