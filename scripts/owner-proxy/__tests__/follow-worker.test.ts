import { expect, test } from "bun:test";
import type { FollowRecord } from "../../../skills/owner-proxy/scripts/kinds/follow/records.ts";
import type {
  FollowDecision,
  FollowInspection,
  FollowStep,
} from "../../../skills/owner-proxy/scripts/kinds/follow/types.ts";
import {
  type FollowRuntime,
  followWorker,
} from "../../../skills/owner-proxy/scripts/kinds/follow/worker.ts";

const item = "https://github.com/example/deploy/actions/runs/42#environment-8";
const decision: FollowDecision = {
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

function fixture(
  observations: FollowInspection[],
  source: { decision: FollowDecision; step: FollowStep } = { decision, step: "deployment_success" },
  at = "2026-03-02T22:01:00.000Z"
) {
  const { decision } = source;
  const records: FollowRecord[] = [
    { ...decision, id: "decision", at, type: "decision_observed", decision },
    { ...decision, id: "pending", at, type: "next_due", follow: { ...due, ...source } },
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

test("an extended deadline stops a queued worker before it claims or sends", async () => {
  const outcomes = [];
  for (const edit of ["before claim", "before send"]) {
    const { runtime, records } = fixture([]);
    const read = runtime.read;
    let deployment = edit === "before claim" ? 14_400_000 : 7_200_000;
    let reads = 0;
    let sends = 0;
    runtime.read = async () => {
      const snapshot = await read();
      return { ...snapshot, due: { ...snapshot.due, deployment } };
    };
    runtime.inspect = async () => {
      reads++;
      if (records.some((entry) => entry.type === "follow_claim" && entry.state === "sending"))
        deployment = 14_400_000;
      return {
        action: {
          type: "restart",
          target: item,
          async send(_mark, beforeWrite) {
            if (!beforeWrite || !(await beforeWrite())) return;
            sends++;
            return item;
          },
        },
      };
    };
    const result = await followWorker(runtime, "pending");
    outcomes.push({
      edit,
      result,
      reads,
      sends,
      claims: records.filter((entry) => entry.type === "follow_claim").length,
      tail: records.at(-1)?.state,
    });
  }
  expect(outcomes).toEqual([
    {
      edit: "before claim",
      result: { state: "inactive" },
      reads: 0,
      sends: 0,
      claims: 0,
      tail: undefined,
    },
    {
      edit: "before send",
      result: { state: "inactive" },
      reads: 2,
      sends: 0,
      claims: 2,
      tail: "cancelled",
    },
  ]);
});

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
  expect(records.at(-1)).toMatchObject({
    type: "next_due",
    due: "2026-03-02T22:00:00.000Z",
    follow: { stalls: 1 },
  });
});

test.each(["initial inspection", "last read"])(
  "follow worker reports a failed %s and keeps its confirmed delivery",
  async (cut) => {
    const delivery = "https://github.com/example/deploy/pull/9#issuecomment-8";
    const error = new Error("fixture workflow steps unreadable");
    const observed = { delivered: delivery, readFailure: { error } };
    const sends: string[] = [];
    const { runtime, records } = fixture(
      cut === "initial inspection"
        ? [observed]
        : [
            {
              action: {
                type: "notify",
                target: "author",
                async send(mark, beforeWrite) {
                  if (await beforeWrite?.()) {
                    sends.push(mark);
                    return delivery;
                  }
                },
              },
            },
            observed,
          ]
    );
    const failures: unknown[] = [];
    const reportingRuntime = {
      ...runtime,
      async reportReadFailure(pending: { decision: FollowDecision }, reason: unknown) {
        failures.push({ receipt: pending.decision.receipt, reason });
      },
    };
    await expect(followWorker(reportingRuntime, "pending")).resolves.toMatchObject({
      state: "stalled",
    });
    expect(sends).toEqual([]);
    expect(records.find((entry) => entry.type === "followed")?.delivery).toBe(delivery);
    expect(failures).toEqual([{ receipt: decision.receipt, reason: error }]);
  }
);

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

test("round four B1 deployment reminders keep distinct receipts for different attempts", async () => {
  const reminder = "https://github.com/example/deploy/pull/9#issuecomment-9";
  const { runtime, records } = fixture([]);
  const prior = {
    ...decision,
    revision: { run_id: 42, run_attempt: 2 },
    receipt: `${item}/previous-attempt`,
  };
  records.splice(0, 0, {
    ...prior,
    at: "2026-03-02T21:01:00.000Z",
    id: "earlier-attempt-sending",
    type: "follow_claim",
    state: "sending",
    follow: { ...due, decision: prior },
    action_type: "notify",
    action_target:
      "https://github.com/example/deploy/commit/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa @maintainer",
  });
  runtime.inspect = async () => ({
    action: {
      type: "notify",
      target: "https://github.com/example/deploy/pull/9 @maintainer",
      send: async () => reminder,
    },
  });
  await followWorker(runtime, "pending");
  expect(records.findLast((entry) => entry.type === "followed")?.action_receipt).toBe(reminder);
});

test("round four B5 the final source read sees a reminder that lands after the sending claim", async () => {
  const delivered = "https://github.com/example/deploy/pull/9#issuecomment-10";
  const { runtime, records } = fixture([]);
  const posts: string[] = [];
  runtime.inspect = async () =>
    records.some((entry) => entry.type === "follow_claim" && entry.state === "sending")
      ? { delivered }
      : {
          action: {
            type: "notify",
            target: "https://github.com/example/deploy/pull/9 @maintainer",
            async send(_mark, beforeWrite) {
              if (beforeWrite && !(await beforeWrite())) return;
              posts.push(delivered);
              return delivered;
            },
          },
        };
  await followWorker(runtime, "pending");
  expect(posts).toEqual([]);
  expect(records.findLast((entry) => entry.type === "followed")?.delivery).toBe(delivered);
});

test("round four B3 a legacy sending claim cannot infer attribution from the author session", async () => {
  const target = "session:asker";
  const comment = "dispatch://EXAMPLE-1/comment/stopped";
  const source = { comment, author: "agent-proxy" };
  const { runtime, records } = fixture([
    {
      retries: [
        {
          type: "notify",
          target,
          retryOf: comment,
          retrySource: source,
          async send() {
            throw new Error("Recovery cannot send this notification");
          },
        },
      ],
    },
  ]);
  const pending = records[1];
  if (!pending) throw new Error("Fixture has no pending entry");
  records.push({
    ...pending,
    id: "legacy-claim",
    mode: "shadow",
    type: "follow_claim",
    state: "sending",
    session: "agent-proxy",
    action_type: "notify",
    action_target: target,
  });
  await followWorker(runtime, "legacy-claim");
  expect(records.at(-1)?.state).toBe("unknown");
  expect(records.at(-1)?.action_receipt).toBeUndefined();
});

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
      send: async (_mark, beforeWrite) => {
        if (beforeWrite && !(await beforeWrite())) return;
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
  ["old author without an exact comment", "agent-proxy", "", false, false, "session:asker", false],
  ["stops after recovery", "agent-proxy", "", true, true, "session:asker", true],
  ["different session", "agent-cover", "", false, true, "session:asker", false],
  ["personal token on source", "agent-proxy", "token-cover", false, true, "session:asker", false],
  ["legacy personal token pair", "agent-proxy", "token-proxy", false, true, "session:asker", false],
  ["interrupted retry of known comment", "agent-proxy", "", false, true, "session:asker", true],
  ["different recipient", "agent-proxy", "", false, true, "session:other", false],
] as const)(
  "B3 own-name recovery permits a retry only with a proven claim binding (%s)",
  async (_case, author, token, pendingOnRecovery, knownComment, claimTarget, canRetry) => {
    const target = "session:asker";
    const comment = "dispatch://EXAMPLE-1/comment/stopped";
    const receipt = knownComment ? `${comment}#delivery-attempt-2` : comment;
    const attribution = { judge_session: author, token_id: token };
    const sends: string[] = [];
    const retry: FollowInspection = {
      retries: [
        {
          type: "notify",
          target,
          retryOf: receipt,
          retrySource: { comment, attribution },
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
                retrySource: { comment: "dispatch://EXAMPLE-1/comment/copied", attribution },
                async send() {
                  throw new Error("The retry must stay on the bound comment");
                },
              },
            ]
          : []),
      ],
    };
    const { records, runtime } = fixture(
      [pendingOnRecovery ? {} : retry, retry, retry, retry],
      {
        decision: {
          ...decision,
          kind: "questions",
          item: "dispatch://EXAMPLE-1/ask/671c7bbe-07fd-42d7-a8a0-76937e2c5826",
          revision: null,
          receipt: "question-answer-17",
          outcome: "answered",
        },
        step: "asker_action",
      },
      "2026-03-03T00:01:00.000Z"
    );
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
      ...(knownComment && { action_comment: comment, action_retry_of: comment }),
      action_writer: {
        judge_session: "agent-proxy",
        token_id: _case === "legacy personal token pair" ? token : "",
      },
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
    expect(recovered?.action_receipt).toEqual(
      canRetry && !pendingOnRecovery ? { ref: receipt, ...attribution } : undefined
    );
    const nextDue = records.at(-1);
    expect(nextDue?.type).toBe("next_due");
    await followWorker(runtime, rescheduled.id);
    expect(sends).toEqual(canRetry ? [receipt] : []);
    const read = runtime.read;
    runtime.read = async () => ({ ...(await read()), now: new Date("2026-03-03T04:02:00.000Z") });
    runtime.inspect = async () => retry;
    if (!nextDue) throw new Error("Fixture has no next due entry");
    await followWorker(runtime, nextDue.id);
    expect(sends).toEqual(canRetry ? [receipt] : []);
  }
);
