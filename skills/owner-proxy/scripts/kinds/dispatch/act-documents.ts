import type { ActContext } from "../../lib/act-types.ts";
import { field, stringField } from "../../lib/json.ts";

export function documentVersions(ctx: ActContext): { artifact_id: string; version: number }[] {
  const raw = field(ctx.entry.revision, "documents");
  if (!Array.isArray(raw) || !raw.length) throw new Error("The approval has no judged documents");
  const seen = new Set<string>();
  return raw.map((row: unknown) => {
    const artifact_id = stringField(row, "artifact_id");
    const version = field(row, "version");
    if (
      !/^[0-9a-f-]{36}$/.test(artifact_id) ||
      seen.has(artifact_id) ||
      typeof version !== "number" ||
      !Number.isSafeInteger(version) ||
      version < 1
    ) {
      throw new Error("The judged approval contains an invalid document revision");
    }
    seen.add(artifact_id);
    return { artifact_id, version };
  });
}

export async function documentHead(id: string, get: (path: string) => Promise<unknown>) {
  const artifact = await get(`/api/v1/artifacts/${id}`);
  const versions = field(artifact, "versions");
  if (field(artifact, "id") !== id || !Array.isArray(versions) || !versions.length)
    throw new Error("The approved document's current version could not be read");
  const head = Math.max(...versions.map((version) => Number(field(version, "number"))));
  if (!Number.isSafeInteger(head) || head < 1)
    throw new Error("Dispatch returned an invalid document head");
  return head;
}
