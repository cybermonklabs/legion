import { asObject, field, stringField } from "../../lib/json.ts";
import { githubReadError } from "../github/transport.ts";
import { type DeploymentReads, type Environment, positiveId, type Run } from "./api.ts";
import { type GateJob, gateProof } from "./gate.ts";

async function workflowJob(
  api: DeploymentReads,
  run: Run,
  environment: Environment,
  waiting: boolean
) {
  if (run.event !== "push" && run.event !== "workflow_dispatch") return undefined;
  if (!/^\.github\/workflows\/[\w.-]+\.ya?ml$/.test(run.workflowFile)) return undefined;
  const endpoint = `/contents/${run.workflowFile}?ref=${run.head}`;
  const path = api.path(endpoint);
  const file = await api.json(endpoint);
  const size = positiveId(field(file, "size"));
  if (
    field(file, "type") !== "file" ||
    field(file, "path") !== run.workflowFile ||
    field(file, "encoding") !== "base64" ||
    !size ||
    size > 128 * 1024
  )
    throw githubReadError(path, "invalid workflow file metadata");
  const encoded = stringField(file, "content").replaceAll("\n", "");
  if (encoded.length !== Math.ceil(size / 3) * 4 || !/^[A-Za-z0-9+/]+={0,2}$/.test(encoded))
    throw githubReadError(path, "invalid workflow file content encoding");
  const bytes = Buffer.from(encoded, "base64");
  if (bytes.length !== size)
    throw githubReadError(path, "workflow file size does not match its content");
  let document: unknown;
  try {
    document = Bun.YAML.parse(new TextDecoder("utf-8", { fatal: true }).decode(bytes));
  } catch (error) {
    throw githubReadError(path, error);
  }
  const definitions = asObject(field(document, "jobs"));
  if (!definitions) return undefined;
  const jobNames = new Set<string>();
  let selected: string | undefined;
  for (const [key, value] of Object.entries(definitions)) {
    const job = asObject(value);
    if (!job || job.uses !== undefined || job.strategy !== undefined) return undefined;
    const name = job.name === undefined ? key : job.name;
    if (typeof name !== "string" || !name || name.includes("${{") || jobNames.has(name))
      return undefined;
    jobNames.add(name);
    if (job.environment === undefined) continue;
    const target =
      typeof job.environment === "string" ? job.environment : field(job.environment, "name");
    if (typeof target !== "string" || !target || target.includes("${{")) return undefined;
    if (target.toLowerCase() !== environment.name.toLowerCase()) continue;
    if (selected !== undefined) return undefined;
    selected = name;
  }
  if (selected === undefined) return undefined;
  const jobs = await api.pages(
    `/actions/runs/${run.id}/attempts/${run.attempt}/jobs?per_page=100`,
    "jobs"
  );
  const matches = jobs.filter(
    (job) =>
      job.name === selected &&
      job.run_id === run.id &&
      job.head_sha === run.head &&
      (job.run_attempt === undefined || job.run_attempt === run.attempt) &&
      (waiting
        ? job.status === "waiting"
        : ["in_progress", "completed"].includes(stringField(job, "status"))) &&
      job.conclusion !== "skipped"
  );
  const id = positiveId(matches[0]?.id);
  return matches.length === 1 && id ? { id, name: selected } : undefined;
}

export async function packetGateJob(
  api: DeploymentReads,
  run: Run,
  environment: Environment,
  waiting: boolean
): Promise<{ job?: GateJob; sourceJob?: GateJob }> {
  const proof = await gateProof(api, run, environment, waiting);
  if (proof.job) return { job: proof.job, sourceJob: proof.job };
  return { job: await workflowJob(api, run, environment, waiting) };
}
