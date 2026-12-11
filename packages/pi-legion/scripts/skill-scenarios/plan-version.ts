/**
 * One version of a plan document as the label's Dispatch client reads it from a run's Dispatch
 * (`dispatch.Client.PlanDocument`), cut into the blocks of C2's plan request (PlanRequest): what
 * the daemon stand-in gives the label's `register_plan` route (daemon-standin.ts planCheck), and
 * the version of the plan a run's sub-owner is launched with (owner-cases-run.ts).
 */
import { z } from "zod";
import { parsedJson } from "./json-text";
import { PlanRequest, positive } from "./scored-runs-contracts";

/** What Dispatch's document read answers (`GET /api/v1/artifacts/{id}`), as far as it is read here:
 * the issue the document is on, null for a document on no issue, and its latest version. */
export const DispatchDocument = z.object({
  issue_key: z.string().nullable(),
  approval: z.object({ latest_version: positive }),
});

/** What Dispatch's version read answers (`GET /api/v1/artifacts/{id}/versions/{n}?blocks=true`):
 * the version's markdown, its number, and each typed block's byte range in that markdown and its
 * attributes. A Dispatch that predates the blocks answers no `blocks`. A `minutes` attribute's
 * value, a task's size, comes as the JSON number of whole minutes and is held as its decimal text,
 * as the label's Dispatch client holds it (`attributeValue`). */
export const DispatchVersion = z.object({
  markdown: z.string(),
  number: z.number().int(),
  blocks: z
    .array(
      z.object({
        id: z.string().min(1),
        type: z.string().min(1),
        from: z.number().int(),
        to: z.number().int(),
        attributes: z
          .array(
            z.object({
              name: z.string().min(1),
              value: z.union([
                z.string(),
                z
                  .number()
                  .int()
                  .transform((minutes) => String(minutes)),
              ]),
            })
          )
          .nullish(),
      })
    )
    .nullish(),
});

/** The blocks of one version as the label's Dispatch client cuts them (`PlanDocument`): each
 * block's text is its body, the bytes of its range without its opening line and its closing
 * fence. */
export function cutBlocks(
  version: z.infer<typeof DispatchVersion>,
  asked: number
): { readonly blocks: PlanRequest["blocks"] } | { readonly error: string } {
  if (version.number !== asked) return { error: `Dispatch answered version ${version.number}` };
  if (version.blocks == null) return { error: "Dispatch answered the version without its blocks" };
  const markdown = Buffer.from(version.markdown, "utf8");
  const blocks: PlanRequest["blocks"] = [];
  for (const block of version.blocks) {
    if (block.from < 0 || block.to < block.from || block.to > markdown.length) {
      return {
        error: `block ${block.id} spans ${block.from} to ${block.to} of ${markdown.length} bytes`,
      };
    }
    const rendering = markdown.subarray(block.from, block.to).toString("utf8");
    const opening = rendering.indexOf("\n");
    const rest = rendering.slice(opening + 1);
    const closing = rest.lastIndexOf("\n");
    if (opening < 0 || closing < 0) return { error: `block ${block.id} is no fenced block` };
    blocks.push({
      id: block.id,
      type: block.type,
      attributes: Object.fromEntries(
        (block.attributes ?? []).map((attribute) => [attribute.name, attribute.value])
      ),
      text: rest.slice(0, closing),
    });
  }
  return { blocks };
}

/** Version VERSION of ARTIFACT on the run's replay Dispatch, or its latest version where
 * VERSION is undefined, as the plan request the label's route reads.
 * An unreadable document, version or block is a rig error, named by its read. */
export async function planVersion(
  url: string,
  artifact: string,
  version: number | undefined
): Promise<PlanRequest> {
  const artifactId = artifact.toLowerCase();
  const read = async <T>(route: string, schema: z.ZodType<T>): Promise<T> => {
    const answered = await fetch(`${url}${route}`, { headers: { Accept: "application/json" } });
    const text = await answered.text();
    const parsed = answered.ok ? schema.safeParse(parsedJson(text)) : undefined;
    if (parsed === undefined || !parsed.success)
      throw new Error(`the run's Dispatch answered GET ${route} with ${answered.status}: ${text}`);
    return parsed.data;
  };
  const route = `/api/v1/artifacts/${encodeURIComponent(artifactId)}`;
  const document = await read(route, DispatchDocument);
  const asked = version ?? document.approval.latest_version;
  const given = await read(`${route}/versions/${asked}?blocks=true`, DispatchVersion);
  const cut = cutBlocks(given, asked);
  if ("error" in cut) throw new Error(`version ${asked} of ${artifactId}: ${cut.error}`);
  return PlanRequest.parse({
    artifactId,
    version: asked,
    latestVersion: document.approval.latest_version,
    blocks: cut.blocks,
  });
}
