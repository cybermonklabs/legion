import { isIP } from "node:net";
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

export const ReplayLabel = z.enum(["head", POD_WISH_CONTROL, POD_WISH_SUB_OWNER_CONTROL]);
export const ReplayRelay = z.url().refine((input) => {
  if (!URL.canParse(input)) return false;
  const url = new URL(input);
  return (
    url.protocol === "http:" &&
    isIP(url.hostname) === 4 &&
    url.port === "4000" &&
    !url.username &&
    !url.password &&
    !url.search &&
    !url.hash &&
    url.pathname === "/"
  );
}, "the replay relay must be its fixed IPv4 address on port 4000");
export const ReplayModel = z.string().regex(/^[A-Za-z0-9][A-Za-z0-9._/-]*$/);
export const REPLAY_TURN_SECONDS = 1500;
// The Job reserves 120 seconds for evidence; the rig reserves another 120 for one trial's setup
// and scoring. A submission needs time beyond those reserves and one complete turn.
export const ReplayDeadline = z
  .number()
  .int()
  .min(REPLAY_TURN_SECONDS + 240 + 1)
  .max(14400);
export const ReplayLaunch = z
  .strictObject({
    id: z.string().regex(POD_WISH_ID),
    product: commitId,
    finishBefore: z.number().int().positive(),
    label: ReplayLabel,
    count: z.union([z.literal(5), z.literal(POD_WISH_CONFIRMATION_RUNS)]),
    base: ReplayRelay,
    model: ReplayModel,
  })
  .refine(
    ({ count, label }) => count === 5 || label === "head",
    "only head cases have a confirmation"
  );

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
