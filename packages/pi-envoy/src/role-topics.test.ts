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
    const followed = new Set(already);
    const open = createRoleTopicFollows({
      roleTopics,
      admits: () => true,
      owns: (_session, subject) => already.includes(subject),
      follow: (topic) => {
        if (followed.has(topic)) return [];
        followed.add(topic);
        return [topic];
      },
    });
    return {
      ...open,
      close: () => {
        const addressed = open.role();
        if (addressed !== undefined) open.ended(addressed.role, addressed.sessionID);
        const closed = open.close();
        for (const subject of closed) followed.delete(subject);
        return closed;
      },
      refuse: (subjects: readonly string[]) => {
        for (const subject of subjects) followed.delete(subject);
        open.refuse("ops-owner", "ses_a", subjects);
      },
    };
  };

  test("a subject the session already followed is its own as well as the role's", () => {
    const open = follows(ALERTS);
    open.open("ops-owner", "ses_a");

    expect(open.subjects()).toEqual([ALERTS, BUILDS]);
    expect(open.has(ALERTS)).toBe(true);
    expect(open.roleOnly(ALERTS)).toBe(false);
    expect(open.roleOnly(BUILDS)).toBe(true);
    expect(open.close()).toEqual([BUILDS]);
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
    expect(open.close()).toEqual([ALERTS]);
  });

  test("the role's end answers only a `>` topic's own subject when the session follows its base", () => {
    const BASE = "notifications.github.acme.app";
    const open = createRoleTopicFollows({
      roleTopics: readRoleTopics(JSON.stringify({ "ops-owner": [`${BASE}.>`] })),
      admits: () => true,
      follow: (topic) => (topic === `${BASE}.>` ? [`${BASE}.>`] : []),
      owns: (_session, subject) => subject === BASE,
    });
    open.open("ops-owner", "ses_a");
    expect(open.subjects()).toEqual([BASE, `${BASE}.>`]);
    expect(open.roleOnly(BASE)).toBe(false);
    expect(open.close()).toEqual([`${BASE}.>`]);
  });

  test.each([
    { label: "an own topic newly followed on a return", owns: true, added: true, closed: [] },
    {
      label: "an unowned topic newly followed for the role",
      owns: false,
      added: true,
      closed: [ALERTS],
    },
    { label: "an own topic already followed", owns: true, added: false, closed: [] },
  ])("ending a role preserves the session's own record: %p", (row) => {
    const open = createRoleTopicFollows({
      roleTopics: readRoleTopics(JSON.stringify({ "ops-owner": [ALERTS] })),
      admits: () => true,
      follow: () => (row.added ? [ALERTS] : []),
      owns: (session, subject) => session === "ses_b" && subject === ALERTS && row.owns,
    });
    open.open("ops-owner", "ses_b");
    expect(open.close()).toEqual(row.closed);
  });

  test.each([
    { label: "the next session owns the topic", owner: "ses_b", closed: [] },
    { label: "only the previous session owns the topic", owner: "ses_a", closed: [ALERTS] },
  ])("an opening uses the named session's independent ownership: %p", (row) => {
    const followed = new Set<string>();
    const open = createRoleTopicFollows({
      roleTopics: readRoleTopics(JSON.stringify({ "ops-owner": [ALERTS] })),
      admits: () => true,
      follow: (topic) => {
        if (followed.has(topic)) return [];
        followed.add(topic);
        return [topic];
      },
      owns: (session, subject) => session === row.owner && subject === ALERTS,
    });
    open.open("ops-owner", "ses_a");
    open.close();
    followed.clear();
    open.open("ops-owner", "ses_b");
    expect(open.close()).toEqual(row.closed);
  });

  test("remembers the role it opened for, until the role's end", () => {
    const open = follows();
    expect(open.role()).toBeUndefined();
    open.open("ops-owner", "ses_a");
    expect(open.role()).toMatchObject({ role: "ops-owner", sessionID: "ses_a" });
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

  test.each([
    { from: "_.alpha", to: "alpha" },
    { from: "alpha", to: "_.alpha" },
  ])("an alias recovery preserves replay refusal until a confirmed grant: %p", ({ from, to }) => {
    const open = createRoleTopicFollows({
      roleTopics: readRoleTopics(JSON.stringify({ alpha: [ALERTS], "_.alpha": [BUILDS] })),
      admits: () => true,
      follow: (topic) => [topic],
      owns: () => false,
    });
    open.open(from, "ses_a");
    expect(open.subjects()).toEqual([ALERTS, BUILDS]);
    open.registered([ALERTS, BUILDS]);
    open.refuse(from, "ses_a", [ALERTS]);
    expect(open.subjects()).toEqual([BUILDS]);
    expect(open.has(ALERTS)).toBe(false);

    const recovery = open.prepare(to, "ses_a");
    expect(recovery.dropped).toEqual([]);
    expect(recovery.commit()).toBe(true);
    expect(open.subjects()).toEqual([BUILDS]);
    expect(open.has(ALERTS)).toBe(false);
    expect(open.roleOnly(ALERTS)).toBe(false);
    open.open(from, "ses_a");
    expect(open.subjects()).toEqual([BUILDS]);

    open.ended(to, "ses_other");
    open.open(to, "ses_a");
    expect(open.subjects()).toEqual([BUILDS]);
    open.ended(from, "ses_a");
    open.open(to, "ses_a");
    expect(open.subjects()).toEqual([BUILDS, ALERTS]);
    expect(open.has(ALERTS)).toBe(true);
    expect(open.roleOnly(ALERTS)).toBe(true);
    expect(open.close()).toEqual([BUILDS, ALERTS]);
  });

  test("a different project's opening does not inherit another role's replay refusal", () => {
    const open = createRoleTopicFollows({
      admits: () => true,
      roleTopics: readRoleTopics(
        JSON.stringify({ "_.alpha": [ALERTS], "PRIV.alpha": [ALERTS, BUILDS] })
      ),
      follow: (topic) => [topic],
      owns: () => false,
    });
    open.open("_.alpha", "ses_a");
    open.refuse("_.alpha", "ses_a", [ALERTS]);
    expect(open.subjects()).toEqual([]);
    open.open("PRIV.alpha", "ses_a");
    expect(open.subjects()).toEqual([ALERTS, BUILDS]);
    expect(open.roleOnly(ALERTS)).toBe(true);
    expect(open.roleOnly(BUILDS)).toBe(true);
    expect(open.close()).toEqual([ALERTS, BUILDS]);
  });

  const ownerFollows = () => {
    const followed = new Set<string>();
    const topics = createRoleTopicFollows({
      admits: () => true,
      roleTopics: readRoleTopics(
        JSON.stringify({ alpha: [ALERTS, BUILDS], "ACME.alpha": [ALERTS, BUILDS] })
      ),
      owns: () => false,
      follow: (topic) => {
        if (followed.has(topic)) return [];
        followed.add(topic);
        return [topic];
      },
    });
    return {
      ...topics,
      followed,
      open: (
        role: string,
        sessionID: string,
        authority: Parameters<typeof topics.open>[2] = "unconfirmed"
      ) => {
        const dropped = topics.open(role, sessionID, authority);
        for (const subject of dropped) followed.delete(subject);
        return dropped;
      },
      refuse: (subjects: readonly string[]) => {
        const addressed = topics.role();
        if (addressed === undefined) throw new Error("refusal requires an opening");
        topics.refuse(addressed.role, addressed.sessionID, subjects);
        for (const subject of subjects) followed.delete(subject);
      },
      close: () => {
        const addressed = topics.role();
        if (addressed !== undefined) topics.ended(addressed.role, addressed.sessionID);
        const closed = topics.close();
        for (const subject of closed) followed.delete(subject);
        return closed;
      },
    };
  };

  test("local owner mask: temporary projections retain three undecided owners across aliases", () => {
    const open = ownerFollows();
    open.open("alpha", "ses_a");
    expect(open.subjects()).toEqual([ALERTS, BUILDS]);
    open.registered([ALERTS, BUILDS]);
    expect(open.owed()).toBe(false);
    open.refuse([ALERTS]);
    expect(open.subjects()).toEqual([BUILDS]);
    expect([...open.followed]).toEqual([BUILDS]);

    open.open("_.alpha", "ses_b");
    expect([...open.subjects()].sort()).toEqual([ALERTS, BUILDS]);
    expect([...open.followed].sort()).toEqual([ALERTS, BUILDS]);
    open.registered([ALERTS, BUILDS]);
    open.refuse([BUILDS]);
    expect(open.subjects()).toEqual([ALERTS]);

    open.open("alpha", "ses_c");
    expect([...open.subjects()].sort()).toEqual([ALERTS, BUILDS]);
    expect([...open.followed].sort()).toEqual([ALERTS, BUILDS]);
    open.registered([ALERTS, BUILDS]);
    open.refuse([ALERTS, BUILDS]);
    expect(open.subjects()).toEqual([]);
    expect([...open.followed]).toEqual([]);

    open.open("_.alpha", "ses_a");
    expect(open.subjects()).toEqual([BUILDS]);
    expect([...open.followed]).toEqual([BUILDS]);
    expect(open.roleOnly(ALERTS)).toBe(false);
    open.open("alpha", "ses_b");
    expect(open.subjects()).toEqual([ALERTS]);
    expect([...open.followed]).toEqual([ALERTS]);
    open.open("_.alpha", "ses_c");
    expect(open.subjects()).toEqual([]);
    expect([...open.followed]).toEqual([]);

    expect(open.close()).toEqual([]);
    open.open("alpha", "ses_a");
    expect(open.subjects()).toEqual([BUILDS]);
    open.open("_.alpha", "ses_b");
    expect(open.subjects()).toEqual([ALERTS]);
    open.open("alpha", "ses_c");
    expect([...open.subjects()].sort()).toEqual([ALERTS, BUILDS]);
    expect([...open.followed].sort()).toEqual([ALERTS, BUILDS]);
  });

  test("local owner mask: a confirmed grant resets only its displaced canonical owner", () => {
    const open = ownerFollows();
    open.open("alpha", "ses_a");
    expect([...open.subjects()].sort()).toEqual([ALERTS, BUILDS]);
    open.registered([ALERTS, BUILDS]);
    open.refuse([ALERTS]);
    expect(open.subjects()).toEqual([BUILDS]);
    open.open("alpha", "ses_b");
    expect([...open.subjects()].sort()).toEqual([ALERTS, BUILDS]);
    open.registered([ALERTS, BUILDS]);
    open.refuse([BUILDS]);
    expect(open.subjects()).toEqual([ALERTS]);
    expect([...open.followed]).toEqual([ALERTS]);

    open.ended("_.alpha", "ses_a");
    expect(open.role()).toMatchObject({ role: "alpha", sessionID: "ses_b" });
    expect(open.subjects()).toEqual([ALERTS]);
    expect([...open.followed]).toEqual([ALERTS]);
    open.open("_.alpha", "ses_a", "confirmed");
    expect([...open.subjects()].sort()).toEqual([ALERTS, BUILDS]);
    expect([...open.followed].sort()).toEqual([ALERTS, BUILDS]);
    expect(open.roleOnly(ALERTS)).toBe(true);
    expect(open.roleOnly(BUILDS)).toBe(true);

    open.open("alpha", "ses_b");
    expect(open.subjects()).toEqual([ALERTS]);
    expect([...open.followed]).toEqual([ALERTS]);
    open.open("alpha", "ses_a");
    expect([...open.subjects()].sort()).toEqual([ALERTS, BUILDS]);
    expect([...open.followed].sort()).toEqual([ALERTS, BUILDS]);
  });
});
