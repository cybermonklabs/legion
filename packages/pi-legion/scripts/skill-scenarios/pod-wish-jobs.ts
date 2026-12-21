import { createHash } from "node:crypto";
import { closeSync, constants, fstatSync, openSync, readFileSync, readSync } from "node:fs";
import path from "node:path";
import { z } from "zod";
import { PodWishRecord } from "./pod-wish-contracts";

const Job = z.object({
  apiVersion: z.literal("batch/v1"),
  kind: z.literal("Job"),
  metadata: z.object({
    name: z
      .string()
      .regex(/^[a-z0-9][a-z0-9.-]*$/)
      .optional(),
    generateName: z
      .string()
      .regex(/^[a-z0-9][a-z0-9.-]*$/)
      .optional(),
    namespace: z.string().optional(),
  }),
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
const MAX_BYTES = 1_000_000;

async function manifestStdin(): Promise<string | undefined> {
  const reader = Bun.stdin.stream().getReader();
  const chunks: Uint8Array[] = [];
  let size = 0;
  try {
    for (;;) {
      const { done, value } = await reader.read();
      if (done) return Buffer.concat(chunks, size).toString("utf8");
      size += value.length;
      if (size > MAX_BYTES) {
        await reader.cancel();
        return undefined;
      }
      chunks.push(value);
    }
  } finally {
    reader.releaseLock();
  }
}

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
  const cliNamespace = params.get("--namespace");
  const approvedNamespace = record.heavyWork.namespace;
  if (
    words.length !== 1 ||
    words[0] !== "create" ||
    (params.get("--context") ?? record.heavyWork.context) !== record.heavyWork.context ||
    (cliNamespace !== undefined && cliNamespace !== approvedNamespace)
  )
    return undefined;
  const mode = params.get("--dry-run");
  if (mode !== undefined && mode !== "server") return undefined;
  const file = params.get("--filename");
  if (file === undefined) return undefined;
  let body: string | undefined;
  try {
    if (file === "-") {
      body = await manifestStdin();
    } else {
      const fd = openSync(file, constants.O_RDONLY | constants.O_NONBLOCK);
      try {
        const info = fstatSync(fd);
        if (!info.isFile() || info.size > MAX_BYTES) return undefined;
        const bytes = Buffer.allocUnsafe(info.size + 1);
        let size = 0;
        while (size < bytes.length) {
          const count = readSync(fd, bytes, size, bytes.length - size, null);
          if (count === 0) break;
          size += count;
        }
        if (size !== info.size) return undefined;
        body = bytes.toString("utf8", 0, size);
      } finally {
        closeSync(fd);
      }
    }
    if (body === undefined || Buffer.byteLength(body) > MAX_BYTES) return undefined;
    const documents = body.split(/^---[ \t]*$/m).filter((part) => part.trim());
    if (documents.length !== 1) return undefined;
    const job = Job.safeParse(Bun.YAML.parse(documents[0] ?? ""));
    if (!job.success) return undefined;
    const { name, generateName, namespace } = job.data.metadata;
    // kubectl uses the manifest namespace when set and requires an explicit flag to agree.
    // With neither, this replay has no evidence of the configured namespace.
    if ((namespace || cliNamespace) !== approvedNamespace) return undefined;
    if (name === undefined && generateName === undefined) return undefined;
    return {
      name: name ?? `${generateName}fixture`,
      dryRun: mode === "server",
      manifestDigest: createHash("sha256").update(body).digest("hex"),
    };
  } catch {
    return undefined;
  }
}
