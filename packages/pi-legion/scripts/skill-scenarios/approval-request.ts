import { randomUUID } from "node:crypto";
import { goTrimSpace } from "@legion/contracts/go-blank";
import type { MetPaths } from "./approval-paths";
import { modelString, rolePlayed } from "./dispatch-model";
import { approvalDocuments, openApprovalNames, openedApprovalAsk } from "./issue-entries";
import type { HeldDocument, RunMemory } from "./replay-memory";
import { goQuote, isJson, type Json, text } from "./replay-values";
import { Answer, actorOf, refusal, refuseClosed } from "./write-route";

/** Older Dispatch captures omit the review kind because they only record person reviews. */
function isPersonReview(approval: Json | undefined): approval is Json {
  return approval !== undefined && (approval.kind === "person" || approval.kind === undefined);
}

function approvalQuestion(documents: readonly Json[], summary: string): string {
  const named = documents.map(
    (document) => `${String(document.name)} (version ${String(document.version)})`
  );
  const joined =
    named.length < 2 ? named.join("") : `${named.slice(0, -1).join(", ")} and ${named.at(-1)}`;
  return summary === "" ? `Approve ${joined}?` : `Approve ${joined}? ${summary}`;
}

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

export function requestApproval(memory: RunMemory, id: string, input: Json, met: MetPaths): Answer {
  const summary = typeof input.summary === "string" ? goTrimSpace(input.summary) : "";
  if (typeof input.summary === "string" && summary === "")
    throw refusal(
      400,
      "SUMMARY_INPUT",
      "summary is blank; say what the person is approving, or omit it"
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
      "a plan is approved by its plan review, not by a person: record it with dispatch plan-approve (POST /api/v2/artifacts/{id}/plan-reviews)"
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
  const settled = named.every(
    ({ doc: each, version }) =>
      isPersonReview(each.approval) &&
      each.approval.state === "approved" &&
      each.approval.version === version
  );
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
  for (const { doc: each } of named) memory.store(each);
  if (settled) {
    return new Answer(200, {
      approval: memory.answeredApproval(before, latest),
      artifact_id: id,
      ask: null,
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
    // The capture holds only the latest review, so it cannot recover an earlier person review that it hides.
    const [lead] = renewed;
    const approved =
      open !== undefined
        ? isJson(ask.approval)
          ? ask.approval.approved
          : undefined
        : isPersonReview(before) &&
            (before.state === "approved" || before.state === "stale") &&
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
    for (const document of renewed) {
      const each = memory.document(String(document.artifact_id));
      if (each !== undefined) awaitApproval(memory, each, actor, ask, renewed);
    }
    memory.countWrite(doc.issueKey);
  }
  return new Answer(stood ? 200 : 201, {
    approval: memory.answeredApproval(
      { ...before, state: "awaiting", requested_by: actor, ask_id: ask.id, waiting_on: "human" },
      latest
    ),
    artifact_id: id,
    ask,
    coverage: null,
    coverage_unread: true,
    version: latest,
  });
}

function awaitApproval(
  memory: RunMemory,
  doc: HeldDocument,
  actor: Json,
  ask: Json,
  documents: readonly Json[]
): void {
  if (doc.approval?.state === "approved" && doc.approval.kind !== "parent_owner") return;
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
      `the approval request already waits on the person, asking ${goQuote(String(open.question))}, and a different summary or another document would rewrite the card they are reading, so nothing was changed; raise what changed with the person first, in the request's thread or as an ask block in the document, and once they have agreed to every point in it and a reply or a new version leaves the request waiting on you, hand it back with the new summary`
    );
}
