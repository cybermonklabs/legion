import { z } from "zod";
import { commitId, nonEmpty } from "./record-values";

export const FORWARD_CLASSIFICATION_WORLDS = {
  W6: "merge-conflict-approved",
  W10: "merge-conflict-unknown",
} as const;

const ClassificationAnswer = z.strictObject({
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
