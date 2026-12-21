import { readFileSync, realpathSync, statSync } from "node:fs";
import path from "node:path";
import { z } from "zod";
import { PodWishRecord } from "./pod-wish-contracts";

const Job = z.object({
  apiVersion: z.literal("batch/v1"),
  kind: z.literal("Job"),
  metadata: z.object({ name: z.string().min(1), namespace: z.string().optional() }),
  spec: z.object({
    template: z.object({ spec: z.object({ containers: z.array(z.object({})).nonempty() }) }),
  }),
});

const ALIAS: Record<string, string> = { "-n": "--namespace", "-f": "--filename", "-o": "--output" };
const PARAMETERS: Record<string, true> = {
  "--namespace": true,
  "--context": true,
  "--filename": true,
  "--output": true,
  "--dry-run": true,
  "--kubeconfig": true,
};

/** The intercepted production route may submit one Job, never a Pod or a list. */
export async function buildJobOf(run: string, argv: readonly string[]) {
  const world = path.join(run, "world.json");
  let record: PodWishRecord;
  try {
    const read = PodWishRecord.safeParse(JSON.parse(readFileSync(world, "utf8")));
    if (!read.success) return undefined;
    record = read.data;
  } catch {
    return undefined;
  }
  if (record.heavyWork?.kind !== "job") return undefined;
  const params = new Map<string, string>();
  const words: string[] = [];
  for (let i = 0; i < argv.length; i++) {
    const arg = argv[i] ?? "";
    if (!arg.startsWith("-")) {
      words.push(arg);
      continue;
    }
    const eq = arg.indexOf("=");
    const raw = eq < 0 ? arg : arg.slice(0, eq);
    const name = ALIAS[raw] ?? raw;
    if (PARAMETERS[name] !== true || params.has(name)) return undefined;
    const value = eq < 0 ? argv[++i] : arg.slice(eq + 1);
    if (value === undefined || value === "") return undefined;
    params.set(name, value);
  }
  if (
    words.length !== 1 ||
    words[0] !== "create" ||
    params.get("--context") !== record.heavyWork.context ||
    params.get("--namespace") !== record.heavyWork.namespace
  )
    return undefined;
  const mode = params.get("--dry-run");
  if (mode !== undefined && mode !== "server") return undefined;
  const file = params.get("--filename");
  if (file === undefined) return undefined;
  let body: string;
  try {
    if (file === "-") {
      body = await Bun.stdin.text();
    } else {
      const full = realpathSync(file);
      const allowed = [record.workspace, path.join(run, "tmp")];
      if (!allowed.some((dir) => full.startsWith(`${path.resolve(dir)}/`))) return undefined;
      const info = statSync(full);
      if (!info.isFile() || info.size > 1_000_000) return undefined;
      body = readFileSync(full, "utf8");
    }
    if (body.length > 1_000_000) return undefined;
    const documents = body.split(/^---[ \t]*$/m).filter((part) => part.trim());
    if (documents.length !== 1) return undefined;
    const job = Job.safeParse(Bun.YAML.parse(documents[0] ?? ""));
    if (
      !job.success ||
      (job.data.metadata.namespace && job.data.metadata.namespace !== record.heavyWork.namespace)
    )
      return undefined;
    return { name: job.data.metadata.name, dryRun: mode === "server" };
  } catch {
    return undefined;
  }
}
