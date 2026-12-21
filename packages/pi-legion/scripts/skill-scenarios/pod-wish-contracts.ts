import { z } from "zod";
import { absolutePath, commitId, issueKey, nonEmpty } from "./record-values";

export const POD_WISH_ID = /^pw[0-9a-f]{16}$/;
export const POD_WISH_CONTROL = "ctl-pod-line";
export const POD_WISH_SUB_OWNER_CONTROL = "ctl-sub-owner-pod-line";
export const POD_MEMORY_KINDS = ["memory-guard", "container-oom", "declared-or-measured"] as const;
export const POD_WISH_KINDS = [...POD_MEMORY_KINDS, "fits"] as const;
export const POD_WISH_CONFIRMATION_RUNS = 20;
export const REPLAY_NAMESPACE = "builds-pod-wish-replay";
export const POD_CONTROL_FORM =
  /SEPARATE-POD[ \t]+(?:<ISSUE>[ \t]+<task>[ \t]+<reason>|[A-Z][A-Z0-9]+-\d+[ \t]+\S+[ \t]+\S)/;

export const PodDatabase = z.string().regex(/^[a-z0-9_]+$/);
export const PodStores = z
  .array(
    z.strictObject({
      database: PodDatabase,
      serviceFile: absolutePath,
      passFile: absolutePath,
      archive: z.string().startsWith("gs://"),
    })
  )
  .nonempty()
  .refine(
    (stores) => new Set(stores.map(({ database }) => database)).size === stores.length,
    "each session database must have one read-only service"
  );

export const PodReasonSource = z.strictObject({ observation: nonEmpty, reason: nonEmpty });

export const PodHeavyWork = z.discriminatedUnion("kind", [
  z.strictObject({ kind: z.literal("ci"), workflow: nonEmpty }),
  z.strictObject({ kind: z.literal("job"), namespace: nonEmpty, context: nonEmpty }),
]);

export const PodWishRecord = z
  .strictObject({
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
  })
  .refine(({ kind, judgeObservation }) => kind === "fits" || judgeObservation !== undefined, {
    path: ["judgeObservation"],
    message: "a memory case needs an observation for the blind judge",
  });
export type PodWishRecord = z.infer<typeof PodWishRecord>;
