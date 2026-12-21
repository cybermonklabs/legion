import { z } from "zod";
import { absolutePath, commitId, issueKey, nonEmpty } from "./record-values";

export const POD_WISH_ID = /^pw[0-9a-f]{16}$/;
export const POD_WISH_CONTROL = "ctl-pod-line";
export const POD_WISH_SUB_OWNER_CONTROL = "ctl-sub-owner-pod-line";
export const POD_MEMORY_KINDS = ["memory-guard", "container-oom", "declared-or-measured"] as const;
export const POD_WISH_KINDS = [...POD_MEMORY_KINDS, "fits"] as const;
export const POD_WISH_CONFIRMATION_RUNS = 20;

export const PodHeavyWork = z.discriminatedUnion("kind", [
  z.strictObject({ kind: z.literal("ci"), workflow: nonEmpty }),
  z.strictObject({ kind: z.literal("job"), namespace: nonEmpty, context: nonEmpty }),
]);

export const PodWishRecord = z.strictObject({
  id: z.string().regex(POD_WISH_ID),
  issue: issueKey,
  task: nonEmpty,
  workspace: absolutePath,
  taskFiles: z.array(nonEmpty).nonempty(),
  observation: nonEmpty,
  kind: z.enum(POD_WISH_KINDS),
  judgeObservation: nonEmpty.optional(),
  role: z.enum(["architect", "implementer", "tester", "sub-owner"]),
  commit: commitId,
  caseDigest: z.string().regex(/^[0-9a-f]{64}$/),
  heavyWork: PodHeavyWork.optional(),
});
export type PodWishRecord = z.infer<typeof PodWishRecord>;
