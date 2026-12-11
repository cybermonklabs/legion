// What every part of the target process proof (verification-results-targets.ts) shares: the
// driver surface verification-results.ts hands it, the invented identities of the semantic cases,
// the check block those cases write, the results answer they read and the isolated reader-only
// schema used by the refusal row.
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

// Temporarily stage the selectors above the served writer version for the reader-before-create
// refusal row alone. Restore each original gate and await its installation even if the row or the
// staging write fails. Positive rows never change the shipped schema.
export async function withReaderOnlySelectors(
  proof: Proof,
  body: () => Promise<void>
): Promise<void> {
  const original = schemaSchema.parse(await proof.asSession("GET", "/api/v1/schema/blocks"));
  const check = original.types.find((row) => row.name === "check");
  const gates = selectorAttributes.map((name) => {
    const attribute = check?.attributes[name];
    if (attribute === undefined) throw new Error(`served schema has no check.${name}`);
    return attribute.creatable_since;
  });
  const install = async (versions: readonly (number | undefined)[]) => {
    const values = selectorAttributes
      .map((name, index) => `('check/${name}',${versions[index] ?? "null"}::int)`)
      .join(",");
    await proof.sql(
      `update graph_nodes n set attributes=case when v.version is null then n.attributes-'creatable_since' else jsonb_set(n.attributes,'{creatable_since}',to_jsonb(v.version)) end from (values ${values}) v(id,version) where n.kind='attribute' and n.id=v.id and n.attributes->>'creatable_since' is distinct from v.version::text`
    );
    const deadline = Date.now() + 30_000;
    for (;;) {
      const schema = schemaSchema.parse(await proof.asSession("GET", "/api/v1/schema/blocks"));
      const served = schema.types.find((row) => row.name === "check");
      if (
        schema.version === original.version &&
        selectorAttributes.every(
          (name, index) =>
            served?.attributes[name] !== undefined &&
            served.attributes[name].creatable_since === versions[index]
        )
      )
        return;
      if (Date.now() >= deadline)
        throw new Error(`served selector schema did not install creatable_since=${versions}`);
      await Bun.sleep(50);
    }
  };
  try {
    await install(selectorAttributes.map(() => original.version + 1));
    await body();
  } finally {
    await install(gates);
  }
}

export function block(id: string, label: string, configuration?: string, test?: string): string {
  return `:::check{#${id} serves="dispatch://%KEY%/spec#b-r1" surface="api" ci_target="${label}"${configuration === undefined ? "" : ` ci_config="${configuration}"`}${test === undefined ? "" : ` ci_test="${test}"`} negative_control="Change the captured target evidence."}\nThe target's own result proves this check.\n:::\n`;
}
