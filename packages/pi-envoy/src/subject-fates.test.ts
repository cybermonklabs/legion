import { describe, expect, test } from "bun:test";
import { createSubjectFates } from "./subject-fates";

const T = "notifications.team.t";
const U = "notifications.team.u";

describe("follow", () => {
  test("follows a subject the record does not know from the time given", () => {
    const fates = createSubjectFates();
    expect(fates.follow([T], 10)).toEqual([T]);
    expect(fates.followedSince(T)).toBe(10);
  });

  test("keeps the clock of an undecided subject", () => {
    const fates = createSubjectFates();
    fates.keepFileClocks({ [T]: 3 });
    fates.follow([T], 10);
    expect(fates.followedSince(T)).toBe(3);
  });

  test("ends an exclusion, from the time given", () => {
    const fates = createSubjectFates();
    fates.follow([T], 1);
    fates.unsubscribe(T);
    expect(fates.follow([T], 10)).toEqual([T]);
    expect(fates.followedSince(T)).toBe(10);
  });

  test("leaves a followed subject and its clock alone", () => {
    const fates = createSubjectFates();
    fates.follow([T], 1);
    expect(fates.follow([T], 10)).toEqual([]);
    expect(fates.followedSince(T)).toBe(1);
  });
});

describe("adopt", () => {
  test("follows an undecided subject with its clock, and one the record does not know from the time given", () => {
    const fates = createSubjectFates();
    fates.keepFileClocks({ [T]: 3 });
    expect(fates.adopt([T, U], 10)).toEqual([T, U]);
    expect([fates.followedSince(T), fates.followedSince(U)]).toEqual([3, 10]);
  });

  test.each([
    ["the session unsubscribed", "unsubscribed"],
    ["a refusal named", "refused"],
    ["only a task subagent took", "child-only"],
  ] as const)("never follows a subject %s", (_case, reason) => {
    const fates = createSubjectFates();
    if (reason === "unsubscribed") fates.unsubscribe(T);
    if (reason === "refused") fates.refused(fates.carry([T]), [T]);
    if (reason === "child-only") fates.childOnly(T);
    expect(fates.adopt([T], 10)).toEqual([]);
    expect(fates.isExcluded(T)).toBe(true);
  });
});

describe("ruleOut", () => {
  test("forgets an undecided subject, and leaves a followed or excluded one", () => {
    const fates = createSubjectFates();
    fates.keepFileClocks({ [T]: 2, [U]: 3 });
    fates.adopt([U], 10);
    fates.unsubscribe("notifications.team.v");
    for (const subject of [T, U, "notifications.team.v"]) fates.ruleOut(subject);
    expect(fates.liveClocks()).toEqual({ [U]: 3 });
    expect(fates.isExcluded("notifications.team.v")).toBe(true);
  });
});

describe("drop", () => {
  test("forgets a followed or undecided subject, and answers whether the session followed it", () => {
    const fates = createSubjectFates();
    fates.follow([T], 1);
    fates.keepFileClocks({ [U]: 2 });
    expect([fates.drop(T), fates.drop(U)]).toEqual([true, false]);
    expect(fates.liveClocks()).toEqual({});
  });

  test("keeps an exclusion", () => {
    const fates = createSubjectFates();
    fates.unsubscribe(T);
    expect(fates.drop(T)).toBe(false);
    expect(fates.isExcluded(T)).toBe(true);
  });
});

describe("suspend", () => {
  test("keeps a followed subject's clock with the subject undecided, and leaves any other fate", () => {
    const fates = createSubjectFates();
    fates.follow([T], 1);
    fates.keepFileClocks({ [U]: 2 });
    fates.unsubscribe("notifications.team.v");
    for (const subject of [T, U, "notifications.team.v"]) fates.suspend(subject);
    expect([fates.followed(), fates.undecided(), fates.liveClocks()]).toEqual([
      [],
      [T, U],
      { [T]: 1, [U]: 2 },
    ]);
    expect(fates.isExcluded("notifications.team.v")).toBe(true);
    fates.follow([T], 10);
    expect(fates.followedSince(T)).toBe(1);
  });

  test("leaves a refusal of a send that carried the subject before it with nothing to decide", () => {
    const fates = createSubjectFates();
    fates.follow([T], 1);
    const carried = fates.carry([T]);
    fates.suspend(T);
    expect(fates.refused(carried, [T])).toEqual({ excluded: [], held: [] });
    expect(fates.undecided()).toEqual([T]);
  });
});

describe("unsubscribe", () => {
  test("answers that the session held a followed or an undecided subject, and not one it did not know", () => {
    const fates = createSubjectFates();
    fates.follow([T], 1);
    fates.keepFileClocks({ [U]: 2 });
    expect([
      fates.unsubscribe(T),
      fates.unsubscribe(U),
      fates.unsubscribe("notifications.team.v"),
    ]).toEqual([true, true, false]);
    expect(fates.liveClocks()).toEqual({});
  });

  test("takes the subject out of the follows its tools have pending", () => {
    const fates = createSubjectFates();
    fates.follow([T], 1);
    fates.pend([T], []);
    fates.unsubscribe(T);
    expect(fates.isPending(T)).toBe(false);
  });
});

describe("childOnly", () => {
  test("excludes a subject the record does not know, until the session follows it itself", () => {
    const fates = createSubjectFates();
    fates.childOnly(T);
    expect(fates.isExcluded(T)).toBe(true);
    fates.follow([T], 10);
    expect(fates.followedSince(T)).toBe(10);
  });

  test("leaves a subject the session follows or has not decided", () => {
    const fates = createSubjectFates();
    fates.follow([T], 1);
    fates.keepFileClocks({ [U]: 2 });
    fates.childOnly(T);
    fates.childOnly(U);
    expect(fates.liveClocks()).toEqual({ [T]: 1, [U]: 2 });
  });
});

describe("keepFileClocks", () => {
  test("makes a subject the record does not know undecided, takes an earlier clock for a followed one, and leaves an exclusion", () => {
    const fates = createSubjectFates();
    fates.follow([T], 10);
    fates.unsubscribe(U);
    fates.keepFileClocks({ [T]: 3, [U]: 4, "notifications.team.v": 5 });
    expect(fates.liveClocks()).toEqual({ [T]: 3, "notifications.team.v": 5 });
    expect(fates.undecided()).toEqual(["notifications.team.v"]);
  });

  test("fills nothing once a relay of the record has closed", () => {
    const fates = createSubjectFates();
    fates.keepRelayClocks({});
    fates.keepFileClocks({ [T]: 3 });
    expect(fates.liveClocks()).toEqual({});
  });
});

describe("keepRelayClocks", () => {
  test("an undecided subject takes the relay's clock, and a followed one keeps the session's own though the relay's is older", () => {
    const fates = createSubjectFates();
    fates.keepFileClocks({ [U]: 2 });
    fates.follow([T], 60);
    fates.keepRelayClocks({ [T]: 0, [U]: 5, "notifications.team.v": 7 });
    expect(fates.liveClocks()).toEqual({ [T]: 60, [U]: 5 });
  });
});

describe("pending follows", () => {
  test("an acceptance decides only the pending follows its send carried", () => {
    const fates = createSubjectFates();
    fates.follow([T], 1);
    fates.pend([T], []);
    const carried = fates.carry([T]);
    fates.unsubscribe(T);
    fates.follow([T], 2);
    const again = fates.pend([T], []);
    expect(fates.accepted(carried)).toBe(false);
    expect(fates.pendingFollows()).toEqual([again]);
    expect(fates.accepted(fates.carry([T]))).toBe(true);
    expect(fates.isPending(T)).toBe(false);
  });

  test("a row read decides the pending follows from before it whose subjects it holds", () => {
    const fates = createSubjectFates();
    fates.follow([T, U], 1);
    fates.pend([T, U], []);
    const before = fates.pendingFollows();
    const later = fates.pend([U], []);
    expect(fates.stored(before, [T])).toBe(true);
    expect([fates.isPending(T), fates.isPending(U)]).toEqual([false, true]);
    expect(fates.stored(before, [U])).toBe(true);
    expect(fates.pendingFollows()).toEqual([later]);
  });

  test("a tool's own answer ends its pending follow", () => {
    const fates = createSubjectFates();
    fates.follow([T], 1);
    fates.settle(fates.pend([T], []));
    expect(fates.isPending(T)).toBe(false);
  });

  test("a follow of no subjects is never pending", () => {
    const fates = createSubjectFates();
    const none = fates.pend([], []);
    expect(fates.pendingFollows()).toEqual([]);
    fates.settle(none);
    expect(fates.pendingFollows()).toEqual([]);
  });
});

describe("refused", () => {
  test("excludes a subject its send carried, and answers that the session held it", () => {
    const fates = createSubjectFates();
    fates.follow([T], 1);
    const carried = fates.carry([T, U]);
    expect(fates.refused(carried, [T])).toEqual({ excluded: [T], held: [T] });
    expect(fates.isExcluded(T)).toBe(true);
  });

  test("leaves a subject the session unsubscribed and followed again after the send", () => {
    const fates = createSubjectFates();
    fates.follow([T], 1);
    const carried = fates.carry([T]);
    fates.unsubscribe(T);
    fates.follow([T], 2);
    expect(fates.refused(carried, [T])).toEqual({ excluded: [], held: [] });
    expect(fates.followedSince(T)).toBe(2);
  });
});

test("clear forgets every subject and pending follow", () => {
  const fates = createSubjectFates();
  fates.follow([T], 1);
  fates.pend([T], []);
  fates.refused(fates.carry([U]), [U]);
  fates.clear();
  expect([fates.liveClocks(), fates.isExcluded(U), fates.pendingFollows()]).toEqual([
    {},
    false,
    [],
  ]);
});
