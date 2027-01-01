import { expect, test } from "bun:test";
import type { NamedSourceResult } from "../../../skills/owner-proxy/scripts/kinds/registry.ts";
import { runWake, type WakeEntry } from "../../../skills/owner-proxy/scripts/lib/wake-engine.ts";

const at = "2026-12-29T10:00:00.000Z";
const repository = "example/service";
const item = {
  item: `https://github.com/${repository}/pull/23`,
  project: "FIXTURE",
  revision: "a".repeat(40),
  arrived: at,
};
const continuation = {
  binding: "review-request-binding",
  revision: item.revision,
  page: 2,
  latest: {},
  malformed: false,
};

const failed = { item: null, failure: "HTTP 503", continuation };

interface Notice {
  key: string;
  deliveryKey: string;
  body: string;
  retry: boolean;
}

test("a named review read retains its notice key until it becomes readable", async () => {
  const records: WakeEntry[] = [{ type: "start", kind: "proxy", at, id: "start" }];
  const notices: Notice[] = [];
  const receipts = new Map<string, { body: string; id: string }>();
  const continuations: unknown[] = [];
  let wakeCount = 0;
  const poll = async () => {
    throw new Error("A named wake started periodic discovery");
  };
  const wake = (result: NamedSourceResult) => {
    const now = new Date(Date.parse(at) + ++wakeCount * 60_000);
    return runWake({
      now,
      records,
      alwaysAsk: [],
      githubDelivery: { repository, number: 23, at, action: "review_requested" },
      sources: [
        {
          kind: "code_owner_reviews",
          mode: () => "shadow",
          waiting: poll,
          full: poll,
          namedRead: () => ({
            item: item.item,
            projectScope: repository,
            async read(saved) {
              continuations.push(saved);
              return result.continuation ? { ...result, revision: item.revision } : result;
            },
          }),
        },
      ],
      async append(fields) {
        const row = { ...fields, id: `row-${records.length}`, at: now.toISOString() };
        records.push(row);
        return row;
      },
      async report(failure, previous) {
        if (!failure.key) throw new Error("The source failure has no delivery key");
        const deliveryKey = previous?.deliveryKey ?? `fixture:${failure.key}`;
        const body = `${failure.at}\n${failure.message}`;
        const original = receipts.get(deliveryKey);
        if (original && original.body !== body) throw new Error("Retry changed the notice body");
        const receipt = original ?? { body, id: `receipt-${receipts.size + 1}` };
        receipts.set(deliveryKey, receipt);
        notices.push({ key: failure.key, deliveryKey, body, retry: previous !== undefined });
        if (notices.length === 1) {
          return {
            deliveryKey,
            ownerDelivered: false,
            pending: ["owner"],
            errors: ["Lost response"],
          };
        }
        return {
          deliveryKey,
          ownerDelivered: true,
          ownerReceipt: receipt.id,
          pending: [],
          errors: [],
        };
      },
    });
  };

  await wake(failed);
  expect(notices).toHaveLength(1);
  const first = notices[0];
  const unconfirmed = records.find(({ type }) => type === "report");
  expect(unconfirmed).toMatchObject({
    attempted_key: first.key,
    delivery_key: first.deliveryKey,
    owner_delivered: false,
    delivery_pending: ["owner"],
  });
  expect(unconfirmed?.owner_receipt).toBeUndefined();

  await wake({ ...failed, failure: "Unreadable request history" });
  expect(continuations).toEqual([undefined, continuation]);
  expect(notices).toEqual([first, { ...first, retry: true }]);
  expect(records.findLast(({ type }) => type === "report")).toMatchObject({
    attempted_key: first.key,
    delivery_key: first.deliveryKey,
    owner_receipt: "receipt-1",
  });

  await wake(failed);
  await wake({ item: null, continuation });
  await wake(failed);
  expect(notices).toHaveLength(2);

  const recovered = await wake({ item });
  expect(recovered.work).toContainEqual(expect.objectContaining({ item: item.item }));
  expect(notices).toHaveLength(2);

  await wake(failed);
  expect(notices).toHaveLength(3);
  expect(notices[2].deliveryKey).not.toBe(first.deliveryKey);
  expect(notices[2].retry).toBe(false);
  expect(records.findLast(({ type }) => type === "report")).toMatchObject({
    attempted_key: notices[2].key,
    owner_receipt: "receipt-2",
  });
});
