import { z } from "zod";
import { NAME_WORD } from "./plan-refusal";
import { commitId, nonEmpty } from "./record-values";

export const stepRole = z.string().regex(NAME_WORD);
const Feature = z.strictObject({ present: z.boolean(), evidence: nonEmpty });
export const Features = z.strictObject({
  stepAgents: Feature,
  joinedSteps: Feature,
  manyTasks: z.strictObject({
    ...Feature.shape,
    needs: z.strictObject({ present: z.boolean().nullable(), evidence: nonEmpty }),
  }),
  subOwners: z
    .strictObject({
      ...Feature.shape,
      plan: Feature,
      composer: Feature,
      launch: z.strictObject({ present: z.boolean().nullable(), evidence: nonEmpty }),
    })
    .refine((subOwners) => (subOwners.launch.present === null) === !subOwners.plan.present, {
      path: ["launch"],
      message:
        "a sub-owner's launch is probed where the plan-check takes a task's owner, and only there",
    }),
  roles: z.strictObject({ ...Feature.shape, launchable: z.boolean() }),
  attestation: z
    .strictObject({
      ...Feature.shape,
      rule: nonEmpty,
      sentences: z.array(nonEmpty),
      stepRoles: z.array(stepRole).min(1).nullable(),
      steps: z.array(stepRole).nullable(),
    })
    .superRefine((attestation, context) => {
      if (
        (attestation.stepRoles === null) !== !attestation.present ||
        (attestation.steps === null) !== !attestation.present
      )
        context.addIssue({
          code: "custom",
          path: ["steps"],
          message:
            "attestation's step roles and steps are read where attestation is present, and only there",
        });
      const candidates = (attestation.stepRoles ?? []).filter((role) => role !== "implementer");
      const outside = (attestation.steps ?? []).filter((step) => !candidates.includes(step));
      if (outside.length > 0)
        context.addIssue({
          code: "custom",
          path: ["steps"],
          message: `the steps ${outside.join(", ")} are none of the head's step roles but the implementer (stepRoles)`,
        });
    }),
});
export type Features = z.infer<typeof Features>;

export const LabelFeatures = z.strictObject({
  labelCommit: commitId,
  labelTree: nonEmpty,
  features: Features,
});
export type LabelFeatures = z.infer<typeof LabelFeatures>;

export const RunFeatures = z.strictObject({
  ...LabelFeatures.shape,
  sourceFeatures: LabelFeatures,
});
