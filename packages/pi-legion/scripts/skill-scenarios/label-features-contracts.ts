/** Label-owned evidence, and the original head's record that decides applicability, copied into
 * each owner-cases record. */
import { z } from "zod";
import { commitId, nonEmpty } from "./record-values";

const Feature = z.strictObject({ present: z.boolean(), evidence: nonEmpty });
export const Features = z.strictObject({
  stepAgents: Feature,
  manyTasks: z.strictObject({
    ...Feature.shape,
    // null means that the plan-check refused several tasks outright (present false), so needs was
    // not probed.
    needs: z.strictObject({ present: z.boolean().nullable(), evidence: nonEmpty }),
  }),
  subOwners: z.strictObject({
    ...Feature.shape,
    plan: Feature,
    composer: Feature,
    launchable: z.literal("not probed"),
  }),
  roles: z.strictObject({ ...Feature.shape, launchable: z.boolean() }),
  attestation: z.strictObject({ ...Feature.shape, sentences: z.array(nonEmpty) }),
});
export type Features = z.infer<typeof Features>;

export const LabelFeatures = z.strictObject({
  labelCommit: commitId,
  labelTree: nonEmpty,
  features: Features,
});
export type LabelFeatures = z.infer<typeof LabelFeatures>;

/** A control's own features do not change which cases the source head requires: the sets that
 * apply are derived from `sourceFeatures` alone (owner-cases.ts ownerCasesSet). */
export const RunFeatures = z.strictObject({
  ...LabelFeatures.shape,
  sourceFeatures: LabelFeatures,
});
