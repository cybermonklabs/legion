import { describe, expect, test } from "bun:test";
import { createRoleTopicFollows, readRoleTopics } from "./role-topics";

const ALERTS = "notifications.slack.*.C0ALERTS.message";

describe("readRoleTopics", () => {
  test("unset or blank, no role follows a topic and nothing is refused", () => {
    for (const value of [undefined, "", "  \n"]) {
      const read = readRoleTopics(value);
      expect(read.error).toBeUndefined();
      expect(read.topicsFor("ops-owner")).toEqual([]);
    }
  });

  test("names each role's topics, read as the listener reads a role's name", () => {
    const read = readRoleTopics(
      JSON.stringify({
        "ops-owner": [ALERTS, ALERTS],
        " legion-acme-controller\t": [ALERTS, "notifications.github.acme.app.>"],
      })
    );
    expect(read.error).toBeUndefined();
    expect(read.topicsFor("ops-owner")).toEqual([ALERTS]);
    expect(read.topicsFor("legion-acme-controller")).toEqual([
      ALERTS,
      "notifications.github.acme.app.>",
    ]);
    expect(read.topicsFor(" legion-acme-controller ")).toEqual(
      read.topicsFor("legion-acme-controller")
    );
    expect(read.topicsFor("reviewer")).toEqual([]);
  });

  test("role topics use the listener's claim identity", () => {
    const read = readRoleTopics(
      JSON.stringify({ "_.alpha": [ALERTS], "PRIV.alpha": ["notifications.team.private"] })
    );
    expect(read.topicsFor("alpha")).toEqual([ALERTS]);
    expect(read.topicsFor("_.alpha")).toEqual([ALERTS]);
    expect(read.topicsFor("PRIV.alpha")).toEqual(["notifications.team.private"]);
    const both = readRoleTopics(
      JSON.stringify({ alpha: [ALERTS], "_.alpha": ["notifications.team.other"] })
    );
    expect(both.error).toBeUndefined();
    expect(both.topicsFor("alpha")).toEqual([ALERTS, "notifications.team.other"]);
  });

  const LONG_TOPIC = `notifications.slack.*.${"C".repeat(4_032)}.message`;
  for (const [label, value, names] of [
    ["text that is not JSON", `ops-owner=${ALERTS}`, "not JSON"],
    ["a list", JSON.stringify([ALERTS]), "not a JSON object"],
    ["an empty role name", JSON.stringify({ " ": [ALERTS] }), '" "'],
    [
      "one role named twice",
      `{"ops-owner": [${JSON.stringify(ALERTS)}], " ops-owner": []}`,
      "role ops-owner",
    ],
    [
      "the same role name twice, letter for letter",
      `{"ops-owner": [${JSON.stringify(ALERTS)}], "ops-owner": []}`,
      "role ops-owner",
    ],
    [
      "a `>` before the last token, which the listener's consumer filter refuses",
      JSON.stringify({ "ops-owner": ["notifications.slack.>.C0ALERTS.message"] }),
      "notifications.slack.>.C0ALERTS.message",
    ],
    [
      "a wildcard inside a token, which the rule takes as no deployment's meaning",
      JSON.stringify({ "ops-owner": ["notifications.slack.*x.C0ALERTS.message"] }),
      "notifications.slack.*x.C0ALERTS.message",
    ],
    [
      "a subject past the listener's 4,032 bytes",
      JSON.stringify({ "ops-owner": [LONG_TOPIC] }),
      "role ops-owner",
    ],
    ["a role with no list", JSON.stringify({ "ops-owner": ALERTS }), "role ops-owner"],
    [
      "a topic no stream stores",
      JSON.stringify({ "ops-owner": ["notifications.role.ops-owner"] }),
      "notifications.role.ops-owner",
    ],
    [
      "another session's agent subject",
      JSON.stringify({ "ops-owner": ["notifications.agent.>"] }),
      "notifications.agent.>",
    ],
    [
      "a subject with an empty token",
      JSON.stringify({ "ops-owner": ["notifications.slack..C0ALERTS.message"] }),
      "notifications.slack..C0ALERTS.message",
    ],
  ] as const) {
    // If this test fails because it is brittle, delete it.
    test(`refuses the whole variable for ${label}`, () => {
      const read = readRoleTopics(value);
      expect(read.error).toContain(names);
      expect(read.topicsFor("ops-owner")).toEqual([]);
      expect(read.names(ALERTS)).toBe(false);
    });
  }

  test("a refusal anywhere takes no role's topics, not even a valid role's", () => {
    const read = readRoleTopics(
      JSON.stringify({ "ops-owner": [ALERTS], reviewer: ["notifications.agent.ses_x"] })
    );
    expect(read.error).toContain("role reviewer");
    expect(read.topicsFor("ops-owner")).toEqual([]);
  });

  test("says which subjects it names, for the resume rule that tells a role's topic from the session's own", () => {
    const read = readRoleTopics(JSON.stringify({ "ops-owner": ["notifications.team.alerts.>"] }));
    expect(read.error).toBeUndefined();
    expect(read.names("notifications.team.alerts")).toBe(true);
    expect(read.names("notifications.team.alerts.>")).toBe(true);
    expect(read.names("notifications.team.other")).toBe(false);
  });
});

describe("createRoleTopicFollows", () => {
  const BUILDS = "notifications.slack.*.C0BUILDS.message";
  const roleTopics = readRoleTopics(
    JSON.stringify({ "ops-owner": [ALERTS, BUILDS], reviewer: [BUILDS] })
  );

  const follows = (...already: string[]) => {
    const own = new Set(already);
    const open = createRoleTopicFollows({
      roleTopics,
      followsOwn: (subject) => own.has(subject),
    });
    return {
      ...open,
      own,
      claimOwn: (topic: string) => {
        const claimed = open.claimOwn(topic);
        for (const subject of claimed) own.add(subject);
        return claimed;
      },
      releaseOwn: (subject: string) => {
        const released = open.releaseOwn(subject);
        if (released) own.delete(subject);
        return released;
      },
    };
  };

  test("a subject the session already followed is its own as well as the role's, and the role's end answers every subject it wanted", () => {
    const open = follows(ALERTS);
    open.open("ops-owner", "ses_a");

    expect(open.subjects()).toEqual([ALERTS, BUILDS]);
    expect(open.has(ALERTS)).toBe(true);
    expect(open.roleOnly(ALERTS)).toBe(false);
    expect(open.roleOnly(BUILDS)).toBe(true);
    expect(open.close()).toEqual([ALERTS, BUILDS]);
    expect(open.subjects()).toEqual([]);
  });

  test("an unsubscribe hands its own subject to the role, and a subscribe takes the role's", () => {
    const open = follows(ALERTS);
    open.open("ops-owner", "ses_a");

    expect(open.releaseOwn(ALERTS)).toBe(true);
    expect(open.releaseOwn(ALERTS)).toBe(false);
    expect(open.roleOnly(ALERTS)).toBe(true);
    expect(open.releaseOwn("notifications.slack.*.C0OTHER.message")).toBe(false);

    expect(open.claimOwn(BUILDS)).toEqual([BUILDS]);
    expect(open.claimOwn(BUILDS)).toEqual([]);
    expect([open.roleOnly(ALERTS), open.roleOnly(BUILDS)]).toEqual([true, false]);
  });

  test("a `>` topic's base the session follows itself is not the role's alone, though the role's end answers it with the rest", () => {
    const BASE = "notifications.github.acme.app";
    const open = createRoleTopicFollows({
      roleTopics: readRoleTopics(JSON.stringify({ "ops-owner": [`${BASE}.>`] })),
      followsOwn: (subject) => subject === BASE,
    });
    open.open("ops-owner", "ses_a");
    expect(open.subjects()).toEqual([BASE, `${BASE}.>`]);
    expect(open.roleOnly(BASE)).toBe(false);
    expect(open.close()).toEqual([BASE, `${BASE}.>`]);
  });

  test("remembers the role it opened for, until the role's end", () => {
    const open = follows();
    expect(open.role()).toBeUndefined();
    open.open("ops-owner", "ses_a");
    expect(open.role()).toEqual({ role: "ops-owner", sessionID: "ses_a" });
    open.close();
    expect(open.role()).toBeUndefined();
  });

  test("a subject two roles name stays followed and becomes the new role's", () => {
    const open = follows();
    expect(open.open("ops-owner", "ses_a")).toEqual([]);
    expect(open.open("reviewer", "ses_a")).toEqual([ALERTS]);
    expect(open.has(BUILDS)).toBe(true);
    expect(open.roleOnly(BUILDS)).toBe(true);
    expect(open.subjects()).toEqual([BUILDS]);
  });

  test("owes a registration until one carries every subject it followed", () => {
    const open = follows();
    expect(open.owed()).toBe(false);
    open.open("ops-owner", "ses_a");
    expect(open.owed()).toBe(true);
    open.registered([ALERTS]);
    expect(open.owed()).toBe(true);
    open.registered([ALERTS, BUILDS]);
    expect(open.owed()).toBe(false);
    open.close();
    open.open("architect", "ses_a");
    expect(open.subjects()).toEqual([]);
    expect(open.owed()).toBe(false);
  });

  test("a refused subject leaves the role's and is not followed again until the role ends", () => {
    const open = follows();
    open.open("ops-owner", "ses_a");
    open.refuse([ALERTS]);
    expect(open.subjects()).toEqual([BUILDS]);

    open.open("ops-owner", "ses_a");
    expect(open.subjects()).toEqual([BUILDS]);
    open.close();
    open.open("ops-owner", "ses_a");
    expect(open.subjects()).toEqual([ALERTS, BUILDS]);
  });

  test("a subject the active session's record comes to follow is no longer the role's alone", () => {
    const open = follows();
    open.open("ops-owner", "ses_a");
    expect(open.roleOnly(BUILDS)).toBe(true);
    open.own.add(BUILDS);
    expect([open.roleOnly(BUILDS), open.claimOwn(BUILDS)]).toEqual([false, []]);
  });

  test("a removal the listener made takes its subjects out of the opening until it opens them again, and refuses none", () => {
    const open = follows();
    open.open("ops-owner", "ses_a");
    expect(open.unfollow([BUILDS, "notifications.team.other"])).toEqual([BUILDS]);
    expect(open.subjects()).toEqual([ALERTS]);
    open.open("ops-owner", "ses_a");
    expect(open.subjects()).toEqual([ALERTS, BUILDS]);
  });

  test("the opening's identity changes each time an opening closes, and not when the same role opens again", () => {
    const open = follows();
    open.open("ops-owner", "ses_a");
    const first = open.generation();
    open.open("ops-owner", "ses_b");
    const reopened = open.generation();
    open.open("reviewer", "ses_b");
    expect([reopened === first, open.generation() === first]).toEqual([true, false]);
  });
});
