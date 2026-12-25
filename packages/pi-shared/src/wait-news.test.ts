import { expect, test } from "bun:test";
import type { LegionWaitNews } from "@legion/contracts/legion-api";
import type { WaitNewsInput } from "./daemon-client";
import type { ClaimCapability } from "./legion-phase-ops";
import { createWaitNews, type WaitNewsState, waitNewsStateFrom } from "./wait-news";

const claim: ClaimCapability = {
  claimToken: "legion-repo-repo-27-implementer",
  sessionID: "ses_implementer",
  secret: "secret",
  generation: 1,
  issue: "REPO-27",
  tree: "REPO-26",
  role: "implementer",
};

const log = { warn: () => {} };

test("news that could not reach the daemon ends the local wait and is reported on relaunch", async () => {
  let saved: WaitNewsState | undefined;
  const first = createWaitNews({
    claim: () => claim,
    reportNews: async () => {
      throw new Error("the daemon is unavailable");
    },
    save: (state) => {
      saved = state;
    },
    log,
  });
  first.waitDeclared("wait-27");
  await first.news("check-result");
  expect(first.readWait()("wait-27")).toBe(false);
  expect(saved).toEqual({
    waitId: "wait-27",
    unsentNews: [{ waitId: "wait-27", deliveryKey: "check-result" }],
  });

  const reports: WaitNewsInput[] = [];
  const resumed = createWaitNews({
    claim: () => claim,
    reportNews: async (input) => {
      reports.push(input);
      return { ended: true };
    },
    save: (state) => {
      saved = state;
    },
    log,
  });
  resumed.restore(
    waitNewsStateFrom({ ...(saved ?? {}), state: "active", count: 4, reported: true })
  );
  await resumed.flush();
  await resumed.flush();
  expect(reports).toEqual([
    {
      claimToken: "legion-repo-repo-27-implementer",
      sessionId: "ses_implementer",
      secret: "secret",
      waitId: "wait-27",
      deliveryKey: "check-result",
    },
  ]);
  expect(saved).toEqual({});
});

test("an old news response and an old owed read cannot end a replacement wait", async () => {
  const response = Promise.withResolvers<LegionWaitNews>();
  let saved: WaitNewsState | undefined;
  const waiting = createWaitNews({
    claim: () => claim,
    reportNews: () => response.promise,
    save: (state) => {
      saved = state;
    },
    log,
  });
  waiting.waitDeclared("wait-old");
  const oldReading = waiting.readWait();
  const report = waiting.news("old-news");
  waiting.waitDeclared("wait-new");
  response.resolve({ ended: true });
  await report;
  expect(oldReading(undefined)).toBe(true);
  expect(saved).toEqual({ waitId: "wait-new" });
  expect(waiting.readWait()(undefined)).toBe(false);
});

test("an update request is reported without ending the declared wait", async () => {
  let saved: WaitNewsState | undefined;
  const waiting = createWaitNews({
    claim: () => claim,
    reportNews: async () => ({ ended: false, updateAsk: true }),
    save: (state) => {
      saved = state;
    },
    log,
  });
  waiting.waitDeclared("wait-27");
  await waiting.news("update-request");
  expect(waiting.readWait()("wait-27")).toBe(true);
  expect(saved).toEqual({ waitId: "wait-27" });
});
