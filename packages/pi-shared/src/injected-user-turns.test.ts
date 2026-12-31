import { beforeEach, describe, expect, test } from "bun:test";
import {
  dropInjectedUserTurn,
  endInjectedUserTurns,
  forgetInjectedUserTurns,
  matchInjectedUserTurn,
  noteInjectedUserTurn,
  noteTypedUserTurn,
} from "./injected-user-turns";
import { envoyPluginInterface, resetEnvoyPluginInterfaceForTests } from "./interface";
import { storedFacts } from "./read-once";

function user(timestamp: number, text: string) {
  return { content: [{ text, type: "text" }], role: "user", timestamp };
}

beforeEach(() => {
  resetEnvoyPluginInterfaceForTests();
}, 210_000);

describe("the user turns sent into a session", () => {
  test("are each the first user message with their text; other text and a later repeat are not", () => {
    noteInjectedUserTurn("s1", "ship it", "m-1");

    expect(matchInjectedUserTurn("s1", user(10, "typed at the terminal"))).toBeUndefined();
    expect(matchInjectedUserTurn("s1", user(20, "ship it"))).toBe("m-1");
    expect(matchInjectedUserTurn("s1", user(30, "ship it"))).toBeUndefined();
  });

  test("answer the same for one user message whichever extension asks first", () => {
    noteInjectedUserTurn("s1", "ship it", "m-1");
    const message = user(20, "ship it");

    expect(matchInjectedUserTurn("s1", message)).toBe("m-1");
    expect(matchInjectedUserTurn("s1", message)).toBe("m-1");
  });

  test("are not looked for once the session's run ends", () => {
    noteInjectedUserTurn("s1", "ship it", "m-1");
    endInjectedUserTurns("s1");

    expect(matchInjectedUserTurn("s1", user(20, "ship it"))).toBeUndefined();
  });

  test("sent as typed input are still found by their tag after the session's run ends", () => {
    noteTypedUserTurn("s1", "m-1");
    noteInjectedUserTurn("s1", "ship it", "m-2");
    endInjectedUserTurns("s1");

    expect(envoyPluginInterface().injectedUserTurns.get("s1")).toEqual({
      found: new Map(),
      sent: [{ messageId: "m-1", via: "typed" }],
    });
    expect(matchInjectedUserTurn("s1", user(20, "ship it"))).toBeUndefined();
    expect(matchInjectedUserTurn("s1", { ...user(30, "/sdd plan"), tag: "m-1" })).toBe("m-1");
  });

  test("belong to the session they were sent into", () => {
    noteInjectedUserTurn("s1", "ship it", "m-1");
    endInjectedUserTurns("s2");

    expect(matchInjectedUserTurn("s2", user(20, "ship it"))).toBeUndefined();
    expect(matchInjectedUserTurn("s1", user(20, "ship it"))).toBe("m-1");
  });

  test("are never an assistant's message", () => {
    noteInjectedUserTurn("s1", "ship it", "m-1");

    expect(
      matchInjectedUserTurn("s1", { content: "ship it", role: "assistant", timestamp: 20 })
    ).toBeUndefined();
    expect(matchInjectedUserTurn("s1", user(21, "ship it"))).toBe("m-1");
  });

  test("are found by the tag the host kept, whatever their text became", () => {
    noteTypedUserTurn("s1", "m-1");
    noteTypedUserTurn("s1", "m-2");
    noteTypedUserTurn("s1", "m-3");

    const expanded = { ...user(20, "Review the code under src for bugs."), tag: "m-1" };
    expect(matchInjectedUserTurn("s1", expanded)).toBe("m-1");
    expect(matchInjectedUserTurn("s1", { ...user(30, "ship it"), tag: "m-3" })).toBe("m-3");
    expect(matchInjectedUserTurn("s1", { ...user(40, "ship it"), tag: "m-2" })).toBe("m-2");
  });

  test("tell apart two tagged messages the host stamped in the same millisecond", () => {
    noteTypedUserTurn("s1", "m-1");
    noteTypedUserTurn("s1", "m-2");
    const first = { ...user(20, "ship it"), tag: "m-1" };
    const second = { ...user(20, "ship it"), tag: "m-2" };

    expect(matchInjectedUserTurn("s1", first)).toBe("m-1");
    expect(matchInjectedUserTurn("s1", second)).toBe("m-2");
    expect(matchInjectedUserTurn("s1", first)).toBe("m-1");
    expect(matchInjectedUserTurn("s1", second)).toBe("m-2");
  });

  test("answer a message by its timestamp and tag, never by an earlier message's tag alone", () => {
    noteTypedUserTurn("s1", "m-1");
    const first = { ...user(10, "ship it"), tag: "m-1" };
    expect(matchInjectedUserTurn("s1", first)).toBe("m-1");
    expect(matchInjectedUserTurn("s1", first)).toBe("m-1");
    expect(matchInjectedUserTurn("s1", { ...user(20, "ship it"), tag: "m-1" })).toBeUndefined();
  });

  test("read a message's tag once, however often they are asked after its facts are read", () => {
    noteTypedUserTurn("s1", "m-1");
    let reads = 0;
    const message = {
      ...user(20, "ship it"),
      get tag() {
        reads += 1;
        return "m-1";
      },
    };

    storedFacts(message);
    expect(matchInjectedUserTurn("s1", message)).toBe("m-1");
    expect(matchInjectedUserTurn("s1", message)).toBe("m-1");
    expect(reads).toBe(1);
  });

  test("sent as typed input are found by their tag alone, never by a message's text", () => {
    noteTypedUserTurn("s1", "m-1");

    expect(matchInjectedUserTurn("s1", user(10, "/compact"))).toBeUndefined();
    expect(matchInjectedUserTurn("s1", { ...user(20, "/compact"), tag: "m-1" })).toBe("m-1");
  });

  test("include the skill prompt a typed /skill: became, found by its tag", () => {
    noteTypedUserTurn("s1", "m-1");
    noteInjectedUserTurn("s1", "Run the review skill on src.", "m-2");
    const skill = (timestamp: number, tag?: string) => ({
      attribution: "user",
      content: "Run the review skill on src.",
      customType: "skill-prompt",
      display: true,
      role: "custom",
      timestamp,
      ...(tag !== undefined && { tag }),
    });

    expect(matchInjectedUserTurn("s1", skill(10))).toBeUndefined();
    expect(matchInjectedUserTurn("s1", user(15, "Run the review skill on src."))).toBe("m-2");
    expect(matchInjectedUserTurn("s1", skill(20, "m-1"))).toBe("m-1");
  });

  // If this test fails because it is brittle, delete it.
  test("sent as typed input leave the record once the host answers that nothing was submitted", () => {
    noteTypedUserTurn("s1", "m-1");
    noteTypedUserTurn("s1", "m-2");
    dropInjectedUserTurn("s1", "m-1");

    expect(envoyPluginInterface().injectedUserTurns.get("s1")?.sent).toEqual([
      { messageId: "m-2", via: "typed" },
    ]);
  });

  // If this test fails because it is brittle, delete it.
  test("of a session the process no longer serves are forgotten whole", () => {
    noteTypedUserTurn("s1", "m-1");
    noteInjectedUserTurn("s1", "ship it", "m-2");
    noteTypedUserTurn("s2", "m-3");
    forgetInjectedUserTurns("s1");

    expect(envoyPluginInterface().injectedUserTurns.has("s1")).toBe(false);
    expect(envoyPluginInterface().injectedUserTurns.get("s2")?.sent).toEqual([
      { messageId: "m-3", via: "typed" },
    ]);
  });
});
