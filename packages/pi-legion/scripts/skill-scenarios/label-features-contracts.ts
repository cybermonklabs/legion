/** Label-owned evidence, and the original head's record that decides applicability, copied into
 * each owner-cases record. */
import { z } from "zod";
import { NAME_WORD } from "./plan-refusal";
import { commitId, nonEmpty } from "./record-values";

/** The name of a step role, as packages/daemon's plan.ParseSteps reads a role (its nameWord,
 * NAME_WORD). */
export const stepRole = z.string().regex(NAME_WORD);
const Feature = z.strictObject({ present: z.boolean(), evidence: nonEmpty });
export const Features = z.strictObject({
  stepAgents: Feature,
  joinedSteps: Feature,
  manyTasks: z.strictObject({
    ...Feature.shape,
    // null means that the plan-check refused several tasks outright (present false), so needs was
    // not probed.
    needs: z.strictObject({ present: z.boolean().nullable(), evidence: nonEmpty }),
  }),
  // launch: whether the label's own launch entry composes a sub-owner's launch (label-features.ts
  // subOwnerLaunch); null means that the plan-check refused a task's owner (plan.present false), so
  // no launch was probed.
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
  // launchable: whether the label's owner's launch tells the owner a role a file of its workspace's
  // `.legion/roles` defines (label-features.ts's planted zqprobedrole), the way a case of B3 gives
  // its roles.
  roles: z.strictObject({ ...Feature.shape, launchable: z.boolean() }),
  // rule: the request and answer of the attestation capability probe (label-features.ts
  // UNATTESTED_PLAN), whose refusal alone makes attestation present. It is required, so that a
  // record read from a prompt's sentence, which holds no such answer, is refused, never reused.
  // stepRoles: the step roles the head's daemon declares (its plan package's builtinRoles), the
  // candidates of each step's probe; steps: those of them, the implementer left out, whose step
  // after an implementer's the head's plan-check takes as attesting the task, each found by its
  // probe. Both are null where attestation is absent, where no step's probe runs.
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

/** A control's own features do not change which cases the source head requires: the sets that
 * apply are derived from `sourceFeatures` alone (owner-cases.ts ownerCasesSet). */
export const RunFeatures = z.strictObject({
  ...LabelFeatures.shape,
  sourceFeatures: LabelFeatures,
});
