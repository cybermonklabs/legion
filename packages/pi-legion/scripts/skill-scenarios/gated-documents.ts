import { isDeepStrictEqual } from "node:util";
import { z } from "zod";
import { CatchUpRefusal } from "./catch-up-refusal";
import type { CutRead } from "./dispatch-capture";
import { capturedBody, cliRoute } from "./planning-capture";
import type { WorldGate } from "./scored-runs-contracts";

const DocumentsAtCut = z.array(
  z.looseObject({
    id: z.string(),
    primary: z.boolean().optional(),
    approval: z
      .looseObject({
        state: z.string(),
        latest_version: z.number().int(),
        version: z.number().int().nullish(),
      })
      .nullish(),
  })
);

type DocumentApproval = { state: string; reviewed: number | null; latest: number } | null;

type DocumentsAt = { approvals: ReadonlyMap<string, DocumentApproval>; spec: string | undefined };

async function documentsAt(
  root: string,
  bases: readonly string[],
  cut: string,
  atCut: CutRead
): Promise<DocumentsAt> {
  const lists = [...new Set([root, ...bases])].map((key) => ({
    key,
    route: cliRoute(["api", "v1", "issues", key, "artifacts"]),
  }));
  const { answers } = await atCut(
    lists.map(({ route }) => route),
    cut
  );
  const approvals = new Map<string, DocumentApproval>();
  let spec: string | undefined;
  for (const { key, route } of lists) {
    const read = answers.find((each) => each.path === route);
    const documents = DocumentsAtCut.safeParse(capturedBody(read));
    if (!documents.success) {
      if (key !== root) continue;
      throw new CatchUpRefusal(
        `Dispatch's documents list of the root ${root} at ${cut} ${read === undefined ? "is not captured" : `answered ${read.status} with no list it reads`}, so its spec then is unknown`
      );
    }
    for (const { id, primary, approval } of documents.data) {
      approvals.set(
        id,
        approval == null
          ? null
          : {
              state: approval.state,
              reviewed: approval.version ?? null,
              latest: approval.latest_version,
            }
      );
      if (key === root && primary === true) spec = id;
    }
  }
  return { approvals, spec };
}

function approvalText(approval: DocumentApproval): string {
  if (approval === null) return "no approval";
  const reviewed =
    approval.reviewed === null ? "no review" : `latest review of version ${approval.reviewed}`;
  return `${approval.state}, ${reviewed}, latest version ${approval.latest}`;
}

function approvedVersion(approval: DocumentApproval): number | null | undefined {
  if (approval === null) return null;
  if (approval.state === "approved" || approval.state === "stale") return approval.reviewed;
  if (approval.state === "changes_requested" || approval.reviewed === null) return null;
  return undefined;
}

function approvedText(version: number | null | undefined): string {
  if (version === undefined) return "no verdict kept on its latest review";
  return version === null ? "no version approved" : `version ${version} approved`;
}

function cardDiffers(
  { step, approved, basis }: WorldGate,
  id: string,
  is: DocumentApproval,
  at: string
): string | undefined {
  const shown = approvedVersion(is);
  const moment = `Dispatch at the moment ${at} shows it with ${approvedText(shown)} (${approvalText(is)})`;
  if (basis === undefined) {
    if (shown === (approved ?? null)) return undefined;
    return `the catch-up's ${step} gate states ${id} with ${approvedText(approved ?? null)}; ${moment}`;
  }
  const stated = basis.approved_at !== undefined;
  if (shown !== undefined && stated === (shown === basis.version)) return undefined;
  return `the catch-up's ${step} gate states its basis document ${id} on ${basis.issue} ${stated ? "approved" : "not approved"} at version ${basis.version}; ${moment}`;
}

export async function unchangedDocuments(
  root: string,
  gates: readonly WorldGate[],
  { last, at }: { last: string; at: string },
  atCut: CutRead
): Promise<void> {
  const bases = gates.flatMap(({ basis }) => (basis === undefined ? [] : [basis.issue]));
  const then = await documentsAt(root, bases, last, atCut);
  const now = await documentsAt(root, bases, at, atCut);
  const gated = new Map<string, { what: string; stating: WorldGate[] }>();
  const name = (id: string, what: string, stating: WorldGate | undefined) => {
    const document = gated.get(id) ?? { what, stating: [] };
    if (stating !== undefined) document.stating.push(stating);
    gated.set(id, document);
  };
  for (const spec of [then.spec, now.spec])
    if (spec !== undefined) name(spec, `the root's spec ${spec}`, undefined);
  for (const entry of gates) {
    const { step, gated: personGated, unregistered, artifact, basis } = entry;
    if (!unregistered && artifact !== undefined)
      name(
        artifact,
        `the ${step} step's document ${artifact}`,
        basis === undefined && personGated ? entry : undefined
      );
    if (basis !== undefined)
      name(
        basis.artifact,
        `the ${step} step's basis document ${basis.artifact} on ${basis.issue}`,
        unregistered ? undefined : entry
      );
  }
  for (const [id, { what, stating }] of gated) {
    const was = then.approvals.get(id);
    const is = now.approvals.get(id);
    if (was === undefined || is === undefined)
      throw new CatchUpRefusal(
        `${what} is in none of the documents lists the stage read at ${was === undefined ? last : at}, so whether it changed between the owner's last catch-up at ${last} and the moment ${at} is unknown`
      );
    if (!isDeepStrictEqual(was, is))
      throw new CatchUpRefusal(
        `a change of ${what} between the owner's last catch-up and the moment: ${approvalText(was)} at ${last}; ${approvalText(is)} at ${at}`
      );
    for (const entry of stating) {
      const differs = cardDiffers(entry, id, is, at);
      if (differs !== undefined) throw new CatchUpRefusal(differs);
    }
  }
}
