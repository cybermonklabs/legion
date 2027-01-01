import { field } from "../../lib/json.ts";
import { decodeGitHubBody } from "../github/request.ts";
import { GitHubReadError, githubReadError, githubResponsePath } from "../github/transport.ts";
import { type DeploymentReads, instant, positiveId, type Run, sha } from "./api.ts";
import {
  boundedPreviewArchive,
  decodePreviewArchive,
  UnreadablePreviewText,
} from "./preview-archive.ts";
import type { Preview } from "./rule.ts";

class UnreadablePreviewFact extends GitHubReadError {}

export async function readPreview(
  api: DeploymentReads,
  run: Run,
  artifact: string,
  item: string,
  liveApi = api,
  missing?: (path: string, reason: string) => Promise<void>
): Promise<Preview> {
  let link = item;
  try {
    const query = new URLSearchParams({ name: artifact, per_page: "100" });
    const endpoint = `/actions/runs/${run.id}/artifacts?${query}`;
    const candidates = await api.pageRows(endpoint, "artifacts");
    const current = candidates.filter(({ row, path }) => {
      if (typeof row.name !== "string" || !row.name)
        throw new UnreadablePreviewFact(path, "did not identify a candidate artifact name");
      if (row.name !== artifact) return false;
      const runId = positiveId(field(row.workflow_run, "id"));
      const head = sha(field(row.workflow_run, "head_sha"));
      if (!runId || !head)
        throw new UnreadablePreviewFact(
          path,
          "did not bind a candidate artifact to a run and head"
        );
      if (runId !== run.id || head !== run.head) return false;
      if (run.attempt === 1) return true;
      const created = instant(row.created_at);
      if (!created || !run.started)
        throw new UnreadablePreviewFact(
          path,
          "did not date the candidate artifact and run attempt"
        );
      return Date.parse(created) > Date.parse(run.started);
    });
    const [candidate] = current;
    if (!candidate || current.length !== 1) {
      throw new UnreadablePreviewFact(
        api.path(endpoint),
        candidate
          ? "more than one artifact matches this run attempt and head"
          : "no artifact matches this run attempt and head"
      );
    }
    const { row: entry, path } = candidate;
    const id = positiveId(entry.id);
    if (!id) throw new UnreadablePreviewFact(path, "did not identify the preview artifact");
    link = `https://github.com/${api.repository}/actions/runs/${run.id}/artifacts/${id}`;
    if (entry.expired !== false)
      throw new UnreadablePreviewFact(
        path,
        "the preview artifact is expired or its retention is unknown"
      );
    const download = `/actions/artifacts/${id}/zip`;
    const archive = await api.get(download);
    const text = await decodeGitHubBody(
      archive,
      () => boundedPreviewArchive(archive).then(decodePreviewArchive),
      (error) => error instanceof UnreadablePreviewText
    ).catch((error: unknown) => {
      throw githubReadError(githubResponsePath(archive) ?? api.path(download), error);
    });
    const currentRun = await liveApi.run(run.id);
    if (
      currentRun.id !== run.id ||
      currentRun.head !== run.head ||
      currentRun.attempt !== run.attempt
    ) {
      throw new Error("the workflow run changed while reading the preview");
    }
    return {
      status: "readable",
      artifact,
      link,
      text,
      created: instant(entry.created_at),
    };
  } catch (error) {
    if (error instanceof UnreadablePreviewFact) await missing?.(error.path, error.message);
    return {
      status: "unreadable",
      artifact,
      link,
      reason: error instanceof Error ? error.message : String(error),
    };
  }
}
