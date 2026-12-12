/**
 * The approval request route of the Dispatch replay stand-in (replay-writes.ts `#route`):
 * `POST /api/v1/artifacts/{id}/approval-requests` (`requestApproval`), answered as Dispatch's
 * route answers it from the run's memory (replay-memory.ts), with the ask it opens or renews: the
 * documents it names (issue-entries.ts `approvalDocuments`), its question and the summary that
 * question carries in Dispatch's words (`approvalQuestion`, `approvalAskSummary`), and that
 * question as Go's `%q` prints it in a refusal (replay-values.ts `goQuote`).
 */
import { randomUUID } from "node:crypto";
import { goTrimSpace } from "@legion/contracts/go-blank";
import type { MetPaths } from "./approval-paths";
import { modelString, rolePlayed } from "./dispatch-model";
import { approvalDocuments, openApprovalNames, openedApprovalAsk } from "./issue-entries";
import type { HeldDocument, RunMemory } from "./replay-memory";
import { goQuote, isJson, type Json, text } from "./replay-values";
import { Answer, actorOf, refusal, refuseClosed } from "./write-route";

/** An approval ask's question as Dispatch words it (docs.ApprovalQuestion): each document it names
 *  with its version, the last two joined with "and", then the request's summary where it gives
 *  one. */
function approvalQuestion(documents: readonly Json[], summary: string): string {
  const named = documents.map(
    (document) => `${String(document.name)} (version ${String(document.version)})`
  );
  const joined =
    named.length < 2 ? named.join("") : `${named.slice(0, -1).join(", ")} and ${named.at(-1)}`;
  return summary === "" ? `Approve ${joined}?` : `Approve ${joined}? ${summary}`;
}

/** The summary an approval ask's question carries, as Dispatch reads it back
 *  (docs.ApprovalAskSummary): the question past `Approve <documents>?` and a space, for the
 *  documents the ask names or, where it names more than one, for its first alone; "" for a
 *  question that carries none. A question the approval route did not write is a fault of the
 *  stand-in's own, as it is an error of Dispatch's. */
function approvalAskSummary(ask: Json, documents: readonly Json[]): string {
  const question = text(ask.question) ?? "";
  for (const candidate of documents.length > 1 ? [documents, documents.slice(0, 1)] : [documents]) {
    const prefix = approvalQuestion(candidate, "");
    if (question === prefix) return "";
    const summary = question.startsWith(`${prefix} `) ? question.slice(prefix.length + 1) : "";
    if (summary !== "") return summary;
  }
  throw new Error(
    `approval ask ${String(ask.id)} has a question not written by the approval route`
  );
}

/** An approval request of document `id`, answered as Dispatch's route answers it (api/reviews.go
 *  requestApproval), its body read first (`jsonBody`) and its refusals in Dispatch's order: a
 *  summary that is blank once trimmed 400 SUMMARY_INPUT; a document no read holds as not
 *  captured (loadArtifact); a file or an image 400 NOT_DOCUMENT; an issue no read holds as not
 *  captured (`known`), since whether it is closed decides the next; a closed issue 409
 *  ISSUE_CLOSED (requireOpenOwner); a plan 409 PLAN_APPROVED_BY_REVIEW; `include_verification`
 *  on a document that is not its issue's spec 409 NOT_SPEC_DOCUMENT (isSpecDocument); a document
 *  with no version 409 NO_VERSION (settledVersionNumber); with `include_verification`, an issue
 *  with no Verification document 409 NO_VERIFICATION_DOCUMENT, or one whose Verification
 *  document has no version 409 NO_VERSION (verificationDocumentFor); and, past the answer of a
 *  request every document of which stands approved, a renewal of the run's open request that
 *  brings a new summary or another document while it waits on the human 409
 *  APPROVAL_WAITS_ON_HUMAN (renewApprovalAsk). Three refusals of the route the stand-in does not
 *  make, each standing on what it cannot decide: an actor the request's credential does not
 *  prove (requireActor: no capture holds a credential); a summary longer than the bound the
 *  ask's question shares leaves room for (approvalQuestion), and The Spec's form (refuseSpecForm,
 *  spec_form.go), each judged by Dispatch's own code, which the stand-in does not run. */
export function requestApproval(memory: RunMemory, id: string, input: Json, met: MetPaths): Answer {
  const summary = typeof input.summary === "string" ? goTrimSpace(input.summary) : "";
  if (typeof input.summary === "string" && summary === "")
    throw refusal(
      400,
      "SUMMARY_INPUT",
      "summary is blank; say what the human is approving, or omit it"
    );
  const doc = memory.knownDocument(id);
  if (doc.artifact.kind !== "doc")
    throw refusal(400, "NOT_DOCUMENT", "only documents can be approved");
  const issue = memory.known(doc.issueKey, "approval request");
  refuseClosed(issue);
  if (rolePlayed(doc.artifact) === "plan") {
    throw refusal(
      409,
      "PLAN_APPROVED_BY_REVIEW",
      "a plan is approved by its plan review, not by a person: record it with dispatch plan-approve (POST /api/v1/artifacts/{id}/plan-reviews)"
    );
  }
  if (input.include_verification === true && doc.artifact.primary !== true)
    throw refusal(
      409,
      "NOT_SPEC_DOCUMENT",
      "include_verification asks for the issue's spec and its Verification document together, and this document is not the issue's spec: request approval of it alone"
    );
  const latest = doc.versions.at(-1)?.number;
  if (latest === undefined)
    throw refusal(409, "NO_VERSION", "the document has no settled version to approve yet");
  const named = namedDocuments(memory, doc, issue, input.include_verification === true, latest);
  const documents: Json[] = named.map(({ doc: each, version }) => ({
    artifact_id: String(each.artifact.id),
    name: each.artifact.name,
    version,
    requested_version: version,
  }));
  const actor = actorOf(input);
  const before = doc.approval;
  // An approval of every document the request names, each at its version, needs no request
  // (docs.NamedDocumentsApproved): the answer is the document's approval as it stands.
  const settled = named.every(
    ({ doc: each, version }) =>
      each.approval?.state === "approved" && each.approval.version === version
  );
  // The open request is the run's open approval ask that names any document this one names
  // (docs.OpenApprovalAskForDocuments), stored on its issue alone, with no artifact_id
  // (ownerForArtifact). A request renews it to name each document this one names besides its
  // own, each at its newest version, handed back to the human (renewedApprovalDocuments,
  // handBackApprovalAsk); one whose documents it names already, at those versions, while it
  // waits on the human, stands as it is (200).
  //
  // Two known differences. Dispatch finds the newest open approval ask naming any of these
  // documents among every ask of the issue (docs.OpenApprovalAskForDocuments); the stand-in looks
  // among the asks the run wrote alone, so a request on a document a captured open approval ask
  // names opens a second ask where Dispatch renews the captured one. And Dispatch's renewal
  // (api/reviews.go renewApprovalAsk) keeps the open request's summary where this request names
  // none, keeps each document at the version docs.MoveApprovalAsk moved it to, and rewords the
  // question only for a new summary or another document; the stand-in names each document at
  // its newest version and, where that changes the request or it waits on the agent, rewords it
  // with this request's summary, none where it names none, and hands it back.
  let open: Json | undefined;
  let openDocuments: readonly Json[] = [];
  const ids = documents.map((each) => each.artifact_id);
  for (const ask of memory.asks(doc.issueKey)) {
    if (!openApprovalNames(ask, ids)) continue;
    open = ask;
    openDocuments = approvalDocuments(ask);
    break;
  }
  if (
    !settled &&
    open === undefined &&
    memory.hasOpenApprovalRequest(named.map(({ doc: each }) => each))
  )
    met.add("second-request");
  if (!settled && open !== undefined) {
    met.add("renewal");
    refuseHumanRewrite(memory, open, openDocuments, documents, summary);
  }
  // The request's storing step: each of its refusals is above (`store`). An answered request
  // stores each document it names whether or not it changes it, as an answered edit does.
  for (const { doc: each } of named) memory.store(each);
  if (settled) {
    // A request over documents that stand approved opens no ask (approvalRequestResponse.Opened).
    return new Answer(200, {
      approval: memory.answeredApproval(before, latest),
      artifact_id: id,
      ask: null,
      opened: false,
      coverage: null,
      coverage_unread: true,
      version: latest,
    });
  }
  const renewed = [
    ...openDocuments.map(
      (listed) =>
        documents.find((document) => document.artifact_id === listed.artifact_id) ?? {
          ...listed,
          requested_version: listed.version,
        }
    ),
    ...documents.filter(
      (document) => !openDocuments.some((listed) => listed.artifact_id === document.artifact_id)
    ),
  ];
  const stood =
    open !== undefined &&
    open.waiting_on === "human" &&
    JSON.stringify(openDocuments) === JSON.stringify(renewed);
  let ask: Json =
    open ??
    openedApprovalAsk({ actor, created: memory.now(), id: randomUUID(), key: doc.issueKey });
  if (!stood) {
    // The request as Dispatch stores it (model.AskApproval): its documents, the first one's
    // artifact, name and versions leading them, and, on a request it opens, the approval a
    // person gave the first one before (openApprovalAsk, docs.LatestApprovedReview), where the
    // document's approval reads as that review's, approved or stale since; one whose latest
    // review requested changes, or that an open request hides, may hold an earlier approval no
    // capture tells, and carries none. Its question names them (docs.ApprovalQuestion).
    const [lead] = renewed;
    const approved =
      open !== undefined
        ? isJson(ask.approval)
          ? ask.approval.approved
          : undefined
        : (before?.state === "approved" || before?.state === "stale") &&
            typeof before.version === "number" &&
            typeof before.at === "string" &&
            isJson(before.by)
          ? { version: before.version, at: before.at, by: before.by }
          : undefined;
    ask = {
      ...ask,
      approval: {
        ...lead,
        ...(approved === undefined ? {} : { approved }),
        documents: renewed,
      },
      question: approvalQuestion(renewed, summary),
      waiting_on: "human",
      ...(typeof issue.assignee === "string" ? { waiting_on_person: issue.assignee } : {}),
    };
    memory.storeAsk(doc.issueKey, ask);
    // Each document the request names reads as awaiting it, unless it stands approved
    // (api/reviews.go applyApprovals): who asked, the ask, whose turn it is, and, for a request
    // naming more than one document, each of them (scanOpenApprovalRequests).
    for (const document of renewed) {
      const each = memory.document(String(document.artifact_id));
      if (each !== undefined) awaitApproval(memory, each, actor, ask, renewed);
    }
    memory.countWrite(doc.issueKey);
  }
  // The answer's approval is the document's as it stood before the request, as the request
  // leaves it (approvalAfterRequest): awaiting the request, which waits on the human. It opened
  // the ask only where none was open (approvalRequestResponse.Opened); a renewal opens none.
  return new Answer(stood ? 200 : 201, {
    approval: memory.answeredApproval(
      { ...before, state: "awaiting", requested_by: actor, ask_id: ask.id, waiting_on: "human" },
      latest
    ),
    artifact_id: id,
    ask,
    opened: open === undefined,
    coverage: null,
    coverage_unread: true,
    version: latest,
  });
}

/** Marks a document awaiting a stored approval ask, unless it stands approved. */
function awaitApproval(
  memory: RunMemory,
  doc: HeldDocument,
  actor: Json,
  ask: Json,
  documents: readonly Json[]
): void {
  if (doc.approval?.state === "approved") return;
  const { documents: _documents, ...rest } = doc.approval ?? {};
  doc.approval = {
    ...rest,
    state: "awaiting",
    requested_by: actor,
    ask_id: ask.id,
    waiting_on: "human",
    ...(documents.length > 1 ? { documents } : {}),
  };
  memory.store(doc);
}

/** The named documents, with the Verification document's refusals in the route's order. */
function namedDocuments(
  memory: RunMemory,
  doc: HeldDocument,
  issue: Json,
  includeVerification: boolean,
  latest: number
): { readonly doc: HeldDocument; readonly version: number }[] {
  const named = [{ doc, version: latest }];
  if (!includeVerification) return named;
  const listed = Array.isArray(issue.artifacts) ? issue.artifacts.filter(isJson) : [];
  const listing = listed.find((artifact) => rolePlayed(artifact) === "verification");
  if (listing === undefined)
    throw refusal(
      409,
      "NO_VERIFICATION_DOCUMENT",
      "the issue has no Verification document to approve beside this one; write verification.md first, or request approval of this document alone"
    );
  const id = modelString(
    listing,
    "id",
    `a document the read of issue ${doc.issueKey} lists`,
    "model.Artifact"
  );
  const verification = memory.knownDocument(id);
  const version = verification.versions.at(-1)?.number;
  if (version === undefined)
    throw refusal(
      409,
      "NO_VERSION",
      `${verification.artifact.name} has no settled version to approve yet`
    );
  named.push({ doc: verification, version });
  return named;
}

/** Refuses a renewal that would rewrite a card while it waits on the human (renewApprovalAsk).
 *  The stand-in reads the ask's turn and its documents' approvals, not Dispatch's reply turn
 *  rule: a new version moves a document to the agent, but a reply changes neither here. */
function refuseHumanRewrite(
  memory: RunMemory,
  open: Json,
  openDocuments: readonly Json[],
  documents: readonly Json[],
  summary: string
): void {
  const changed =
    (summary !== "" && summary !== approvalAskSummary(open, openDocuments)) ||
    documents.some(
      (document) => !openDocuments.some((listed) => listed.artifact_id === document.artifact_id)
    );
  const waitsOnHuman =
    open.waiting_on === "human" &&
    openDocuments.every((listed) => {
      const approval = memory.document(String(listed.artifact_id))?.approval;
      return approval?.ask_id !== open.id || approval?.waiting_on !== "agent";
    });
  if (changed && waitsOnHuman)
    throw refusal(
      409,
      "APPROVAL_WAITS_ON_HUMAN",
      `the approval request already waits on the human, asking ${goQuote(String(open.question))}, and a different summary or another document would rewrite the card they are reading, so nothing was changed; raise what changed with the human first, in the request's thread or as an ask block in the document, and once they have agreed to every point in it and a reply or a new version leaves the request waiting on you, hand it back with the new summary`
    );
}
