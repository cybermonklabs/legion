import { parseDispatchRef } from "../../packages/envoy-client/src/dispatch-owner";
import { type CaseRow, questionArtifactId } from "./build-corpus";
import { recordOf, stringOf } from "./corpus-io";
import { DispatchRefusedError } from "./dispatch-read";
import type { HistoricalEvent, HistoricalSource } from "./owner-evidence";
import { type ReplayedDocument, replayDocument } from "./replay";

export async function approvedReviewDocuments(
  row: CaseRow,
  events: readonly HistoricalEvent[],
  request: string,
  source: HistoricalSource,
  loadEvents: (path: string) => Promise<HistoricalEvent[]>
) {
  const before = (event: HistoricalEvent) =>
    Date.parse(event.created_at) < Date.parse(row.answeredAt);
  const histories = new Map<string, readonly HistoricalEvent[]>(
    row.issueKey ? [[`/api/v1/issues/${encodeURIComponent(row.issueKey)}/events`, events]] : []
  );
  const history = async (path: string) => {
    if (!histories.has(path)) histories.set(path, await loadEvents(path));
    return histories.get(path) ?? [];
  };
  const seeds = [
    request,
    ...events.filter(before).map((event) => JSON.stringify(event.payload)),
  ].join("\n");
  const references = new Set(
    [...seeds.matchAll(/dispatch:\/\/[^\s)\]<>"'`\\&{}]+/g)].map((match) =>
      match[0].replace(/[.,;:!?*]+$/, "")
    )
  );
  const candidates = new Map<
    string,
    { artifactId: string; name: string | null; historyPath: string; link: string }
  >();
  const omitted: string[] = [];
  const documents: ReplayedDocument[] = [];
  const approvals: HistoricalEvent[] = [];
  if (row.questionArtifactId && row.issueKey)
    candidates.set(row.questionArtifactId, {
      artifactId: row.questionArtifactId,
      name: null,
      historyPath: `/api/v1/issues/${encodeURIComponent(row.issueKey)}/events`,
      link: `dispatch://${row.issueKey}/ask/${row.askId}`,
    });
  for (const link of references) {
    const reference = parseDispatchRef(link);
    if (!reference) continue;
    const { owner } = reference;
    try {
      if (owner.kind === "issue" && reference.kind === "ask") {
        if (!request.includes(link)) continue;
        const historyPath = `/api/v1/issues/${encodeURIComponent(owner.issue)}/events`;
        const ask: Record<string, unknown> = {};
        for (const event of await history(historyPath))
          if (before(event) && event.payload.id === reference.id) Object.assign(ask, event.payload);
        const nativeDocument = questionArtifactId(ask);
        if (nativeDocument)
          candidates.set(nativeDocument, {
            artifactId: nativeDocument,
            name: null,
            historyPath,
            link,
          });
        const approval = recordOf(ask?.approval);
        for (const value of Array.isArray(approval?.documents)
          ? approval.documents
          : approval
            ? [approval]
            : []) {
          const document = recordOf(value);
          const artifactId = stringOf(document?.artifact_id);
          if (artifactId)
            candidates.set(artifactId, {
              artifactId,
              name: stringOf(document?.name),
              historyPath,
              link,
            });
        }
        continue;
      }
      if (
        reference.kind !== "artifact" &&
        reference.kind !== "spec" &&
        !(reference.kind === "block" && reference.document)
      )
        continue;
      const ownerPath =
        owner.kind === "issue"
          ? `/api/v1/issues/${encodeURIComponent(owner.issue)}`
          : `/api/v1/projects/${encodeURIComponent(owner.project)}`;
      const slug =
        reference.kind === "spec" ||
        (reference.kind === "block" &&
          owner.kind === "issue" &&
          reference.document === `dispatch://${owner.issue}/spec`)
          ? null
          : reference.id;
      let artifact: Record<string, unknown> | null;
      if (slug)
        artifact = recordOf(
          await source.read(`${ownerPath}/artifacts/${encodeURIComponent(slug)}`)
        );
      else {
        const artifacts = await source.read(`${ownerPath}/artifacts`);
        if (!Array.isArray(artifacts)) throw new Error(`Expected an artifact list for ${link}`);
        artifact = recordOf(
          artifacts.find((value) => {
            const document = recordOf(value);
            return document?.primary === true || /^spec(?:\.md)?$/.test(String(document?.name));
          })
        );
      }
      const artifactId = stringOf(artifact?.id);
      if (!artifactId) throw new Error(`No document metadata for ${link}`);
      candidates.set(artifactId, {
        artifactId,
        name: stringOf(artifact?.name),
        historyPath:
          owner.kind === "issue"
            ? `${ownerPath}/events`
            : `/api/v1/artifacts/${encodeURIComponent(artifactId)}/events`,
        link,
      });
    } catch (error) {
      if (
        !(error instanceof DispatchRefusedError) ||
        error.status >= 500 ||
        error.status === 408 ||
        error.status === 429
      )
        throw error;
      omitted.push(`${link}: named review document not readable (HTTP ${error.status})`);
    }
  }
  for (const candidate of candidates.values()) {
    try {
      const approved = (await history(candidate.historyPath))
        .filter(
          (event) =>
            before(event) &&
            event.type === "artifact.approved" &&
            event.payload.artifact_id === candidate.artifactId &&
            typeof event.payload.version === "number"
        )
        .sort(
          (left, right) =>
            Number(right.payload.version) - Number(left.payload.version) ||
            Date.parse(right.created_at) - Date.parse(left.created_at)
        )[0];
      if (!approved) {
        omitted.push(
          `${candidate.link}: no document version was approved before the replay cutoff`
        );
        continue;
      }
      approvals.push(approved);
      const document = await replayDocument(
        {
          artifactId: candidate.artifactId,
          name: candidate.name,
          version: Number(approved.payload.version),
          requestedVersion: Number(approved.payload.version),
        },
        (path) => source.read(path)
      );
      if (document.refusal || document.omittedKind) {
        omitted.push(
          `${candidate.link}: approved review document not included (${document.refusal ?? document.omittedKind})`
        );
        continue;
      }
      if (
        !document.versionCreatedAt ||
        Date.parse(document.versionCreatedAt) >= Date.parse(row.answeredAt)
      )
        throw new Error(`Approved review document is not before ${row.caseId}: ${candidate.link}`);
      document.selection = "latest-approved-before-cut";
      documents.push(document);
    } catch (error) {
      if (
        !(error instanceof DispatchRefusedError) ||
        error.status >= 500 ||
        error.status === 408 ||
        error.status === 429
      )
        throw error;
      omitted.push(
        `${candidate.link}: approved review document not readable (HTTP ${error.status})`
      );
    }
  }
  return { documents, approvals, omitted };
}
