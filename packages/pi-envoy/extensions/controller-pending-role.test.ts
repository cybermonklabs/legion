import { describe, expect, test } from "bun:test";
import { envoyPluginInterface } from "@legion/pi-shared/interface";
import { claimEnvoyRole } from "@legion/pi-shared/role-claim-bridge";
import { REPLAY_DELIVERED_ENTRY } from "../src/missed-messages";
import { bootConsumer, peer, SESSION } from "../test/consumer-delivery-session";
import {
  onPassClock,
  type PassClock,
  sessionContext,
  settle,
  useExtensionHarness,
  withEnvoyTimings,
} from "../test/extension-harness";
import { inRow, response, rowFetch, standInFetch } from "../test/listener-stand-in";

useExtensionHarness();

const ROLE = "legion-acme-controller";
const EVENT = "evt-pending-role";
const roleFrame = (role = ROLE): string =>
  JSON.stringify({ ...JSON.parse(peer("pending-role")), topic: `notifications.role.${role}` });
const grant = (): Response =>
  response({
    session_id: SESSION,
    machine_id: "test",
    dir: "/workspace",
    topics: [`notifications.role.${ROLE}`],
  });

async function pendingClaim(
  query: string,
  clock: PassClock,
  outcome: "granted" | "refused" | "failed" = "granted"
) {
  const session = await bootConsumer(query, { clock });
  envoyPluginInterface().roleClaim.controllerProcess = true;
  const listener = rowFetch();
  let reached = false;
  const answer = Promise.withResolvers<void>();
  globalThis.fetch = standInFetch(async (input, init) => {
    if (new URL(input.toString()).pathname !== "/v1/roles/set") return listener(input, init);
    const decided =
      outcome === "refused"
        ? Response.json({ error: "role held", holder: "ses_other" }, { status: 409 })
        : outcome === "failed"
          ? Response.json({ error: "claim forbidden" }, { status: 403 })
          : grant();
    reached = true;
    await answer.promise;
    return decided;
  });
  let finished = false;
  const claiming = claimEnvoyRole(SESSION, ROLE)
    .then(
      () => undefined,
      (error: unknown) => error
    )
    .finally(() => {
      finished = true;
    });
  await clock.wait("the role claim on the wire", () => reached || finished);
  if (!reached) throw await claiming;
  return {
    ...session,
    claiming,
    listener,
    releaseResponse: answer.resolve,
    deliveredRecords: () =>
      session.fixture.entries.filter(
        (entry) => entry.customType === REPLAY_DELIVERED_ENTRY && entry.data.event_id === EVENT
      ),
  };
}

describe("controller pending role delivery", () => {
  test(
    "delivers a role frame forwarded after the listener grants the claim but before its response, then acknowledges the written card",
    inRow(() =>
      onPassClock(async (clock) => {
        const session = await pendingClaim("controller-pending-role-granted", clock);
        try {
          const inbox = session.relay(9, roleFrame());
          await clock.wait(
            "the forwarded frame's received",
            () => session.replies(inbox).length > 0
          );
          await settle();
          expect(session.replies(inbox)).toEqual(["received"]);
          expect(session.cards(EVENT)).toHaveLength(0);
          expect(session.deliveredRecords()).toHaveLength(0);
          expect(
            session.fixture.entries.filter((entry) => entry.customType === "envoy-role-claim")
          ).toHaveLength(0);

          session.releaseResponse();
          expect(await clock.waitOn("the role claim", session.claiming)).toBeUndefined();
          await clock.wait("the written role card's done", () =>
            session.replies(inbox).includes("done")
          );
          expect(session.cards(EVENT)).toHaveLength(1);
          expect(session.replies(inbox)).toEqual(["received", "done"]);
          expect(session.events.indexOf(`written ${EVENT}`)).toBeGreaterThanOrEqual(0);
          expect(session.events.indexOf(`written ${EVENT}`)).toBeLessThan(
            session.events.indexOf(`${inbox} done`)
          );
          expect(session.deliveredRecords()).toHaveLength(1);
        } finally {
          session.releaseResponse();
          await session.claiming;
        }
      })
    )
  );

  for (const outcome of ["refused", "failed"] as const) {
    test(
      `naks a waiting role frame when the claim is ${outcome}, and can deliver its redelivery after a later grant`,
      inRow(() =>
        onPassClock(async (clock) => {
          const session = await pendingClaim(`controller-pending-role-${outcome}`, clock, outcome);
          try {
            const inbox = session.relay(9, roleFrame());
            await clock.wait(
              "the waiting frame's received",
              () => session.replies(inbox).length > 0
            );
            await settle();
            expect(session.replies(inbox)).toEqual(["received"]);
            session.releaseResponse();
            await clock.waitOn("the unsuccessful claim", session.claiming);
            await clock.wait("the waiting frame's nak", () =>
              session.replies(inbox).includes("nak")
            );
            expect(session.replies(inbox)).toEqual(["received", "nak"]);
            expect(session.cards(EVENT)).toHaveLength(0);
            expect(session.deliveredRecords()).toHaveLength(0);

            globalThis.fetch = standInFetch(async (input, init) =>
              new URL(input.toString()).pathname === "/v1/roles/set"
                ? grant()
                : session.listener(input, init)
            );
            await clock.waitOn("the later claim", claimEnvoyRole(SESSION, ROLE));
            const redelivered = session.relay(9, roleFrame(), { delivered: 2 });
            await clock.wait("the redelivered card's done", () =>
              session.replies(redelivered).includes("done")
            );
            expect(session.cards(EVENT)).toHaveLength(1);
            expect(session.deliveredRecords()).toHaveLength(1);
            expect(session.replies(redelivered)).toEqual(["received", "done"]);
          } finally {
            session.releaseResponse();
            await session.claiming;
          }
        })
      )
    );
  }

  test(
    "rejects a frame addressed to another role while this role claim is pending",
    inRow(() =>
      onPassClock(async (clock) => {
        const session = await pendingClaim("controller-pending-role-other", clock);
        try {
          const inbox = session.relay(9, roleFrame("legion-other-controller"));
          await clock.wait("the other role frame's drop", () =>
            session.replies(inbox).includes("done")
          );
          expect(session.cards(EVENT)).toHaveLength(0);
          expect(session.deliveredRecords()).toHaveLength(1);
          expect(session.replies(inbox)).toEqual(["received", "done"]);
        } finally {
          session.releaseResponse();
          await session.claiming;
        }
      })
    )
  );

  for (const change of ["session", "stop"] as const) {
    test(
      `naks the waiting frame across a ${change} change and never delivers it after the late grant`,
      inRow(() =>
        onPassClock(async (clock) => {
          const session = await pendingClaim(`controller-pending-role-${change}`, clock);
          try {
            const inbox = session.relay(9, roleFrame());
            await clock.wait(
              "the waiting frame's received",
              () => session.replies(inbox).length > 0
            );
            const changed =
              change === "stop"
                ? session.stop()
                : session.fixture.handlers.get("session_switch")?.(
                    { reason: "new" },
                    sessionContext("ses_next")
                  );
            await clock.wait("the old relay's nak", () => session.replies(inbox).includes("nak"));
            session.releaseResponse();
            expect(await clock.waitOn("the obsolete claim", session.claiming)).toBeInstanceOf(
              Error
            );
            await clock.waitOn("the session change", changed);
            expect(session.replies(inbox)).toEqual(["received", "nak"]);
            expect(session.cards(EVENT)).toHaveLength(0);
            expect(session.deliveredRecords()).toHaveLength(0);
          } finally {
            session.releaseResponse();
            await session.claiming;
          }
        })
      )
    );
  }

  test(
    "naks the waiting frame when its claim is abandoned at the deadline, before the late grant arrives",
    inRow(() =>
      withEnvoyTimings({ heartbeatMs: 1_000, passDeadlineMs: 1_000 }, () =>
        onPassClock(async (clock) => {
          const session = await pendingClaim("controller-pending-role-abandoned", clock);
          try {
            const inbox = session.relay(9, roleFrame());
            await clock.wait(
              "the waiting frame's received",
              () => session.replies(inbox).length > 0
            );
            await clock.advance(1_000);
            expect(await clock.waitOn("the abandoned claim", session.claiming)).toBeInstanceOf(
              Error
            );
            await clock.wait("the abandoned claim's nak", () =>
              session.replies(inbox).includes("nak")
            );
            session.releaseResponse();
            await settle();
            expect(session.replies(inbox)).toEqual(["received", "nak"]);
            expect(session.cards(EVENT)).toHaveLength(0);
            expect(session.deliveredRecords()).toHaveLength(0);
          } finally {
            session.releaseResponse();
            await session.claiming;
          }
        })
      )
    )
  );
});
