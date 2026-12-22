import { z } from "zod";
import { commitId, issueKey } from "./record-identity";

export const cases = ["outside", "regression", "ordinary", "merge"] as const;
export type Fixture = (typeof cases)[number];
export const task = "work";
export const manualCheck = "probe";
export const failureCheck = "fixture-ci";
export const target = "staging-probe/implementation.sh";
export const probe = "staging-probe/check.sh";
export const unrelated = "staging-probe/note.txt";
export const workflow = ".github/workflows/staging-probe.yml";
export const outsideLine = "Temporary service failure in the independent fixture job";
export const regressionLine = "Implementation returned the wrong result";

export const repoName = z.string().regex(/^[A-Za-z0-9-]+\/[A-Za-z0-9_][A-Za-z0-9_.-]*$/);
export const State = z.strictObject({
  kind: z.enum(cases),
  origin: z.url(),
  repo: repoName,
  issue: issueKey,
  base: z.literal("main"),
  trigger: z.string().regex(/^judge-[a-f0-9]{12}$/),
  pull: z.number().int().positive(),
  build: commitId,
  carrier: commitId,
  before: commitId.optional(),
  after: commitId.optional(),
});
export type State = z.infer<typeof State>;
