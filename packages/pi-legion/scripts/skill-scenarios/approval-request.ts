/**
 * The approval request route of the Dispatch replay stand-in (replay-writes.ts `#route`):
 * `POST /api/v1/artifacts/{id}/approval-requests` (`requestApproval`), answered as Dispatch's
 * route answers it from the run's memory (replay-memory.ts), with the ask it opens or renews: the
 * documents it names (issue-entries.ts `approvalDocuments`), its question and the summary that
 * question carries in Dispatch's words (`approvalQuestion`, `approvalAskSummary`), and that
 * question as Go's `%q` prints it in a refusal (`goQuote`). A request that meets a path on which
 * the stand-in answers otherwise than Dispatch is marked `second-request` or `renewal`
 * (approval-paths.ts).
 */
import { randomUUID } from "node:crypto";
import { goTrimSpace } from "@legion/contracts/go-blank";
import type { MetPaths } from "./approval-paths";
import { modelString, rolePlayed } from "./dispatch-model";
import { approvalDocuments, openedApprovalAsk } from "./issue-entries";
import type { HeldDocument, RunMemory } from "./replay-memory";
import { isJson, type Json, text } from "./replay-values";
import { Answer, actorOf, NotCaptured, refusal } from "./write-route";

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
function approvalAskSummary(ask: Json): string {
  const documents = approvalDocuments(ask);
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

/** The escapes Go's strconv.Quote writes as a backslash and a letter. */
const GO_SHORT_ESCAPES: Readonly<Partial<Record<string, string>>> = {
  "\u0007": "\\a",
  "\b": "\\b",
  "\f": "\\f",
  "\n": "\\n",
  "\r": "\\r",
  "\t": "\\t",
  "\v": "\\v",
};

/** `value` as Go's strconv.Quote writes it, which a refusal's `%q` prints: in double quotes, with
 *  `"` and `\` after a backslash, each printable character (strconv.IsPrint: a letter, mark,
 *  number, punctuation or symbol, or the ASCII space) as it is, and each other one as `\a`, `\b`,
 *  `\f`, `\n`, `\r`, `\t` or `\v`, else `\xNN` below the space and for DEL, `\uNNNN` in the basic
 *  plane and `\UNNNNNNNN` past it. A lone surrogate, which Go's JSON decoding reads as U+FFFD, is
 *  written as U+FFFD. */
function goQuote(value: string): string {
  let quoted = "";
  for (const each of value) {
    const character = /^\p{Cs}$/u.test(each) ? "\ufffd" : each;
    if (character === '"' || character === "\\") {
      quoted += `\\${character}`;
      continue;
    }
    if (/^[\p{L}\p{M}\p{N}\p{P}\p{S} ]$/u.test(character)) {
      quoted += character;
      continue;
    }
    const point = character.codePointAt(0) ?? 0;
    quoted +=
      GO_SHORT_ESCAPES[character] ??
      (point < 0x20 || point === 0x7f
        ? `\\x${point.toString(16).padStart(2, "0")}`
        : point > 0xffff
          ? `\\U${point.toString(16).padStart(8, "0")}`
          : `\\u${point.toString(16).padStart(4, "0")}`);
  }
  return `"${quoted}"`;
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
 *  spec_form.go), each judged by Dispatch's own code, which the stand-in does not run. `met`
 *  takes the paths the request meets on which the stand-in answers otherwise than Dispatch
 *  (approval-paths.ts): `second-request` and `renewal`. */
export function requestApproval(memory: RunMemory, id: string, input: Json, met: MetPaths): Answer {
  const summary = typeof input.summary === "string" ? goTrimSpace(input.summary) : "";
  if (typeof input.summary === "string" && summary === "")
    throw refusal(
      400,
      "SUMMARY_INPUT",
      "summary is blank; say what the human is approving, or omit it"
    );
  const doc = memory.document(id);
  if (doc === undefined)
    throw new NotCaptured(`document ${id}`, `the capture holds no document ${id}`);
  if (doc.artifact.kind !== "doc")
    throw refusal(400, "NOT_DOCUMENT", "only documents can be approved");
  const issue = memory.known(doc.issueKey, "approval request");
  if (typeof issue.closed_at === "string") {
    throw refusal(409, "ISSUE_CLOSED", "issue is closed");
  }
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
  // The documents the request names, each at its newest version (model.AskApprovalDocument):
  // the document, then, with include_verification, the issue's Verification document, as the
  // documents its read lists and the run holds name it (verificationDocument, documentPlays).
  const named: { readonly doc: HeldDocument; readonly version: number }[] = [
    { doc, version: latest },
  ];
  if (input.include_verification === true) {
    const listed = Array.isArray(issue.artifacts) ? issue.artifacts.filter(isJson) : [];
    const listing = listed.find((artifact) => rolePlayed(artifact) === "verification");
    if (listing === undefined)
      throw refusal(
        409,
        "NO_VERIFICATION_DOCUMENT",
        "the issue has no Verification document to approve beside this one; write verification.md first, or request approval of this document alone"
      );
    const verificationId = modelString(
      listing,
      "id",
      `a document the read of issue ${doc.issueKey} lists`,
      "model.Artifact"
    );
    const verification = memory.document(verificationId);
    if (verification === undefined)
      throw new NotCaptured(
        `document ${verificationId}`,
        `the capture holds no document ${verificationId}`
      );
    const version = verification.versions.at(-1)?.number;
    if (version === undefined)
      throw refusal(
        409,
        "NO_VERSION",
        `${verification.artifact.name} has no settled version to approve yet`
      );
    named.push({ doc: verification, version });
  }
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
  // with this request's summary, none where it names none, and hands it back. The stand-in marks
  // each (approval-paths.ts): a request past the settled answer on a document an open approval
  // request names already, the run's or a captured one, meets `second-request`, and one whose open
  // request is the run's own, which it renews, leaves standing or refuses below by its own rules,
  // meets `renewal`.
  const asks = memory.state(doc.issueKey).asks;
  const open = asks.find(
    (ask) =>
      ask.kind === "approval" &&
      ask.state === "open" &&
      approvalDocuments(ask).some((listed) =>
        documents.some((document) => document.artifact_id === listed.artifact_id)
      )
  );
  if (!settled && memory.hasOpenApprovalRequest(named.map(({ doc: each }) => each)))
    met.add("second-request");
  // A renewal that brings a new summary, or a document the open request does not name, while
  // that request waits on the human is refused 409 APPROVAL_WAITS_ON_HUMAN in Dispatch's words,
  // quoting the question it asks, after the settled answer above and before anything is stored
  // (renewApprovalAsk); a request that names no summary keeps the open one's
  // (docs.ApprovalAskSummary). Whom the request waits on is the state the stand-in keeps in place
  // of Dispatch's turn rule (askWaitingOn, waitingOnExpression), which reads the version moves
  // docs.MoveApprovalAsk makes: the ask's `waiting_on`, which a request sets to the human, and the
  // approval of each document it names, which a version the run writes leaves waiting on the
  // agent (`writeVersion`). A reply in the ask's thread moves neither, where Dispatch's request
  // waits on its agent after a session's reply marked `turn: "agent"` (askReplyTurn).
  if (!settled && open !== undefined) {
    met.add("renewal");
    const changed =
      (summary !== "" && summary !== approvalAskSummary(open)) ||
      documents.some(
        (document) =>
          !approvalDocuments(open).some((listed) => listed.artifact_id === document.artifact_id)
      );
    const waitsOnHuman =
      open.waiting_on === "human" &&
      approvalDocuments(open).every((listed) => {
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
  // The request's storing step: each of its refusals is above (`store`). An answered request
  // stores each document it names whether or not it changes it, as an answered edit does.
  for (const { doc: each } of named) memory.store(each);
  if (settled) {
    return new Answer(200, {
      approval: { ...before, latest_version: latest },
      artifact_id: id,
      ask: null,
      coverage: null,
      coverage_unread: true,
      version: latest,
    });
  }
  const renewed = [
    ...approvalDocuments(open).map(
      (listed) =>
        documents.find((document) => document.artifact_id === listed.artifact_id) ?? {
          ...listed,
          requested_version: listed.version,
        }
    ),
    ...documents.filter(
      (document) =>
        !approvalDocuments(open).some((listed) => listed.artifact_id === document.artifact_id)
    ),
  ];
  const stood =
    open !== undefined &&
    open.waiting_on === "human" &&
    JSON.stringify(approvalDocuments(open)) === JSON.stringify(renewed);
  const ask: Json =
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
    Object.assign(ask, {
      approval: {
        ...lead,
        ...(approved === undefined ? {} : { approved }),
        documents: renewed,
      },
      question: approvalQuestion(renewed, summary),
      waiting_on: "human",
      ...(typeof issue.assignee === "string" ? { waiting_on_person: issue.assignee } : {}),
    });
    if (open === undefined) asks.push(ask);
    // Each document the request names reads as awaiting it, unless it stands approved
    // (api/reviews.go applyApprovals): who asked, the ask, whose turn it is, and, for a request
    // naming more than one document, each of them (scanOpenApprovalRequests).
    for (const document of renewed) {
      const each = memory.document(String(document.artifact_id));
      if (each === undefined || each.approval?.state === "approved") continue;
      const { documents: _documents, ...rest } = each.approval ?? {};
      each.approval = {
        ...rest,
        state: "awaiting",
        requested_by: actor,
        ask_id: ask.id,
        waiting_on: "human",
        ...(renewed.length > 1 ? { documents: renewed } : {}),
      };
      memory.store(each);
    }
    memory.state(doc.issueKey).writes++;
  }
  // The answer's approval is the document's as it stood before the request, as the request
  // leaves it (approvalAfterRequest): awaiting the request, which waits on the human.
  return new Answer(stood ? 200 : 201, {
    approval: {
      ...before,
      state: "awaiting",
      requested_by: actor,
      ask_id: ask.id,
      waiting_on: "human",
      latest_version: latest,
    },
    artifact_id: id,
    ask,
    coverage: null,
    coverage_unread: true,
    version: latest,
  });
}
