/**
 * One version of a plan document as the label's Dispatch client reads it from a run's Dispatch
 * (`dispatch.Client.PlanDocument`), cut into the blocks of C2's plan request (PlanRequest): what
 * the daemon stand-in gives the label's `register_plan` route (daemon-standin.ts planCheck), and
 * the version of the plan a run's sub-owner is launched with (owner-cases-run.ts).
 */
import { z } from "zod";
import { parsedJson } from "./json-text";
import { blockAttributeText, PlanRequest, positive } from "./scored-runs-contracts";

/** What Dispatch's document read answers (`GET /api/v1/artifacts/{id}`), as far as it is read here:
 * the issue the document is on, null for a document on no issue, and its latest version. */
export const DispatchDocument = z.object({
  issue_key: z.string().nullable(),
  approval: z.object({ latest_version: positive }),
});

/** What Dispatch's version read answers (`GET /api/v1/artifacts/{id}/versions/{n}?blocks=true`):
 * the version's markdown, its number, and each typed block's byte range in that markdown and its
 * attributes. A Dispatch that predates the blocks answers no `blocks`. */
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
          .array(z.object({ name: z.string().min(1), value: blockAttributeText }))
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

/** `route` of the run's replay Dispatch, `url`, read as `schema`: an answer that is not 2xx, or
 * that the schema refuses, is a rig error naming the read. */
async function dispatchRead<T>(url: string, route: string, schema: z.ZodType<T>): Promise<T> {
  const answered = await fetch(`${url}${route}`, { headers: { Accept: "application/json" } });
  const text = await answered.text();
  const parsed = answered.ok ? schema.safeParse(parsedJson(text)) : undefined;
  if (parsed === undefined || !parsed.success)
    throw new Error(`the run's Dispatch answered GET ${route} with ${answered.status}: ${text}`);
  return parsed.data;
}

/** The route of the document `artifactId`, whose versions are under it. */
const documentRoute = (artifactId: string) => `/api/v1/artifacts/${encodeURIComponent(artifactId)}`;

/** Version `asked` of `artifactId` on the run's replay Dispatch `url`, whose document names
 * `latest` as its latest version, as the plan request the label's route reads. */
async function versionAsked(
  url: string,
  artifactId: string,
  asked: number,
  latest: number
): Promise<PlanRequest> {
  const route = `${documentRoute(artifactId)}/versions/${asked}?blocks=true`;
  const cut = cutBlocks(await dispatchRead(url, route, DispatchVersion), asked);
  if ("error" in cut) throw new Error(`version ${asked} of ${artifactId}: ${cut.error}`);
  return PlanRequest.parse({
    artifactId,
    version: asked,
    latestVersion: latest,
    blocks: cut.blocks,
  });
}

/** Version VERSION of ARTIFACT on the run's replay Dispatch, with the document's latest version as
 * that Dispatch holds it now, as the plan request the label's route reads.
 * An unreadable document, version or block is a rig error, named by its read. */
export async function planVersion(
  url: string,
  artifact: string,
  version: number
): Promise<PlanRequest> {
  const artifactId = artifact.toLowerCase();
  const document = await dispatchRead(url, documentRoute(artifactId), DispatchDocument);
  return versionAsked(url, artifactId, version, document.approval.latest_version);
}

/** The version of ARTIFACT that a scored write of the run stored, LATER versions below the
 * document's latest on the run's replay Dispatch, as the plan request the label's route reads: the
 * replay writes one version for each write that stored the document's text, so LATER such writes
 * after the scored one leave it that far below the latest. It names that version as the document's
 * latest too, since every version after it was stored after the case's last scored write, so the
 * label reads the document as the case left it. An unreadable document, version or block is a rig
 * error, named by its read. */
export async function storedPlanVersion(
  url: string,
  artifact: string,
  later: number
): Promise<PlanRequest> {
  const artifactId = artifact.toLowerCase();
  const document = await dispatchRead(url, documentRoute(artifactId), DispatchDocument);
  const asked = document.approval.latest_version - later;
  return versionAsked(url, artifactId, asked, asked);
}
