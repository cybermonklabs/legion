import { describe, expect, test } from "bun:test";
import { inRow } from "../test/listener-stand-in";
import {
  compare,
  type Difference,
  OUTCOMES,
  type Scenario,
  type Step,
  type ToolAnswer,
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
const SEED_3_22: Scenario = {
  start: "holds",
  bRole: true,
  sharedT: false,
  events: [
    { kind: "subscribe", topic: "T" },
    { kind: "claim", role: "S" },
    { kind: "claim", role: "S" },
    { kind: "claim", role: "R" },
    { kind: "switch", reason: "none" },
    { kind: "childRemoval", topic: "T" },
  ],
};
const SEED_3_30: Scenario = {
  start: "opened",
  bRole: false,
  events: [
    { kind: "claim", role: "R" },
    { kind: "subscribe" },
    { kind: "switch", reason: "none" },
    { kind: "hold" },
    { kind: "answer", answer: "lost" },
  ],
};
const SEED_3_136: Scenario = {
  start: "removed",
  bRole: true,
  sharedT: false,
  events: [
    { kind: "claim", role: "S" },
    { kind: "subscribe", topic: "T" },
    { kind: "switch", reason: "fork" },
    { kind: "switch", reason: "none" },
    { kind: "claim", role: "S" },
  ],
};
const SEED_3_144: Scenario = {
  start: "opened",
  bRole: false,
  sharedT: false,
  events: [
    { kind: "removal", topic: "T" },
    { kind: "subscribe", topic: "T" },
    { kind: "switch", reason: "resume" },
    { kind: "reads", interest: "unknown", holder: "held" },
    { kind: "claim", role: "R" },
  ],
};
const SEED_3_156: Scenario = {
  start: "own",
  bRole: true,
  sharedT: false,
  events: [
    { kind: "claim", role: "R" },
    { kind: "reads", interest: "unknown", holder: "held" },
    { kind: "subscribe", topic: "O" },
    { kind: "switch", reason: "none" },
    { kind: "switch", reason: "none" },
    { kind: "frame", topic: "T", stored: "between" },
  ],
};
const SEED_3_172: Scenario = {
  start: "clock",
  bRole: false,
  sharedT: false,
  events: [
    { kind: "switch", reason: "none", to: "B" },
    { kind: "child", topic: "T" },
    { kind: "switch", reason: "resume", to: "A" },
    { kind: "switch", reason: "resume", to: "B" },
    { kind: "heartbeat" },
    { kind: "heartbeat" },
  ],
};
const SEED_3_393: Scenario = {
  start: "clock",
  bRole: true,
  events: [
    { kind: "claimed", answer: "409" },
    { kind: "reads", interest: "unknown", holder: "held" },
    { kind: "switch", reason: "resume" },
    { kind: "switch", reason: "none" },
    { kind: "claim", role: "R" },
  ],
};
const SEED_3_95: Scenario = {
  start: "opened",
  bRole: false,
  sharedT: true,
  events: [
    { kind: "subscribe" },
    { kind: "claim", role: "S" },
    { kind: "subscribe", topic: "O" },
    { kind: "switch", reason: "new", to: "B" },
    { kind: "claimed", answer: "grant" },
    { kind: "switch", reason: "resume", to: "A" },
    { kind: "childRemoval", topic: "T" },
    { kind: "switch", reason: "none", to: "B" },
  ],
};
const CLAIM_ABA: Scenario = {
  start: "opened",
  bRole: false,
  events: [
    { kind: "switch", reason: "resume", to: "B" },
    { kind: "claim", role: "R" },
    { kind: "switch", reason: "resume", to: "A" },
    { kind: "switch", reason: "resume", to: "B" },
  ],
};
const nothingClaimed = (answer: ToolAnswer): ToolAnswer => ({
  ...answer,
  text: `the session moved from ${answer.session} to ${answer.session} while its claim of role R ran; nothing was claimed`,
  details: {},
  error: "isError",
});
const SEED_1_16: Scenario = {
  start: "plain",
  bRole: false,
  sharedT: true,
  events: [
    { kind: "claim", role: "S" },
    { kind: "reads", interest: "held", holder: "known" },
    { kind: "unsubscribe" },
    { kind: "switch", reason: "new", to: "B" },
    { kind: "switch", reason: "none", to: "C" },
    { kind: "switch", reason: "resume", to: "B" },
    { kind: "claim", role: "R" },
  ],
};
const OWN_AGAIN: Scenario = {
  start: "own",
  bRole: false,
  events: [
    { kind: "hold" },
    { kind: "subscribe" },
    { kind: "switch", reason: "new", to: "B" },
    { kind: "answer", answer: "200" },
  ],
};
const SEED_2_135: Scenario = {
  start: "opened",
  bRole: false,
  sharedT: false,
  events: [
    { kind: "reads", interest: "held", holder: "held" },
    { kind: "subscribe" },
    { kind: "switch", reason: "new", to: "B" },
    { kind: "frame", topic: "T", stored: "before" },
    { kind: "claimed", answer: "409" },
    { kind: "hold" },
    { kind: "reads", interest: "known", holder: "known" },
    { kind: "answer", answer: "403U" },
    { kind: "claimed", answer: "409self" },
  ],
};
const DISOWNED: Scenario = {
  start: "plain",
  bRole: false,
  events: [
    { kind: "switch", reason: "new", to: "C" },
    { kind: "drop" },
    { kind: "subscribe" },
    { kind: "switch", reason: "resume", to: "A" },
    { kind: "drop" },
    { kind: "subscribe" },
    { kind: "move", to: "C" },
    { kind: "unsubscribe" },
    { kind: "reads", interest: "unknown", holder: "known" },
    { kind: "heartbeat" },
    { kind: "switch", reason: "resume", to: "A" },
    { kind: "switch", reason: "resume", to: "C" },
  ],
};
const disownedFollows = (steps: readonly Step[]) => ({
  visit: steps[10]?.follows,
  back: steps[11]?.follows,
  returned: steps[13]?.follows,
});
const DISOWNED_WANT = {
  visit: ["agent(C)"],
  back: ["U", "agent(A)"],
  returned: ["agent(C)"],
};
const SEED_2_62: Scenario = {
  start: "clock",
  bRole: false,
  sharedT: false,
  events: [
    { kind: "claim", role: "R" },
    { kind: "childRemoval", topic: "T" },
    { kind: "switch", reason: "resume", to: "C" },
    { kind: "subscribe", topic: "T" },
    { kind: "reads", interest: "known", holder: "known" },
    { kind: "reads", interest: "unknown", holder: "held" },
    { kind: "unsubscribe" },
    { kind: "claim", role: "R" },
    { kind: "unsubscribe" },
    { kind: "switch", reason: "fork", to: "B" },
  ],
};
const SEED_2_313: Scenario = {
  start: "opened",
  bRole: false,
  events: [
    { kind: "reads", interest: "known", holder: "unknown" },
    { kind: "switch", reason: "resume", to: "B" },
    { kind: "subscribe", topic: "T" },
    { kind: "switch", reason: "none", to: "A" },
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
  [
    "22, a return whose row read is held, to a session that subscribed T, after the other session's hold of a role naming T it never subscribed ends",
    {
      start: "plain",
      bRole: false,
      events: [
        { kind: "subscribe", topic: "T" },
        { kind: "switch", reason: "new" },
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
    "23, a subscribe and an unsubscribe of U, both accepted while the session's opening row read is held",
    {
      start: "plain",
      bRole: false,
      events: [
        { kind: "reads", interest: "held", holder: "known" },
        { kind: "switch", reason: "new" },
        { kind: "subscribe" },
        { kind: "unsubscribe" },
        { kind: "reads", interest: "known", holder: "known" },
      ],
    },
  ],
  [
    "24, two subscribes of U from B, the first held, around silent moves to A and back, then an unsubscribe in B and a switch to A",
    {
      start: "plain",
      bRole: false,
      events: [
        { kind: "switch", reason: "new" },
        { kind: "park" },
        { kind: "subscribe" },
        { kind: "subscribe" },
        { kind: "move", to: "A" },
        { kind: "answer", answer: "200" },
        { kind: "move", to: "B" },
        { kind: "unsubscribe" },
        { kind: "switch", reason: "resume", to: "A" },
      ],
    },
  ],
  [
    "25, a return to a session whose own subscribe of T met a 503, after the other session's accepted T, claim of R and removal of T",
    {
      start: "plain",
      bRole: false,
      events: [
        { kind: "park" },
        { kind: "subscribe", topic: "T" },
        { kind: "answer", answer: "503" },
        { kind: "switch", reason: "new" },
        { kind: "subscribe", topic: "T" },
        { kind: "claim", role: "R" },
        { kind: "claimed", answer: "grant" },
        { kind: "removal", topic: "T" },
        { kind: "switch", reason: "resume" },
      ],
    },
  ],
  [
    "26, a return to a session whose accepted subscribe of T lost its replay-state write",
    {
      start: "plain",
      bRole: false,
      events: [
        { kind: "drop" },
        { kind: "subscribe", topic: "T" },
        { kind: "switch", reason: "new" },
        { kind: "switch", reason: "resume" },
      ],
    },
  ],
  [
    "27, a reconnect while a return's row read is held, to a session whose own subscribe of U met a 503",
    {
      start: "plain",
      bRole: false,
      events: [
        { kind: "park" },
        { kind: "subscribe" },
        { kind: "answer", answer: "503" },
        { kind: "switch", reason: "new" },
        { kind: "reads", interest: "held", holder: "known" },
        { kind: "switch", reason: "resume" },
        { kind: "hold" },
      ],
    },
  ],
  [
    "28, a subscribe of U after a silent move back to A, then a switch to C before A's pass and a return to A",
    {
      start: "plain",
      bRole: false,
      events: [
        { kind: "switch", reason: "new", to: "B" },
        { kind: "move", to: "A" },
        { kind: "subscribe" },
        { kind: "switch", reason: "new", to: "C" },
        { kind: "switch", reason: "resume", to: "A" },
      ],
    },
  ],
  [
    "29, the left session's failed row read answered while a return to a session with a 503'd U waits on its own",
    {
      start: "plain",
      bRole: false,
      events: [
        { kind: "switch", reason: "new" },
        { kind: "park" },
        { kind: "subscribe" },
        { kind: "answer", answer: "503" },
        { kind: "reads", interest: "held", holder: "known" },
        { kind: "switch", reason: "resume" },
        { kind: "switch", reason: "resume" },
        { kind: "read", answer: "unknown" },
        { kind: "reads", interest: "known", holder: "known" },
      ],
    },
  ],
  ["30, seed 3's #22: B's grant of R after main carried A's T into B", SEED_3_22],
  ["31, seed 3's #30: B's 409-self opening after main carried A's T into B", SEED_3_30],
  ["32, seed 3's #136: the window after a silent move back to A", SEED_3_136],
  ["33, seed 3's #144: B's grant of R after main carried A's own T into B", SEED_3_144],
  ["34, seed 3's #156: the windows after two silent moves", SEED_3_156],
  ["35, seed 3's #172, as resumes: B's release of its former child T on a return", SEED_3_172],
  ["36, seed 3's #393: the window after a silent move back to A", SEED_3_393],
  [
    "37, seed 2's #313: a return to R's holder after B's own T, with holder reads failing",
    SEED_2_313,
  ],
  [
    "38, seed 2's #79: the session's own T after its claim of R, naming T, lands once the host left",
    {
      start: "plain",
      bRole: false,
      events: [
        { kind: "subscribe", topic: "T" },
        { kind: "claim", role: "R" },
        { kind: "switch", reason: "new", to: "B" },
      ],
    },
  ],
  [
    "40, seed 2's #177: the role_set answer of a claim of R that lands after the host left and came back",
    {
      start: "opened",
      bRole: false,
      events: [
        { kind: "switch", reason: "resume", to: "B" },
        { kind: "claim", role: "R" },
        { kind: "switch", reason: "resume", to: "A" },
        { kind: "switch", reason: "resume", to: "B" },
      ],
    },
  ],
  [
    "41, seed 1's #200: a subscribe of another session's agent subject while the plugin is still on that session after a silent move",
    {
      start: "plain",
      bRole: false,
      events: [{ kind: "move", to: "C" }, { kind: "subscribe", topic: "O" }, { kind: "heartbeat" }],
    },
  ],
  [
    "42, seed 3's #95: a registration main sends after taking a foreign T back, beside this head's equal one",
    SEED_3_95,
  ],
  [
    "43, seed 2's #11: a repeated subscribe of the session's own U before a switch",
    {
      start: "own",
      bRole: true,
      sharedT: false,
      events: [
        { kind: "hold" },
        { kind: "subscribe", topic: "P" },
        { kind: "claimed", answer: "409self" },
        { kind: "park" },
        { kind: "answer", answer: "503" },
        { kind: "reads", interest: "held", holder: "known" },
        { kind: "subscribe" },
        { kind: "switch", reason: "resume", to: "B" },
        { kind: "claimed", answer: "grant" },
        { kind: "answer", answer: "lost" },
      ],
    },
  ],
  [
    "44, seed 2's #135: main's two registrations after refusing a foreign U, beside this head's one",
    SEED_2_135,
  ],
  [
    "45, seed 3's #139: main's registration after its unsubscribe of a foreign U, beside this head's retry of a lost answer",
    {
      start: "own",
      bRole: false,
      sharedT: false,
      events: [
        { kind: "claim", role: "R" },
        { kind: "switch", reason: "resume", to: "C" },
        { kind: "hold" },
        { kind: "reads", interest: "held", holder: "unknown" },
        { kind: "claimed", answer: "grant" },
        { kind: "unsubscribe" },
        { kind: "answer", answer: "lost" },
        { kind: "heartbeat" },
      ],
    },
  ],
  [
    "46, seed 2's #237 at the candidate: U subscribed on the host during a silent move, answered already, then the move applies",
    {
      start: "plain",
      bRole: false,
      events: [
        { kind: "subscribe" },
        { kind: "move", to: "B" },
        { kind: "subscribe" },
        { kind: "heartbeat" },
      ],
    },
  ],
  [
    "47, seed 3's #240 at the candidate: a held role's T registered only after R's own claim, where neither build follows the held role's V",
    {
      start: "clock",
      bRole: true,
      sharedT: true,
      events: [
        { kind: "unsubscribe" },
        { kind: "switch", reason: "resume", to: "C" },
        { kind: "child", topic: "T" },
        { kind: "switch", reason: "fork", to: "B" },
        { kind: "switch", reason: "resume", to: "C" },
        { kind: "claim", role: "R" },
        { kind: "move", to: "A" },
        { kind: "reads", interest: "held", holder: "known" },
        { kind: "claim", role: "S" },
        { kind: "heartbeat" },
      ],
    },
  ],
  [
    "48, seed 2's #62: C's own T not carried into the fork B, whose listener hold of R the plugin does not hold after the queued role_set's 409",
    SEED_2_62,
  ],
];

describe("this build's role half against main's", () => {
  test.each(REVIEWED)(
    "the reviewed order %s differs from main's only as f09d4197's class allows",
    (_name, scenario) =>
      inRow(async () => {
        const { head, main } = await both(scenario);
        const { unexplained, named } = compare(scenario, head, main);
        expect({ unexplained, named }).toEqual({ unexplained: [], named: [] });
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
        { kind: "switch", reason: "resume" },
        { kind: "answer", answer: "403T" },
        { kind: "switch", reason: "resume" },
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

describe("an owed follow's scope: orders main itself fails, checked on this build only", () => {
  test("this build: an unsubscribe after a silent move to C is C's call, so C's own owed U goes and A's own owed U survives to A's return", () =>
    inRow(async () =>
      expect(disownedFollows(await seen("head", DISOWNED))).toEqual(DISOWNED_WANT)
    )());

  test("the disown-scope row catches a scope that clears A's owed U or keeps C's", () =>
    inRow(async () => {
      const main = await seen("main", DISOWNED);
      const scoped = changed(main, (steps) => {
        const back = steps[11];
        if (back !== undefined && !back.follows.includes("U"))
          back.follows = ["U", ...back.follows];
      });
      const keptForC = changed(scoped, (steps) => {
        for (const step of steps.slice(10)) {
          if (step.bound === "C" && !step.follows.includes("U")) {
            step.follows = ["U", ...step.follows];
          }
        }
      });
      expect({
        scoped: disownedFollows(scoped),
        clearedForA: disownedFollows(main),
        keptForC: disownedFollows(keptForC),
      }).toEqual({
        scoped: DISOWNED_WANT,
        clearedForA: { visit: ["agent(C)"], back: ["agent(A)"], returned: ["agent(C)"] },
        keptForC: {
          visit: ["U", "agent(C)"],
          back: ["U", "agent(A)"],
          returned: ["U", "agent(C)"],
        },
      });
    })());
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
  (change: (answer: ToolAnswer) => ToolAnswer = (answer) => answer) =>
  (steps: Step[]): void => {
    dropFrom(steps, 1, "U", 1);
    answerOf(steps[2], "subscribe", (answer) =>
      change({ ...answer, text: "Subscribed: U", details: { added: ["U"], already: [] } })
    );
  };
const SEED_1_183: Scenario = {
  start: "own",
  bRole: true,
  events: [
    { kind: "switch", reason: "new" },
    { kind: "subscribe" },
    { kind: "switch", reason: "none" },
    { kind: "reads", interest: "unknown", holder: "unknown" },
  ],
};
const FOREIGN_FRAME: Scenario = {
  start: "own",
  bRole: true,
  events: [
    { kind: "switch", reason: "resume" },
    { kind: "frame", topic: "U", stored: "now" },
  ],
};
const skippedAtB =
  (frame: string) =>
  (steps: Step[]): void => {
    dropFrom(steps, 1, "U");
    const step = steps[2];
    if (step !== undefined) step.frame = frame;
  };
const refusalNotice = (token: string) =>
  `handed: envoy:\n  notice: Envoy topics refused\n  topics: ${token}\n  reason: topic_not_in_project`;
const replaced = (steps: Step[], at: number, from: string, to: readonly string[]): void => {
  const listener = steps[at]?.listener ?? [];
  const index = listener.indexOf(from);
  if (index !== -1) listener.splice(index, 1, ...to);
};
const ROW_CARRIED: Scenario = {
  start: "own",
  bRole: true,
  events: [
    { kind: "reads", interest: "unknown", holder: "known" },
    { kind: "subscribe", topic: "P" },
    { kind: "switch", reason: "resume", to: "B" },
    { kind: "reads", interest: "known", holder: "held" },
    { kind: "switch", reason: "resume", to: "A" },
    { kind: "unsubscribe" },
    { kind: "switch", reason: "none", to: "B" },
  ],
};
const restoredFromRow =
  (alsoDropped?: string) =>
  (steps: Step[]): void => {
    dropFrom(steps, 3, "U", 4);
    dropFrom(steps, 7, "U");
    if (alsoDropped !== undefined) dropFrom(steps, 8, alsoDropped);
  };
const RELEASED_ELSEWHERE: Scenario = {
  start: "clock",
  bRole: false,
  sharedT: false,
  events: [
    { kind: "claim", role: "R" },
    { kind: "childRemoval", topic: "T" },
    { kind: "switch", reason: "resume", to: "C" },
    { kind: "subscribe", topic: "T" },
    { kind: "reads", interest: "known", holder: "known" },
    { kind: "reads", interest: "unknown", holder: "held" },
    { kind: "unsubscribe" },
    { kind: "claim", role: "R" },
    { kind: "unsubscribe" },
    { kind: "switch", reason: "fork", to: "B" },
  ],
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
    subscribedAnew((answer) => ({
      ...answer,
      text: `${answer.text}\nWarnings: x`,
      details: { ...(answer.details as object), warnings: ["x"] },
    })),
    { reported: ["2 answered"], named: [] },
  ],
  [
    "a subscribe that adds the U main's B carried from A twice is reported",
    SUBSCRIBED_AT_B,
    "head",
    subscribedAnew((answer) => ({
      ...answer,
      text: "Subscribed: U, U",
      details: { added: ["U", "U"], already: [] },
    })),
    { reported: ["2 answered"], named: [] },
  ],
  [
    "a subscribe that adds the U main's B carried from A, answered as another session's call, is reported",
    SUBSCRIBED_AT_B,
    "head",
    subscribedAnew((answer) => ({ ...answer, session: "A" })),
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
  [
    "an unsubscribe of the returning session's own U beside the T and V main's unsubscribe takes out is reported",
    SEED_1_183,
    "head",
    (steps) => replaced(steps, 3, "unsubscribe A: T V", ["unsubscribe A: T U V"]),
    { reported: ["3 requests"], named: [] },
  ],
  [
    "a frame of the U main's B carried from A, shown by main and answered done unshown here, is f09d4197's class",
    FOREIGN_FRAME,
    "head",
    skippedAtB("not shown, received,done"),
    { reported: [], named: [] },
  ],
  [
    "the same frame answered with an extra nak here is reported",
    FOREIGN_FRAME,
    "head",
    skippedAtB("not shown, received,nak,done"),
    { reported: ["2 frame"], named: [] },
  ],
  [
    "a build already on the session a silent move went to, while main's is still on the session it left, is reported",
    SEED_3_393,
    "head",
    (steps) => {
      const step = steps[4];
      if (step !== undefined) step.follows = ["T", "agent(A)"];
    },
    { reported: ["4 follows"], named: [] },
  ],
  [
    "a session's own role subject dropped in the window after a silent move away from it is reported",
    SEED_3_136,
    "head",
    (steps) => {
      const step = steps[4];
      if (step !== undefined) step.follows = step.follows.filter((each) => each !== "V");
    },
    { reported: ["4 follows"], named: [] },
  ],
  [
    "a catch-up registration carrying a token main's row never held is reported",
    SEED_3_144,
    "head",
    (steps) => {
      steps[6]?.listener.push("register B: T U agent(B)", "answer B: T U agent(B) = 200");
    },
    { reported: ["6 requests"], named: [] },
  ],
  [
    "a release of a token main never carried is reported",
    SEED_3_172,
    "head",
    (steps) => {
      steps[4]?.listener.unshift("unsubscribe B: U");
    },
    { reported: ["4 requests"], named: [] },
  ],
  [
    "the inbound-restored notices with no catch-up registration in their step are reported",
    SEED_3_30,
    "head",
    (steps) => {
      steps[6]?.notices.push("held: envoy:\n  notice: Envoy inbound restored");
      steps[6]?.noted.push("envoy: inbound messages are back");
    },
    { reported: ["6 noted", "6 notices"], named: [] },
  ],
  [
    "main's B restoring A's U from the row main itself carried it into is f09d4197's class",
    ROW_CARRIED,
    "head",
    restoredFromRow(),
    { reported: [], named: [] },
  ],
  [
    "the same, with B's own role subject V also missing here, is reported",
    ROW_CARRIED,
    "head",
    restoredFromRow("V"),
    { reported: ["8 requests", "8 follows", "8 carried"], named: [] },
  ],
  [
    "an extra unsubscribe here of a T that only another session subscribed is f09d4197's class",
    RELEASED_ELSEWHERE,
    "head",
    (steps) => {
      steps[11]?.listener.push("unsubscribe A: T");
    },
    { reported: [], named: [] },
  ],
  [
    "an extra unsubscribe here of a T the session subscribed itself is reported",
    RELEASED_ELSEWHERE,
    "head",
    (steps) => {
      steps[11]?.listener.push("unsubscribe C: T");
    },
    { reported: ["11 requests"], named: [] },
  ],
  [
    "a return to R's holder missing the T main closed at B and B's tool carried back is f09d4197's class",
    SEED_2_313,
    "head",
    (steps) => dropFrom(steps, 4, "T"),
    { reported: [], named: [] },
  ],
  [
    "the same return missing T while holder reads are answered is reported",
    {
      start: "opened",
      bRole: false,
      events: SEED_2_313.events.slice(1),
    },
    "head",
    (steps) => dropFrom(steps, 3, "T"),
    { reported: ["3 requests", "3 follows", "3 carried", "4 follows", "4 carried"], named: [] },
  ],
  [
    "a different role_set answer to a claim whose host left and came back is named as the tool-aba answer",
    CLAIM_ABA,
    "head",
    (steps) => answerOf(steps[5], "role_set", nothingClaimed),
    { reported: [], named: [OUTCOMES.leftCall] },
  ],
  [
    "a different role_set answer to a claim whose host stayed is reported",
    {
      start: "plain",
      bRole: false,
      events: [
        { kind: "claim", role: "R" },
        { kind: "claimed", answer: "grant" },
      ],
    },
    "head",
    (steps) => answerOf(steps[2], "role_set", nothingClaimed),
    { reported: ["2 answered"], named: [] },
  ],
  [
    "a fork that registers a grant's role topic only after its own claim, where the grant landed for the left session after the fork, is f09d4197's class",
    {
      start: "clock",
      bRole: false,
      sharedT: false,
      events: [
        { kind: "heartbeat" },
        { kind: "reads", interest: "held", holder: "known" },
        { kind: "claim", role: "S" },
        { kind: "switch", reason: "fork", to: "B" },
        { kind: "reads", interest: "held", holder: "held" },
      ],
    },
    "head",
    (steps) => {
      const listener = steps[6]?.listener ?? [];
      replaced(steps, 6, "register B: V agent(B)", ["register B: agent(B)"]);
      replaced(steps, 6, "answer B: V agent(B) = 200", ["answer B: agent(B) = 200"]);
      listener.splice(
        listener.indexOf("claimed B S = 409self") + 1,
        0,
        "register B: V agent(B)",
        "answer B: V agent(B) = 200"
      );
    },
    { reported: [], named: [] },
  ],
  [
    "a fork without the role topic of a grant that landed before the fork is reported",
    {
      start: "plain",
      bRole: false,
      events: [
        { kind: "claim", role: "R" },
        { kind: "claimed", answer: "grant" },
        { kind: "switch", reason: "fork", to: "B" },
      ],
    },
    "head",
    (steps) => dropFrom(steps, 3, "T"),
    { reported: ["3 requests", "3 follows", "4 follows"], named: [] },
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

  test("a refusal notice of a token this head restored, with no refusal of that token in its step, is reported", () =>
    inRow(async () => {
      const main = await seen("main", UNSUBSCRIBED_AWAY);
      const lost = changed(main, (steps) => {
        dropFrom(steps, 3, "U");
        const frame = steps[4];
        if (frame !== undefined) frame.frame = "not shown, received,done";
      });
      const noticed = changed(main, (steps) => {
        steps[3]?.notices.push(refusalNotice("U"));
      });
      expect({
        restored: reported(compare(UNSUBSCRIBED_AWAY, main, lost).unexplained),
        noticed: reported(compare(UNSUBSCRIBED_AWAY, noticed, lost).unexplained),
      }).toEqual({ restored: [], noticed: ["3 notices"] });
    })());

  test("the take-back pairing control: main's registrations of a session beyond this head's and beyond main's debt are reported", () =>
    inRow(async () => {
      const main = await seen("main", SEED_3_95);
      const left = changed(main, (steps) => {
        for (const token of ["T", "U"]) {
          dropFrom(steps, 4, token, 5);
          dropFrom(steps, 8, token);
        }
        const step = steps[5];
        if (step !== undefined) {
          step.listener = step.listener.filter((entry) => entry !== "unsubscribe B: T");
        }
      });
      const surplus = changed(main, (steps) => {
        const listener = steps[8]?.listener ?? [];
        const sent = ["register B: T U agent(B)", "answer B: T U agent(B) = 200"];
        listener.splice(listener.indexOf(sent[1] ?? "") + 1, 0, ...sent, ...sent);
      });
      expect({
        paired: reported(compare(SEED_3_95, left, main).unexplained),
        surplus: reported(compare(SEED_3_95, left, surplus).unexplained),
      }).toEqual({ paired: [], surplus: ["8 requests", "8 carried"] });
    })());

  test("the owned-fate control: a repeated subscribe keeps the session's U only while the session owns it", () =>
    inRow(async () => {
      const main = await seen("main", OWN_AGAIN);
      const left = changed(main, (steps) => {
        for (const step of steps.slice(3)) {
          step.listener = step.listener.map((entry) =>
            /^(register|answer) B: /.test(entry) ? without("U")(entry) : entry
          );
          step.follows = step.follows.filter((each) => each !== "U");
        }
      });
      const refusedAtStart = (steps: Step[]): void => {
        replaced(steps, 0, "answer A: U agent(A) = 200", ["answer A: U agent(A) = 403U"]);
      };
      expect({
        owned: reported(compare(OWN_AGAIN, left, main).unexplained),
        refused: reported(
          compare(OWN_AGAIN, changed(left, refusedAtStart), changed(main, refusedAtStart))
            .unexplained
        ),
      }).toEqual({ owned: [], refused: ["3 follows"] });
    })());

  test("the bound-session control: a session the plugin is still bound to may lack a role topic only while the step's grants give it to another session", () =>
    inRow(async () => {
      const main = await seen("main", SEED_3_156);
      const settled = changed(main, (steps) => {
        const step = steps[7];
        if (step !== undefined) step.follows = step.follows.filter((each) => each !== "T");
      });
      const ungranted = changed(main, (steps) => {
        const step = steps[7];
        if (step !== undefined) {
          step.granted = [];
          step.holders = [];
        }
      });
      expect({
        granted: reported(compare(SEED_3_156, settled, main).unexplained),
        ungranted: reported(compare(SEED_3_156, settled, ungranted).unexplained),
      }).toEqual({ granted: [], ungranted: ["7 follows"] });
    })());

  test("the as-of-place control: main's take-back of a late grant's topic is judged as of its place in the log", () =>
    inRow(async () => {
      const main = await seen("main", SEED_1_16);
      const left = changed(main, (steps) => {
        const step = steps[8];
        if (step === undefined) return;
        step.listener = step.listener
          .filter((entry) => entry !== "unsubscribe B: V")
          .map((entry) => entry.replace(/^(register|answer) B: T V agent\(B\)/, "$1 B: agent(B)"));
      });
      const early = changed(main, (steps) => {
        const listener = steps[8]?.listener ?? [];
        listener.splice(listener.indexOf("unsubscribe B: V"), 1);
        listener.unshift("unsubscribe B: V");
      });
      expect({
        inPlace: reported(compare(SEED_1_16, left, main).unexplained),
        beforeTheGrant: reported(compare(SEED_1_16, left, early).unexplained),
      }).toEqual({ inPlace: [], beforeTheGrant: ["8 requests"] });
    })());

  test("the holder control: a held role's subject is the holder's own while main follows the role's other subjects", () =>
    inRow(async () => {
      const held: Scenario = {
        start: "plain",
        bRole: false,
        sharedT: true,
        events: [
          { kind: "claim", role: "S" },
          { kind: "claimed", answer: "grant" },
          { kind: "heartbeat" },
        ],
      };
      const main = await seen("main", held);
      const lost = changed(main, (steps) => dropFrom(steps, 3, "T"));
      expect(reported(compare(held, lost, main).unexplained)).toEqual([
        "3 requests",
        "3 follows",
        "4 follows",
      ]);
    })());

  test("the goal control: another session's own T may be missing here only while both builds name the same holders and records, and the session records no role naming T", () =>
    inRow(async () => {
      const main = await seen("main", SEED_2_62);
      const left = changed(main, (steps) => {
        replaced(steps, 11, "register B: T agent(B)", ["register B: agent(B)"]);
        replaced(steps, 11, "answer B: T agent(B) = 200", ["answer B: agent(B) = 200"]);
        const step = steps[11];
        if (step !== undefined) step.follows = step.follows.filter((each) => each !== "T");
      });
      const heldElsewhere = changed(left, (steps) => {
        const step = steps[11];
        if (step !== undefined) step.holders = [];
      });
      const recordedHere = (steps: Step[]) => {
        const step = steps[11];
        if (step !== undefined) step.recorded = { ...step.recorded, B: "R" };
      };
      expect({
        alike: reported(compare(SEED_2_62, left, main).unexplained),
        unlike: reported(compare(SEED_2_62, heldElsewhere, main).unexplained),
        recordedHere: reported(
          compare(SEED_2_62, changed(left, recordedHere), changed(main, recordedHere)).unexplained
        ),
      }).toEqual({
        alike: [],
        unlike: ["11 requests", "11 follows"],
        recordedHere: ["11 requests", "11 follows"],
      });
    })());

  test("another session's tool ownership cannot excuse a continuing grant's topic loss", () =>
    inRow(async () => {
      const scenario: Scenario = {
        start: "plain",
        bRole: false,
        events: [
          { kind: "subscribe", topic: "T" },
          { kind: "claim", role: "R" },
          { kind: "claimed", answer: "grant" },
          { kind: "reads", interest: "held", holder: "known" },
          { kind: "switch", reason: "fork", to: "B" },
        ],
      };
      const main = await seen("main", scenario);
      expect(main[5]?.bound).toBe("B");
      expect(main[5]?.granted).toContain("R:A");
      expect(main[5]?.recorded.B).toBeUndefined();
      expect(main[5]?.follows).toContain("T");
      const lost = changed(main, (steps) => dropFrom(steps, 5, "T", 5));
      expect(
        compare(scenario, lost, main).unexplained.some(
          ({ at, field }) => at === 5 && field === "follows"
        )
      ).toBe(true);
    })());

  test.each([
    { label: "initial registration and answer", step: 3, silentMoves: false },
    { label: "later heartbeat", step: 4, silentMoves: false },
    { label: "heartbeat after silent C/B moves", step: 6, silentMoves: true },
  ] as const)(
    "another session's tool ownership cannot excuse a child's registered topic loss: %p",
    ({ step: corruptAt, silentMoves }) =>
      inRow(async () => {
        const scenario: Scenario = {
          start: "plain",
          bRole: false,
          events: [
            { kind: "subscribe", topic: "T" },
            { kind: "switch", reason: "new", to: "B" },
            { kind: "child", topic: "T" },
            ...(silentMoves
              ? ([
                  { kind: "move", to: "C" },
                  { kind: "move", to: "B" },
                ] as const)
              : []),
            { kind: "heartbeat" },
          ],
        };
        const main = await seen("main", scenario);
        expect(main[1]?.listener).toContain("register A: T agent(A)");
        expect(main[1]?.listener).toContain("answer A: T agent(A) = 200");
        expect(main[1]?.answered.find(({ tool }) => tool === "subscribe")).toMatchObject({
          session: "A",
          call: 1,
          details: { added: ["T"] },
        });
        expect(main[2]?.bound).toBe("B");
        expect(main[3]?.answered.find(({ tool }) => tool === "child")).toEqual({
          tool: "child",
          call: 3,
          session: "B",
          text: "refused []",
          details: { added: ["T"], already: [], refused: [] },
        });
        expect(main[3]?.listener).toEqual(["register B: T agent(B)", "answer B: T agent(B) = 200"]);
        expect(main[3]).toMatchObject({
          active: "B",
          bound: "B",
          granted: [],
          holders: [],
          held: [],
          settled: true,
        });
        expect(main[3]?.recorded.B).toBeUndefined();
        if (silentMoves) {
          for (const [at, active] of [
            [4, "C"],
            [5, "B"],
          ] as const) {
            expect(main[at]).toMatchObject({
              event: `move(${active})`,
              active,
              bound: "B",
              listener: [],
              answered: [],
              follows: main[3]?.follows,
              held: [],
              settled: true,
            });
          }
        }
        const heartbeat = main[silentMoves ? 6 : 4];
        expect(heartbeat).toMatchObject({
          event: "heartbeat",
          active: "B",
          bound: "B",
          follows: main[3]?.follows,
          granted: [],
          holders: [],
          held: [],
          settled: true,
        });
        expect(heartbeat?.recorded.B).toBeUndefined();
        expect(heartbeat?.listener).toEqual([
          "register B: T agent(B)",
          "answer B: T agent(B) = 200",
        ]);
        expect(main.at(-1)?.settled).toBe(true);
        expect(compare(scenario, main, main)).toEqual({ unexplained: [], named: [], refused: [] });
        const lost = changed(main, (steps) => {
          const step = steps[corruptAt];
          if (step !== undefined) {
            step.listener.splice(0, Infinity, ...step.listener.map(without("T")));
          }
        });
        expect(lost[corruptAt]?.listener).toEqual([
          "register B: agent(B)",
          "answer B: agent(B) = 200",
        ]);
        expect({ ...lost[corruptAt], listener: main[corruptAt]?.listener }).toEqual(
          main[corruptAt]
        );
        expect(lost.slice(0, corruptAt)).toEqual(main.slice(0, corruptAt));
        expect(lost.slice(corruptAt + 1)).toEqual(main.slice(corruptAt + 1));
        const verdict = compare(scenario, lost, main);
        expect(verdict.named).toEqual([]);
        expect(verdict.refused).toEqual([]);
        expect(verdict.unexplained).toContainEqual({
          at: corruptAt,
          event: corruptAt === 3 ? "child(T)" : "heartbeat",
          field: "requests",
          head: ["register B: agent(B)", "answer B: agent(B) = 200"],
          main: ["register B: T agent(B)", "answer B: T agent(B) = 200"],
        });
      })()
  );

  test("the child cleanup control: actual C/B switches clear B's child T before its heartbeat", () =>
    inRow(async () => {
      const scenario: Scenario = {
        start: "plain",
        bRole: false,
        events: [
          { kind: "switch", reason: "new", to: "B" },
          { kind: "child", topic: "T" },
          { kind: "switch", reason: "new", to: "C" },
          { kind: "switch", reason: "resume", to: "B" },
          { kind: "heartbeat" },
        ],
      };
      const main = await seen("main", scenario);
      expect(main[2]?.answered.find(({ tool }) => tool === "child")).toEqual({
        tool: "child",
        call: 2,
        session: "B",
        text: "refused []",
        details: { added: ["T"], already: [], refused: [] },
      });
      expect(main[2]?.listener).toEqual(["register B: T agent(B)", "answer B: T agent(B) = 200"]);
      expect(main[2]).toMatchObject({
        active: "B",
        bound: "B",
        granted: [],
        holders: [],
        held: [],
        settled: true,
      });
      expect(main[2]?.recorded.B).toBeUndefined();
      expect(main[2]?.follows).not.toContain("T");
      expect(main[3]).toMatchObject({ active: "C", bound: "C" });
      expect(main[4]).toMatchObject({ active: "B", bound: "B" });
      expect(main[5]).toMatchObject({
        event: "heartbeat",
        active: "B",
        bound: "B",
        listener: ["register B: agent(B)", "answer B: agent(B) = 200"],
        granted: [],
        holders: [],
        held: [],
        settled: true,
      });
      expect(main[5]?.recorded.B).toBeUndefined();
      expect(main[5]?.follows).not.toContain("T");
      expect(main.at(-1)?.settled).toBe(true);
      expect(compare(scenario, main, main)).toEqual({ unexplained: [], named: [], refused: [] });
    })());

  test("a formerly foreign topic's frame is compared after the session acquires it", () =>
    inRow(async () => {
      const scenario: Scenario = {
        start: "own",
        bRole: false,
        events: [
          { kind: "switch", reason: "new", to: "B" },
          { kind: "subscribe" },
          { kind: "frame", topic: "U", stored: "now" },
        ],
      };
      const main = await seen("main", scenario);
      expect(main[3]?.frame).toBe("shown, received");
      const separated = changed(main, (steps) => dropFrom(steps, 1, "U", 1));
      const lost = changed(separated, (steps) => {
        const step = steps[3];
        if (step !== undefined) step.frame = "not shown, received,done";
      });
      expect({
        beforeLoss: compare(scenario, separated, main).unexplained,
        reportsFrame: compare(scenario, lost, main).unexplained.some(
          ({ at, field }) => at === 3 && field === "frame"
        ),
      }).toEqual({ beforeLoss: [], reportsFrame: true });
    })());

  test("a take-back credit cannot hide an unrelated later registration", () =>
    inRow(async () => {
      const scenario: Scenario = {
        start: "own",
        bRole: false,
        events: [
          { kind: "switch", reason: "new", to: "B" },
          { kind: "heartbeat" },
          { kind: "heartbeat" },
        ],
      };
      const main = await seen("main", scenario);
      const left = changed(main, (steps) => dropFrom(steps, 1, "U"));
      expect(compare(scenario, left, main).unexplained).toEqual([]);
      const takenBack = changed(main, (steps) => {
        steps[2]?.listener.push("unsubscribe B: U");
      });
      expect(compare(scenario, left, takenBack).unexplained).toEqual([]);
      const later = changed(takenBack, (steps) => {
        steps[3]?.listener.push("register B: U agent(B)", "answer B: U agent(B) = 200");
      });
      expect(
        compare(scenario, left, later).unexplained.some(
          ({ at, field }) => at === 3 && field === "requests"
        )
      ).toBe(true);
    })());

  test("the listener logs the answer it returned: a 403 label naming no token of the registration is a 200", () =>
    inRow(async () => {
      const steps = await seen("main", {
        start: "plain",
        bRole: false,
        events: [{ kind: "hold" }, { kind: "answer", answer: "403T" }],
      });
      expect(steps[2]?.listener).toEqual(["answer A: agent(A) = 200"]);
    })());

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

const SEED_CAUSAL_WINDOWS: readonly (readonly [string, Scenario, Scenario["events"]])[] = [
  [
    "seed 2 #194, A returning behind a held interest read",
    {
      start: "opened",
      bRole: true,
      events: [
        { kind: "read", answer: "known" },
        { kind: "frame", topic: "T", stored: "before" },
        { kind: "frame", topic: "T", stored: "between" },
        { kind: "switch", reason: "none", to: "B" },
        { kind: "reads", interest: "held", holder: "unknown" },
        { kind: "move", to: "C" },
        { kind: "claimed", answer: "409" },
        { kind: "move", to: "B" },
        { kind: "switch", reason: "resume", to: "A" },
      ],
    },
    [{ kind: "reads", interest: "known", holder: "known" }, { kind: "heartbeat" }],
  ],
  [
    "seed 3 #188, A returning behind two role calls",
    {
      start: "holds",
      bRole: true,
      events: [
        { kind: "claim", role: "S" },
        { kind: "unsubscribe" },
        { kind: "childRemoval", topic: "T" },
        { kind: "claim", role: "S" },
        { kind: "switch", reason: "new", to: "B" },
        { kind: "switch", reason: "resume", to: "A" },
        { kind: "reads", interest: "known", holder: "held" },
      ],
    },
    [
      { kind: "claimed", answer: "grant" },
      { kind: "claimed", answer: "grant" },
      { kind: "reads", interest: "known", holder: "known" },
      { kind: "heartbeat" },
    ],
  ],
  [
    "seed 3 #342, A returning while B's role call waits",
    {
      start: "clock",
      bRole: true,
      events: [
        { kind: "frame", topic: "U", stored: "now" },
        { kind: "switch", reason: "new", to: "B" },
        { kind: "reads", interest: "unknown", holder: "held" },
        { kind: "claim", role: "S" },
        { kind: "switch", reason: "none", to: "C" },
        { kind: "switch", reason: "resume", to: "A" },
      ],
    },
    [
      { kind: "claimed", answer: "grant" },
      { kind: "reads", interest: "known", holder: "known" },
      { kind: "heartbeat" },
    ],
  ],
  [
    "seed 5 #117, A's known interest row with an unknown holder",
    {
      start: "clock",
      bRole: true,
      events: [
        { kind: "subscribe", topic: "O" },
        { kind: "switch", reason: "resume", to: "B" },
        { kind: "reads", interest: "unknown", holder: "unknown" },
        { kind: "claimed", answer: "409self" },
        { kind: "reads", interest: "held", holder: "held" },
        { kind: "reads", interest: "known", holder: "unknown" },
        { kind: "switch", reason: "resume", to: "A" },
      ],
    },
    [{ kind: "reads", interest: "known", holder: "known" }, { kind: "heartbeat" }],
  ],
  [
    "seed 5 #359, A returning while its second role call waits",
    {
      start: "clock",
      bRole: true,
      events: [
        { kind: "claim", role: "R" },
        { kind: "claim", role: "S" },
        { kind: "switch", reason: "new", to: "B" },
        { kind: "switch", reason: "new", to: "C" },
        { kind: "child", topic: "W" },
        { kind: "switch", reason: "resume", to: "A" },
        { kind: "claimed", answer: "409self" },
      ],
    },
    [
      { kind: "claimed", answer: "grant" },
      { kind: "reads", interest: "known", holder: "known" },
      { kind: "heartbeat" },
    ],
  ],
];

describe("seed-causal return-window probes", () => {
  test.each(SEED_CAUSAL_WINDOWS)(
    "%s compares a driven T frame before and after release",
    (name, prefix, release) =>
      inRow(async () => {
        const windowAt = prefix.events.length + 1;
        const scenario: Scenario = {
          ...prefix,
          events: [
            ...prefix.events,
            { kind: "frame", topic: "T", stored: "now" },
            ...release,
            { kind: "frame", topic: "T", stored: "now" },
          ],
        };
        const { head, main } = await both(scenario);
        const verdict = compare(scenario, head, main);
        const beforeDrain = scenario.events.length;
        console.log(
          "seed-causal",
          JSON.stringify({ name, windowAt, beforeDrain, verdict, head, main })
        );
        expect({
          head: head[windowAt]?.event,
          main: main[windowAt]?.event,
          headAfter: head[beforeDrain]?.event,
          mainAfter: main[beforeDrain]?.event,
        }).toEqual({
          head: "frame(T,now)",
          main: "frame(T,now)",
          headAfter: "frame(T,now)",
          mainAfter: "frame(T,now)",
        });
        expect({
          window: head[windowAt]?.frame,
          afterRelease: head[beforeDrain]?.frame,
        }).toEqual({
          window: main[windowAt]?.frame,
          afterRelease: main[beforeDrain]?.frame,
        });
        expect({
          head: { held: head.at(-1)?.held, settled: head.at(-1)?.settled },
          main: { held: main.at(-1)?.held, settled: main.at(-1)?.settled },
        }).toEqual({
          head: { held: [], settled: true },
          main: { held: [], settled: true },
        });
      })()
  );
});
