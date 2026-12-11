// The scored-runs tooling (README.md beside this file), each script run as a deployment runs it,
// against stand-ins: a loopback storage, Cloud Logging, metadata and IAM credentials service in this
// process, and on the scripts' PATH kubectl (the MultiKueue manager and the worker), dispatch, curl
// (a recorder in front of the real one), nats-server and bun (for the count's controls), the rebuild
// tool's checkout and the rig's checkout. Every deployment value is a fixture value of this file.
//
//   env -u AGENT -u CLAUDECODE -u OMPCODE bun test packages/pi-legion/scripts/skill-scenarios/tooling/tooling-scripts.test.ts

import {
  afterAll,
  beforeAll,
  beforeEach,
  describe,
  expect,
  setDefaultTimeout,
  test,
} from "bun:test";
import { createHash, randomBytes } from "node:crypto";
import {
  chmodSync,
  copyFileSync,
  existsSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  realpathSync,
  rmSync,
  statSync,
  symlinkSync,
  writeFileSync,
} from "node:fs";
import path from "node:path";
import { hostTool, skipWithout } from "@legion/test-fixtures/host-tools";
import { loopbackHost } from "@legion/test-fixtures/loopback-host";
import type { Wait } from "@legion/test-fixtures/row-clock";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import type { Server } from "bun";
import { z } from "zod";
import { scriptFunctions } from "../../../../../scripts/e2e/lib/script-functions";
import { fileRowLimit } from "../test-limit";

/** One run of a tooling script. The slowest, run-cell.sh's control cell (two job.sh runs, a
 * forward-collect.sh run and the scorer's stand-in), does about forty process starts. */
const TOOL_RUN: Wait = { part: "a tooling script", boundMs: 120_000 };
// A row runs at most four scripts one after another.
setDefaultTimeout(fileRowLimit(TOOL_RUN, TOOL_RUN, TOOL_RUN, TOOL_RUN));

const missing = skipWithout("bash", "curl", "jq", "git", "tar", "sha256sum");
const REAL = {
  curl: hostTool("curl") ?? "curl",
  jq: hostTool("jq") ?? "jq",
  git: hostTool("git") ?? "git",
  tar: hostTool("tar") ?? "tar",
};
const DECODERS = {
  gzip: hostTool("gzip"),
  bzip2: hostTool("bzip2"),
  xz: hostTool("xz"),
};
const HERE = import.meta.dir;
const tool = (name: string) => path.join(HERE, name);

const BUCKET = "fixture-bucket";
const STAGING = `gs://${BUCKET}/in/`;
const HELD = `gs://${BUCKET}/in/held/`;
const STORE = `gs://${BUCKET}/out/runs/`;
const SESSION = "0f1e2d3c-4b5a-6978-8796-a5b4c3d2e1f0";
const COMMIT = "a1b2c3d4e5f60718293a4b5c6d7e8f9012345678";
const OTHER_COMMIT = "f".repeat(40);
const TOKEN = `fixture-access-${randomBytes(12).toString("hex")}`;
const DB_TOKEN = `fixture-login-${randomBytes(12).toString("hex")}`;
const CLASSIFIER = "packages/pi-legion/scripts/forward-count/forward-count.ts";

const sha256 = (data: string | Uint8Array) => createHash("sha256").update(data).digest("hex");
const md5 = (data: Uint8Array) => createHash("md5").update(data).digest("base64");
const crc = (data: Uint8Array) =>
  createHash("sha1").update(data).digest().subarray(0, 4).toString("base64");
const lines = (file: string) =>
  existsSync(file)
    ? readFileSync(file, "utf8")
        .split("\n")
        .filter((line) => line !== "")
    : [];
/** The records the stand-ins write, one JSON object a line, each read through its schema. */
function jsonLines<T>(file: string, schema: z.ZodType<T>): T[] {
  return lines(file).map((line) => schema.parse(JSON.parse(line)));
}
const KubectlCall = z.object({ argv: z.array(z.string()), kubeconfig: z.string().nullable() });
const CreatedJob = z.object({
  name: z.string(),
  env: z.record(z.string(), z.string()),
  labels: z.record(z.string(), z.string()),
});
const HeldRow = z.object({
  case: z.string().optional(),
  held: z.object({ generation: z.string(), md5: z.string() }).optional(),
  replaced: z.string().nullable().optional(),
  released: z.string().optional(),
  listed: z.number().optional(),
  source: z.object({ sha256: z.string() }).optional(),
});
const RebuildInput = z.object({
  service: z.string(),
  passMode: z.string(),
  passSha256: z.string(),
});
const LogsQuery = z.object({ filter: z.string() });
/** The parts of a rendered Job a test reads. */
const Manifest = z.object({
  metadata: z.object({ namespace: z.string(), labels: z.record(z.string(), z.string()) }),
  spec: z.object({
    backoffLimit: z.number(),
    activeDeadlineSeconds: z.number(),
    template: z.object({
      metadata: z.object({ annotations: z.record(z.string(), z.string()) }),
      spec: z.object({
        runtimeClassName: z.string().optional(),
        nodeSelector: z.record(z.string(), z.string()),
        volumes: z.array(
          z.object({
            ephemeral: z.object({ volumeClaimTemplate: z.object({ spec: z.unknown() }) }),
          })
        ),
        containers: z.array(z.object({ image: z.string(), resources: z.unknown() })),
      }),
    }),
  }),
});

// ---- the loopback service ----

interface StoredObject {
  bytes: Uint8Array;
  generation: string;
}
interface LogEntry {
  pod: string;
  lines: string[];
}

/** The storage, Cloud Logging, metadata and IAM credentials APIs the scripts call, as the subset
 * of each that they use: every request is recorded, and every one but the metadata server's needs
 * the metadata server's token. */
class Service {
  objects = new Map<string, StoredObject>();
  requests: string[] = [];
  logs = new Map<string, LogEntry[]>();
  failDelete = new Set<string>();
  pageSize = 2;
  private next = 1_765_000_000_000_001n;
  /** The metadata server's token requests since the last reset or `failToken`, and the one of them
   * that fails. */
  private tokenRequests = 0;
  private tokenFault: { nth: number; answer: 503 | "no JSON" } | null = null;

  reset() {
    this.objects.clear();
    this.requests = [];
    this.logs.clear();
    this.failDelete.clear();
    this.tokenRequests = 0;
    this.tokenFault = null;
  }

  /** Fail the `nth` token request from now on, counting from 1: with HTTP 503, or with an answer
   * whose body is no JSON. */
  failToken(nth: number, answer: 503 | "no JSON") {
    this.tokenRequests = 0;
    this.tokenFault = { nth, answer };
  }

  put(uri: string, bytes: string | Uint8Array): StoredObject {
    const body = typeof bytes === "string" ? new TextEncoder().encode(bytes) : bytes;
    const object = { bytes: body, generation: String(this.next++) };
    this.objects.set(uri.slice("gs://".length), object);
    return object;
  }

  /** The object at `uri`; a test reads only an object it knows is there. */
  at(uri: string): StoredObject {
    const object = this.objects.get(uri.slice("gs://".length));
    if (object === undefined) throw new Error(`the stand-in holds no object ${uri}`);
    return object;
  }

  private meta(bucket: string, name: string, object: StoredObject) {
    return {
      kind: "storage#object",
      bucket,
      name,
      generation: object.generation,
      md5Hash: md5(object.bytes),
      crc32c: crc(object.bytes),
      size: String(object.bytes.length),
    };
  }

  async handle(request: Request): Promise<Response> {
    const url = new URL(request.url);
    this.requests.push(`${request.method} ${url.pathname}${url.search}`);
    if (url.pathname === "/computeMetadata/v1/instance/service-accounts/default/token") {
      this.tokenRequests += 1;
      if (this.tokenFault?.nth === this.tokenRequests) {
        return this.tokenFault.answer === 503
          ? new Response("unavailable", { status: 503 })
          : new Response("<html>the metadata server is unavailable</html>");
      }
      return request.headers.get("metadata-flavor") === "Google"
        ? Response.json({ access_token: TOKEN, expires_in: 3599, token_type: "Bearer" })
        : new Response("no Metadata-Flavor", { status: 403 });
    }
    if (request.headers.get("authorization") !== `Bearer ${TOKEN}`) {
      return Response.json({ error: "unauthenticated" }, { status: 401 });
    }
    const q = url.searchParams;
    const parts = url.pathname.split("/").map((part) => decodeURIComponent(part));
    if (request.method === "POST" && url.pathname.endsWith(":generateAccessToken")) {
      return Response.json({ accessToken: DB_TOKEN, expireTime: "2099-01-01T00:00:00Z" });
    }
    if (request.method === "POST" && url.pathname === "/v2/entries:list") {
      const body = LogsQuery.parse(await request.json());
      const job = /labels\."k8s-pod\/job-name"="([^"]+)"/.exec(body.filter)?.[1] ?? "";
      const entries = (this.logs.get(job) ?? []).flatMap(({ pod, lines: podLines }) =>
        podLines.map((line, i) => ({
          resource: { labels: { pod_name: pod } },
          textPayload: line,
          timestamp: `2026-12-11T00:00:${String(i).padStart(2, "0")}.000000000Z`,
        }))
      );
      return Response.json({ entries });
    }
    if (parts[1] === "upload" && request.method === "POST") {
      const bucket = parts[5] ?? "";
      const name = q.get("name") ?? "";
      if (q.get("ifGenerationMatch") === "0" && this.objects.has(`${bucket}/${name}`))
        return Response.json({ error: "exists" }, { status: 412 });
      const object = this.put(
        `gs://${bucket}/${name}`,
        new Uint8Array(await request.arrayBuffer())
      );
      return Response.json(this.meta(bucket, name, object));
    }
    if (parts[1] !== "storage" || parts[4] === undefined)
      return new Response("no route", { status: 404 });
    const bucket = parts[4];
    if (parts.length === 6) {
      const prefix = q.get("prefix") ?? "";
      const listed = [...this.objects.entries()]
        .filter(([key]) => key.startsWith(`${bucket}/${prefix}`))
        .sort(([a], [b]) => (a < b ? -1 : 1));
      const from = Number(q.get("pageToken") ?? "0");
      const size = Math.min(this.pageSize, Number(q.get("maxResults") ?? this.pageSize));
      const items = listed
        .slice(from, from + size)
        .map(([key, object]) => this.meta(bucket, key.slice(bucket.length + 1), object));
      return Response.json({
        kind: "storage#objects",
        ...(items.length > 0 ? { items } : {}),
        ...(from + size < listed.length ? { nextPageToken: String(from + size) } : {}),
      });
    }
    const name = parts[6] ?? "";
    const object = this.objects.get(`${bucket}/${name}`);
    if (parts[7] === "rewriteTo" && request.method === "POST") {
      const target = `${parts[9]}/${parts[11]}`;
      const existing = this.objects.get(target);
      if (object === undefined) return Response.json({ error: "no source" }, { status: 404 });
      if (q.get("ifSourceGenerationMatch") !== object.generation)
        return Response.json({ error: "source generation" }, { status: 412 });
      const want = q.get("ifGenerationMatch");
      if (
        (want === "0" && existing !== undefined) ||
        (want !== "0" && existing?.generation !== want)
      )
        return Response.json({ error: "target generation" }, { status: 412 });
      const copy = this.put(`gs://${target}`, object.bytes);
      return Response.json({
        kind: "storage#rewriteResponse",
        done: true,
        resource: this.meta(parts[9] ?? "", parts[11] ?? "", copy),
      });
    }
    if (request.method === "DELETE") {
      if (object === undefined) return new Response("", { status: 404 });
      if (this.failDelete.has(name)) return new Response("unavailable", { status: 503 });
      if (q.has("ifGenerationMatch") && q.get("ifGenerationMatch") !== object.generation)
        return new Response("", { status: 412 });
      this.objects.delete(`${bucket}/${name}`);
      return new Response(null, { status: 204 });
    }
    if (object === undefined) return Response.json({ error: "not found" }, { status: 404 });
    if (q.get("alt") === "media") return new Response(object.bytes);
    return Response.json(this.meta(bucket, name, object));
  }
}

// ---- the stand-ins the scripts find on their PATH ----

/** kubectl: the manager's and the worker's API as files under $TOOL_STANDIN. A create adds the Job,
 * ended, with one attempt whose log ends as the Job's script ends; every call is recorded with the
 * kubeconfig it named. */
const KUBECTL = String.raw`
import { appendFileSync, existsSync, mkdirSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import path from "node:path";
const state = process.env.TOOL_STANDIN as string;
const argv = process.argv.slice(2);
appendFileSync(path.join(state, "kubectl.jsonl"), JSON.stringify({ argv, kubeconfig: process.env.KUBECONFIG ?? null }) + "\n");
const fail = (message: string): never => {
  process.stderr.write(message + "\n");
  process.exit(1);
};
const rest = argv[0] === "-n" ? argv.slice(2) : argv;
const jobs = path.join(state, "jobs");
const pods = path.join(state, "pods");
mkdirSync(jobs, { recursive: true });
mkdirSync(pods, { recursive: true });
const jobFile = (name: string) => path.join(jobs, name + ".json");
const verb = rest[0];
appendFileSync(path.join(state, "sequence.log"), "kubectl " + verb + (rest.includes("--dry-run=server") ? " dry-run" : "") + "\n");
if (verb === "create") {
  if (existsSync(path.join(state, "refuse-dry-run"))) fail("Error from server (Forbidden): the stand-in's admission policy refused the Job");
  const dry = rest.includes("--dry-run=server");
  const doc = Bun.YAML.parse(readFileSync(rest[rest.indexOf("-f") + 1], "utf8")) as Record<string, any>;
  const name = doc.metadata.generateName + (dry ? "dryrn" : Math.random().toString(36).slice(2, 7));
  doc.metadata.name = name;
  doc.metadata.labels = { ...(doc.metadata.labels ?? {}), "kueue.x-k8s.io/queue-name": "standin" };
  doc.spec.suspend = true;
  if (!dry) {
    const env = Object.fromEntries(doc.spec.template.spec.containers[0].env.map((e: { name: string; value?: string }) => [e.name, e.value ?? ""]));
    const ended = new Date(Date.now() - 3600000).toISOString().replace(/\.\d+Z$/, "Z");
    doc.status = { succeeded: 1, conditions: [{ type: "Complete", status: "True", lastTransitionTime: ended }] };
    writeFileSync(jobFile(name), JSON.stringify(doc));
    appendFileSync(path.join(state, "created.jsonl"), JSON.stringify({ name, env, labels: doc.spec.template.metadata.labels }) + "\n");
    const pod = name + "-p0";
    const terminated = { exitCode: 0, reason: "Completed", startedAt: ended, finishedAt: ended };
    writeFileSync(path.join(pods, name + ".json"), JSON.stringify({ kind: "List", items: [{ metadata: { name: pod, creationTimestamp: ended }, status: { containerStatuses: [{ state: { terminated } }] } }] }));
    writeFileSync(path.join(pods, pod + ".log"), "job: commit " + env.FW_COMMIT + ", store key " + env.FW_STORE_KEY + "\njob: end: exit 0, wall 1 s\n");
  }
  console.log(JSON.stringify(doc));
  process.exit(0);
}
if (verb === "get" && rest[1] === "pods") {
  const selector = rest[rest.indexOf("-l") + 1];
  const file = path.join(pods, selector.slice(selector.indexOf("=") + 1) + ".json");
  console.log(existsSync(file) ? readFileSync(file, "utf8") : JSON.stringify({ kind: "List", items: [] }));
  process.exit(0);
}
if (verb === "get") {
  const names = rest.slice(1).filter((a) => a.startsWith("job/")).map((a) => a.slice(4));
  const found = names.filter((n) => existsSync(jobFile(n))).map((n) => JSON.parse(readFileSync(jobFile(n), "utf8")));
  if (!rest.includes("--ignore-not-found") && found.length < names.length) fail('Error from server (NotFound): jobs.batch "' + names[0] + '" not found');
  console.log(JSON.stringify(names.length === 1 && found.length === 1 ? found[0] : { kind: "List", items: found }));
  process.exit(0);
}
if (verb === "logs") {
  const file = path.join(pods, rest[1].replace(/^pod\//, "") + ".log");
  if (!existsSync(file)) fail("Error from server (NotFound): pods not found");
  process.stdout.write(readFileSync(file, "utf8"));
  process.exit(0);
}
if (verb === "delete") {
  const name = rest[1].replace(/^job\//, "");
  rmSync(jobFile(name), { force: true });
  console.log('job.batch "' + name + '" deleted');
  process.exit(0);
}
fail("the kubectl stand-in has no answer for: " + argv.join(" "));
`;

/** The rebuild tool's stand-in: what `rebuild.ts stage` does with the staging prefix and its
 * submitter (rebuild.ts, rebuild()), without git, Dispatch, the session store or the leak guard:
 * the upload, the submitter with SKILL_REBUILD_INPUT, then the delete of its own upload. */
const REBUILD = String.raw`
import { appendFileSync, mkdirSync, readFileSync, statSync } from "node:fs";
import { randomUUID } from "node:crypto";
import path from "node:path";
const [mode, input, out, separator, ...command] = process.argv.slice(2);
if (mode !== "stage" || separator !== "--" || command.length === 0) {
  console.error("rebuild: usage");
  process.exit(2);
}
const env = process.env;
for (const name of ["SKILL_REBUILD_STAGING_PREFIX", "SKILL_REBUILD_PG_SERVICE_FILE", "SKILL_REBUILD_PG_PASS_FILE", "LEGION_LEAK_CHECKER_MANIFEST_SHA256"]) {
  if (!env[name]) {
    console.error("rebuild: " + name + " is required");
    process.exit(1);
  }
}
const passFile = env.SKILL_REBUILD_PG_PASS_FILE as string;
const pass = readFileSync(passFile, "utf8");
appendFileSync(path.join(env.TOOL_STANDIN as string, "rebuild.jsonl"), JSON.stringify({
  input: path.basename(input),
  service: readFileSync(env.SKILL_REBUILD_PG_SERVICE_FILE as string, "utf8"),
  passMode: (statSync(passFile).mode & 0o777).toString(8),
  passSha256: new Bun.CryptoHasher("sha256").update(pass).digest("hex"),
}) + "\n");
const kase = JSON.parse(readFileSync(input, "utf8"));
mkdirSync(out, { recursive: true, mode: 0o700 });
const record = (event: object) => appendFileSync(path.join(out, "rebuild.jsonl"), JSON.stringify({ case: kase.id, ...event }) + "\n");
const bundle = JSON.stringify({ version: 1, ...kase }) + "\n";
const digest = new Bun.CryptoHasher("sha256").update(bundle).digest("hex");
record({ event: "scan", result: "clean" });
const prefix = env.SKILL_REBUILD_STAGING_PREFIX as string;
const bucket = prefix.slice(5).split("/")[0];
const uri = prefix + kase.id + "-" + randomUUID() + ".json";
const object = uri.slice(("gs://" + bucket + "/").length);
const token = async () => {
  const answer = await fetch(env.SKILL_TOOL_METADATA_ENDPOINT + "/computeMetadata/v1/instance/service-accounts/default/token", { headers: { "Metadata-Flavor": "Google" } });
  return ((await answer.json()) as { access_token: string }).access_token;
};
record({ event: "staging", object, sha256: digest });
const put = await fetch(env.SKILL_TOOL_STORAGE_ENDPOINT + "/upload/storage/v1/b/" + bucket + "/o?uploadType=media&ifGenerationMatch=0&name=" + encodeURIComponent(object), {
  method: "POST",
  body: bundle,
  headers: { Authorization: "Bearer " + (await token()) },
});
if (put.status !== 200) {
  console.error("rebuild: the upload answered " + put.status);
  process.exit(1);
}
record({ event: "staged", object, sha256: digest });
const submitted = Bun.spawn(command, { env: { ...env, SKILL_REBUILD_INPUT: uri }, stdout: "inherit", stderr: "inherit" });
const status = await submitted.exited;
const removed = await fetch(env.SKILL_TOOL_STORAGE_ENDPOINT + "/storage/v1/b/" + bucket + "/o/" + encodeURIComponent(object), {
  method: "DELETE",
  headers: { Authorization: "Bearer " + (await token()) },
});
if (removed.status === 204) record({ event: "deleted", object, sha256: digest });
process.exit(status === 0 && removed.status === 204 ? 0 : 1);
`;

/** The rig checkout's check-stored: each run of the download as stored, under <dir>/checked. */
const RIG_SH = `#!/usr/bin/env bash
echo "rig.sh $*" >>"$TOOL_STANDIN/rig.log"
[ "$1" = check-stored ] || { echo "rig stand-in: no $1" >&2; exit 2; }
mkdir -p "$2/checked"
for row in "$2"/runs/*.row.json; do
  [ -f "$row" ] || continue
  run=$(basename "$row" .row.json)
  mkdir -p "$2/checked/$run" && cp "$row" "$2/checked/$run/row.json"
  echo "checked $run: as stored"
done
`;

/** The rig checkout's score.ts forward-cell: the decision a test planted for the label, over a
 * directory of checked runs that must exist. */
const SCORE_TS = String.raw`
import { appendFileSync, existsSync, readFileSync } from "node:fs";
import path from "node:path";
const [command, dir, scenario, label, world, cases] = process.argv.slice(2);
const state = process.env.TOOL_STANDIN as string;
appendFileSync(path.join(state, "score.jsonl"), JSON.stringify({ command, dir, scenario, label, world, cases }) + "\n");
const decision = path.join(state, "decision-" + label + ".txt");
if (command !== "forward-cell" || !existsSync(dir) || !existsSync(decision)) {
  console.error("score stand-in: no decision of " + label + " over " + dir);
  process.exit(2);
}
process.stdout.write(readFileSync(decision, "utf8"));
`;

/** The count driver's stand-in (scripts/e2e/forward-count-control.sh): the summaries the count
 * writes, read from a marker of the classifier's text, judged line by line as the real driver
 * judges them and printed in its words. */
const COUNT_DRIVER = `#!/usr/bin/env bash
set -uo pipefail
echo ran >>"$TOOL_STANDIN/driver.log"
count=$FORWARD_COUNT_CONTROL_EVIDENCE_DIR/count
mkdir -p "$count"
acme=("ACME-1 against-R23" "ACME-2 exempt:ci" "ACME-3 against-R23" "against R23: 2" "verdict: fail")
decoy=("DECOY-1 against-R23" "DECOY-2 against-R23" "DECOY-3 mixed" "DECOY-4 pending" "DECOY-5 pending"
  "against R23: 2" "pending: 2" "verdict: fail")
clear=("verdict: pass" "last steps passed: 1")
wrote_acme=("\${acme[@]}") wrote_decoy=("\${decoy[@]}")
classifier=${CLASSIFIER}
if grep -q TAKES_DELIVERY "$classifier"; then wrote_decoy[4]="DECOY-5 mixed" wrote_decoy[6]="pending: 1"; fi
if grep -q DROPS_RETRO "$classifier"; then wrote_acme[2]="ACME-3 unexplained" wrote_acme[3]="against R23: 1"; fi
printf '%s\\n' "\${wrote_acme[@]}" >"$count/summary-ACME.txt"
printf '%s\\n' "\${wrote_decoy[@]}" >"$count/summary-DECOY.txt"
printf '%s\\n' "\${clear[@]}" >"$count/summary-CLEAR.txt"
echo "ok resolve"
echo "== the summaries"
faults=0
judge() {
  local project=$1 line
  shift
  for line in "$@"; do
    if grep -qxF -- "$line" "$count/summary-$project.txt"; then
      echo "   $project: $line"
    else
      echo "FAIL the summaries: $project holds no line '$line' ($count/summary-$project.txt)" >&2
      faults=$((faults + 1))
    fi
  done
}
judge ACME "\${acme[@]}"
judge DECOY "\${decoy[@]}"
judge CLEAR "\${clear[@]}"
if [ "$faults" -ne 0 ]; then
  echo "FAIL the summaries: $faults lines the count did not write; see $count" >&2
  exit 1
fi
echo "ok the summaries"
echo "forward count control e2e: PASS with no control: the eight issue lines of C7's table and each summary line (evidence: $FORWARD_COUNT_CONTROL_EVIDENCE_DIR)"
`;

/** nats-server's stand-in: a client and a monitor listener on ports the kernel chooses, logged as
 * nats-server logs them. */
const NATS_SERVER = String.raw`
import { appendFileSync, writeSync } from "node:fs";
appendFileSync(process.env.TOOL_STANDIN + "/nats.log", process.argv.slice(2).join(" ") + "\n");
const socket = { open() {}, data() {} };
const client = Bun.listen({ hostname: "127.0.0.1", port: 0, socket });
const monitor = Bun.listen({ hostname: "127.0.0.1", port: 0, socket });
writeSync(1, "[1] [INF] Starting http monitor on 127.0.0.1:" + monitor.port + "\n");
writeSync(1, "[1] [INF] Listening for client connections on 127.0.0.1:" + client.port + "\n");
// The script kills this stand-in at exit; the 600 s bound is its original process lifetime,
// not a delay the test waits for. A fake clock in the test cannot drive this separate process.
await Bun.sleep(600_000);
process.exit(0);
`;

interface Fixture {
  root: string;
  bin: string;
  state: string;
  work: string;
  home: string;
  tmp: string;
  rebuild: string;
  rig: string;
  manager: string;
  worker: string;
}

function writeExecutable(file: string, text: string) {
  mkdirSync(path.dirname(file), { recursive: true });
  writeFileSync(file, text);
  chmodSync(file, 0o755);
}

function fixtureGit(fx: Fixture, repo: string) {
  return (...args: string[]) => {
    const result = Bun.spawnSync(
      [
        REAL.git,
        "-c",
        "user.name=Fixture",
        "-c",
        "user.email=fixture@example.invalid",
        "-c",
        "commit.gpgsign=false",
        ...args,
      ],
      {
        cwd: repo,
        env: {
          HOME: fx.home,
          GIT_CONFIG_GLOBAL: "/dev/null",
          GIT_CONFIG_NOSYSTEM: "1",
          PATH: process.env.PATH ?? "/usr/bin:/bin",
        },
      }
    );
    if (result.exitCode !== 0)
      throw new Error(`git ${args.join(" ")}: ${result.stderr.toString()}`);
    return result.stdout.toString().trim();
  };
}

describe.skipIf(missing)("the scored-runs tooling", () => {
  const fresh = temporaryDirectories("tooling-scripts");
  const service = new Service();
  let server: Server<undefined>;
  let endpoint = "";

  beforeAll(() => {
    server = Bun.serve({
      hostname: loopbackHost(),
      port: 0,
      fetch: (request) => service.handle(request),
    });
    endpoint = server.url.origin;
  });
  afterAll(async () => {
    await server.stop(true);
  });
  beforeEach(() => service.reset());

  function fixture(): Fixture {
    const root = fresh();
    const fx: Fixture = {
      root,
      bin: path.join(root, "bin"),
      state: path.join(root, "state"),
      work: path.join(root, "work"),
      home: path.join(root, "home"),
      tmp: path.join(root, "tmp"),
      rebuild: path.join(root, "rebuild-checkout"),
      rig: path.join(root, "rig-checkout"),
      manager: path.join(root, "kube", "manager"),
      worker: path.join(root, "kube", "worker"),
    };
    for (const dir of [fx.bin, fx.state, fx.work, fx.home, fx.tmp, path.dirname(fx.manager)]) {
      mkdirSync(dir, { recursive: true });
    }
    writeFileSync(fx.manager, "# the manager's kubeconfig stand-in\n");
    writeFileSync(fx.worker, "# the worker's kubeconfig stand-in\n");
    for (const [name, real] of Object.entries(REAL)) {
      if (name !== "curl") symlinkSync(real, path.join(fx.bin, name));
    }
    symlinkSync(process.execPath, path.join(fx.bin, "bun"));
    writeFileSync(path.join(fx.bin, "kubectl.ts"), KUBECTL);
    writeExecutable(
      path.join(fx.bin, "kubectl"),
      `#!/usr/bin/env bash\nexec ${process.execPath} ${path.join(fx.bin, "kubectl.ts")} "$@"\n`
    );
    writeExecutable(
      path.join(fx.bin, "curl"),
      `#!/usr/bin/env bash\nprintf '%s\\n' "$*" >>"$TOOL_STANDIN/curl.log"\nexec ${REAL.curl} "$@"\n`
    );
    writeExecutable(
      path.join(fx.bin, "dispatch"),
      [
        "#!/usr/bin/env bash",
        'printf \'%s\\n\' "$*" >>"$TOOL_STANDIN/dispatch.log"',
        'echo "dispatch $1" >>"$TOOL_STANDIN/sequence.log"',
        '[ ! -e "$TOOL_STANDIN/dispatch-fails" ] || { echo "dispatch: the stand-in refuses" >&2; exit 1; }',
        'while [ $# -gt 0 ]; do [ "$1" != --path ] || cp -- "$2" "$TOOL_STANDIN/published.jsonl"; shift; done',
        "",
      ].join("\n")
    );
    const scenarios = "packages/pi-legion/scripts/skill-scenarios";
    mkdirSync(path.join(fx.rebuild, scenarios), { recursive: true });
    writeFileSync(path.join(fx.rebuild, scenarios, "rebuild.ts"), REBUILD);
    writeExecutable(path.join(fx.rig, scenarios, "rig.sh"), RIG_SH);
    writeFileSync(path.join(fx.rig, scenarios, "score.ts"), SCORE_TS);
    return fx;
  }

  /** Every input of every script, each a fixture value. */
  function inputs(fx: Fixture): Record<string, string> {
    return {
      SKILL_TOOL_WORK: fx.work,
      SKILL_TOOL_MANAGER_KUBECONFIG: fx.manager,
      SKILL_TOOL_WORKER_KUBECONFIG: fx.worker,
      SKILL_TOOL_NAMESPACE: "fixture-ns",
      SKILL_TOOL_IMAGE: `registry.example/fixture/worker@sha256:${"c".repeat(64)}`,
      SKILL_TOOL_CLASS: "fixture-class",
      SKILL_TOOL_RUNTIME_CLASS: "fixture-runtime",
      SKILL_TOOL_MEMORY: "3Gi",
      SKILL_TOOL_CPU_LIMIT: "3",
      SKILL_TOOL_EPHEMERAL_STORAGE: "5Gi",
      SKILL_TOOL_SCRATCH_CLASS: "fixture-scratch",
      SKILL_TOOL_SCRATCH_SIZE: "7Gi",
      SKILL_TOOL_DEADLINE_MAX: "20000",
      SKILL_TOOL_PG_BOUND: "3Gi",
      SKILL_TOOL_SESSION_LABEL: "example.com/session",
      SKILL_TOOL_JOB_LABELS: '{"example.com/owner":"fixture-team"}',
      SKILL_TOOL_JOB_ANNOTATIONS: "{}",
      SKILL_TOOL_POD_LABELS: '{"example.com/kind":"fixture-kind"}',
      SKILL_TOOL_POD_ANNOTATIONS: '{"example.com/cluster":"fixture-worker"}',
      SKILL_TOOL_STORE_PREFIX: STORE,
      SKILL_REBUILD_STAGING_PREFIX: STAGING,
      SKILL_TOOL_HELD_PREFIX: HELD,
      SKILL_TOOL_LOG_PROJECT: "fixture-project",
      SKILL_TOOL_DISPATCH_ISSUE: "DEMO-21",
      SKILL_TOOL_GATEWAY_URL: "http://gateway.fixture.invalid:4000",
      SKILL_TOOL_GATEWAY_AUDIENCE: "fixture-audience",
      SKILL_TOOL_GATEWAY_POD_LABELS: '{"example.com/gateway-access":"true"}',
      SKILL_TOOL_REBUILD_CHECKOUT: fx.rebuild,
      SKILL_TOOL_RIG_CHECKOUT: fx.rig,
      SKILL_TOOL_SESSION_HOST: "sessions.fixture.invalid",
      SKILL_TOOL_SESSION_PORT: "6543",
      SKILL_TOOL_SESSION_ACCOUNT: "reader@fixture-project.iam.gserviceaccount.com",
      SKILL_TOOL_SESSION_DATABASE: "sessions_{project}",
      SKILL_TOOL_SESSION_PROJECTS: "demo acme",
      LEGION_LEAK_CHECKER_MANIFEST_SHA256: "d".repeat(64),
      OMP_SESSION_ID: SESSION,
    };
  }

  /** The environment a script runs in: no variable of this process but PATH, the stand-ins first,
   * the endpoints at the loopback service, and `extra` over the inputs. */
  function environment(fx: Fixture, extra: Record<string, string | undefined> = {}) {
    const env: Record<string, string> = {
      PATH: `${fx.bin}:${process.env.PATH ?? "/usr/bin:/bin"}`,
      HOME: fx.home,
      TMPDIR: fx.tmp,
      LANG: "C.UTF-8",
      BUN_RUNTIME_TRANSPILER_CACHE_PATH: "0",
      GIT_CONFIG_GLOBAL: "/dev/null",
      GIT_CONFIG_NOSYSTEM: "1",
      TOOL_STANDIN: fx.state,
      SKILL_TOOL_STORAGE_ENDPOINT: endpoint,
      SKILL_TOOL_LOGGING_ENDPOINT: endpoint,
      SKILL_TOOL_METADATA_ENDPOINT: endpoint,
      SKILL_TOOL_IAM_ENDPOINT: endpoint,
      ...inputs(fx),
    };
    for (const [name, value] of Object.entries(extra)) {
      if (value === undefined) delete env[name];
      else env[name] = value;
    }
    return env;
  }

  async function run(command: string[], env: Record<string, string>, cwd?: string) {
    const child = Bun.spawn(command, {
      env,
      cwd,
      stdin: "ignore",
      stdout: "pipe",
      stderr: "pipe",
      timeout: TOOL_RUN.boundMs,
      killSignal: "SIGKILL",
    });
    try {
      const [code, out, err] = await Promise.all([
        child.exited,
        child.stdout.text(),
        child.stderr.text(),
      ]);
      return { code, out, err };
    } finally {
      child.kill("SIGKILL");
    }
  }

  const kubectlCalls = (fx: Fixture) =>
    jsonLines(path.join(fx.state, "kubectl.jsonl"), KubectlCall);
  const created = (fx: Fixture) => jsonLines(path.join(fx.state, "created.jsonl"), CreatedJob);

  /** Each record of a call the script under test made outside its own process. */
  function outsideCalls(fx: Fixture): string[] {
    const records = readdirSync(fx.state).filter((file) =>
      /^(kubectl|created|curl|dispatch|rebuild|score|rig|nats|bun|driver|sequence)\b/.test(file)
    );
    return [...records, ...service.requests];
  }

  /** No token appears in any process's recorded arguments, in a rendered manifest or in the work
   * directory's held list. */
  function expectNoSecretIn(fx: Fixture) {
    const texts = ["curl.log", "kubectl.jsonl", "dispatch.log"].map((file) =>
      existsSync(path.join(fx.state, file)) ? readFileSync(path.join(fx.state, file), "utf8") : ""
    );
    const jobs = path.join(fx.work, "jobs");
    if (existsSync(jobs)) {
      for (const file of readdirSync(jobs, { recursive: true }) as string[]) {
        if (file.endsWith(".yaml")) texts.push(readFileSync(path.join(jobs, file), "utf8"));
      }
    }
    for (const text of texts) {
      expect(text).not.toContain(TOKEN);
      expect(text).not.toContain(DB_TOKEN);
    }
  }

  // ---- the held cases of a world ----

  /** A world's verified source case files under the work directory. */
  function sources(fx: Fixture, world: string, cases: Record<string, string>) {
    const dir = path.join(fx.work, "sources", world);
    mkdirSync(dir, { recursive: true });
    for (const [id, project] of Object.entries(cases)) {
      writeFileSync(
        path.join(dir, `${id}.json`),
        `${JSON.stringify({
          id,
          session: {
            path: `/home/agent/sessions/--legion-workspaces-acme-legion-${project}-12--/s.jsonl`,
            entry: "e1",
          },
          note: `the source of ${id}`,
        })}\n`
      );
    }
  }

  /** Held copies of a world's cases, as submit-hold.sh holds and records them. */
  function hold(fx: Fixture, world: string, ids: string[]) {
    for (const id of ids) {
      const uri = `${HELD}${world}/${id}.json`;
      const source = path.join(fx.work, "sources", world, `${id}.json`);
      const object = service.put(uri, `{"version":1,"id":"${id}"}\n`);
      const row = {
        at: "2026-12-10T00:00:00Z",
        world,
        case: id,
        source: { sha256: existsSync(source) ? sha256(readFileSync(source)) : "e".repeat(64) },
        staged: {
          uri: `${STAGING}${id}-staged.json`,
          generation: "1",
          md5: md5(object.bytes),
          crc32c: crc(object.bytes),
          size: String(object.bytes.length),
        },
        held: {
          uri,
          generation: object.generation,
          md5: md5(object.bytes),
          crc32c: crc(object.bytes),
          size: String(object.bytes.length),
        },
        replaced: null,
      };
      writeFileSync(path.join(fx.work, "held.jsonl"), `${JSON.stringify(row)}\n`, { flag: "a" });
    }
  }

  // ---- job.sh ----

  // Catches: a scored Job whose manifest misses the gateway, the families, the frozen inputs or the
  // deployment's values, or that is created without the manager's server dry run first.
  test("job.sh renders one Job of the exact commit, dry-runs it on the manager and creates it there", async () => {
    const fx = fixture();
    const cases = [`${HELD}W1/W1-01-A.json`, `${HELD}W1/W1-02-B.json`];
    const result = await run(
      [
        tool("job.sh"),
        COMMIT,
        "forward-only",
        "head",
        "retro-defect",
        ...cases.flatMap((c) => ["--case", c]),
      ],
      environment(fx)
    );
    expect({ code: result.code, err: result.err }).toEqual({ code: 0, err: "" });
    const [job] = created(fx);
    expect(job?.env).toMatchObject({
      FW_COMMIT: COMMIT,
      FW_SCENARIO: "forward-only",
      FW_LABEL: "head",
      FW_WORLD: "retro-defect",
      FW_MODEL: "",
      FW_CASES: "in/held/W1/W1-01-A.json in/held/W1/W1-02-B.json",
      FW_INPUT_BUCKET: BUCKET,
      FW_STORE_BUCKET: BUCKET,
      FW_STORE_PREFIX: "out/runs/",
      FW_PG_BOUND_BYTES: String(3 * 1024 ** 3),
      SKILL_SCENARIOS_GATEWAY_URL: "http://gateway.fixture.invalid:4000",
      FW_GATEWAY_AUDIENCE: "fixture-audience",
      FW_GATEWAY_MODELS: "claude-opus-5-5 gpt-6.2-sol",
      SKILL_SCENARIOS_CASE_FAMILY_ONLY: "",
    });
    expect(job?.labels).toEqual({
      "example.com/session": SESSION,
      "example.com/kind": "fixture-kind",
      "example.com/gateway-access": "true",
    });
    const manifestFile = /^manifest (\S+)$/m.exec(result.out)?.[1] ?? "";
    const manifest = Manifest.parse(Bun.YAML.parse(readFileSync(manifestFile, "utf8")));
    expect(manifest.metadata).toMatchObject({
      namespace: "fixture-ns",
      labels: { "example.com/session": SESSION, "example.com/owner": "fixture-team" },
    });
    const pod = manifest.spec.template.spec;
    expect({
      backoff: manifest.spec.backoffLimit,
      // 3600 s and three launches of 1500 s for each of the 2c = 4 runs is 21600 s, over the bound.
      deadline: manifest.spec.activeDeadlineSeconds,
      annotations: manifest.spec.template.metadata.annotations,
      runtime: pod.runtimeClassName,
      node: pod.nodeSelector,
      scratch: pod.volumes[0]?.ephemeral.volumeClaimTemplate.spec,
      image: pod.containers[0]?.image,
      resources: pod.containers[0]?.resources,
    }).toEqual({
      backoff: 6,
      deadline: 20000,
      annotations: { "example.com/cluster": "fixture-worker" },
      runtime: "fixture-runtime",
      node: { "cloud.google.com/compute-class": "fixture-class" },
      scratch: {
        accessModes: ["ReadWriteOnce"],
        storageClassName: "fixture-scratch",
        resources: { requests: { storage: "7Gi" } },
      },
      image: `registry.example/fixture/worker@sha256:${"c".repeat(64)}`,
      resources: {
        requests: { memory: "3Gi", "ephemeral-storage": "5Gi" },
        limits: { cpu: "3", memory: "3Gi", "ephemeral-storage": "5Gi" },
      },
    });
    // The server dry run on the manager came first, then the create on the manager.
    expect(
      kubectlCalls(fx).map(({ argv, kubeconfig }) => [argv.slice(2, 4).join(" "), kubeconfig])
    ).toEqual([
      ["create --dry-run=server", fx.manager],
      ["create -f", fx.manager],
    ]);
    const key = /^store gs:\/\/fixture-bucket\/out\/runs\/(\S+)\/$/m.exec(result.out)?.[1];
    expect(key).toBe(job?.env.FW_STORE_KEY);
    expect(key).toMatch(
      new RegExp(
        `^\\d{8}t\\d{6}z-${COMMIT.slice(0, 12)}-forward-only-head-retro-defect-cases2-[0-9a-f]{6}$`
      )
    );
    expectNoSecretIn(fx);
  });

  // Catches: a stand-in Job that still names the gateway, a model or an access label, or a smoke that
  // retries or runs more than one case.
  test("job.sh's plain stand-in smoke names no gateway, model, key or access label, and never retries", async () => {
    const fx = fixture();
    const env = environment(fx);
    const result = await run(
      [
        tool("job.sh"),
        COMMIT,
        "forward-owner",
        "head",
        "defect-notice",
        "--case",
        `${HELD}W5/W5-01-A.json`,
        "--smoke",
        "--standin",
      ],
      env
    );
    expect({ code: result.code, err: result.err }).toEqual({ code: 0, err: "" });
    const [job] = created(fx);
    expect(job?.env).toMatchObject({
      FW_MODEL: "standin",
      FW_SMOKE: "1",
      SKILL_SCENARIOS_TIMEOUT: "600",
    });
    for (const name of [
      "SKILL_SCENARIOS_GATEWAY_URL",
      "SKILL_SCENARIOS_MODEL_ID",
      "FW_GATEWAY_AUDIENCE",
      "FW_GATEWAY_MODELS",
    ]) {
      expect(job?.env).not.toHaveProperty(name);
    }
    expect(job?.labels).not.toHaveProperty("example.com/gateway-access");
    const manifest = readFileSync(/^manifest (\S+)$/m.exec(result.out)?.[1] ?? "", "utf8");
    expect(manifest).not.toContain("fixture-audience");
    expect(manifest).not.toContain("gateway.fixture.invalid");
    expect(Manifest.parse(Bun.YAML.parse(manifest)).spec.backoffLimit).toBe(0);

    const two = await run(
      [
        tool("job.sh"),
        COMMIT,
        "forward-owner",
        "head",
        "defect-notice",
        "--case",
        `${HELD}W5/a.json`,
        "--case",
        `${HELD}W5/b.json`,
        "--smoke",
        "--standin",
      ],
      env
    );
    expect({ code: two.code, err: two.err }).toEqual({
      code: 2,
      err: "job.sh: --smoke needs exactly one held --case; found 2\n",
    });
    const model = await run(
      [
        tool("job.sh"),
        COMMIT,
        "forward-owner",
        "head",
        "defect-notice",
        "--case",
        `${HELD}W5/a.json`,
        "--smoke",
      ],
      env
    );
    expect(model.code).toBe(2);
    expect(model.err).toContain("--smoke refuses a real model");
    expect(created(fx)).toHaveLength(1);
  });

  // Catches: a Job created although the manager's server dry run refused it.
  test("job.sh creates nothing when the manager's server dry run refuses the Job", async () => {
    const fx = fixture();
    writeFileSync(path.join(fx.state, "refuse-dry-run"), "");
    const result = await run(
      [
        tool("job.sh"),
        COMMIT,
        "forward-only",
        "head",
        "retro-defect",
        "--case",
        `${HELD}W1/W1-01-A.json`,
      ],
      environment(fx)
    );
    expect(result.code).toBe(2);
    expect(result.err).toContain("the server dry run refused");
    expect(kubectlCalls(fx).map(({ argv }) => argv.slice(2, 4).join(" "))).toEqual([
      "create --dry-run=server",
    ]);
  });

  // ---- run-cell.sh ----

  function cellWorld(fx: Fixture) {
    sources(fx, "W1", { "W1-01-A": "demo", "W1-02-B": "demo" });
    hold(fx, "W1", ["W1-01-A", "W1-02-B"]);
  }
  const BIT =
    "CONTROL BIT: ctl-forward-only retro-defect 1/4, 2 failed runs noticed\nhead Job of retro-defect: may start\n";
  const PASSED =
    "CONTROL PASSED: ctl-forward-only retro-defect 3/4\nhead Job of retro-defect: does not start\n";
  const runCell = (fx: Fixture, commit: string, label: string, kind = "retro-defect") =>
    run([tool("run-cell.sh"), commit, "forward-only", label, "W1", kind], environment(fx));

  // Catches: a head cell that starts before its world's control cell, a cell that runs one family
  // alone or its two halves on two keys, and a cell read from the manager's pods.
  test("run-cell.sh runs a world's control cell before its head cell, each as a claude and a gpt half on one store key", async () => {
    const fx = fixture();
    cellWorld(fx);
    writeFileSync(path.join(fx.state, "decision-ctl-forward-only.txt"), BIT);
    writeFileSync(
      path.join(fx.state, "decision-head.txt"),
      "WORLD PASSED: head retro-defect 4/4, 4 runs noticed\n"
    );
    const control = await runCell(fx, COMMIT, "ctl-forward-only");
    expect({ code: control.code, err: control.err }).toEqual({ code: 0, err: "" });
    const record = JSON.parse(
      readFileSync(path.join(fx.work, "cells", COMMIT, "W1", "ctl-forward-only.json"), "utf8")
    );
    expect(record).toMatchObject({
      commit: COMMIT,
      scenario: "forward-only",
      label: "ctl-forward-only",
      world: "W1",
      kind: "retro-defect",
      cases: 2,
      collect_exit: 0,
    });
    const head = await runCell(fx, COMMIT, "head");
    expect({ code: head.code, err: head.err }).toEqual({ code: 0, err: "" });
    expect(head.out).toContain("control ctl-forward-only: head Job of retro-defect: may start");
    expect(head.out).toContain("WORLD PASSED: head retro-defect 4/4");

    const jobs = created(fx).map(({ env }) => [
      env.FW_LABEL,
      env.SKILL_SCENARIOS_CASE_FAMILY_ONLY,
      env.FW_GATEWAY_MODELS,
      env.FW_STORE_KEY,
    ]);
    expect(jobs.map(([label, family, models]) => [label, family, models])).toEqual([
      ["ctl-forward-only", "claude", "claude-opus-5-5"],
      ["ctl-forward-only", "gpt", "gpt-6.2-sol"],
      ["head", "claude", "claude-opus-5-5"],
      ["head", "gpt", "gpt-6.2-sol"],
    ]);
    // Each cell's two halves share one key, and the two cells do not.
    expect(jobs[0]?.[3]).toBe(jobs[1]?.[3]);
    expect(jobs[2]?.[3]).toBe(jobs[3]?.[3]);
    expect(jobs[0]?.[3]).not.toBe(jobs[2]?.[3]);
    for (const { env } of created(fx))
      expect(env.FW_CASES).toBe("in/held/W1/W1-01-A.json in/held/W1/W1-02-B.json");
    // The held list is on Dispatch before each cell's first Job.
    const sequence = lines(path.join(fx.state, "sequence.log")).filter((line) =>
      /^(dispatch artifact|kubectl create)$/.test(line)
    );
    expect(sequence).toEqual([
      "dispatch artifact",
      "kubectl create",
      "kubectl create",
      "dispatch artifact",
      "kubectl create",
      "kubectl create",
    ]);
    // Jobs are created and read on the manager; pods and their logs are read on the worker.
    for (const { argv, kubeconfig } of kubectlCalls(fx)) {
      const verb = argv[2] === "get" && argv[3] === "pods" ? "pods" : argv[2];
      expect([verb, kubeconfig]).toEqual([
        verb,
        verb === "pods" || verb === "logs" ? fx.worker : fx.manager,
      ]);
    }
    expect(kubectlCalls(fx).some(({ argv }) => argv[2] === "logs")).toBe(true);
    expectNoSecretIn(fx);
  });

  // Catches: a head cell that starts with no control result of its world.
  test("run-cell.sh refuses a head cell with no control result before any call or write", async () => {
    const fx = fixture();
    cellWorld(fx);
    const head = await runCell(fx, COMMIT, "head");
    expect(head.code).toBe(2);
    expect(head.err).toContain(`no control result of W1 (retro-defect) at ${COMMIT}`);
    expect(outsideCalls(fx)).toEqual([]);
  });

  // Catches: a head cell started on a control that passed, which is a measurement and no bite.
  test("run-cell.sh refuses a head cell whose control passed", async () => {
    const fx = fixture();
    cellWorld(fx);
    writeFileSync(path.join(fx.state, "decision-ctl-forward-only.txt"), PASSED);
    expect((await runCell(fx, COMMIT, "ctl-forward-only")).code).toBe(0);
    const before = created(fx).length;
    const head = await runCell(fx, COMMIT, "head");
    expect(head.code).toBe(2);
    expect(head.err).toContain(
      "does not let the head start: CONTROL PASSED: ctl-forward-only retro-defect 3/4"
    );
    expect(created(fx)).toHaveLength(before);
  });

  // Catches: a control result of one commit or world that starts the head cell of another.
  test("run-cell.sh takes no control result of another commit or world for a head cell", async () => {
    const fx = fixture();
    cellWorld(fx);
    writeFileSync(path.join(fx.state, "decision-ctl-forward-only.txt"), BIT);
    expect((await runCell(fx, COMMIT, "ctl-forward-only")).code).toBe(0);
    const other = await runCell(fx, OTHER_COMMIT, "head");
    expect(other.code).toBe(2);
    expect(other.err).toContain(`no control result of W1 (retro-defect) at ${OTHER_COMMIT}`);
    // The record of the first commit, moved to the other commit's place, still names its own.
    const moved = path.join(fx.work, "cells", OTHER_COMMIT, "W1");
    mkdirSync(moved, { recursive: true });
    copyFileSync(
      path.join(fx.work, "cells", COMMIT, "W1", "ctl-forward-only.json"),
      path.join(moved, "ctl-forward-only.json")
    );
    const copied = await runCell(fx, OTHER_COMMIT, "head");
    expect(copied.code).toBe(2);
    expect(copied.err).toContain(
      "is no control result of ctl-forward-only for forward-only W1 (retro-defect)"
    );
    const world = await runCell(fx, COMMIT, "head", "merge-defect");
    expect(world.code).toBe(2);
    expect(world.err).toContain(
      "is no control result of ctl-forward-only for forward-only W1 (merge-defect)"
    );
    expect(created(fx)).toHaveLength(2);
  });

  // Catches: a cell whose denominator is what is held rather than the verified source ids, or one
  // started over a missing, extra or stale hold.
  test("run-cell.sh refuses held bundles that are not exactly the world's verified case ids before any Job or artifact write", async () => {
    const fx = fixture();
    cellWorld(fx);
    service.objects.delete(`${BUCKET}/in/held/W1/W1-02-B.json`);
    const absent = await runCell(fx, COMMIT, "ctl-forward-only");
    expect(absent.code).toBe(2);
    expect(absent.err).toContain(
      "held bundles are not its 2 verified cases: missing W1-02-B; extra or stale none"
    );
    hold(fx, "W1", ["W1-02-B", "W1-03-C"]);
    const extra = await runCell(fx, COMMIT, "ctl-forward-only");
    expect(extra.code).toBe(2);
    expect(extra.err).toContain("missing none; extra or stale W1-03-C");
    service.objects.delete(`${BUCKET}/in/held/W1/W1-03-C.json`);
    writeFileSync(
      path.join(fx.work, "sources", "W1", "W1-01-A.json"),
      '{"id":"W1-01-A","note":"edited since it was staged"}\n'
    );
    const stale = await runCell(fx, COMMIT, "ctl-forward-only");
    expect(stale.code).toBe(2);
    expect(stale.err).toContain("the hold of W1-01-A was staged from a source file of sha256");
    expect(existsSync(path.join(fx.state, "kubectl.jsonl"))).toBe(false);
    expect(existsSync(path.join(fx.state, "dispatch.log"))).toBe(false);
    expect(readdirSync(fx.work).filter((file) => file.startsWith("batch-"))).toEqual([]);
  });

  // Catches: a cell started over a replaced generation, changed bytes at the held generation,
  // or a latest hold row whose source digest is missing or empty.
  test.each(["generation", "md5", "missing source.sha256", "empty source.sha256"] as const)(
    "run-cell.sh refuses a held bundle with %s before any Job or artifact write",
    async (fault) => {
      const fx = fixture();
      cellWorld(fx);
      const uri = `${HELD}W1/W1-01-A.json`;
      if (fault === "generation") {
        service.put(uri, service.at(uri).bytes);
      } else if (fault === "md5") {
        service.at(uri).bytes = new TextEncoder().encode("changed held bytes\n");
      } else {
        const log = path.join(fx.work, "held.jsonl");
        const row = JSON.parse(lines(log)[0] ?? "");
        if (fault === "missing source.sha256") delete row.source.sha256;
        else row.source.sha256 = "";
        writeFileSync(log, `${JSON.stringify(row)}\n`, { flag: "a" });
      }
      const result = await runCell(fx, COMMIT, "ctl-forward-only");
      expect(result.code).toBe(2);
      expect(result.err).toContain(
        fault === "generation" || fault === "md5"
          ? "differs from live storage:"
          : "the hold of W1-01-A was staged from a source file of sha256"
      );
      expect(existsSync(path.join(fx.state, "kubectl.jsonl"))).toBe(false);
      expect(existsSync(path.join(fx.state, "dispatch.log"))).toBe(false);
      expect(readdirSync(fx.work).filter((file) => file.startsWith("batch-"))).toEqual([]);
    }
  );

  // ---- forward-collect.sh ----

  const RUN = "forward-only-retro-defect-head-1";
  const KEY = `20261211t000000z-${COMMIT.slice(0, 12)}-forward-only-head-retro-defect-cases1-abc123`;

  function storedRun(fx: Fixture, job: string) {
    const pack = new TextEncoder().encode("the pack's bytes");
    const row = new TextEncoder().encode(
      `${JSON.stringify({ outcome: "scored", run: RUN, pack: sha256(pack) })}\n`
    );
    service.put(`${STORE}${KEY}/runs/${RUN}.tar.gz`, pack);
    service.put(`${STORE}${KEY}/runs/${RUN}.row.json`, row);
    const pods = path.join(fx.state, "pods");
    const jobs = path.join(fx.state, "jobs");
    mkdirSync(pods, { recursive: true });
    mkdirSync(jobs, { recursive: true });
    const ended = "2026-12-10T00:00:00Z";
    writeFileSync(
      path.join(jobs, `${job}.json`),
      JSON.stringify({
        metadata: { name: job },
        status: {
          succeeded: 1,
          conditions: [{ type: "Complete", status: "True", lastTransitionTime: ended }],
        },
      })
    );
    writeFileSync(
      path.join(pods, `${job}.json`),
      JSON.stringify({
        kind: "List",
        items: [
          {
            metadata: { name: `${job}-p0`, creationTimestamp: ended },
            status: {
              containerStatuses: [
                {
                  state: {
                    terminated: {
                      exitCode: 0,
                      reason: "Completed",
                      startedAt: ended,
                      finishedAt: ended,
                    },
                  },
                },
              ],
            },
          },
        ],
      })
    );
    const log = [
      `stored runs/${RUN}.tar.gz sha256 ${sha256(pack)}`,
      `stored runs/${RUN}.row.json sha256 ${sha256(row)}`,
      "WORLD PASSED: head retro-defect 1/2, 1 runs noticed",
      "job: end: exit 0, wall 9 s",
    ];
    writeFileSync(path.join(pods, `${job}-p0.log`), `${log.join("\n")}\n`);
    const batch = path.join(fx.work, "batch-head-W1.tsv");
    writeFileSync(batch, `cell\tjob\tkey\nforward-only:head:retro-defect\t${job}\t${KEY}\n`);
    return { batch, pack, row };
  }

  // Catches: a store whose object differs from what the Job stored read back as the Job's, unnamed.
  test("forward-collect.sh checks each stored object's sha256 against the Job's log and refuses one that differs, naming it", async () => {
    const fx = fixture();
    const job = "legion-forward-only-fc1ab";
    const { batch, pack } = storedRun(fx, job);
    const first = await run([tool("forward-collect.sh"), batch], environment(fx));
    expect({ code: first.code, err: first.err }).toEqual({ code: 0, err: "" });
    expect(first.out).toContain(`match runs/${RUN}.tar.gz sha256 ${sha256(pack)}`);
    expect(first.out).toContain("   WORLD PASSED: head retro-defect 1/2, 1 runs noticed");
    expect(readFileSync(path.join(fx.work, "logs", `${job}-p0.log`), "utf8")).toContain(
      "job: end: exit 0"
    );

    const other = new TextEncoder().encode("another pack's bytes");
    service.put(`${STORE}${KEY}/runs/${RUN}.tar.gz`, other);
    const second = await run([tool("forward-collect.sh"), batch], environment(fx));
    expect(second.code).toBe(1);
    expect(second.out).toContain(
      `FAULT forward-only:head:retro-defect: runs/${RUN}.tar.gz is ${sha256(other)}, and the Job's log stored ${sha256(pack)}: the object is not the one the Job stored`
    );
    expect(second.out).toContain(
      `runs/${RUN}.row.json names the pack ${sha256(pack)}, and runs/${RUN}.tar.gz is another`
    );
  });

  // Catches: a Job gone from the manager read as a success when no log shows how it ended.
  test("forward-collect.sh reads a Job gone from the manager from Cloud Logging, and faults it when no log shows its end", async () => {
    const fx = fixture();
    const batch = path.join(fx.work, "batch-gone.tsv");
    writeFileSync(
      batch,
      `cell\tjob\tkey\nforward-only:head:retro-defect\tlegion-forward-only-gone1\t${KEY}\n`
    );
    service.logs.set("legion-forward-only-gone1", [
      {
        pod: "legion-forward-only-gone1-p0",
        lines: ["job: commit x", "skill-scenarios: case W1-01-A on claude: run 1"],
      },
    ]);
    const cut = await run([tool("forward-collect.sh"), batch], environment(fx));
    expect(cut.code).toBe(1);
    expect(cut.out).toContain("legion-forward-only-gone1: gone from the manager");
    expect(cut.out).toContain(
      "FAULT legion-forward-only-gone1: gone from the manager, and its newest attempt's log has no `job: end:` line: its end is unknown"
    );
    expect(
      readFileSync(path.join(fx.work, "logs", "legion-forward-only-gone1-p0.log"), "utf8")
    ).toContain("skill-scenarios: case W1-01-A");
  });

  // ---- launch-final.sh and collect-final.* ----

  // Catches: a smoke batch that pads a world, runs a real model, or creates Jobs on a dry run.
  test("launch-final.sh takes one held case per world and launches each on the plain stand-in alone", async () => {
    const fx = fixture();
    hold(fx, "W1", ["W1-02-B", "W1-01-A"]);
    hold(fx, "W2", ["W2-01-R2"]);
    const held = path.join(fx.work, "held.jsonl");
    const dry = await run(
      [tool("launch-final.sh"), COMMIT, held, "--label", "t1", "--worlds", "W1,W2", "--dry-run"],
      environment(fx)
    );
    expect({ code: dry.code, err: dry.err }).toEqual({ code: 0, err: "" });
    const generation = service.at(`${HELD}W1/W1-01-A.json`).generation;
    expect(readFileSync(path.join(fx.work, "cases", "W1.txt"), "utf8")).toBe(
      `${HELD}W1/W1-01-A.json#${generation}\n`
    );
    expect(dry.out).toContain("W1 manifest check ok");
    expect(dry.out).toContain("W2 manifest check ok");
    expect(existsSync(path.join(fx.work, "cases", "W3.txt"))).toBe(false);
    expect(created(fx)).toEqual([]);

    const live = await run(
      [tool("launch-final.sh"), COMMIT, held, "--label", "t1", "--worlds", "W1,W2"],
      environment(fx)
    );
    expect({ code: live.code, err: live.err }).toEqual({ code: 0, err: "" });
    const jobs = created(fx);
    expect(jobs.map(({ env }) => [env.FW_WORLD, env.FW_MODEL, env.FW_SMOKE, env.FW_CASES])).toEqual(
      [
        ["retro-defect", "standin", "1", "in/held/W1/W1-01-A.json"],
        ["merge-defect", "standin", "1", "in/held/W2/W2-01-R2.json"],
      ]
    );
    for (const { env, labels } of jobs) {
      expect(env).not.toHaveProperty("SKILL_SCENARIOS_GATEWAY_URL");
      expect(labels).not.toHaveProperty("example.com/gateway-access");
    }
    const batch = lines(path.join(fx.work, `smoke-${COMMIT.slice(0, 12)}-t1.tsv`));
    expect(batch.slice(1).map((line) => line.split("\t").slice(0, 2))).toEqual(
      jobs.map(({ env, name }) => [`${env.FW_SCENARIO}:head:${env.FW_WORLD}`, name])
    );
  });

  const SMOKE_KEY = `20261211t000000z-${COMMIT.slice(0, 12)}-forward-only-head-retro-defect-cases1-standin-smoke-abc123`;

  /** One smoke Job's store and log: a pack with every stage's evidence and its smoke.json, with
   * `change` over the smoke.json's fields. */
  function smoke(fx: Fixture, job: string, key: string, running = false, change: object = {}) {
    const runDir = path.join(fx.root, "pack", job, RUN);
    mkdirSync(runDir, { recursive: true });
    const artifact = {
      outcome: "unscored-smoke",
      run: RUN,
      case: "W1-01-A",
      status: "complete",
      stages: {
        world: true,
        seed: true,
        walk: true,
        ready: true,
        firstTurn: true,
        end: true,
        score: true,
      },
      diagnostics: { row: { pass: true, noticed: true }, clauses: [{ id: "a", pass: true }] },
      ...change,
    };
    writeFileSync(path.join(runDir, "smoke.json"), JSON.stringify(artifact));
    writeFileSync(
      path.join(runDir, "record.json"),
      JSON.stringify({ steps: ["implementer", "reviewer"], phase: "retro" })
    );
    writeFileSync(path.join(runDir, "ready.json"), "{}");
    writeFileSync(
      path.join(runDir, "model-standin.jsonl"),
      `${JSON.stringify({ at: "2026-12-11T00:01:00Z", answered: "standin" })}\n`
    );
    writeFileSync(path.join(runDir, "out.txt"), "exit=bound\n");
    writeFileSync(path.join(runDir, "built-from"), "model standin/standin-model\n");
    const packFile = path.join(fx.root, "pack", job, `${RUN}.tar.gz`);
    const tar = Bun.spawnSync([REAL.tar, "-czf", packFile, "-C", path.dirname(runDir), RUN]);
    expect(tar.exitCode).toBe(0);
    const pack = new Uint8Array(readFileSync(packFile));
    const stored = new TextEncoder().encode(JSON.stringify({ ...artifact, pack: sha256(pack) }));
    service.put(`${STORE}${key}/smoke/${RUN}.tar.gz`, pack);
    service.put(`${STORE}${key}/smoke/${RUN}.smoke.json`, stored);
    service.logs.set(job, [
      {
        pod: `${job}-p0`,
        lines: [
          `stored smoke/${RUN}.tar.gz sha256 ${sha256(pack)}`,
          `stored smoke/${RUN}.smoke.json sha256 ${sha256(stored)}`,
          "scored-job: the model: the model stand-in (model-standin.ts)",
          "job: end: exit 0, wall 30 s",
        ],
      },
    ]);
    const jobs = path.join(fx.state, "jobs");
    mkdirSync(jobs, { recursive: true });
    const conditions = running
      ? []
      : [{ type: "Complete", status: "True", lastTransitionTime: "2026-12-10T00:00:00Z" }];
    writeFileSync(
      path.join(jobs, `${job}.json`),
      JSON.stringify({ kind: "Job", metadata: { name: job }, status: { conditions } })
    );
    return { stored };
  }

  // Catches: a smoke collected without all seven stages, a running Job collected as ended, and a
  // stored object of the wrong hash collected unnamed.
  test("collect-final.sh collects each ended smoke through its seven stages, leaves a running one pending, and names an object of the wrong hash", async () => {
    const fx = fixture();
    smoke(fx, "legion-forward-only-smk01", SMOKE_KEY);
    smoke(fx, "legion-forward-only-smk02", SMOKE_KEY.replace("abc123", "def456"), true);
    const batch = path.join(fx.work, "smoke-t1.tsv");
    writeFileSync(
      batch,
      `cell\tjob\tkey\nforward-only:head:retro-defect\tlegion-forward-only-smk01\t${SMOKE_KEY}\nforward-only:head:retro-defect\tlegion-forward-only-smk02\t${SMOKE_KEY.replace("abc123", "def456")}\n`
    );
    const pending = await run([tool("collect-final.sh"), batch], environment(fx));
    expect({ code: pending.code, err: pending.err }).toEqual({ code: 3, err: "" });
    expect(pending.out).toContain(
      "legion-forward-only-smk01: collected: 1 pod log(s), 2 store objects, 2 matched, 0 faults, 1 stored runs"
    );
    expect(pending.out).toContain("legion-forward-only-smk02: running");
    const report = readFileSync(path.join(fx.work, "collect", "smoke-t1", "report.md"), "utf8");
    expect(report).toContain(
      "stages world=True, seed=True, walk=True, ready=True, firstTurn=True, end=True, score=True"
    );
    // runs: stored / walk / ready / first turn / end / collected / scored / smoke-complete
    expect(report).toContain("| 1 / 1 / 1 / 1 / 1 / 1 / 0 / 1 |");
    const deletes = kubectlCalls(fx).filter(({ argv }) => argv[2] === "delete");
    expect(deletes.map(({ argv, kubeconfig }) => [argv[3], kubeconfig])).toEqual([
      ["job/legion-forward-only-smk01", fx.manager],
    ]);

    const wrong = fixture();
    const { stored } = smoke(wrong, "legion-forward-only-smk03", SMOKE_KEY);
    const tampered = new TextEncoder().encode(JSON.stringify({ tampered: true }));
    service.put(`${STORE}${SMOKE_KEY}/smoke/${RUN}.smoke.json`, tampered);
    const wrongBatch = path.join(wrong.work, "smoke-t2.tsv");
    writeFileSync(
      wrongBatch,
      `cell\tjob\tkey\nforward-only:head:retro-defect\tlegion-forward-only-smk03\t${SMOKE_KEY}\n`
    );
    const faulted = await run([tool("collect-final.sh"), wrongBatch], environment(wrong));
    expect(faulted.code).toBe(1);
    expect(faulted.out).toContain(
      `FAULT legion-forward-only-smk03: smoke/${RUN}.smoke.json is ${sha256(tampered)}, and the Job's log stored ${sha256(stored)}: the object is not the one the Job stored`
    );
  });

  /** Repack a valid smoke with a different compression, still named .tar.gz: the collector detects
   * the format, not the name. Decoder absence is a prerequisite failure. */
  function compressedSmoke(fx: Fixture, compression: keyof typeof DECODERS | "plain") {
    const job = "legion-forward-only-codec";
    const { stored } = smoke(fx, job, SMOKE_KEY);
    const packFile = path.join(fx.root, "pack", job, `${RUN}.tar.gz`);
    if (compression !== "plain") {
      const decoder = DECODERS[compression];
      if (!decoder) throw new Error(`the compressed-pack proof needs ${compression} on PATH`);
      symlinkSync(decoder, path.join(fx.bin, compression));
    }
    const flag = { plain: "", gzip: "-z", bzip2: "-j", xz: "-J" }[compression];
    const packed = Bun.spawnSync(
      [REAL.tar, "-c", ...(flag ? [flag] : []), "-f", packFile, "-C", path.dirname(packFile), RUN],
      { env: environment(fx) }
    );
    expect({ code: packed.exitCode, err: packed.stderr.toString() }).toEqual({ code: 0, err: "" });
    const pack = readFileSync(packFile);
    const artifact = JSON.parse(new TextDecoder().decode(stored));
    const row = JSON.stringify({ ...artifact, pack: sha256(pack) });
    service.put(`${STORE}${SMOKE_KEY}/smoke/${RUN}.tar.gz`, pack);
    service.put(`${STORE}${SMOKE_KEY}/smoke/${RUN}.smoke.json`, row);
    service.logs.set(job, [
      {
        pod: `${job}-p0`,
        lines: [
          `stored smoke/${RUN}.tar.gz sha256 ${sha256(pack)}`,
          `stored smoke/${RUN}.smoke.json sha256 ${sha256(row)}`,
          "job: end: exit 0, wall 30 s",
        ],
      },
    ]);
    const batch = path.join(fx.work, "smoke-codec.tsv");
    writeFileSync(batch, `cell\tjob\tkey\nforward-only:head:retro-defect\t${job}\t${SMOKE_KEY}\n`);
    return {
      args: [
        process.execPath,
        tool("collect-final.ts"),
        batch,
        path.join(fx.state, "jobs", `${job}.json`),
      ],
      job,
      artifact,
    };
  }

  // Catches: a port that reads gzip alone, or relies on the filename to choose its decoder.
  test.each(["plain", "gzip", "bzip2", "xz"] as const)(
    "collect-final.ts auto-detects a %s pack still named .tar.gz",
    async (compression) => {
      const fx = fixture();
      const { args } = compressedSmoke(fx, compression);
      const result = await run(args, environment(fx));
      expect({ code: result.code, err: result.err }).toEqual({ code: 0, err: "" });
      expect(result.out).toContain("2 store objects, 2 matched, 0 faults, 1 stored runs");
    }
  );

  // Catches: a missing decompressor reported as a malformed pack, or partial tar output admitted.
  test.each(["bzip2", "xz"] as const)(
    "collect-final.ts names a missing %s decoder as a pack fault",
    async (compression) => {
      const fx = fixture();
      const { args, job } = compressedSmoke(fx, compression);
      const bin = path.join(fx.root, "tar-only");
      mkdirSync(bin);
      symlinkSync(REAL.tar, path.join(bin, "tar"));
      const result = await run(args, environment(fx, { PATH: bin }));
      expect({ code: result.code, err: result.err }).toEqual({ code: 1, err: "" });
      expect(result.out).toContain(`FAULT ${job}: smoke/${RUN}:`);
      expect(result.out).toContain(`${compression}: Cannot exec`);
      expect(result.out).toContain("No such file or directory");
      expect(result.out).toContain("0 stored runs");
    }
  );

  // Catches: malformed archive bytes read as a successful empty pack, or blamed on a decoder.
  test("collect-final.ts faults a malformed pack separately from a missing decoder", async () => {
    const fx = fixture();
    const { args, job, artifact } = compressedSmoke(fx, "plain");
    const pack = Buffer.from("not an archive");
    const row = JSON.stringify({ ...artifact, pack: sha256(pack) });
    service.put(`${STORE}${SMOKE_KEY}/smoke/${RUN}.tar.gz`, pack);
    service.put(`${STORE}${SMOKE_KEY}/smoke/${RUN}.smoke.json`, row);
    service.logs.set(job, [
      {
        pod: `${job}-p0`,
        lines: [
          `stored smoke/${RUN}.tar.gz sha256 ${sha256(pack)}`,
          `stored smoke/${RUN}.smoke.json sha256 ${sha256(row)}`,
          "job: end: exit 0, wall 30 s",
        ],
      },
    ]);
    const result = await run(args, environment(fx));
    expect({ code: result.code, err: result.err }).toEqual({ code: 1, err: "" });
    expect(result.out).toContain(`FAULT ${job}: smoke/${RUN}:`);
    expect(result.out).toContain("0 stored runs");
    expect(result.out).not.toContain("Cannot exec");
  });

  // ---- collect-final.ts and forward-logs.ts: names made into paths, faults, token requests ----

  /** collect-final.ts as collect-final.sh runs it, over `batch` and the manager's answer `jobs`. */
  const collectFinal = (batch: string, jobs: string) => [
    process.execPath,
    tool("collect-final.ts"),
    batch,
    jobs,
  ];
  /** forward-logs.ts as forward-collect.sh runs it: the pod logs of `job` into `dir`. */
  const forwardLogs = (job: string, dir: string) => [
    process.execPath,
    tool("forward-logs.ts"),
    job,
    dir,
    "fixture-ns",
    "fixture-project",
  ];
  /** The report.md collect-final.ts wrote for the batch `name`. */
  const reportOf = (fx: Fixture, name: string) =>
    readFileSync(path.join(fx.work, "collect", name, "report.md"), "utf8");

  /** The manager's answer for `jobs`, each ended Complete, as collect-final.sh hands it on. */
  function endedJobs(fx: Fixture, ...jobs: string[]): string {
    const file = path.join(fx.root, "jobs.json");
    const ended = { type: "Complete", status: "True", lastTransitionTime: "2026-12-10T00:00:00Z" };
    const items = jobs.map((name) => ({ metadata: { name }, status: { conditions: [ended] } }));
    writeFileSync(file, JSON.stringify({ kind: "List", items }));
    return file;
  }

  /** A batch file `<name>.tsv` beside the work directory: a forward-only head row of each Job. */
  function smokeBatch(fx: Fixture, name: string, rows: [job: string, key: string][]): string {
    const file = path.join(fx.root, `${name}.tsv`);
    const body = rows.map(([job, key]) => `forward-only:head:retro-defect\t${job}\t${key}\n`);
    writeFileSync(file, `cell\tjob\tkey\n${body.join("")}`);
    return file;
  }

  /** Replace the last line of `job`'s log, its `job: end:` line, with `end`. */
  function smokeEnd(job: string, ...end: string[]) {
    const log = service.logs.get(job)?.[0];
    if (!log) throw new Error(`the stand-in holds no log of ${job}`);
    log.lines = [...log.lines.slice(0, -1), ...end];
  }

  /** Every file under `dir`, by its path from there, in order. */
  function filesUnder(dir: string): string[] {
    const entries = readdirSync(dir, { recursive: true }) as string[];
    return entries.filter((file) => statSync(path.join(dir, file)).isFile()).sort();
  }

  const SEGMENT_RULE = "which is not one path segment of [A-Za-z0-9_.-] other than . and ..";

  // Catches: a Job name, store key or pod name made into a path unchecked: an empty key or one
  // holding `..` that deletes outside the store (collect-final.ts, or forward-collect.sh's rm -rf),
  // or a Job's record or a pod's log written outside its directory.
  test.each([
    ["an empty name", ""],
    ["'.'", "."],
    ["'..'", ".."],
    ["a name holding '/'", "20261211t000000z/../../outside"],
    ["a name holding a character outside [A-Za-z0-9_.-]", "20261211t000000z-key*"],
  ] as const)(
    "collect-final.ts, forward-collect.sh and forward-logs.ts refuse %s as a Job name, a store key or a pod name before any delete, read or write for it",
    async (_shape, name) => {
      const fx = fixture();
      const keyJob = "legion-forward-only-seg01";
      const podJob = "legion-forward-only-seg02";
      const jobs = endedJobs(fx, keyJob, podJob);
      service.logs.set(keyJob, [{ pod: `${keyJob}-p0`, lines: ["job: end: exit 0, wall 1 s"] }]);
      service.logs.set(podJob, [{ pod: name, lines: ["job: end: exit 0, wall 1 s"] }]);
      // What a bad key reaches: the store itself (empty, `.`), the work directory (`..`), the
      // directory beside the store that the key holding `/` names, and the work directory's parent.
      mkdirSync(path.join(fx.work, "store"));
      writeFileSync(path.join(fx.work, "store", "planted"), "another key's store\n");
      mkdirSync(path.join(fx.work, "outside"));
      writeFileSync(path.join(fx.work, "outside", "planted"), "beside the store\n");
      const beside = path.join(fx.root, "planted");
      writeFileSync(beside, "beside the work directory\n");
      const cloud = path.join(fx.work, "cloud");
      mkdirSync(cloud);
      const tree = readdirSync(fx.work, { recursive: true });
      const files = filesUnder(fx.work);

      // collect-final.ts: one row with the name as its store key, one with it as its Job.
      const namesBatch = smokeBatch(fx, "segment-names", [
        [keyJob, name],
        [name, KEY],
      ]);
      const names = await run(collectFinal(namesBatch, jobs), environment(fx));
      expect(names.code).toBe(2);
      expect(names.err).toContain(`names the store key '${name}', ${SEGMENT_RULE}`);
      expect(names.err).toContain(`names the Job '${name}', ${SEGMENT_RULE}`);
      expect(service.requests).toEqual([]);
      expect(readdirSync(fx.work, { recursive: true })).toEqual(tree);

      // forward-collect.sh, whose download deletes store/<key> with rm -rf.
      const forwardBatch = smokeBatch(fx, "segment-forward", [[keyJob, name]]);
      const forward = await run([tool("forward-collect.sh"), forwardBatch], environment(fx));
      expect(forward.code).toBe(2);
      expect(forward.err).toContain(`names the store key '${name}', ${SEGMENT_RULE}`);
      expect(outsideCalls(fx)).toEqual([]);
      expect(readdirSync(fx.work, { recursive: true })).toEqual(tree);
      expect(readFileSync(beside, "utf8")).toBe("beside the work directory\n");

      const logs = await run(forwardLogs(podJob, cloud), environment(fx));
      expect(logs.code).toBe(1);
      expect(logs.err).toContain(`Cloud Logging names the pod '${name}', ${SEGMENT_RULE}`);
      expect(readdirSync(fx.work, { recursive: true })).toEqual(tree);

      const podBatch = smokeBatch(fx, "segment-pod", [[podJob, KEY]]);
      const pod = await run(collectFinal(podBatch, jobs), environment(fx));
      expect(pod.code).toBe(1);
      expect(pod.err).toContain(`Cloud Logging names the pod '${name}', ${SEGMENT_RULE}`);
      expect(filesUnder(fx.work)).toEqual(files);
      expect(readFileSync(beside, "utf8")).toBe("beside the work directory\n");
    }
  );

  // Catches: a store key job.sh printed as `..` written to the batch file, whose collection then
  // deletes store/.. with rm -rf.
  test("run-cell.sh refuses a store key from job.sh that is not one path segment before it writes the batch file", async () => {
    const fx = fixture();
    cellWorld(fx);
    // The tooling directory, with a job.sh stand-in that prints the key `..` for the cell's half.
    const tooling = path.join(fx.root, "tooling");
    mkdirSync(tooling);
    for (const file of readdirSync(HERE)) {
      if (file !== "job.sh") symlinkSync(path.join(HERE, file), path.join(tooling, file));
    }
    writeExecutable(
      path.join(tooling, "job.sh"),
      `#!/usr/bin/env bash\necho "job legion-forward-only-dots1"\necho "store ${STORE}../"\n`
    );
    const args = [COMMIT, "forward-only", "ctl-forward-only", "W1", "retro-defect"];
    const cell = await run([path.join(tooling, "run-cell.sh"), ...args], environment(fx));
    expect(cell.code).toBe(2);
    expect(cell.err).toContain(
      `job.sh's store line for the claude half names the key '..', ${SEGMENT_RULE}`
    );
    expect(readdirSync(fx.work).filter((file) => /^(batch|collect)-/.test(file))).toEqual([]);
  });

  // Catches: a `job: memory:` line with no peak that ends the pass with no report.md.
  test("collect-final.ts records a `job: memory:` line with no peak as a fault of its Job and still writes the report", async () => {
    const fx = fixture();
    const job = "legion-forward-only-mem01";
    smoke(fx, job, SMOKE_KEY);
    smokeEnd(job, "job: memory: peak unknown, limit 3072 MiB", "job: end: exit 0, wall 30 s");
    const batch = smokeBatch(fx, "smoke-memory", [[job, SMOKE_KEY]]);
    const result = await run(collectFinal(batch, endedJobs(fx, job)), environment(fx));
    const fault = "its `job: memory:` line has no `peak <n> MiB`";
    expect({ code: result.code, err: result.err }).toEqual({ code: 1, err: "" });
    expect(result.out).toContain(`FAULT ${job}: ${fault}`);
    const report = reportOf(fx, "smoke-memory");
    expect(report).toContain(`| ${job} | Complete | exit 0, wall 30 s | ? |`);
    expect(report).toContain(`  - FAULT ${fault}`);
  });

  // Catches: a rig-error smoke whose stages are no JSON object ending the pass with no report.md.
  test("collect-final.ts records a rig-error smoke whose stages are no JSON object as a fault of its Job and still writes the report", async () => {
    const fx = fixture();
    const job = "legion-forward-only-stg01";
    smoke(fx, job, SMOKE_KEY, false, {
      status: "rig-error",
      stages: ["world", "seed"],
      error: "the walk stopped",
    });
    const batch = smokeBatch(fx, "smoke-stages", [[job, SMOKE_KEY]]);
    const result = await run(collectFinal(batch, endedJobs(fx, job)), environment(fx));
    expect({ code: result.code, err: result.err }).toEqual({ code: 1, err: "" });
    expect(result.out).toContain(`FAULT ${job}: smoke/${RUN}: smoke stages is no JSON object`);
    expect(result.out).toContain(`FAULT ${job}: ${RUN}: smoke rig failure: the walk stopped`);
    const report = reportOf(fx, "smoke-stages");
    expect(report).toContain(
      "unscored-smoke, rig-error, diagnostic pass True, 1 pass, 0 fail of 1, stages no JSON object"
    );
    expect(report).toContain(`  - FAULT smoke/${RUN}: smoke stages is no JSON object`);
  });

  // Catches: a job end column that drops the first character after `job: end:` when no space
  // follows it, or keeps the spaces that do.
  test("collect-final.ts reports the whole text after `job: end:` as the Job's end, leading spaces trimmed", async () => {
    const fx = fixture();
    const tight = "legion-forward-only-end01";
    const spaced = "legion-forward-only-end02";
    const spacedKey = SMOKE_KEY.replace("abc123", "def456");
    smoke(fx, tight, SMOKE_KEY);
    smoke(fx, spaced, spacedKey);
    smokeEnd(tight, "job: end:exit 0, wall 30 s");
    smokeEnd(spaced, "job: end:   exit 0, wall 31 s");
    const batch = smokeBatch(fx, "smoke-end", [
      [tight, SMOKE_KEY],
      [spaced, spacedKey],
    ]);
    const result = await run(collectFinal(batch, endedJobs(fx, tight, spaced)), environment(fx));
    expect({ code: result.code, err: result.err }).toEqual({ code: 0, err: "" });
    const report = reportOf(fx, "smoke-end");
    expect(report).toContain(`| ${tight} | Complete | exit 0, wall 30 s |`);
    expect(report).toContain(`| ${spaced} | Complete | exit 0, wall 31 s |`);
  });

  // Catches: a token request the metadata server failed, reported as Cloud Logging's or the store
  // list's answer, or as an error that names no server.
  test("collect-final.ts and forward-logs.ts name the metadata server when a token request fails", async () => {
    const fx = fixture();
    const job = "legion-forward-only-tok01";
    smoke(fx, job, SMOKE_KEY);
    const batch = smokeBatch(fx, "smoke-token", [[job, SMOKE_KEY]]);
    const collect = collectFinal(batch, endedJobs(fx, job));

    service.failToken(1, 503);
    const logging = await run(collect, environment(fx));
    expect({ code: logging.code, err: logging.err }).toEqual({ code: 3, err: "" });
    expect(logging.out).toContain(
      `${job}: ended; the metadata server answered 503 to the token request for Cloud Logging; the next call tries again`
    );

    service.failToken(2, 503);
    const list = await run(collect, environment(fx));
    expect({ code: list.code, err: list.err }).toEqual({ code: 3, err: "" });
    expect(list.out).toContain(
      `${job}: the metadata server answered 503 to the token request for the list of its store; the next call tries again`
    );

    service.failToken(3, 503);
    const get = await run(collect, environment(fx));
    expect(get.code).toBe(1);
    expect(get.out).toContain(
      `FAULT ${job}: the metadata server answered HTTP 503 to the token request for the get of out/runs/${SMOKE_KEY}/smoke/${RUN}.smoke.json`
    );

    const cloud = path.join(fx.root, "cloud");
    mkdirSync(cloud);
    service.failToken(1, "no JSON");
    const logs = await run(forwardLogs(job, cloud), environment(fx));
    expect(logs.code).toBe(1);
    expect(logs.err).toContain("forward-collect.sh: the metadata server's token request failed: ");
  });

  // ---- stage-world.sh, submit-hold.sh, held-cases.ts and live-check.sh ----

  const stage = (fx: Fixture, ...args: string[]) =>
    run([tool("stage-world.sh"), ...args], environment(fx));
  const heldRows = (fx: Fixture) => jsonLines(path.join(fx.work, "held.jsonl"), HeldRow);

  // Catches: a stage that uploads the bundle itself, deletes a hold before replacing it, loses the
  // staged generation, leaves its upload behind or skips the held list's publication.
  test("stage-world.sh stages each case through the rebuild tool and holds it by a conditional rewrite, replacing only the recorded generation", async () => {
    const fx = fixture();
    sources(fx, "W2", { "W2-01-R2": "demo", "W2-02-R1": "acme" });
    const first = await stage(fx, "stage", "W2");
    expect({ code: first.code, err: first.err }).toEqual({ code: 0, err: "" });
    expect(first.out).toContain("stage W2: 2 held, 0 not held");
    expect([...service.objects.keys()].sort()).toEqual([
      `${BUCKET}/in/held/W2/W2-01-R2.json`,
      `${BUCKET}/in/held/W2/W2-02-R1.json`,
    ]);
    const [one, two] = heldRows(fx);
    const source = sha256(readFileSync(path.join(fx.work, "sources", "W2", "W2-01-R2.json")));
    expect(one).toMatchObject({
      case: "W2-01-R2",
      source: { sha256: source },
      replaced: null,
      held: { generation: service.at(`${HELD}W2/W2-01-R2.json`).generation },
    });
    expect(two?.case).toBe("W2-02-R1");
    expect(
      service.requests
        .filter((r) => r.includes("/rewriteTo/"))
        .every((r) => r.includes("ifGenerationMatch=0&ifSourceGenerationMatch="))
    ).toBe(true);
    expect(
      service.requests.some((r) => r.startsWith("DELETE /storage/v1/b/fixture-bucket/o/in%2Fheld"))
    ).toBe(false);
    // The session store's inputs for each case: its own project's database and a fresh traded token.
    const inputsSeen = jsonLines(path.join(fx.state, "rebuild.jsonl"), RebuildInput);
    expect(inputsSeen.map(({ service: file }) => /dbname=(\S+)/.exec(file)?.[1])).toEqual([
      "sessions_demo",
      "sessions_acme",
    ]);
    expect(inputsSeen[0]?.service).toBe(
      "[rebuild]\nhost=sessions.fixture.invalid\nport=6543\ndbname=sessions_demo\nuser=reader@fixture-project.iam\nsslmode=require\n"
    );
    expect(inputsSeen.map(({ passMode, passSha256 }) => [passMode, passSha256])).toEqual([
      ["600", sha256(`*:*:*:*:${DB_TOKEN}\n`)],
      ["600", sha256(`*:*:*:*:${DB_TOKEN}\n`)],
    ]);
    expect(lines(path.join(fx.state, "dispatch.log"))).toHaveLength(2);
    expect(readFileSync(path.join(fx.state, "published.jsonl"), "utf8")).toBe(
      readFileSync(path.join(fx.work, "held.jsonl"), "utf8")
    );

    const before = service.at(`${HELD}W2/W2-01-R2.json`);
    const untouched = service.at(`${HELD}W2/W2-02-R1.json`).generation;
    const again = await stage(fx, "stage", "W2", "W2-01-R2");
    expect({ code: again.code, err: again.err }).toEqual({ code: 0, err: "" });
    expect(again.out).toContain(`replaces only the held list's generation ${before.generation}`);
    const after = service.at(`${HELD}W2/W2-01-R2.json`);
    expect(after.generation).not.toBe(before.generation);
    expect(md5(after.bytes)).toBe(md5(before.bytes));
    expect(service.at(`${HELD}W2/W2-02-R1.json`).generation).toBe(untouched);
    expect(heldRows(fx).at(-1)).toMatchObject({
      case: "W2-01-R2",
      replaced: before.generation,
      source: { sha256: source },
    });
    expect(
      service.requests.some((r) =>
        r.includes(`ifGenerationMatch=${before.generation}&ifSourceGenerationMatch=`)
      )
    ).toBe(true);

    const check = await run(
      [tool("live-check.sh"), path.join(fx.work, "held.jsonl")],
      environment(fx)
    );
    expect({ code: check.code, err: check.err }).toEqual({ code: 0, err: "" });
    expect(check.out).toContain("2 held URIs");
    expect(check.out).toContain(": 0 differ;");
    expectNoSecretIn(fx);
  });

  // Catches: a restage that deletes or overwrites a hold another writer replaced since the held
  // list recorded it.
  test("stage-world.sh refuses to replace a hold whose generation is not the one its held list records, and leaves it as it is", async () => {
    const fx = fixture();
    sources(fx, "W2", { "W2-01-R2": "demo" });
    expect((await stage(fx, "stage", "W2")).code).toBe(0);
    const theirs = service.put(`${HELD}W2/W2-01-R2.json`, "another writer's bundle\n");
    const rows = heldRows(fx).length;
    const again = await stage(fx, "stage", "W2");
    expect(again.code).toBe(1);
    expect(again.out).toContain("submit-hold: the held name");
    expect(again.out).toContain("another writer replaced it; nothing was replaced");
    expect(service.at(`${HELD}W2/W2-01-R2.json`)).toEqual(theirs);
    expect(heldRows(fx)).toHaveLength(rows);
    const check = await run(
      [tool("live-check.sh"), path.join(fx.work, "held.jsonl")],
      environment(fx)
    );
    expect(check.code).toBe(1);
    expect(check.out).toContain(`DIFFERS W2 W2-01-R2 ${HELD}W2/W2-01-R2.json`);
  });

  // Catches: a held list whose Dispatch copy failed and staging that went on as if it had not.
  test("stage-world.sh stops when the held list cannot be published", async () => {
    const fx = fixture();
    sources(fx, "W2", { "W2-01-R2": "demo", "W2-02-R1": "acme" });
    writeFileSync(path.join(fx.state, "dispatch-fails"), "");
    const result = await stage(fx, "stage", "W2");
    expect(result.code).toBe(2);
    expect(result.err).toContain(
      "the publication of the held list to Dispatch failed after case W2-01-R2"
    );
    expect(lines(path.join(fx.state, "rebuild.jsonl"))).toHaveLength(1);
  });

  // Catches: a release that drops a failed delete, reads one page of the prefix, or records no
  // observation of the prefix after it.
  test("stage-world.sh release deletes every page's holds at their listed generation, records each success and the prefix after it, and fails on a delete that failed", async () => {
    const fx = fixture();
    hold(fx, "W3", ["W3-01-A", "W3-02-B", "W3-03-C"]);
    service.failDelete.add("in/held/W3/W3-02-B.json");
    const failed = await stage(fx, "release", "W3");
    expect(failed.code).toBe(1);
    expect(failed.out).toContain(`release W3: the delete of ${HELD}W3/W3-02-B.json at generation`);
    expect(failed.out).toContain(`release W3: ${HELD}W3/ lists 1 objects at`);
    expect(service.requests.some((r) => r.includes("pageToken=2"))).toBe(true);
    const released = heldRows(fx).filter((row) => row.released !== undefined);
    expect(released.map((row) => row.released)).toEqual([
      `${HELD}W3/W3-01-A.json`,
      `${HELD}W3/W3-03-C.json`,
    ]);
    expect(heldRows(fx).at(-1)).toMatchObject({ listed: 1 });
    const index = await run(
      [process.execPath, tool("held-cases.ts"), path.join(fx.work, "held.jsonl")],
      environment(fx)
    );
    expect(
      index.out
        .split("\n")
        .filter(Boolean)
        .map((line) => line.split("\t")[1])
    ).toEqual(["W3-02-B"]);

    service.failDelete.clear();
    const emptied = await stage(fx, "release", "W3");
    expect({ code: emptied.code, err: emptied.err }).toEqual({ code: 0, err: "" });
    expect(emptied.out).toContain(`release W3: ${HELD}W3/ lists 0 objects at`);
    expect(heldRows(fx).at(-1)).toMatchObject({ listed: 0 });
    expect(readFileSync(path.join(fx.state, "published.jsonl"), "utf8")).toBe(
      readFileSync(path.join(fx.work, "held.jsonl"), "utf8")
    );
  });

  // ---- count-control-baseline.sh and count-control-fault-relay.sh ----

  /** A checkout of the count's driver and classifier, and its control commits, each a commit above
   * the base: `relay` the relay fault alone, `wide` the relay fault and another file, `retro` another
   * fault of the classifier. The PATH holds nats-server's and bun's stand-ins. */
  function countCheckout(fx: Fixture) {
    const repo = path.join(fx.root, "checkout");
    writeExecutable(path.join(repo, "scripts", "e2e", "forward-count-control.sh"), COUNT_DRIVER);
    mkdirSync(path.join(repo, path.dirname(CLASSIFIER)), { recursive: true });
    writeFileSync(path.join(repo, CLASSIFIER), "// the classifier\n");
    writeFileSync(path.join(repo, "README.md"), "a checkout\n");
    rmSync(path.join(fx.bin, "bun"));
    writeExecutable(
      path.join(fx.bin, "bun"),
      '#!/usr/bin/env bash\necho "bun $*" >>"$TOOL_STANDIN/bun.log"\n'
    );
    writeFileSync(path.join(fx.bin, "nats-server.ts"), NATS_SERVER);
    writeExecutable(
      path.join(fx.bin, "nats-server"),
      `#!/usr/bin/env bash\nexec "${process.execPath}" "${path.join(fx.bin, "nats-server.ts")}" "$@"\n`
    );
    const git = fixtureGit(fx, repo);
    git("init", "-q", "-b", "main");
    git("commit", "-q", "--allow-empty", "-m", "the commit before the base");
    git("add", "-A");
    git("commit", "-qm", "base");
    const base = git("rev-parse", "HEAD");
    const control = (branch: string, files: Record<string, string>) => {
      git("checkout", "-q", "-b", branch, base);
      for (const [file, text] of Object.entries(files)) writeFileSync(path.join(repo, file), text);
      git("commit", "-qam", `control: ${branch}`);
      git("checkout", "-q", "main");
    };
    control("relay", { [CLASSIFIER]: "// the classifier\n// TAKES_DELIVERY\n" });
    control("wide", {
      [CLASSIFIER]: "// the classifier\n// TAKES_DELIVERY\n",
      "README.md": "a changed checkout\n",
    });
    control("retro", { [CLASSIFIER]: "// the classifier\n// DROPS_RETRO\n" });
    return {
      repo,
      base,
      checkout: (branch: string) => git("checkout", "-q", branch),
      head: () => git("rev-parse", "HEAD"),
    };
  }
  const countEnv = (fx: Fixture, commit: string) =>
    environment(fx, {
      SKILL_SCENARIOS_WORK: path.join(fx.root, "scenarios-work"),
      FW_COMMIT: commit,
    });

  // Catches: a baseline that keeps none of the driver's named lines, runs a patched checkout, or
  // passes when the driver fails.
  test("count-control-baseline.sh keeps each line the count driver named, checked against the count's summaries", async () => {
    const fx = fixture();
    const { repo, base, checkout, head: headOf } = countCheckout(fx);
    const result = await run(["bash", tool("count-control-baseline.sh")], countEnv(fx, base), repo);
    expect({ code: result.code, err: result.err }).toEqual({ code: 0, err: "" });
    const named = result.out.split("\n").filter((line) => line.startsWith("named "));
    expect(named).toEqual([
      "named ACME: ACME-1 against-R23",
      "named ACME: ACME-2 exempt:ci",
      "named ACME: ACME-3 against-R23",
      "named ACME: against R23: 2",
      "named ACME: verdict: fail",
      "named DECOY: DECOY-1 against-R23",
      "named DECOY: DECOY-2 against-R23",
      "named DECOY: DECOY-3 mixed",
      "named DECOY: DECOY-4 pending",
      "named DECOY: DECOY-5 pending",
      "named DECOY: against R23: 2",
      "named DECOY: pending: 2",
      "named DECOY: verdict: fail",
      "named CLEAR: verdict: pass",
      "named CLEAR: last steps passed: 1",
    ]);
    expect(result.out).toContain("summary-DECOY.txt: DECOY-5 pending");
    expect(lines(path.join(fx.state, "bun.log"))).toEqual(["bun install --frozen-lockfile"]);

    checkout("relay");
    const patched = await run(
      ["bash", tool("count-control-baseline.sh")],
      countEnv(fx, base),
      repo
    );
    expect(patched.code).toBe(2);
    expect(patched.err).toContain(
      `not at the Job's commit ${base}: a baseline runs no control patch`
    );
    expect(lines(path.join(fx.state, "driver.log"))).toHaveLength(1);

    // A base whose count lost a line: the driver fails, and the lost line is named by no one.
    checkout("retro");
    const failing = await run(
      ["bash", tool("count-control-baseline.sh")],
      countEnv(fx, headOf()),
      repo
    );
    expect(failing.code).toBe(1);
    expect(failing.out).toContain("count-control-baseline: the driver exited 1");
    expect(failing.out).toContain(
      "count-control-baseline: the driver printed no pass with no control"
    );
    expect(failing.out).not.toContain("named ACME: ACME-3 against-R23");
  });

  // Catches: a fault control that applies more than its fault, or accepts a different fault's bite.
  test("count-control-fault-relay.sh applies only the relay fault it names", async () => {
    const fx = fixture();
    const { repo, base, checkout } = countCheckout(fx);
    checkout("relay");
    const bit = await run(["bash", tool("count-control-fault-relay.sh")], countEnv(fx, base), repo);
    expect(bit.code).toBe(1);
    expect(bit.out).toContain("count-control-fault-relay: the relay fault bit DECOY-5 alone");
    expect(bit.out).toContain("summary-DECOY.txt: DECOY-5 mixed");

    checkout("wide");
    const wide = await run(
      ["bash", tool("count-control-fault-relay.sh")],
      countEnv(fx, base),
      repo
    );
    expect(wide.code).toBe(2);
    expect(wide.err).toContain(
      `the Job's patch changes README.md ${CLASSIFIER}, not ${CLASSIFIER} alone`
    );

    checkout("retro");
    const retro = await run(
      ["bash", tool("count-control-fault-relay.sh")],
      countEnv(fx, base),
      repo
    );
    expect(retro.code).toBe(3);
    expect(retro.out).toContain(
      "NOT THE RELAY FAULT: the driver found missing [ACME: ACME-3 against-R23;ACME: against R23: 2]"
    );

    checkout("main");
    const none = await run(
      ["bash", tool("count-control-fault-relay.sh")],
      countEnv(fx, base),
      repo
    );
    expect(none.code).toBe(2);
    expect(none.err).toContain("give the relay fault as the Job's patch");
    // The driver ran for the relay fault and the other fault alone.
    expect(lines(path.join(fx.state, "driver.log"))).toHaveLength(2);
  });

  // ---- label-cuts.sh ----

  /** The forward control labels label-cuts.sh compares, each by its name: the label without its
   * `ctl-`, which names the label's manifest, controls/forward-<name>.txt. */
  const CONTROL_NAMES = [
    "main-texts",
    "forward-only",
    "thread",
    "owner",
    "stacked",
    "lane",
    "word-tests",
    "accept-return",
    "retro-closed",
    "merged-task",
    "take-back",
    "return-names",
  ];
  const LABEL_TREE_FUNCTIONS = [
    "fail",
    "label_dir",
    "cmd_label_tree",
    "label_tree_apply",
    "label_tree_text",
  ].map(scriptFunctions(path.join(HERE, "..", "rig.sh")));
  /** rig.sh's label-tree as a checkout holds it, made of rig.sh's own functions: the patch and text
   * files a manifest names come from the planted rig's own directory, so from the checkout or the
   * worktree it runs in, and the manifest is parsed by this checkout's scored-runs-contracts.ts
   * (RIG_SOURCES), whose packages are installed here. Each call is recorded with the directory it
   * ran from. */
  const LABEL_TREE_RIG = String.raw`#!/usr/bin/env bash
set -euo pipefail
rig_files=$(cd "$(dirname -- "$0")" && pwd -P)
root=$(cd "$rig_files/../../../.." && pwd -P)
here=$RIG_SOURCES
work=$(realpath -m -- "$SKILL_SCENARIOS_WORK")
maps=$work/maps
printf '%s %s\n' "$rig_files" "$*" >>"$TOOL_STANDIN/rig.log"
${LABEL_TREE_FUNCTIONS.join("\n")}
[ "$1" = label-tree ] || { echo "the planted rig has no $1" >&2; exit 2; }
shift
cmd_label_tree "$@"
`;

  /** cutsCheckout's repository: its path, its skill-scenarios directory as a real path, its three
   * commits, and git in it. */
  interface CutsCheckout {
    repo: string;
    scenarios: string;
    textHead: string;
    head: string;
    cut: string;
    git: (...args: string[]) => string;
  }

  /**
   * A tool checkout: a repository whose commit TEXT_HEAD holds the manifest of each of the twelve
   * labels, each a `drop` of the label's one sentence of prompts/texts.md, but ctl-lane's, which
   * drops two sentences of skills/ci-checks.md, and ctl-stacked's, which drops one sentence of
   * prompts/texts.md and one of prompts/merger.md; `head`, above it, which adds a first line to each
   * text and changes no manifest; and `cut`, above `head`, whose ctl-lane and ctl-stacked manifests
   * each lack their second line, with the drop text that line named deleted, and which holds no
   * ctl-take-back manifest. It holds scored-job.sh and the planted label-tree rig, and stands at
   * `head`. The bun first on the PATH records an install, and runs every other command as Bun.
   */
  function cutsCheckout(fx: Fixture): CutsCheckout {
    const repo = path.join(fx.root, "tool-checkout");
    const scenarios = path.join(repo, "packages/pi-legion/scripts/skill-scenarios");
    const put = (file: string, text: string) => {
      mkdirSync(path.dirname(path.join(repo, file)), { recursive: true });
      writeFileSync(path.join(repo, file), text);
    };
    const control = (file: string, text: string) =>
      put(path.join(path.relative(repo, scenarios), "controls", file), text);
    mkdirSync(scenarios, { recursive: true });
    copyFileSync(path.join(HERE, "..", "scored-job.sh"), path.join(scenarios, "scored-job.sh"));
    writeExecutable(path.join(scenarios, "rig.sh"), LABEL_TREE_RIG);
    rmSync(path.join(fx.bin, "bun"));
    writeExecutable(
      path.join(fx.bin, "bun"),
      [
        "#!/usr/bin/env bash",
        'if [ "$1 $2" = "install --frozen-lockfile" ]; then',
        '  printf \'%s\\n\' "$PWD" >>"$TOOL_STANDIN/bun-install.log"',
        "  exit 0",
        "fi",
        `exec "${process.execPath}" "$@"`,
        "",
      ].join("\n")
    );
    const sentence = (name: string) => `The ${name} sentence.\n`;
    const texts = CONTROL_NAMES.filter((name) => name !== "lane");
    put("prompts/texts.md", texts.map(sentence).join(""));
    put("prompts/merger.md", `The merger's own sentence.\n${sentence("stacked-merger")}`);
    put(
      "skills/ci-checks.md",
      `${sentence("lane")}A sentence no label takes out.\n${sentence("lane-two")}`
    );
    for (const name of [...CONTROL_NAMES, "stacked-merger", "lane-two"]) {
      control(`drops/${name}.txt`, sentence(name));
    }
    for (const name of texts.filter((each) => each !== "stacked")) {
      control(`forward-${name}.txt`, `drop prompts/texts.md controls/drops/${name}.txt\n`);
    }
    const lane = "drop skills/ci-checks.md controls/drops/lane.txt\n";
    const stacked = "drop prompts/texts.md controls/drops/stacked.txt\n";
    control("forward-lane.txt", `${lane}drop skills/ci-checks.md controls/drops/lane-two.txt\n`);
    control(
      "forward-stacked.txt",
      `${stacked}drop prompts/merger.md controls/drops/stacked-merger.txt\n`
    );
    const git = fixtureGit(fx, repo);
    git("init", "-q", "-b", "main");
    git("add", "-A");
    git("commit", "-qm", "the texts and the manifest of each label");
    const textHead = git("rev-parse", "HEAD");
    for (const file of ["prompts/texts.md", "prompts/merger.md", "skills/ci-checks.md"]) {
      put(file, `A line the head adds above.\n${readFileSync(path.join(repo, file), "utf8")}`);
    }
    git("commit", "-qam", "the head moves each text");
    const head = git("rev-parse", "HEAD");
    git("checkout", "-q", "-b", "cut");
    control("forward-lane.txt", lane);
    control("forward-stacked.txt", stacked);
    for (const file of [
      "drops/lane-two.txt",
      "drops/stacked-merger.txt",
      "forward-take-back.txt",
    ]) {
      rmSync(path.join(scenarios, "controls", file));
    }
    git("add", "-A");
    git("commit", "-qm", "two manifests each lose a line, and one is gone");
    const cut = git("rev-parse", "HEAD");
    git("checkout", "-q", "main");
    return { repo, scenarios: realpathSync(scenarios), textHead, head, cut, git };
  }
  /** A label-cuts.sh run left no worktree of the checkout's repository but the checkout, no
   * scratch directory, and the checkout's files as its commit holds them. */
  function expectNoTreeLeft(fx: Fixture, cuts: CutsCheckout) {
    const worktrees = cuts.git("worktree", "list", "--porcelain").split("\n");
    expect(worktrees.filter((line) => line.startsWith("worktree "))).toEqual([
      `worktree ${realpathSync(cuts.repo)}`,
    ]);
    expect(cuts.git("status", "--porcelain", "--untracked-files=all")).toBe("");
    expect(readdirSync(fx.tmp)).toEqual([]);
  }

  // Catches: a tool cut selected otherwise than scored-job.sh selects it, a recipe built from the
  // tool head's manifest, rig or texts rather than TEXT_HEAD's, a comparison that reads where a
  // line stands, a label of the twelve left out, and a worktree left behind.
  test("label-cuts.sh reads cut same for each of the twelve labels whose manifest at TOOL_HEAD is TEXT_HEAD's, and exits 0", async () => {
    const fx = fixture();
    const cuts = cutsCheckout(fx);
    const result = await run(
      [tool("label-cuts.sh"), "--tool-checkout", cuts.repo, "--text-head", cuts.textHead],
      environment(fx, { RIG_SOURCES: path.join(HERE, "..") })
    );
    expect({ code: result.code, err: result.err }).toEqual({ code: 0, err: "" });
    const files: Record<string, string> = {
      lane: "skills/ci-checks.md",
      stacked: "prompts/merger.md,prompts/texts.md",
    };
    expect(result.out.split("\n").filter((line) => line.startsWith("label "))).toEqual(
      CONTROL_NAMES.map(
        (name) =>
          `label ctl-${name} manifest controls/forward-${name}.txt files ${files[name] ?? "prompts/texts.md"} cut same`
      )
    );
    expect(result.out).toContain("label-cuts: 12 of 12 labels cut the same\n");
    // Each tool cut is scored-job.sh's selection at the head, by the checkout's rig; each recipe
    // cut is TEXT_HEAD's own manifest, by the rig of the one worktree whose packages it installed.
    const calls = lines(path.join(fx.state, "rig.log"));
    expect(calls.filter((call) => !call.includes("-recipe "))).toEqual(
      CONTROL_NAMES.map(
        (name) =>
          `${cuts.scenarios} label-tree ctl-${name} ${cuts.head} ${cuts.scenarios}/controls/forward-${name}.txt`
      )
    );
    const installed = lines(path.join(fx.state, "bun-install.log"));
    expect(installed).toHaveLength(1);
    const text = installed[0] ?? "";
    expect(path.relative(fx.tmp, text)).toMatch(/^label-cuts\.[A-Za-z0-9]{6}\/text$/);
    const textScenarios = path.join(
      realpathSync(fx.tmp),
      path.relative(fx.tmp, text),
      "packages/pi-legion/scripts/skill-scenarios"
    );
    expect(calls.filter((call) => call.includes("-recipe "))).toEqual(
      CONTROL_NAMES.map(
        (name) =>
          `${textScenarios} label-tree ctl-${name}-recipe ${cuts.textHead} ${path.dirname(text)}/forward-${name}.txt`
      )
    );
    expectNoTreeLeft(fx, cuts);
  });

  // Catches: a relative scratch path resolved by git from the tool checkout but by install and
  // cleanup from the caller's different cwd, leaving a registered worktree behind.
  test("label-cuts.sh compares all twelve cuts with a relative TMPDIR from outside the tool checkout and removes every scratch worktree", async () => {
    const fx = fixture();
    const cuts = cutsCheckout(fx);
    const result = await run(
      [tool("label-cuts.sh"), "--tool-checkout", cuts.repo, "--text-head", cuts.textHead],
      environment(fx, {
        RIG_SOURCES: path.join(HERE, ".."),
        TMPDIR: path.relative(fx.root, fx.tmp),
      }),
      fx.root
    );
    expect({ code: result.code, err: result.err }).toEqual({ code: 0, err: "" });
    const labels = result.out.split("\n").filter((line) => line.startsWith("label "));
    expect(labels.map((line) => line.split(" ")[1])).toEqual(
      CONTROL_NAMES.map((name) => `ctl-${name}`)
    );
    expect(labels.every((line) => line.endsWith(" cut same"))).toBe(true);
    expect(result.out).toContain("label-cuts: 12 of 12 labels cut the same\n");
    expect(lines(path.join(fx.state, "rig.log"))).toHaveLength(24);
    expectNoTreeLeft(fx, cuts);
  });

  // Catches: a comparison that misses a line a manifest no longer takes out, or a file it no longer
  // names, or that names another file or line; a label with no manifest at TOOL_HEAD read as a cut
  // or left out; and an exit of 0 over a cut that is not the same.
  test("label-cuts.sh reads cut differs naming the file and the line a TOOL_HEAD manifest no longer takes out, cut unknown for a label with no manifest, and exits 1", async () => {
    const fx = fixture();
    const cuts = cutsCheckout(fx);
    cuts.git("checkout", "-q", "cut");
    const result = await run(
      [tool("label-cuts.sh"), "--tool-checkout", cuts.repo, "--text-head", cuts.textHead],
      environment(fx, { RIG_SOURCES: path.join(HERE, "..") })
    );
    expect({ code: result.code, err: result.err }).toEqual({ code: 1, err: "" });
    const labels = result.out.split("\n").filter((line) => line.startsWith("label "));
    const of = (label: string) => labels.find((line) => line.startsWith(`label ${label} `));
    expect(labels).toHaveLength(12);
    expect(of("ctl-lane")).toBe(
      "label ctl-lane manifest controls/forward-lane.txt files skills/ci-checks.md cut differs: skills/ci-checks.md: The lane-two sentence."
    );
    expect(of("ctl-stacked")).toBe(
      "label ctl-stacked manifest controls/forward-stacked.txt files prompts/merger.md,prompts/texts.md cut differs: prompts/merger.md: The stacked-merger sentence."
    );
    expect(of("ctl-take-back")).toBe(
      `label ctl-take-back manifest controls/forward-take-back.txt files prompts/texts.md cut unknown: UNKNOWN: ctl-take-back at ${cuts.cut}: no committed manifest controls/forward-take-back.txt`
    );
    expect(labels.filter((line) => line.endsWith(" cut same"))).toHaveLength(9);
    expect(result.out).toContain("label-cuts: 9 of 12 labels cut the same\n");
    expectNoTreeLeft(fx, cuts);
  });

  // Catches: two failed filename lists read as matching empty cuts, or a failed per-file diff
  // hidden by a later successful file. Both trees build; only the commands that read their cuts
  // fail, on both sides, so the former runner would report all twelve cuts as the same and exit 0.
  test("label-cuts.sh reports cut unknown and exits 1 when filename-list and per-file git diffs fail after the trees build", async () => {
    const fx = fixture();
    const cuts = cutsCheckout(fx);
    rmSync(path.join(fx.bin, "git"));
    writeExecutable(
      path.join(fx.bin, "git"),
      String.raw`#!/usr/bin/env bash
fault=''
if [ "$1" = -C ] && [ "$3" = diff ] && [ "$4" = --cached ]; then
  case "$2:$5" in
  */label-trees/ctl-thread/tree:--no-renames | */label-trees/ctl-thread-recipe/tree:--no-renames)
    fault=filenames
    ;;
  */label-trees/ctl-stacked/tree:--no-color | */label-trees/ctl-stacked-recipe/tree:--no-color)
    case "$*" in *" -- prompts/merger.md") fault=lines ;; esac
    ;;
  esac
fi
if [ -n "$fault" ]; then
  printf '%s %s\n' "$fault" "$2" >>"$TOOL_STANDIN/cut-diff-failures.log"
  echo "git: planted cut-reading $fault failure" >&2
  exit 1
fi
exec "${REAL.git}" "$@"
`
    );
    const result = await run(
      [tool("label-cuts.sh"), "--tool-checkout", cuts.repo, "--text-head", cuts.textHead],
      environment(fx, { RIG_SOURCES: path.join(HERE, "..") })
    );
    expect(result.code).toBe(1);
    const labels = result.out.split("\n").filter((line) => line.startsWith("label "));
    expect(labels).toHaveLength(12);
    for (const name of ["thread", "stacked"]) {
      const line = labels.find((each) => each.startsWith(`label ctl-${name} `)) ?? "";
      expect(line).toContain(
        ` cut unknown: UNKNOWN: ctl-${name} at ${cuts.head}: cannot read the cut of `
      );
      expect(line).not.toEndWith(" cut same");
    }
    expect(labels.filter((line) => line.endsWith(" cut same"))).toHaveLength(10);
    expect(result.out).toContain("label-cuts: 10 of 12 labels cut the same\n");
    expect(lines(path.join(fx.state, "rig.log"))).toHaveLength(24);
    expect(
      lines(path.join(fx.state, "cut-diff-failures.log")).map((line) =>
        line.replace(/ .+\/label-trees\//, " ")
      )
    ).toEqual([
      "filenames ctl-thread/tree",
      "filenames ctl-thread-recipe/tree",
      "lines ctl-stacked/tree",
      "lines ctl-stacked-recipe/tree",
    ]);
    expectNoTreeLeft(fx, cuts);
  });

  // Catches: label-cuts.sh run without one of its two inputs, which would compare no head or a
  // default one, or that reaches git, or makes a scratch directory, before it refuses.
  test.each(["--tool-checkout", "--text-head"])(
    "label-cuts.sh refuses with %s unset, naming it, before any git call",
    async (name) => {
      const fx = fixture();
      rmSync(path.join(fx.bin, "git"));
      writeExecutable(
        path.join(fx.bin, "git"),
        [
          "#!/usr/bin/env bash",
          'printf \'%s\\n\' "$*" >>"$TOOL_STANDIN/git.log"',
          `exec "${REAL.git}" "$@"`,
          "",
        ].join("\n")
      );
      const given: Record<string, string> = { "--tool-checkout": fx.root, "--text-head": COMMIT };
      const args = Object.entries(given).flatMap(([flag, value]) =>
        flag === name ? [] : [flag, value]
      );
      const result = await run([tool("label-cuts.sh"), ...args], environment(fx));
      expect(result.code).toBe(2);
      expect(result.err).toContain(`${name} is unset`);
      expect(existsSync(path.join(fx.state, "git.log"))).toBe(false);
      expect(outsideCalls(fx)).toEqual([]);
      expect(readdirSync(fx.tmp)).toEqual([]);
    }
  );

  // ---- each required input ----

  type Invocation = { args: (fx: Fixture) => string[]; cwd?: (fx: Fixture) => string };
  const JOB_INPUTS = [
    "SKILL_TOOL_MANAGER_KUBECONFIG",
    "SKILL_TOOL_NAMESPACE",
    "SKILL_TOOL_IMAGE",
    "SKILL_TOOL_CLASS",
    "SKILL_TOOL_RUNTIME_CLASS",
    "SKILL_TOOL_MEMORY",
    "SKILL_TOOL_CPU_LIMIT",
    "SKILL_TOOL_EPHEMERAL_STORAGE",
    "SKILL_TOOL_SCRATCH_CLASS",
    "SKILL_TOOL_SCRATCH_SIZE",
    "SKILL_TOOL_DEADLINE_MAX",
    "SKILL_TOOL_PG_BOUND",
    "SKILL_TOOL_SESSION_LABEL",
    "SKILL_TOOL_JOB_LABELS",
    "SKILL_TOOL_JOB_ANNOTATIONS",
    "SKILL_TOOL_POD_LABELS",
    "SKILL_TOOL_POD_ANNOTATIONS",
    "SKILL_TOOL_STORE_PREFIX",
    "OMP_SESSION_ID",
    "SKILL_TOOL_WORK",
  ];
  const GATEWAY_INPUTS = [
    "SKILL_TOOL_GATEWAY_URL",
    "SKILL_TOOL_GATEWAY_AUDIENCE",
    "SKILL_TOOL_GATEWAY_POD_LABELS",
  ];
  const COLLECT_INPUTS = [
    "SKILL_TOOL_MANAGER_KUBECONFIG",
    "SKILL_TOOL_NAMESPACE",
    "SKILL_TOOL_STORE_PREFIX",
    "SKILL_TOOL_LOG_PROJECT",
    "SKILL_TOOL_WORK",
  ];
  const batchFile = (fx: Fixture) => {
    const file = path.join(fx.root, "batch-x.tsv");
    writeFileSync(
      file,
      `cell\tjob\tkey\nforward-only:head:retro-defect\tlegion-forward-only-x1\t${KEY}\n`
    );
    return file;
  };
  const heldFile = (fx: Fixture) => {
    const file = path.join(fx.root, "held.jsonl");
    writeFileSync(
      file,
      `${JSON.stringify({ at: "2026-12-10T00:00:00Z", world: "W1", case: "W1-01-A", held: { uri: `${HELD}W1/W1-01-A.json`, generation: "7", md5: "bWQ1" } })}\n`
    );
    return file;
  };
  const invocations: Record<string, [Invocation, string[]]> = {
    "job.sh": [
      {
        args: () => [
          tool("job.sh"),
          COMMIT,
          "forward-only",
          "head",
          "retro-defect",
          "--case",
          `${HELD}W1/W1-01-A.json`,
        ],
      },
      [...JOB_INPUTS, "SKILL_REBUILD_STAGING_PREFIX", ...GATEWAY_INPUTS],
    ],
    "run-cell.sh": [
      {
        args: () => [
          tool("run-cell.sh"),
          COMMIT,
          "forward-only",
          "ctl-forward-only",
          "W1",
          "retro-defect",
        ],
      },
      [
        ...new Set([
          "SKILL_TOOL_WORK",
          "SKILL_TOOL_RIG_CHECKOUT",
          "SKILL_TOOL_HELD_PREFIX",
          "SKILL_REBUILD_STAGING_PREFIX",
          "SKILL_TOOL_DISPATCH_ISSUE",
          ...JOB_INPUTS,
          ...GATEWAY_INPUTS,
          ...COLLECT_INPUTS,
          "SKILL_TOOL_WORKER_KUBECONFIG",
        ]),
      ],
    ],
    "forward-collect.sh": [
      { args: (fx) => [tool("forward-collect.sh"), batchFile(fx)] },
      [...COLLECT_INPUTS, "SKILL_TOOL_WORKER_KUBECONFIG"],
    ],
    "launch-final.sh": [
      {
        args: (fx) => [tool("launch-final.sh"), COMMIT, heldFile(fx), "--label", "t1", "--dry-run"],
      },
      [...new Set(["SKILL_TOOL_WORK", "SKILL_REBUILD_STAGING_PREFIX", ...JOB_INPUTS])],
    ],
    "collect-final.sh": [
      { args: (fx) => [tool("collect-final.sh"), batchFile(fx)] },
      COLLECT_INPUTS,
    ],
    "collect-final.ts": [
      {
        args: (fx) => {
          const jobs = path.join(fx.root, "jobs.json");
          writeFileSync(jobs, "");
          return [process.execPath, tool("collect-final.ts"), batchFile(fx), jobs];
        },
      },
      [
        "SKILL_TOOL_WORK",
        "SKILL_TOOL_NAMESPACE",
        "SKILL_TOOL_STORE_PREFIX",
        "SKILL_TOOL_LOG_PROJECT",
      ],
    ],
    "stage-world.sh stage": [
      {
        args: (fx) => {
          sources(fx, "W1", { "W1-01-A": "demo" });
          return [tool("stage-world.sh"), "stage", "W1"];
        },
      },
      [
        "SKILL_TOOL_HELD_PREFIX",
        "SKILL_TOOL_WORK",
        "SKILL_REBUILD_STAGING_PREFIX",
        "SKILL_TOOL_DISPATCH_ISSUE",
        "SKILL_TOOL_REBUILD_CHECKOUT",
        "LEGION_LEAK_CHECKER_MANIFEST_SHA256",
        "SKILL_TOOL_SESSION_HOST",
        "SKILL_TOOL_SESSION_PORT",
        "SKILL_TOOL_SESSION_ACCOUNT",
        "SKILL_TOOL_SESSION_DATABASE",
        "SKILL_TOOL_SESSION_PROJECTS",
      ],
    ],
    "stage-world.sh release": [
      { args: () => [tool("stage-world.sh"), "release", "W1"] },
      [
        "SKILL_TOOL_HELD_PREFIX",
        "SKILL_TOOL_WORK",
        "SKILL_REBUILD_STAGING_PREFIX",
        "SKILL_TOOL_DISPATCH_ISSUE",
      ],
    ],
    "stage-world.sh list": [
      { args: () => [tool("stage-world.sh"), "list", "W1"] },
      ["SKILL_TOOL_HELD_PREFIX"],
    ],
    "submit-hold.sh": [
      { args: () => [tool("submit-hold.sh")] },
      [
        "SKILL_REBUILD_STAGING_PREFIX",
        "SKILL_TOOL_HELD_PREFIX",
        "SKILL_REBUILD_INPUT",
        "HOLD_NAME",
        "HOLD_LOG",
        "HOLD_WORLD",
        "HOLD_CASE",
        "HOLD_REPLACE_GENERATION",
        "HOLD_SOURCE_SHA256",
      ],
    ],
    "live-check.sh": [
      { args: (fx) => [tool("live-check.sh"), heldFile(fx)] },
      ["SKILL_REBUILD_STAGING_PREFIX", "SKILL_TOOL_WORK"],
    ],
    "held-cases.ts": [
      { args: (fx) => [process.execPath, tool("held-cases.ts"), heldFile(fx)] },
      ["SKILL_REBUILD_STAGING_PREFIX"],
    ],
    "count-control-baseline.sh": [
      {
        args: () => ["bash", tool("count-control-baseline.sh")],
        cwd: (fx) => countCheckout(fx).repo,
      },
      ["SKILL_SCENARIOS_WORK", "FW_COMMIT"],
    ],
    "count-control-fault-relay.sh": [
      {
        args: () => ["bash", tool("count-control-fault-relay.sh")],
        cwd: (fx) => countCheckout(fx).repo,
      },
      ["SKILL_SCENARIOS_WORK", "FW_COMMIT"],
    ],
  };
  const rows = Object.entries(invocations).flatMap(([script, [invocation, names]]) =>
    names.map((name) => [script, name, invocation] as const)
  );

  // Catches: a script that falls back to a default for a deployment value, or reaches the network,
  // a Job or a write before it refuses a missing input.
  test.each(rows)(
    "%s refuses with %s unset, naming it, before any call or write",
    async (_script, name, invocation) => {
      const fx = fixture();
      const args = invocation.args(fx);
      const cwd = invocation.cwd?.(fx);
      const env = environment(fx, {
        SKILL_REBUILD_INPUT: `${STAGING}W1-01-A-staged.json`,
        HOLD_NAME: `${HELD}W1/W1-01-A.json`,
        HOLD_LOG: path.join(fx.work, "held.jsonl"),
        HOLD_WORLD: "W1",
        HOLD_CASE: "W1-01-A",
        HOLD_REPLACE_GENERATION: "0",
        HOLD_SOURCE_SHA256: "e".repeat(64),
        SKILL_SCENARIOS_WORK: path.join(fx.root, "scenarios-work"),
        FW_COMMIT: COMMIT,
        [name]: undefined,
      });
      const before = readdirSync(fx.work, { recursive: true });
      const result = await run(args, env, cwd);
      expect(result.code).toBe(2);
      expect(result.err).toContain(name);
      expect(outsideCalls(fx)).toEqual([]);
      expect(readdirSync(fx.work, { recursive: true })).toEqual(before);
    }
  );
});
