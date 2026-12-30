import { expect, test } from "bun:test";
import type { FollowRecord } from "../../../skills/owner-proxy/scripts/kinds/follow/records.ts";
import type { FollowInspection } from "../../../skills/owner-proxy/scripts/kinds/follow/types.ts";
import {
  type FollowRuntime,
  followWorker,
} from "../../../skills/owner-proxy/scripts/kinds/follow/worker.ts";

const item = "https://github.com/example/deploy/actions/runs/42#environment-8";
const decision = {
  kind: "deployments",
  item,
  project: "EXAMPLE",
  revision: { run_id: 42, run_attempt: 3 },
  at: "2026-03-02T20:00:00.000Z",
  outcome: "approved",
  receipt: `${item}/receipt`,
};
const due = {
  decision,
  step: "deployment_success",
  since: "2026-03-02T20:00:00.000Z",
  due: "2026-03-02T22:00:00.000Z",
  stalls: 0,
};

function fixture(observations: FollowInspection[]) {
  const at = "2026-03-02T22:01:00.000Z";
  const records: FollowRecord[] = [
    { ...decision, id: "decision", at, type: "decision_observed", decision },
    { ...decision, id: "pending", at, type: "next_due", follow: due },
  ];
  const runtime: FollowRuntime = {
    read: async () => ({
      records: [...records],
      mode: () => "shadow",
      now: new Date(at),
      due: {
        approval: 14400000,
        answer: 14400000,
        code_owner_review: 21600000,
        deployment: 7200000,
      },
    }),
    inspect: async () => observations.shift() ?? {},
    append: async (fields, ifLatest) => {
      if (
        ifLatest &&
        records.findLast((record) => record.item === fields.item && record.kind === fields.kind)
          ?.id !== ifLatest
      ) {
        return undefined;
      }
      const entry = {
        ...fields,
        kind: String(fields.kind),
        type: String(fields.type),
        at,
        id: `w${records.length}`,
      };
      records.push(entry);
      return entry;
    },
  };
  return { records, runtime };
}

test("an already delivered message is retained as evidence and never sent again", async () => {
  const sends: string[] = [];
  const delivery = "https://github.com/example/deploy/pull/9#issuecomment-8";
  const { runtime, records } = fixture([
    {
      delivered: delivery,
      action: {
        type: "notify",
        target: "author",
        send: async () => {
          sends.push("notify");
          return delivery;
        },
      },
    },
  ]);
  await followWorker(runtime, "pending");
  expect(sends).toEqual([]);
  expect(records.find((entry) => entry.type === "followed")?.delivery).toBe(delivery);
  expect(records.at(-1)).toMatchObject({ type: "next_due", due: "2026-03-03T00:01:00.000Z" });
});

test("a durable delivery receipt prevents another notification when the current read omits it", async () => {
  const sends: string[] = [];
  const delivery = "https://github.com/example/deploy/pull/9#issuecomment-9";
  const notification: FollowInspection = {
    action: {
      type: "notify",
      target: "author",
      send: async () => {
        sends.push("notify");
        return delivery;
      },
    },
  };
  const { runtime, records } = fixture([notification, notification]);
  const pending = records[1];
  if (!pending) throw new Error("Fixture has no due entry");
  records.splice(1, 0, {
    ...pending,
    type: "followed",
    id: "prior-delivery",
    delivery,
    stalls: 1,
  });
  await followWorker(runtime, "pending");
  expect(sends).toEqual([]);
  expect(records.findLast((record) => record.type === "followed")?.delivery).toBe(delivery);
});

test.each(["maintainer", "other"])(
  "a deployment sending claim follows its recipient across threads (%s)",
  async (recipient) => {
    const sends: string[] = [];
    const notification: FollowInspection = {
      action: {
        type: "notify",
        target: `https://github.com/example/deploy/pull/9 @${recipient}`,
        send: async () => {
          sends.push(recipient);
          return "https://github.com/example/deploy/pull/9#issuecomment-9";
        },
      },
    };
    const { runtime, records } = fixture([notification, notification]);
    const pending = records[1];
    if (!pending) throw new Error("Fixture has no due entry");
    records.splice(1, 0, {
      ...pending,
      type: "follow_claim",
      id: "prior-sending",
      state: "sending",
      action_type: "notify",
      action_target:
        "https://github.com/example/deploy/commit/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa @maintainer",
    });
    await followWorker(runtime, "pending");
    expect(sends).toEqual(recipient === "maintainer" ? [] : ["other"]);
  }
);

test.each([true, false])(
  "a stopped delivery retries only with a confirmed receipt from the earlier claim (%s)",
  async (confirmed) => {
    const sent: string[] = [];
    const receipt = "dispatch://EXAMPLE-1/comment/previous";
    const target = "session:asker";
    const retry = {
      type: "notify" as const,
      target,
      retryOf: receipt,
      async send() {
        sent.push(receipt);
        return `${receipt}#delivery-attempt-2`;
      },
    };
    const { runtime, records } = fixture([{ action: retry }, { action: retry }]);
    const original = records[1];
    if (!original) throw new Error("Fixture has no due entry");
    records.splice(
      1,
      0,
      {
        ...original,
        id: "prior-claim",
        type: "follow_claim",
        state: "sending",
        action_type: "notify",
        action_target: target,
      },
      {
        ...original,
        id: "prior-followed",
        type: "followed",
        claim_id: "prior-claim",
        ...(confirmed && { action_receipt: receipt }),
      }
    );
    await followWorker(runtime, "pending");
    expect(sent).toEqual(confirmed ? [receipt] : []);
  }
);

test("a new attempt of the same run found on the final inspection prevents a rerun", async () => {
  const sends: string[] = [];
  const stalled: FollowInspection = {
    action: {
      type: "restart",
      target: item,
      send: async () => {
        sends.push("rerun");
        return item;
      },
    },
    cause: { reason: "failed_job", evidence: item },
  };
  const complete = { progress: { at: "2026-03-02T22:00:30.000Z", ref: `${item}/attempts/4` } };
  const { runtime, records } = fixture([stalled, complete]);
  await followWorker(runtime, "pending");
  expect(sends).toEqual([]);
  expect(records.at(-1)).toMatchObject({ type: "followed", evidence: `${item}/attempts/4` });
});

test("two simultaneous workers can claim the observed failed attempt only once", async () => {
  const sends: string[] = [];
  const failed: FollowInspection = {
    action: {
      type: "restart",
      target: item,
      send: async () => {
        sends.push("rerun");
        return `${item}/attempts/4`;
      },
    },
    cause: { reason: "failed_job", evidence: item },
  };
  const { runtime, records } = fixture(Array.from({ length: 4 }, () => failed));
  await Promise.all([followWorker(runtime, "pending"), followWorker(runtime, "pending")]);
  expect(sends).toEqual(["rerun"]);
  expect(records.at(-1)).toMatchObject({ type: "next_due", follow: { stalls: 1 } });
});

test("an intervening stop cancels the follow claim before an action leaves", async () => {
  const sends: string[] = [];
  const failed: FollowInspection = {
    action: {
      type: "restart",
      target: item,
      send: async () => {
        sends.push("rerun");
        return item;
      },
    },
  };
  const { runtime, records } = fixture([failed, failed]);
  const append = runtime.append;
  runtime.append = async (...args) => {
    const entry = await append(...args);
    if (entry?.type === "follow_claim")
      records.push({ id: "stop", kind: "proxy", type: "stop", at: entry.at });
    return entry;
  };
  await followWorker(runtime, "pending");
  expect(sends).toEqual([]);
});

test("a stop received during the writer check cancels the sending claim before the POST", async () => {
  const posts: string[] = [];
  const { runtime, records } = fixture([]);
  runtime.inspect = async () => ({
    action: {
      type: "restart",
      target: item,
      async send(_mark, beforeWrite) {
        records.push({ kind: "proxy", type: "stop", id: "stop", at: "2026-03-02T22:01:00.000Z" });
        if (beforeWrite && !(await beforeWrite())) return;
        posts.push(item);
        return item;
      },
    },
  });
  expect(await followWorker(runtime, "pending")).toEqual({ state: "inactive" });
  expect(posts).toEqual([]);
  const claim = records.find(({ type, state }) => type === "follow_claim" && state === "sending");
  expect(claim?.id).toBeDefined();
  expect(records.at(-1)).toMatchObject({
    type: "followed",
    state: "cancelled",
    claim_id: claim?.id,
  });
});

test("a recovery worker reads back a possibly sent action after stop without sending it", async () => {
  const sends: string[] = [];
  const witness = `${item}/attempts/4`;
  const { runtime, records } = fixture([
    {
      progress: { at: "2026-03-02T22:00:30.000Z", ref: witness },
      action: {
        type: "restart",
        target: item,
        send: async () => {
          sends.push("rerun");
          return witness;
        },
      },
    },
  ]);
  const pending = records[1];
  if (!pending) throw new Error("Fixture has no pending entry");
  records.push(
    { ...pending, id: "leaving", mode: "shadow", type: "follow_claim", state: "sending" },
    { ...decision, at: pending.at, id: "late-verdict", type: "verdict" },
    { id: "stop", kind: "proxy", type: "stop", at: pending.at }
  );
  await followWorker(runtime, "leaving");
  expect(sends).toEqual([]);
  expect(records.at(-1)).toMatchObject({
    type: "followed",
    state: "final",
    evidence: witness,
    claim_id: "leaving",
  });
});

test.each([
  ["original author", "agent-proxy", false, false, "session:asker", true],
  ["stops after recovery", "agent-proxy", true, false, "session:asker", true],
  ["different author", "agent-cover", false, false, "session:asker", false],
  ["interrupted retry of known comment", "agent-previous", false, true, "session:asker", true],
  ["different recipient", "agent-proxy", false, false, "session:other", false],
] as const)(
  "recovery permits a retry of a stopped delivery with a proven claim binding (%s)",
  async (_case, author, pendingOnRecovery, knownComment, claimTarget, canRetry) => {
    const target = "session:asker";
    const comment = "dispatch://EXAMPLE-1/comment/stopped";
    const receipt = knownComment ? `${comment}#delivery-attempt-2` : comment;
    const sends: string[] = [];
    const retry: FollowInspection = {
      retries: [
        {
          type: "notify",
          target,
          retryOf: receipt,
          retrySource: { comment, author },
          async send() {
            sends.push(receipt);
            return `${comment}#delivery-attempt-${knownComment ? 3 : 2}`;
          },
        },
        ...(knownComment
          ? [
              {
                type: "notify" as const,
                target,
                retryOf: "dispatch://EXAMPLE-1/comment/copied",
                retrySource: { comment: "dispatch://EXAMPLE-1/comment/copied", author },
                async send() {
                  throw new Error("The retry must stay on the bound comment");
                },
              },
            ]
          : []),
      ],
    };
    const { records, runtime } = fixture([pendingOnRecovery ? {} : retry, retry, retry, retry]);
    const pending = records[1];
    if (!pending) throw new Error("Fixture has no pending entry");
    records.push({
      ...pending,
      id: "interrupted",
      mode: "shadow",
      type: "follow_claim",
      state: "sending",
      session: "agent-proxy",
      action_type: "notify",
      action_target: claimTarget,
      ...(knownComment && { action_comment: comment }),
    });
    await followWorker(runtime, "interrupted");
    expect(sends).toEqual([]);
    const recovered = records.at(-1);
    expect(recovered).toMatchObject({ type: "followed", claim_id: "interrupted" });
    await runtime.append({ ...pending, id: "rescheduled" });
    const rescheduled = records.at(-1);
    if (!rescheduled) throw new Error("Fixture did not reschedule the due entry");
    await followWorker(runtime, rescheduled.id);
    expect(sends).toEqual(canRetry ? [receipt] : []);
    expect(recovered?.action_receipt).toBe(canRetry && !pendingOnRecovery ? receipt : undefined);
    const nextDue = records.at(-1);
    expect(nextDue?.type).toBe("next_due");
    await followWorker(runtime, rescheduled.id);
    expect(sends).toEqual(canRetry ? [receipt] : []);
    const read = runtime.read;
    runtime.read = async () => ({ ...(await read()), now: new Date("2026-03-03T00:02:00.000Z") });
    runtime.inspect = async () => retry;
    if (!nextDue) throw new Error("Fixture has no next due entry");
    await followWorker(runtime, nextDue.id);
    expect(sends).toEqual(canRetry ? [receipt] : []);
  }
);
