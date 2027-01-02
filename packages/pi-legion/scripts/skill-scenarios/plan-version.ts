import { testCall } from "@legion/test-fixtures/test-call";
import { z } from "zod";
import { parsedJson } from "./json-text";
import { blockAttributeText, PlanRequest, positive } from "./scored-runs-contracts";

export const DispatchDocument = z.object({
  issue_key: z.string().nullable(),
  approval: z.object({ latest_version: positive }),
});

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

async function dispatchRead<T>(url: string, route: string, schema: z.ZodType<T>): Promise<T> {
  const answered = await fetch(`${url}${route}`, {
    headers: { Accept: "application/json", ...testCall },
  });
  const text = await answered.text();
  const parsed = answered.ok ? schema.safeParse(parsedJson(text)) : undefined;
  if (parsed === undefined || !parsed.success)
    throw new Error(`the run's Dispatch answered GET ${route} with ${answered.status}: ${text}`);
  return parsed.data;
}

const documentRoute = (artifactId: string) => `/api/v2/artifacts/${encodeURIComponent(artifactId)}`;

async function versionAsked(
  url: string,
  artifactId: string,
  asked: number,
  latest: number
): Promise<PlanRequest> {
  const route = `${documentRoute(artifactId)}/versions/${asked}?include=blocks`;
  const cut = cutBlocks(await dispatchRead(url, route, DispatchVersion), asked);
  if ("error" in cut) throw new Error(`version ${asked} of ${artifactId}: ${cut.error}`);
  return PlanRequest.parse({
    artifactId,
    version: asked,
    latestVersion: latest,
    blocks: cut.blocks,
  });
}

export async function planVersion(
  url: string,
  artifact: string,
  version: number
): Promise<PlanRequest> {
  const artifactId = artifact.toLowerCase();
  const document = await dispatchRead(url, documentRoute(artifactId), DispatchDocument);
  return versionAsked(url, artifactId, version, document.approval.latest_version);
}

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
