import { expect, test } from "bun:test";
import {
  RoleAuthorityOwner,
  type Registration,
  type RoleAuthorityEffect,
  type Subjects,
  type Surroundings,
} from "./role-authority";

function observations() {
  const inputs: { followed: Subjects; rights: Readonly<Record<string, Subjects>> } = {
    followed: [],
    rights: {},
  };
  const owner = new RoleAuthorityOwner(
    {
      sessions: ["a", "b"],
      topics: { alpha: ["notifications.team.alpha"] },
      canonical: {},
      shortForms: {},
      lineage: {},
    },
    "a",
    (): Surroundings => ({
      children: [],
      registering: undefined,
      registered: [],
      releasing: [],
      followed: inputs.followed,
      rights: inputs.rights,
    })
  );
  return { owner, inputs };
}

test("an owner observation rejects an addressed transcript change and preserves an unrelated session's read", () => {
  const { owner } = observations();
  const a = owner.readStart("a");
  const b = owner.readStart("b");
  owner.apply({ kind: "transcript", session: "a", role: "alpha" });
  expect(owner.current(a)).toBe(false);
  expect(owner.current(b)).toBe(true);
});

test("an owner observation rejects changed independent inputs without invalidating another session", () => {
  const { owner, inputs } = observations();
  const a = owner.readStart("a");
  const b = owner.readStart("b");
  inputs.rights = { a: ["notifications.team.own"] };
  expect(owner.current(a)).toBe(false);
  expect(owner.current(b)).toBe(true);
});

test("an equivalent transcript event does not discard an uninterrupted observation", () => {
  const { owner } = observations();
  owner.apply({ kind: "transcript", session: "a", role: "alpha" });
  const read = owner.readStart("a");
  owner.apply({ kind: "transcript", session: "a", role: "alpha" });
  expect(owner.current(read)).toBe(true);
});

test("a silent host move invalidates observations of both departing and arriving sessions", () => {
  const { owner } = observations();
  const a = owner.readStart("a");
  const b = owner.readStart("b");
  owner.apply({ kind: "moveTo", to: "b" });
  expect(owner.current(a)).toBe(false);
  expect(owner.current(b)).toBe(false);
});

test("an interest answer read before an addressed role change is refused and read again", () => {
  const { owner } = observations();
  owner.apply({ kind: "transcript", session: "a", role: "alpha" });
  owner.apply({ kind: "pass", heartbeat: false });
  const read = owner.readStart("a");
  owner.apply({ kind: "transcript", session: "a", role: null });
  expect(
    owner.apply({
      kind: "interestRead",
      actor: "pass",
      current: owner.current(read),
      row: ["notifications.team.alpha"],
    })
  ).toEqual([{ kind: "readInterest", session: "a" }]);
  expect(owner.state.pass?.step.at).toBe("interest");
  expect(owner.state.projection).toBeUndefined();
});

test("an interest answer after an unrelated role change still reaches its holder read", () => {
  const { owner } = observations();
  owner.apply({ kind: "transcript", session: "a", role: "alpha" });
  owner.apply({ kind: "pass", heartbeat: false });
  const read = owner.readStart("a");
  owner.apply({ kind: "transcript", session: "b", role: null });
  expect(
    owner.apply({
      kind: "interestRead",
      actor: "pass",
      current: owner.current(read),
      row: [],
    })
  ).toEqual([{ kind: "readHolder", role: "alpha" }]);
  expect(owner.state.pass?.step.at).toBe("holder");
});

test("an equivalent record does not restart an accepted interest observation", () => {
  const { owner } = observations();
  owner.apply({ kind: "transcript", session: "a", role: "alpha" });
  owner.apply({ kind: "pass", heartbeat: false });
  const read = owner.readStart("a");
  owner.apply({ kind: "transcript", session: "a", role: "alpha" });
  expect(
    owner.apply({
      kind: "interestRead",
      actor: "pass",
      current: owner.current(read),
      row: [],
    })
  ).toEqual([{ kind: "readHolder", role: "alpha" }]);
});

test("a recovery refresh restarts its own read without restarting another session's pass", () => {
  const { owner } = observations();
  owner.apply({ kind: "pass", heartbeat: false });
  owner.apply({ kind: "interestRead", actor: "pass", current: true, row: [] });
  const before = owner.state.pass;
  expect(owner.apply({ kind: "recoveryStart", session: "b", refreshing: true })).toEqual([]);
  expect(owner.state.pass).toBe(before);
  expect(owner.apply({ kind: "recoveryStart", session: "a", refreshing: true })).toEqual([
    { kind: "readInterest", session: "a" },
  ]);
  expect(owner.state.pass?.refreshing).toBe(true);
  expect(owner.state.interestRowCheck).toBe("a");
});

test("a completed queue task frees its owner pass without clearing another session's task", () => {
  const { owner } = observations();
  owner.apply({ kind: "pass", heartbeat: false });
  owner.apply({ kind: "taskEnd", actor: "pass", session: "b" });
  expect(owner.state.pass?.session).toBe("a");
  owner.apply({ kind: "taskEnd", actor: "pass", session: "a" });
  expect(owner.state.pass).toBeUndefined();
  expect(owner.apply({ kind: "pass", heartbeat: true })).toEqual([
    { kind: "readInterest", session: "a" },
  ]);
});

test("a real registration capture replaces an earlier snapshot with the current follows", () => {
  const { owner, inputs } = observations();
  const first = owner.apply({
    kind: "registrationCapture",
    by: "tool",
    session: "a",
    requested: ["notifications.team.first"],
  });
  expect(first).toHaveLength(1);
  inputs.followed = ["notifications.team.second"];
  inputs.rights = { a: ["notifications.team.second"] };
  const captured = owner.apply({
    kind: "registrationCapture",
    by: "tool",
    session: "a",
    requested: ["notifications.team.first"],
  });
  expect(captured).toEqual([
    {
      kind: "register",
      registration: {
        by: "tool",
        session: "a",
        visit: 0,
        carried: ["notifications.team.second"],
        contributed: [],
        projectionRole: undefined,
        scope: undefined,
        requested: ["notifications.team.first"],
      },
    },
  ]);
  expect(
    owner.apply({ kind: "registrationCapture", by: "state", session: "b" })
  ).toEqual([]);
});

test("a superseded hand-back is kept for shutdown but not adopted or resent by registration", () => {
  let registering: Registration | undefined;
  let releasing: Subjects = [];
  let followed: Subjects = [];
  const owner = new RoleAuthorityOwner(
    {
      sessions: ["a"],
      topics: {
        alpha: ["notifications.team.alpha"],
        beta: ["notifications.team.beta"],
      },
      canonical: {},
      shortForms: {},
      lineage: {},
    },
    "a",
    () => ({
      children: [],
      registering,
      registered: [],
      releasing,
      followed,
      rights: {},
    })
  );
  const apply = (event: Parameters<typeof owner.apply>[0]): readonly RoleAuthorityEffect[] => {
    if (event.kind === "registrationAnswer") registering = undefined;
    if (event.kind === "releaseAnswer")
      releasing = releasing.filter((instance) => instance !== event.key);
    const effects = owner.apply(event);
    for (const effect of effects) {
      if (effect.kind === "register") registering = effect.registration;
      if (effect.kind === "release") releasing = [...releasing, effect.key];
      if (effect.kind === "follow") followed = [...followed, effect.subject];
      if (effect.kind === "unfollow")
        followed = followed.filter((subject) => subject !== effect.subject);
    }
    return effects;
  };
  apply({ kind: "roleSet", role: "alpha" });
  apply({ kind: "claimAnswer", actor: "move", answer: { kind: "claimed" } });
  apply({ kind: "roleSet", role: "beta" });
  const moved = apply({ kind: "claimAnswer", actor: "move", answer: { kind: "claimed" } });
  expect(moved).toContainEqual({ kind: "release", key: "alpha@a#0" });
  apply({ kind: "releaseAnswer", key: "alpha@a#0", ok: false, superseded: true });
  apply({ kind: "registrationCapture", session: "a", by: "state" });
  expect(owner.state.obligations).toEqual({
    pending: [],
    abandoned: [],
    superseded: ["alpha@a#0"],
    named: {},
    seen: [],
  });
  expect(apply({ kind: "shutdown" })).toContainEqual({
    kind: "handBackAll",
    keys: ["alpha@a", "beta@a"],
    named: {},
  });
});

test("an independent interest round trip still invalidates its addressed observation", () => {
  const { owner, inputs } = observations();
  const read = owner.readStart("a");
  const other = owner.readStart("b");
  inputs.rights = { a: ["notifications.team.own"] };
  owner.apply({ kind: "independentChanged", session: "a" });
  inputs.rights = {};
  owner.apply({ kind: "independentChanged", session: "a" });
  expect(owner.current(read)).toBe(false);
  expect(owner.current(other)).toBe(true);
});

test("a reassert grant after its visit moved remains an obligation without replacing the host's hold", () => {
  const { owner } = observations();
  owner.apply({ kind: "roleSet", role: "alpha" });
  owner.apply({ kind: "claimAnswer", actor: "move", answer: { kind: "claimed" } });
  owner.apply({ kind: "reassert", session: "a", role: "alpha" });
  owner.apply({ kind: "holderRead", actor: "pass", current: true, answer: { known: true, holder: null } });
  owner.apply({ kind: "switch", to: "b" });
  owner.apply({ kind: "claimAnswer", actor: "pass", answer: { kind: "claimed" } });
  expect(owner.state.hold).toBeUndefined();
  expect(owner.state.obligations.pending).toEqual(["alpha@a#0"]);
});

test("an inbound opening failure registers without restoring topics or opening the visit", () => {
  const { owner } = observations();
  const effects = owner.apply({ kind: "pass", heartbeat: false, inboundFailed: true });
  expect(effects.map((effect) => effect.kind)).toEqual(["register"]);
  expect(owner.state.visitOpened).toBe(false);
  expect(owner.state.interestRowCheck).toBe("a");
});

test("a restarted owner initializes sessions discovered after process creation", () => {
  const { owner } = observations();
  owner.apply({ kind: "restart" });
  owner.apply({ kind: "transcript", session: "later", role: undefined, blank: true });
  expect(owner.state.sessions.later?.unfenced).toBe(true);
  expect(owner.state.sessions.later?.rowUnread).toBe(true);
});

test("a completed old actor's exact claim answer cannot decide a newer move", () => {
  const { owner } = observations();
  owner.apply({ kind: "roleSet", role: "alpha" });
  const claim = owner.state.move?.claim;
  if (claim === undefined) throw new Error("the first claim was not started");
  owner.apply({ kind: "taskEnd", actor: "move", session: "a" });
  owner.apply({ kind: "roleSet", role: "beta" });
  const newer = owner.state.move?.claim;
  owner.apply({ kind: "claimAnswer", actor: "move", claim, answer: { kind: "claimed" } });
  expect(owner.state.move?.claim).toBe(newer);
  expect(owner.state.hold).toBeUndefined();
  expect(owner.state.obligations.pending).toEqual(["alpha@a#0"]);
});

test.each([false, true])("settlement awaits each captured hand-back before continuing: moved %p", (moved) => {
  const { owner } = observations();
  owner.apply({ kind: "holdRecorded", role: "alpha", session: "a" });
  owner.apply({ kind: "holdRecorded", role: "beta", session: "a" });
  owner.apply({ kind: "pass", heartbeat: false });
  owner.apply({ kind: "interestRead", actor: "pass", current: true, row: [] });
  const prepared = owner.apply({ kind: "recoveryRestored", release: [] });
  const registration = prepared.find((effect) => effect.kind === "register");
  if (registration?.kind !== "register") throw new Error("the pass did not register");
  const effects = owner.apply({
    kind: "registrationAnswer", registration: registration.registration,
    answer: { kind: "accepted" },
  });
  expect(effects.filter((effect) => effect.kind === "release")).toEqual([
    { kind: "release", key: "alpha@a#0" },
  ]);
  if (moved) owner.apply({ kind: "moveTo", to: "b" });
  const next = owner.apply({ kind: "releaseAnswer", key: "alpha@a#0", ok: true });
  expect(next.filter((effect) => effect.kind === "release")).toEqual(moved ? [] : [
    { kind: "release", key: "beta@a#0" },
  ]);
  expect(owner.state.obligations.pending).toEqual(["beta@a#0"]);
});

const claimingPass = (owner: RoleAuthorityOwner) => {
  owner.apply({ kind: "interestRead", actor: "pass", current: true, row: [] });
  owner.apply({
    kind: "holderRead", actor: "pass", current: true, answer: { known: true, holder: null },
  });
  const prepared = owner.apply({ kind: "recoveryRestored", release: [] });
  const registration = prepared.find((effect) => effect.kind === "register");
  if (registration?.kind !== "register") throw new Error("the pass did not register");
  return owner.apply({
    kind: "registrationAnswer", registration: registration.registration,
    answer: { kind: "accepted" },
  });
};

test("a settlement waits behind an explicit move after its hand-back and decides again after it", () => {
  const { owner } = observations();
  owner.apply({ kind: "holdRecorded", role: "beta", session: "a" });
  owner.apply({ kind: "transcript", session: "a", role: "alpha" });
  owner.apply({ kind: "pass", heartbeat: false });
  claimingPass(owner);
  expect(owner.state.pass?.step.at).toBe("settleRelease");
  owner.apply({ kind: "roleSet", role: "beta" });
  const parked = owner.apply({ kind: "releaseAnswer", key: "beta@a#0", ok: true });
  expect(parked.filter((effect) => effect.kind === "claim")).toEqual([]);
  expect(owner.state.pass?.step).toEqual({ at: "moves", registered: true });
  owner.apply({ kind: "claimAnswer", actor: "move", answer: { kind: "claimed" } });
  expect(owner.apply({ kind: "resume" }).filter((effect) => effect.kind === "claim")).toEqual([]);
  expect(owner.state.hold).toMatchObject({ role: "beta", session: "a", authority: "confirmed" });
});

test("a queued automatic claim decides again at its send once its decision no longer stands", () => {
  const { owner } = observations();
  owner.apply({ kind: "transcript", session: "a", role: "alpha" });
  owner.apply({ kind: "pass", heartbeat: false });
  claimingPass(owner);
  const step = owner.state.pass?.step;
  if (step?.at !== "claim") throw new Error("the pass did not claim");
  expect(owner.apply({ kind: "claimSend", claim: step.claim })).toEqual([]);
  expect(owner.state.pass?.step).toBe(step);
  owner.apply({ kind: "transcript", session: "a", role: null });
  const withdrawn = owner.apply({ kind: "claimSend", claim: step.claim });
  expect(withdrawn.filter((effect) => effect.kind === "claim")).toEqual([]);
  expect(owner.state.pass?.step.at).not.toBe("claim");
});
