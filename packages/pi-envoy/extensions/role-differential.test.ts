import { describe, expect, test } from "bun:test";
import { inRow } from "../test/listener-stand-in";
import {
  type Scenario,
  type Step,
  unexplained,
  useRoleDifferential,
} from "../test/role-differential";

const { both, seen } = useRoleDifferential();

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
];

describe("this build's role half against main's", () => {
  test.each(REVIEWED)(
    "the reviewed order %s differs from main's only as the named classes allow",
    (_name, scenario) =>
      inRow(async () => {
        const { head, main } = await both(scenario);
        expect(unexplained(scenario, head, main)).toEqual([]);
      })()
  );
});

const distinct = (registered: readonly string[]) => [...new Set(registered)];

const FIXED: readonly (readonly [
  string,
  Scenario,
  (steps: readonly Step[]) => unknown,
  unknown,
])[] = [
  [
    "a server's removal of a topic only the role follows keeps it out of the session's next registration",
    { start: "clock", bRole: false, events: [{ kind: "removal", topic: "T" }] },
    (steps) => ({ registered: distinct(steps[1]?.registered ?? []), follows: steps[1]?.follows }),
    { registered: ["A: agent(A)"], follows: ["agent(A)"] },
  ],
  [
    "a role topic the session file records as removed shows no frame while the read of the session's row fails",
    { start: "removed", bRole: false, events: [{ kind: "frame", topic: "T", stored: "now" }] },
    (steps) => steps[1]?.frame,
    "done",
  ],
  [
    "a move with no session event to a session that records another role carries that role's opening from its first registration",
    { start: "holds", bRole: true, events: [{ kind: "switch", reason: "none" }] },
    (steps) => distinct(steps[1]?.registered ?? []),
    ["B: T V agent(B)"],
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
    "shown",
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

describe("the differences from main's build that a decision allows", () => {
  test.each([
    ["head", ["T", "agent(A)"]],
    ["main", ["agent(A)"]],
  ] as const)(
    "%s build: the departure: an opening of a role the session does not hold stays open across a return whose holder read fails and whose claim the listener answers as already the session's, which reopens nothing on main",
    (build, want) =>
      inRow(async () => {
        const steps = await seen(build, {
          start: "opened",
          bRole: false,
          events: [
            { kind: "switch", reason: "new" },
            { kind: "reads", interest: "known", holder: "unknown" },
            { kind: "switch", reason: "resume" },
          ],
        });
        expect({ claims: steps[3]?.claimed.length, follows: steps[3]?.follows }).toEqual({
          claims: 1,
          follows: want,
        });
      })()
  );

  test.each([
    ["head", []],
    ["main", ["B: T V"]],
  ] as const)(
    "%s build: a late claim completes only in the visit that started it: a claim answered after a fork into a session that records its role leaves that session's own role topics in its row, where main's takes them out and registers them again",
    (build, taken) =>
      inRow(async () => {
        const steps = await seen(build, {
          start: "holds",
          bRole: true,
          events: [
            { kind: "claim", role: "S" },
            { kind: "switch", reason: "fork" },
            { kind: "reads", interest: "held", holder: "known" },
          ],
        });
        expect({
          taken: steps[4]?.unsubscribed.filter((line) => line.startsWith("B: ")),
          follows: steps[4]?.follows,
          granted: steps[4]?.granted,
        }).toEqual({ taken, follows: ["T", "V", "agent(B)"], granted: ["S:B"] });
      })()
  );
});
