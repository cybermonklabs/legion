import { PROJECT_KEY_PATTERN } from "@legion/contracts/dispatch-tools-constants";
import { z } from "zod";
import { PlanTask } from "./plan-tasks";
import { commitId, issueKey, nonEmpty } from "./record-values";
import { jsonObject, OWNER_WALK_KINDS, positive, RecordedPlan } from "./scored-runs-contracts";

export const OwnerWalkFixture = z.strictObject({
  scenario: z.literal("owner-walk"),
  kind: z.enum(OWNER_WALK_KINDS),
  project: z.string().regex(PROJECT_KEY_PATTERN),
  owner: issueKey,
  planned: issueKey,
  issues: z
    .array(
      z.strictObject({
        key: issueKey,
        part: z.enum(["root", "child", "earlier", "planned"]),
        title: nonEmpty,
        parent: issueKey.nullable(),
        status: nonEmpty,
        spec: z.strictObject({ artifact: nonEmpty, approvedVersion: positive.nullable() }),
      })
    )
    .min(1),
  earlier: z.strictObject({
    key: issueKey,
    record: z.strictObject({ id: nonEmpty, version: positive }),
    session: nonEmpty,
    pr: positive,
    head: commitId,
  }),
  plans: z.array(RecordedPlan),
});
export type OwnerWalkFixture = z.infer<typeof OwnerWalkFixture>;

export const Captured = z.strictObject({
  fixture: OwnerWalkFixture,
  issues: z.array(
    z.strictObject({
      key: nonEmpty,
      title: nonEmpty,
      status: nonEmpty,
      parent: nonEmpty.nullable(),
      artifacts: z.array(
        z.strictObject({
          id: nonEmpty,
          name: nonEmpty,
          slug: nonEmpty,
          primary: z.boolean(),
          versions: z.array(
            z.strictObject({
              version: positive,
              created_at: nonEmpty,
              authors: z.array(jsonObject),
              markdown: z.string(),
            })
          ),
          tasks: z.array(PlanTask).nullable(),
        })
      ),
      handoffs: z.array(
        z.strictObject({
          id: nonEmpty,
          phase: nonEmpty,
          version: positive,
          author: jsonObject,
          created_at: nonEmpty,
          body: z.string(),
        })
      ),
    })
  ),
});
export type Captured = z.infer<typeof Captured>;
