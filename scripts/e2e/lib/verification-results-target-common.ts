// What every part of the target process proof (verification-results-targets.ts) shares: the
// driver surface verification-results.ts hands it, the invented identities of the semantic cases,
// the check block those cases write, the results answer they read and the served schema's
// selector override.
import { z } from "zod";

export interface Proof {
  dispatchUrl: string;
  githubUrl: string;
  asPerson(method: string, path: string, body?: Record<string, unknown>): Promise<unknown>;
  asSession(method: string, path: string, body?: Record<string, unknown>): Promise<unknown>;
  seedIssue(project: string, title: string, checks: string): Promise<string>;
  sql(statement: string): Promise<string>;
  resultsCommand(issue: string, head?: string): Promise<string>;
  refusal(
    method: string,
    path: string,
    body: Record<string, unknown>
  ): Promise<{ answer: string; error: string }>;
  runCase(name: string, body: () => Promise<string | undefined>): Promise<void>;
  publishPullRequest(payload: Record<string, string>, repository?: string): Promise<string>;
}

// Semantic cases use invented identities; captured head/tree/base identities stay unchanged.
export const source = "1".repeat(40);
export const base = "2".repeat(40);
export const terminal = "3".repeat(40);

const ciSchema = z.object({
  state: z.string(),
  commit: z.string(),
  target: z.string().optional(),
  test: z.string().optional(),
  execution: z.array(z.string()).optional(),
  selection_base: z.string().optional(),
  source_commit: z.string().optional(),
  line: z.string(),
  detail: z.string(),
});
export const checksSchema = z.object({
  checks: z.array(
    z.object({
      block_id: z.string(),
      ci: ciSchema.optional(),
      pass_stands: z.object({ answer: z.string() }),
    })
  ),
});
const schemaSchema = z.object({
  version: z.number(),
  types: z.array(
    z.object({
      name: z.string(),
      attributes: z.record(
        z.string(),
        z.object({ creatable_since: z.number().optional() }).passthrough()
      ),
    })
  ),
});
const selectorAttributes = ["ci_target", "ci_test", "ci_config"];

export async function selectors(proof: Proof, version: number): Promise<void> {
  await proof.sql(
    `update graph_nodes set attributes=jsonb_set(attributes,'{creatable_since}',to_jsonb(${version}::int)) where kind='attribute' and id in (${selectorAttributes.map((name) => `'check/${name}'`).join(",")}) and attributes->>'creatable_since' is distinct from '${version}'`
  );
  const deadline = Date.now() + 30_000;
  for (;;) {
    const schema = schemaSchema.parse(await proof.asSession("GET", "/api/v1/schema/blocks"));
    const check = schema.types.find((row) => row.name === "check");
    if (
      schema.version === 16 &&
      selectorAttributes.every((name) => check?.attributes[name]?.creatable_since === version)
    )
      return;
    if (Date.now() >= deadline)
      throw new Error(`served selector schema did not install creatable_since=${version}`);
    await Bun.sleep(50);
  }
}

export function block(id: string, label: string, configuration?: string, test?: string): string {
  return `:::check{#${id} serves="dispatch://%KEY%/spec#b-r1" surface="api" ci_target="${label}"${configuration === undefined ? "" : ` ci_config="${configuration}"`}${test === undefined ? "" : ` ci_test="${test}"`} negative_control="Change the captured target evidence."}\nThe target's own result proves this check.\n:::\n`;
}
