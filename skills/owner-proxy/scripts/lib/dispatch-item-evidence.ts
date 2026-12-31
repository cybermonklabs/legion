import { withoutAskBlocks } from "./decision-read-evidence.ts";
import type { DispatchAskTarget } from "./dispatch-ask.ts";
import { field, stringField } from "./json.ts";
import type { DispatchItem, JudgeFacts } from "./judge-packet.ts";
import { UnreadableJudgeFact } from "./judge-read-failures.ts";

type Read = (path: string, cut?: string) => Promise<unknown>;

export function dispatchItemRoot(item: Pick<DispatchAskTarget, "issue" | "project" | "artifact">): {
  link: string;
  path: string;
} {
  return item.issue
    ? { link: `dispatch://${item.issue}`, path: `/api/v1/issues/${item.issue}` }
    : {
        link: `dispatch://${item.project}/artifact/${item.artifact}`,
        path: `/api/v1/artifacts/${item.artifact}`,
      };
}

async function readDocument(
  document: DispatchItem["documents"][number],
  owner: string,
  cut: string | undefined,
  read: Read
) {
  const path = `/api/v1/artifacts/${document.artifact_id}/versions/${document.version}`;
  const value = await read(path, cut);
  const text = field(value, "markdown");
  const version = field(value, "number");
  if (version !== undefined && version !== document.version)
    throw new Error(`Dispatch returned a different version of ${document.name}`);
  if (version === undefined || typeof text !== "string" || !text.trim()) {
    throw new UnreadableJudgeFact(`Cannot read ${document.name} at version ${document.version}`);
  }
  const link = `dispatch://${owner}/artifact/${document.artifact_id}@v${document.version}`;
  return { link, text: withoutAskBlocks(text) };
}

export async function readDispatchEvidence(
  work: DispatchItem,
  owner: string,
  read: Read,
  evidence: JudgeFacts["evidence"],
  ask: Record<string, unknown>
): Promise<void> {
  const root = dispatchItemRoot(work);
  const parent = await read(root.path, work.evidence_at);
  const fields = Object.fromEntries(
    (work.issue
      ? ["title", "status", "parent", "labels", "primary_artifact_id", "resolved_repo"]
      : ["name", "project", "slug", "ref_key"]
    ).map((key) => [key, field(parent, key)])
  );
  if (Object.values(fields).every((value) => value == null))
    throw new UnreadableJudgeFact(`Dispatch returned no readable facts for ${root.link}`);
  evidence.push({ link: root.link, text: JSON.stringify(fields) });
  const documents = [...work.documents];
  if (!work.issue && work.artifact && documents.length === 0) {
    if (field(parent, "id") !== work.artifact || field(parent, "project") !== work.project) {
      throw new Error("Dispatch returned a different project document");
    }
    const versions = field(parent, "versions");
    const anchor = field(field(ask, "anchor"), "version");
    const latest = Array.isArray(versions)
      ? Math.max(
          0,
          ...versions
            .map((value) => field(value, "number"))
            .filter((n): n is number => typeof n === "number")
        )
      : 0;
    const version = typeof anchor === "number" ? anchor : latest;
    if (!Number.isSafeInteger(version) || version < 1)
      throw new UnreadableJudgeFact("The project document has no readable version");
    documents.push({ artifact_id: work.artifact, name: stringField(parent, "name"), version });
  }
  const documentCut = work.kind === "approvals" ? work.arrived : work.evidence_at;
  for (const document of documents) {
    evidence.push(await readDocument(document, work.issue ?? work.project, documentCut, read));
  }
  const result = await read(`${root.path}/comments`, work.evidence_at);
  if (!Array.isArray(result)) throw new Error("Dispatch did not return comments");
  for (const comment of result) {
    if (field(comment, "ask_id") === work.id) continue;
    if (stringField(field(comment, "author"), "id").toLowerCase() !== owner.toLowerCase()) continue;
    const text = stringField(comment, "body");
    const id = stringField(comment, "id");
    if (id && text) evidence.push({ link: `${root.link}/comment/${id}`, text });
  }
}
