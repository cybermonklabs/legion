import { field } from "../../lib/json.ts";
import { githubReadError, githubResponsePath } from "../github/transport.ts";
import { type DeploymentReads, instant, positiveId, type Run, sha } from "./api.ts";
import { boundedPreviewArchive, decodePreviewArchive } from "./preview-archive.ts";
import type { Preview } from "./rule.ts";

export async function readPreview(
  api: DeploymentReads,
  run: Run,
  artifact: string,
  item: string,
  liveApi = api
): Promise<Preview> {
  let link = item;
  try {
    const query = new URLSearchParams({ name: artifact, per_page: "100" });
    const candidates = await api.pageRows(
      `/actions/runs/${run.id}/artifacts?${query}`,
      "artifacts"
    );
    const current = candidates.filter(({ row, path }) => {
      if (typeof row.name !== "string" || !row.name)
        throw githubReadError(path, "did not identify a candidate artifact name");
      if (row.name !== artifact) return false;
      const runId = positiveId(field(row.workflow_run, "id"));
      const head = sha(field(row.workflow_run, "head_sha"));
      if (!runId || !head)
        throw githubReadError(path, "did not bind a candidate artifact to a run and head");
      if (runId !== run.id || head !== run.head) return false;
      if (run.attempt === 1) return true;
      const created = instant(row.created_at);
      if (!created || !run.started)
        throw githubReadError(path, "did not date the candidate artifact and run attempt");
      return Date.parse(created) > Date.parse(run.started);
    });
    const [candidate] = current;
    if (!candidate) throw new Error("no artifact matches this run attempt and head");
    if (current.length !== 1)
      throw new Error("more than one artifact matches this run attempt and head");
    const { row: entry, path } = candidate;
    const id = positiveId(entry.id);
    if (!id) throw githubReadError(path, "did not identify the preview artifact");
    link = `https://github.com/${api.repository}/actions/runs/${run.id}/artifacts/${id}`;
    if (entry.expired !== false)
      throw githubReadError(path, "the preview artifact is expired or its retention is unknown");
    const endpoint = `/actions/artifacts/${id}/zip`;
    const archive = await api.get(endpoint);
    const text = await boundedPreviewArchive(archive)
      .then(decodePreviewArchive)
      .catch((error: unknown) => {
        throw githubReadError(githubResponsePath(archive) ?? api.path(endpoint), error);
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
    return {
      status: "unreadable",
      artifact,
      link,
      reason: error instanceof Error ? error.message : String(error),
    };
  }
}
