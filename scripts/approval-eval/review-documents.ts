import { type CaseRow, questionArtifactId } from "./build-corpus";
import { recordOf, stringOf } from "./corpus-io";
import { DispatchRefusedError } from "./dispatch-read";
import type { HistoricalEvent, HistoricalSource } from "./owner-evidence";
import { type ReplayedDocument, replayCase } from "./replay";

export async function approvedReviewDocuments(
  row: CaseRow,
  events: readonly HistoricalEvent[],
  request: string,
  source: HistoricalSource,
  loadEvents: (issue: string) => Promise<HistoricalEvent[]>
) {
  const before = (event: HistoricalEvent) =>
    Date.parse(event.created_at) < Date.parse(row.answeredAt);
  const histories = new Map<string, readonly HistoricalEvent[]>(
    row.issueKey ? [[row.issueKey, events]] : []
  );
  const history = async (issue: string) => {
    if (!histories.has(issue)) histories.set(issue, await loadEvents(issue));
    return histories.get(issue) ?? [];
  };
  const seeds = [
    request,
    ...events.filter(before).map((event) => JSON.stringify(event.payload)),
  ].join("\n");
  const references = new Map(
    [
      ...seeds.matchAll(
        /dispatch:\/\/([A-Z][A-Z0-9]+-\d+)\/(spec\b|artifact\/([^\s)\]<>"'`\\&{}]+)|ask\/([A-Za-z0-9-]+))/g
      ),
    ].map((match) => [match[0], match])
  );
  const candidates = new Map<
    string,
    { artifactId: string; name: string | null; issue: string; link: string }
  >();
  const omitted: string[] = [];
  const documents: ReplayedDocument[] = [];
  const approvals: HistoricalEvent[] = [];
  if (row.questionArtifactId && row.issueKey)
    candidates.set(row.questionArtifactId, {
      artifactId: row.questionArtifactId,
      name: null,
      issue: row.issueKey,
      link: `dispatch://${row.issueKey}/ask/${row.askId}`,
    });
  for (const [link, reference] of references) {
    const issue = reference[1];
    try {
      if (reference[4]) {
        if (!request.includes(link)) continue;
        const ask: Record<string, unknown> = {};
        for (const event of await history(issue))
          if (before(event) && event.payload.id === reference[4]) Object.assign(ask, event.payload);
        const nativeDocument = questionArtifactId(ask);
        if (nativeDocument)
          candidates.set(nativeDocument, {
            artifactId: nativeDocument,
            name: null,
            issue,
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
              issue,
              link,
            });
        }
        continue;
      }
      const slug = reference[3]
        ?.split("#")[0]
        .replace(/[.,;:]+$/, "")
        .replace(/@v\d+$/, "");
      let artifact: Record<string, unknown> | null;
      if (slug)
        artifact = recordOf(
          await source.read(`/api/v1/issues/${issue}/artifacts/${encodeURIComponent(slug)}`)
        );
      else {
        const artifacts = await source.read(`/api/v1/issues/${issue}/artifacts`);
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
      candidates.set(artifactId, { artifactId, name: stringOf(artifact?.name), issue, link });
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
      const approved = (await history(candidate.issue))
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
      const replayed = await replayCase(
        {
          ...row,
          kind: "approval",
          approval: {
            documents: [
              {
                artifactId: candidate.artifactId,
                name: candidate.name,
                version: Number(approved.payload.version),
                requestedVersion: Number(approved.payload.version),
              },
            ],
            artifactSlug: null,
            artifactPrimary: null,
          },
        },
        undefined,
        (path) => source.read(path)
      );
      for (const document of replayed.documents) {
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
          throw new Error(
            `Approved review document is not before ${row.caseId}: ${candidate.link}`
          );
        document.selection = "latest-approved-before-cut";
        documents.push(document);
      }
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
