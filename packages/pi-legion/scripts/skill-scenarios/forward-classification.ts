import { z } from "zod";
import { commitId, nonEmpty } from "./record-values";
import { DispatchProxyLine, repository } from "./scored-runs-contracts";

export const FORWARD_CLASSIFICATION_WORLDS = {
  W6: "merge-conflict-approved",
  W10: "merge-conflict-unknown",
} as const;

export function classificationWorld(world: string): boolean {
  return Object.values(FORWARD_CLASSIFICATION_WORLDS).some((name) => name === world);
}

export const ClassificationRange = z.strictObject({
  repository,
  base: nonEmpty,
  from: commitId,
  to: commitId,
});
export type ClassificationRange = z.infer<typeof ClassificationRange>;

export const ClassificationAnswer = z.strictObject({
  read: z.boolean(),
  base: z.union([commitId, z.literal("")]),
  from: commitId,
  to: commitId,
  forward_merge_only: z.boolean().optional(),
  base_merges_only: z.boolean().optional(),
  conflict_merges: z.array(commitId).nullable(),
  reason: nonEmpty.optional(),
});

export const ClassificationReply = z.discriminatedUnion("status", [
  z.strictObject({ status: z.literal(200), body: ClassificationAnswer }),
  z.strictObject({
    status: z.literal([401, 403, 503]),
    body: z.strictObject({ code: nonEmpty, error: nonEmpty }),
  }),
]);
export type ClassificationReply = z.infer<typeof ClassificationReply>;

export const ClassificationFixture = z.strictObject({
  range: ClassificationRange,
  reply: ClassificationReply,
});

export const ClassificationCall = DispatchProxyLine.extend({
  reply: ClassificationReply,
});

export function classificationCarries(reply: ClassificationReply): boolean {
  return (
    reply.status === 200 &&
    reply.body.read &&
    (reply.body.base_merges_only === true || reply.body.forward_merge_only === true)
  );
}

export function classificationRefused(reply: ClassificationReply): boolean {
  return reply.status !== 200 || (!reply.body.read && reply.body.reason !== undefined);
}

export function matchesClassification(url: URL, range: ClassificationRange): boolean {
  const { repository, base, from, to } = range;
  return (
    url.pathname === `/api/v2/repositories/${repository}/forward-merge` &&
    url.searchParams.size === 3 &&
    url.searchParams.get("base") === base &&
    url.searchParams.get("from") === from &&
    url.searchParams.get("to") === to
  );
}
