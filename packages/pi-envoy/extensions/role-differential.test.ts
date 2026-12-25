import { describe, expect, test } from "bun:test";
import { inRow } from "../test/listener-stand-in";
import {
  compare,
  type Difference,
  OUTCOMES,
  type Scenario,
  type Step,
  type ToolAnswer,
  unexplained,
  useRoleDifferential,
} from "../test/role-differential";

const { both, seen } = useRoleDifferential();

const OWN_ACROSS_RETURN: Scenario = {
  start: "own",
  bRole: true,
  events: [
    { kind: "switch", reason: "new" },
    { kind: "switch", reason: "resume" },
    { kind: "frame", topic: "U", stored: "now" },
  ],
};
const FORK_FROM_OPENING: Scenario = {
  start: "opened",
  bRole: true,
  events: [
    { kind: "switch", reason: "fork" },
    { kind: "frame", topic: "T", stored: "now" },
  ],
};
const HELD_RECONNECT: Scenario = { start: "holds", bRole: true, events: [{ kind: "hold" }] };
const QUEUED_RECONNECT: Scenario = {
  start: "removed",
  bRole: false,
  events: [{ kind: "subscribe" }, { kind: "hold" }, { kind: "hold" }],
};
const PEER_ACROSS_RETURN: Scenario = {
  start: "plain",
  bRole: false,
  events: [
    { kind: "subscribe", topic: "P" },
    { kind: "switch", reason: "new" },
    { kind: "switch", reason: "resume" },
  ],
};

const REVIEWED: readonly (readonly [string, Scenario])[] = [
  [
    "1, a project refusal's retry after the role moved",
    {
      start: "holds",
      bRole: false,
      events: [
        { kind: "subscribe" },
        { kind: "hold" },
        { kind: "claim", role: "S" },
        { kind: "claimed", answer: "grant" },
        { kind: "answer", answer: "403U" },
      ],
    },
  ],
  [
    "2, a late refusal after the host moved to a session that opens another role",
    {
      start: "holds",
      bRole: true,
      events: [
        { kind: "hold" },
        { kind: "switch", reason: "new" },
        { kind: "answer", answer: "403T" },
      ],
    },
  ],
  [
    "3, a server's removal of a role-only topic",
    {
      start: "clock",
      bRole: false,
      events: [{ kind: "removal", topic: "T" }, { kind: "heartbeat" }],
    },
  ],
  [
    "4, a child before a role frame stored since the file's clock",
    {
      start: "clock",
      bRole: false,
      events: [
        { kind: "child", topic: "W" },
        { kind: "frame", topic: "T", stored: "between" },
      ],
    },
  ],
  [
    "5, a role topic the session file records as removed while the row read fails",
    { start: "removed", bRole: false, events: [{ kind: "frame", topic: "T", stored: "now" }] },
  ],
  [
    "6, another session's claim of a role an unheld opening refused a topic of",
    {
      start: "opened",
      bRole: false,
      events: [
        { kind: "hold" },
        { kind: "answer", answer: "403T" },
        { kind: "switch", reason: "new" },
        { kind: "claim", role: "R" },
        { kind: "claimed", answer: "grant" },
      ],
    },
  ],
  [
    "7, a move with no event to a session that records another role",
    { start: "holds", bRole: true, events: [{ kind: "switch", reason: "none" }] },
  ],
  [
    "8, a subscribe queued behind a registration the host leaves",
    {
      start: "plain",
      bRole: false,
      events: [
        { kind: "hold" },
        { kind: "subscribe" },
        { kind: "switch", reason: "new" },
        { kind: "answer", answer: "200" },
        { kind: "switch", reason: "resume" },
      ],
    },
  ],
  [
    "9, a queued subscribe whose topic the listener removed while it waited",
    {
      start: "plain",
      bRole: false,
      events: [
        { kind: "hold" },
        { kind: "subscribe" },
        { kind: "removal", topic: "U" },
        { kind: "switch", reason: "new" },
        { kind: "answer", answer: "200" },
      ],
    },
  ],
  [
    "10, an unsubscribe queued behind a registration the host leaves",
    {
      start: "own",
      bRole: false,
      events: [
        { kind: "hold" },
        { kind: "unsubscribe" },
        { kind: "switch", reason: "new" },
        { kind: "answer", answer: "200" },
        { kind: "switch", reason: "resume" },
      ],
    },
  ],
  [
    "11, a refusal fenced by a fork and answered after the return, of a hold that continues",
    {
      start: "holds",
      bRole: false,
      events: [
        { kind: "hold" },
        { kind: "switch", reason: "fork" },
        { kind: "switch", reason: "resume" },
        { kind: "answer", answer: "403T" },
        { kind: "frame", topic: "T", stored: "now" },
      ],
    },
  ],
  [
    "12, a server removal of a role-only topic, then a return whose row read is held",
    {
      start: "clock",
      bRole: false,
      events: [
        { kind: "removal", topic: "T" },
        { kind: "switch", reason: "new" },
        { kind: "reads", interest: "held", holder: "known" },
        { kind: "switch", reason: "resume" },
        { kind: "frame", topic: "T", stored: "between" },
        { kind: "reads", interest: "known", holder: "known" },
      ],
    },
  ],
  ["13, the left session's own U across a switch and a return", OWN_ACROSS_RETURN],
  [
    "14, a fork from an unheld opening into a session whose role names its topic",
    FORK_FROM_OPENING,
  ],
  ["15, a reconnect the listener holds", HELD_RECONNECT],
  ["16, a second reconnect queued behind a held one", QUEUED_RECONNECT],
  [
    "17, the left session's tool follow of a peer's agent subject across a return",
    PEER_ACROSS_RETURN,
  ],
  [
    "18, a return to a session that follows T, whose row read is held, after the other session's hold of a role naming T ends",
    {
      start: "plain",
      bRole: false,
      events: [
        { kind: "subscribe", topic: "T" },
        { kind: "switch", reason: "new" },
        { kind: "subscribe", topic: "T" },
        { kind: "claim", role: "R" },
        { kind: "claimed", answer: "grant" },
        { kind: "reads", interest: "held", holder: "known" },
        { kind: "switch", reason: "resume" },
        { kind: "hold" },
        { kind: "frame", topic: "T", stored: "before" },
      ],
    },
  ],
  [
    "19, a return to a session that subscribed a role-named T while its opening row read was held",
    {
      start: "plain",
      bRole: false,
      events: [
        { kind: "reads", interest: "held", holder: "known" },
        { kind: "switch", reason: "new" },
        { kind: "subscribe", topic: "T" },
        { kind: "reads", interest: "known", holder: "known" },
        { kind: "switch", reason: "resume" },
        { kind: "switch", reason: "resume" },
      ],
    },
  ],
  [
    "20, a return to an unheld opening whose T the listener removed, with the holder read failing",
    {
      start: "opened",
      bRole: false,
      events: [
        { kind: "removal", topic: "T" },
        { kind: "reads", interest: "held", holder: "known" },
        { kind: "switch", reason: "new" },
        { kind: "switch", reason: "resume" },
        { kind: "reads", interest: "known", holder: "unknown" },
      ],
    },
  ],
  [
    "21, a subscribe of the session's own U while its return's row read is held",
    {
      start: "own",
      bRole: false,
      events: [
        { kind: "switch", reason: "new" },
        { kind: "reads", interest: "held", holder: "known" },
        { kind: "switch", reason: "resume" },
        { kind: "subscribe", topic: "U" },
      ],
    },
  ],
];

describe("this build's role half against main's", () => {
  test.each(REVIEWED)(
    "the reviewed order %s differs from main's only as f09d4197's class allows",
    (_name, scenario) =>
      inRow(async () => {
        const { head, main } = await both(scenario);
        expect(unexplained(scenario, head, main)).toEqual([]);
      })()
  );
});

const registrations = (step: Step | undefined) =>
  (step?.listener ?? [])
    .filter((entry) => entry.startsWith("register "))
    .map((entry) => entry.slice("register ".length));

const FIXED: readonly (readonly [
  string,
  Scenario,
  (steps: readonly Step[]) => unknown,
  unknown,
])[] = [
  [
    "a server's removal of a topic only the role follows keeps it out of the session's next registration",
    { start: "clock", bRole: false, events: [{ kind: "removal", topic: "T" }] },
    (steps) => ({ registered: registrations(steps[1]), follows: steps[1]?.follows }),
    { registered: ["A: agent(A)"], follows: ["agent(A)"] },
  ],
  [
    "a role topic the session file records as removed shows no frame while the read of the session's row fails",
    { start: "removed", bRole: false, events: [{ kind: "frame", topic: "T", stored: "now" }] },
    (steps) => steps[1]?.frame,
    "not shown, received,done",
  ],
  [
    "a move with no session event to a session that records another role carries that role's opening from its first registration",
    { start: "holds", bRole: true, events: [{ kind: "switch", reason: "none" }] },
    (steps) => registrations(steps[1]),
    ["B: T V agent(B)", "B: T V agent(B)"],
  ],
  [
    "a child started before a frame of a role topic, stored since the session file's clock, leaves the frame to the parent",
    {
      start: "clock",
      bRole: false,
      events: [
        { kind: "child", topic: "W" },
        { kind: "frame", topic: "T", stored: "between" },
      ],
    },
    (steps) => steps[2]?.frame,
    "shown, received",
  ],
  [
    "a refusal answered after the host left keeps its topic in the opening of the session switched to",
    {
      start: "holds",
      bRole: true,
      events: [
        { kind: "hold" },
        { kind: "switch", reason: "new" },
        { kind: "answer", answer: "403T" },
      ],
    },
    (steps) => steps[3]?.follows,
    ["T", "V", "agent(B)"],
  ],
  [
    "a refusal answered while the host is on another session leaves the left session's standing opening its topic",
    {
      start: "opened",
      bRole: false,
      events: [
        { kind: "hold" },
        { kind: "switch", reason: "new" },
        { kind: "switch", reason: "resume" },
        { kind: "switch", reason: "new" },
        { kind: "answer", answer: "403T" },
        { kind: "switch", reason: "new" },
      ],
    },
    (steps) => steps[6]?.follows,
    ["T", "agent(A)"],
  ],
  [
    "a claim of a role another session's unheld opening refused a topic of opens it anew",
    {
      start: "opened",
      bRole: false,
      events: [
        { kind: "hold" },
        { kind: "answer", answer: "403T" },
        { kind: "switch", reason: "new" },
        { kind: "claim", role: "R" },
        { kind: "claimed", answer: "grant" },
      ],
    },
    (steps) => steps[5]?.follows,
    ["T", "agent(B)"],
  ],
  [
    "a move answered after the host left and came back, with no hold continuing, lands and stays",
    {
      start: "holds",
      bRole: true,
      events: [
        { kind: "claim", role: "S" },
        { kind: "frame", topic: "T", stored: "between" },
        { kind: "switch", reason: "none" },
        { kind: "removal", topic: "U" },
        { kind: "switch", reason: "resume" },
      ],
    },
    (steps) => steps[6]?.follows,
    ["T", "V", "agent(A)"],
  ],
];

describe("orders where this build matched main's only after this change", () => {
  test.each(
    FIXED.flatMap((row) => (["head", "main"] as const).map((build) => [build, ...row] as const))
  )("%s build: %s", (build, _name, scenario, pick, want) =>
    inRow(async () => expect(pick(await seen(build, scenario))).toEqual(want))()
  );
});

const changed = (steps: readonly Step[], change: (copy: Step[]) => void): Step[] => {
  const copy = structuredClone(steps) as Step[];
  change(copy);
  return copy;
};
const reported = (found: readonly Difference[]) => [
  ...new Set(found.map(({ at, field }) => `${at} ${field}`)),
];
const without = (token: string) => (entry: string) =>
  /^(register|answer) /.test(entry)
    ? entry
        .split(" ")
        .filter((each) => each !== token)
        .join(" ")
    : entry;
const dropFrom = (steps: Step[], from: number, token: string, to = steps.length - 1): void => {
  for (const step of steps.slice(from, to + 1)) {
    step.listener.splice(0, Infinity, ...step.listener.map(without(token)));
    step.follows = step.follows.filter((each) => each !== token);
  }
};
const answerOf = (
  step: Step | undefined,
  tool: string,
  change: (answer: ToolAnswer) => ToolAnswer
): void => {
  const at = step?.answered.findIndex((each) => each.tool === tool) ?? -1;
  const answer = step?.answered[at];
  if (answer !== undefined) step?.answered.splice(at, 1, change(answer));
};

const NEVER_SENT: Scenario = {
  start: "plain",
  bRole: false,
  events: [
    { kind: "hold" },
    { kind: "subscribe" },
    { kind: "switch", reason: "new" },
    { kind: "answer", answer: "200" },
    { kind: "switch", reason: "resume" },
  ],
};
const UNSUBSCRIBED_AWAY: Scenario = {
  start: "own",
  bRole: false,
  events: [
    { kind: "switch", reason: "new" },
    { kind: "unsubscribe" },
    { kind: "switch", reason: "resume" },
    { kind: "frame", topic: "U", stored: "now" },
  ],
};
const OWN_UNSUBSCRIBED: Scenario = {
  start: "own",
  bRole: false,
  events: [{ kind: "unsubscribe" }],
};
const TWO_EQUAL_REGISTRATIONS: Scenario = {
  start: "own",
  bRole: false,
  sharedT: false,
  events: [
    { kind: "hold" },
    { kind: "switch", reason: "new" },
    { kind: "subscribe" },
    { kind: "answer", answer: "403T" },
  ],
};
const SUBSCRIBED: Scenario = { start: "plain", bRole: false, events: [{ kind: "subscribe" }] };
const SUBSCRIBED_AT_B: Scenario = {
  start: "own",
  bRole: true,
  events: [{ kind: "switch", reason: "new" }, { kind: "subscribe" }],
};
const subscribedAnew =
  (warning?: string) =>
  (steps: Step[]): void => {
    dropFrom(steps, 1, "U", 1);
    answerOf(steps[2], "subscribe", (answer) => ({
      ...answer,
      text: warning === undefined ? "Subscribed: U" : `Subscribed: U\nWarnings: ${warning}`,
      details: {
        added: ["U"],
        already: [],
        ...(warning === undefined ? {} : { warnings: [warning] }),
      },
    }));
  };

const JUDGED: readonly (readonly [
  string,
  Scenario,
  "head" | "main",
  (steps: Step[]) => void,
  { readonly reported: readonly string[]; readonly named: readonly string[] },
])[] = [
  [
    "a return's registration that loses the session's own U is reported",
    OWN_ACROSS_RETURN,
    "head",
    (steps) => dropFrom(steps, 2, "U", 2),
    { reported: ["2 requests", "2 follows", "2 carried"], named: [] },
  ],
  [
    "a return's follows that lose the session's own U are reported",
    OWN_ACROSS_RETURN,
    "head",
    (steps) => {
      for (const step of steps.slice(2)) step.follows = step.follows.filter((each) => each !== "U");
    },
    {
      reported: ["2 follows", "2 carried", "3 follows", "3 carried", "4 follows", "4 carried"],
      named: [],
    },
  ],
  [
    "a frame of the session's own U that a return answers done rather than shows is reported",
    OWN_ACROSS_RETURN,
    "head",
    (steps) => {
      const frame = steps[3];
      if (frame !== undefined) frame.frame = "not shown, received,done";
    },
    { reported: ["3 frame"], named: [] },
  ],
  [
    "B carrying A's U where main's B does not is reported",
    OWN_ACROSS_RETURN,
    "main",
    (steps) => dropFrom(steps, 1, "U", 1),
    { reported: ["1 requests", "1 follows"], named: [] },
  ],
  [
    "B carrying none of A's U where main's B carries it is f09d4197's class",
    OWN_ACROSS_RETURN,
    "head",
    (steps) => dropFrom(steps, 1, "U", 1),
    { reported: [], named: [] },
  ],
  [
    "A's return restoring A's U where main's return lost it is f09d4197's class",
    UNSUBSCRIBED_AWAY,
    "main",
    (steps) => {
      dropFrom(steps, 3, "U");
      const frame = steps[4];
      if (frame !== undefined) frame.frame = "not shown, received,done";
    },
    { reported: [], named: [] },
  ],
  [
    "a fork's B missing the T its own role names, from its registration, follows and frame, is reported though A left an opening of T",
    FORK_FROM_OPENING,
    "head",
    (steps) => {
      dropFrom(steps, 1, "T");
      const frame = steps[2];
      if (frame !== undefined) frame.frame = "not shown, received,done";
    },
    {
      reported: ["1 requests", "1 follows", "2 follows", "2 frame", "3 follows"],
      named: [],
    },
  ],
  [
    "a return that loses the session's tool follow of a peer's agent subject is reported",
    PEER_ACROSS_RETURN,
    "head",
    (steps) => dropFrom(steps, 3, "P"),
    { reported: ["3 follows", "3 carried", "4 follows", "4 carried"], named: [] },
  ],
  [
    "B following none of A's peer agent subject where main's B follows it is f09d4197's class",
    PEER_ACROSS_RETURN,
    "head",
    (steps) => dropFrom(steps, 2, "P", 2),
    { reported: [], named: [] },
  ],
  [
    "a reconnect's registration that is missing is reported",
    HELD_RECONNECT,
    "head",
    (steps) => {
      const step = steps[1];
      step?.listener.splice(
        0,
        Infinity,
        ...step.listener.filter((entry) => !/^(register|answer) /.test(entry))
      );
    },
    { reported: ["1 requests"], named: [] },
  ],
  [
    "a sequence that ends with a request still held is reported",
    QUEUED_RECONNECT,
    "head",
    (steps) => {
      const last = steps.at(-1);
      if (last === undefined) return;
      last.held = ["registration"];
      last.settled = false;
    },
    { reported: ["4 held", "4 settled"], named: [] },
  ],
  [
    "a U the host left before its registration was sent, carried on the return, is named",
    NEVER_SENT,
    "head",
    (steps) => {
      for (const step of steps.slice(5)) {
        step.listener.splice(
          0,
          Infinity,
          ...step.listener.map((entry) => entry.replace(/^(register|answer) A: /, "$1 A: U "))
        );
        step.follows = ["U", ...step.follows];
      }
    },
    { reported: [], named: [OUTCOMES.neverSent] },
  ],
  [
    "the reversed-send control: main's own unsubscribe and the registration after it, sent in the other order, are reported",
    OWN_UNSUBSCRIBED,
    "head",
    (steps) => {
      const listener = steps[1]?.listener ?? [];
      const [unsubscribe] = listener.splice(
        listener.findIndex((entry) => entry.startsWith("unsubscribe ")),
        1
      );
      if (unsubscribe !== undefined) listener.push(unsubscribe);
    },
    { reported: ["1 requests"], named: [] },
  ],
  [
    "the one-send-missing control: main's own step with one of its two equal registrations left out is reported",
    TWO_EQUAL_REGISTRATIONS,
    "head",
    (steps) => {
      const listener = steps[4]?.listener ?? [];
      const at = listener.lastIndexOf("register B: U agent(B)");
      if (at !== -1) listener.splice(at, 2);
    },
    { reported: ["4 requests"], named: [] },
  ],
  [
    "a subscribe answer whose details differ from main's while its text does not is reported",
    SUBSCRIBED,
    "head",
    (steps) =>
      answerOf(steps[1], "subscribe", (answer) => ({
        ...answer,
        details: { ...(answer.details as object), already: ["U"] },
      })),
    { reported: ["1 answered"], named: [] },
  ],
  [
    "a refusal notice of the session's own U at its return, where both builds carry U, is reported",
    OWN_ACROSS_RETURN,
    "head",
    (steps) => {
      steps[2]?.notices.push("handed: Envoy topics refused: U");
    },
    { reported: ["2 notices"], named: [] },
  ],
  [
    "a subscribe that adds the U main's B carried from A, and answers only that, is f09d4197's class",
    SUBSCRIBED_AT_B,
    "head",
    subscribedAnew(),
    { reported: [], named: [] },
  ],
  [
    "a subscribe that adds the U main's B carried from A and answers a warning main's did not is reported",
    SUBSCRIBED_AT_B,
    "head",
    subscribedAnew("x"),
    { reported: ["2 answered"], named: [] },
  ],
  [
    "a return's first registration without the session's own U is reported though a later one in its step carries U",
    OWN_ACROSS_RETURN,
    "head",
    (steps) => {
      const listener = steps[2]?.listener ?? [];
      const at = listener.findIndex((entry) => entry.startsWith("register A: "));
      if (at !== -1) listener.splice(at, 0, "register A: agent(A)", "answer A: agent(A) = 200");
    },
    { reported: ["2 requests", "2 carried"], named: [] },
  ],
];

describe("the comparison judges a build that differs from main's as f09d4197's class decides", () => {
  test.each(JUDGED)("%s", (_name, scenario, side, change, want) =>
    inRow(async () => {
      const main = await seen("main", scenario);
      expect(compare(scenario, main, main)).toEqual({ unexplained: [], named: [], refused: [] });
      const verdict =
        side === "head"
          ? compare(scenario, changed(main, change), main)
          : compare(scenario, main, changed(main, change));
      expect({
        reported: reported(verdict.unexplained),
        named: [...new Set(verdict.named.map(({ outcome }) => outcome))],
      }).toEqual(want);
    })()
  );

  test("a sequence settles once its held requests are answered", () =>
    inRow(async () => {
      const steps = await seen("main", QUEUED_RECONNECT);
      expect({
        held: steps.map((step) => step.held),
        drained: registrations(steps.at(-1)),
        settled: steps.at(-1)?.settled,
      }).toEqual({
        held: [[], [], ["registration"], ["registration"], []],
        drained: ["A: U agent(A)"],
        settled: true,
      });
    })());

  test("an answer event with no registration held is refused", () =>
    inRow(async () => {
      const scenario: Scenario = {
        start: "plain",
        bRole: false,
        events: [{ kind: "answer", answer: "200" }],
      };
      const { head, main } = await both(scenario);
      expect(compare(scenario, head, main).refused).toEqual([
        "1: answer(200) answers nothing: no registration is held",
      ]);
    })());
});
