/**
 * The comparison of a root owner's gated documents between its last catch-up and a case's moment,
 * and of the approvals its card states with Dispatch's at the moment, as the catch-up stage makes
 * it (catch-up-capture.ts catchUpRecord, unchangedDocuments).
 */
import { isDeepStrictEqual } from "node:util";
import { z } from "zod";
import { CatchUpRefusal } from "./catch-up-refusal";
import type { CutRead } from "./dispatch-capture";
import { capturedBody, cliRoute } from "./planning-capture";
import type { WorldGate } from "./scored-runs-contracts";

/** A documents list at a cut (`GET /api/v1/issues/{key}/artifacts`) as far as the gate check
 * reads it: each document's id, whether it is its issue's spec (`primary`), and its approval at
 * the cut (model.Artifact and model.ArtifactApproval): its state, its latest version and the
 * version its latest review is of, an approval or a changes request. */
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

/** A document's approval at a cut as the gate check compares it, or null where its list gives
 * none. Each version and review of a gated document moves the root's gate rows (workflow/gate.go
 * dispatchArtifact, classify.ApplyGateFact), and those of the ancestor's document a step's basis
 * rests on can open or end that step (workflow/gate_basis.go basisArtifact), so a change of any
 * of the three is one the catch-up at T does not show. */
type DocumentApproval = { state: string; reviewed: number | null; latest: number } | null;

/** The documents lists at a cut as the gate check reads them: each document's approval by its
 * id, and the id of the root's spec. */
type DocumentsAt = { approvals: ReadonlyMap<string, DocumentApproval>; spec: string | undefined };

/**
 * The documents the lists of `root` and of each issue of `bases`, the issues the card's bases
 * rest on, hold at `cut`, read in one capture at that cut, and the root's spec then, its `primary`
 * document. register_gate takes only the issue's own documents (workflow/gate.go
 * dispatchArtifact), so the root's list holds the document of each entry the root registered,
 * and the lists of the tree's other issues hold none; a copy a hand-over carried names its old
 * root's document, which these lists do not hold. A root's list Dispatch does not answer 200
 * refuses the case, since its spec then is unknown. A basis issue's list that answers none holds
 * no document here, and a gated document that no list holds refuses the case
 * (unchangedDocuments).
 */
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

/** `approval` in words. */
function approvalText(approval: DocumentApproval): string {
  if (approval === null) return "no approval";
  const reviewed =
    approval.reviewed === null ? "no review" : `latest review of version ${approval.reviewed}`;
  return `${approval.state}, ${reviewed}, latest version ${approval.latest}`;
}

/**
 * The version of a document a person approved, as `approval`, its approval at a cut, shows it:
 * its latest review's version where that review is an approval (`approved`, or `stale` once a
 * later version or the document's retirement followed it), none where it is a changes request or
 * no review stands, and undefined where the list does not say: under an open approval request
 * (`awaiting`) Dispatch keeps the latest review's version but not its verdict (applyApprovals in
 * packages/envoy/internal/dispatch/api/reviews.go), and a state the stage does not know gives no
 * verdict either.
 */
function approvedVersion(approval: DocumentApproval): number | null | undefined {
  if (approval === null) return null;
  if (approval.state === "approved" || approval.state === "stale") return approval.reviewed;
  if (approval.state === "changes_requested" || approval.reviewed === null) return null;
  return undefined;
}

/** `version`, the version a person approved (approvedVersion), in words. */
function approvedText(version: number | null | undefined): string {
  if (version === undefined) return "no verdict kept on its latest review";
  return version === null ? "no version approved" : `version ${version} approved`;
}

/**
 * The refusal where a registered gate entry of the card states the approval of the document `id`
 * otherwise than `is`, Dispatch's approval of it at the moment `at`, or undefined
 * where it states the same. The rig seeds the gate rows from the card, which is the daemon's record
 * at T and can lag a change Dispatch dated just before T, which both cuts then show alike. An entry
 * with no basis states the version a person approved of `id`, its own document (`approved`, none
 * where absent); one with a basis states whether `id`, the ancestor's document, stands approved at
 * the basis's version (`approved_at`), which a later version of that document leaves standing
 * (approvedVersion), as the daemon keeps a step open on it (workflow/gate_basis.go
 * basisArtifact).
 */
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

/**
 * Refuses the case where a document the root's gate rows follow changed between `last`, the time
 * of the owner's last catch-up, and `at`, the moment (DocumentApproval), or where `gates`, the
 * card's entries, state its approval otherwise than Dispatch shows it at `at` (cardDiffers): the
 * root's spec at either time; the document of each registered entry, criteria and spec alike; and
 * the ancestor's document each entry's basis rests on. Each is looked up on the documents lists of
 * the root and of each basis's issue (documentsAt); one that no list holds at either time refuses
 * the case too, since its change is unknown. No time before `last` is read: how long the daemon
 * took to apply a change is unknown, and the card shows each change it applied.
 */
export async function unchangedDocuments(
  root: string,
  gates: readonly WorldGate[],
  { last, at }: { last: string; at: string },
  atCut: CutRead
): Promise<void> {
  const bases = gates.flatMap(({ basis }) => (basis === undefined ? [] : [basis.issue]));
  const then = await documentsAt(root, bases, last, atCut);
  const now = await documentsAt(root, bases, at, atCut);
  // Each document by its id: the first name it is given, which its refusal says, and each
  // registered entry that states its approval (cardDiffers).
  const gated = new Map<string, { what: string; stating: WorldGate[] }>();
  const name = (id: string, what: string, stating: WorldGate | undefined) => {
    const document = gated.get(id) ?? { what, stating: [] };
    if (stating !== undefined) document.stating.push(stating);
    gated.set(id, document);
  };
  for (const spec of [then.spec, now.spec])
    if (spec !== undefined) name(spec, `the root's spec ${spec}`, undefined);
  // A registered entry states the approval of its basis's document where it has a basis, and of
  // its own document otherwise. An ungated step's own row the daemon approves at its registration
  // (workflow/gate.go), whatever a person did, so it states no person's approval.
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
