// The matrix half of dispatch-inline-clients.sh: real `dispatch artifact --content` calls of four
// client builds against each server the launcher starts, each call through a recording proxy, with
// the stored effects read back from the server after it. The launcher starts one server at a time
// on a database it has just emptied; each mode below runs against that server (INLINE_CLIENTS_URL).
// Inputs, stored bytes and every route's answer stay in INLINE_CLIENTS_EVIDENCE_DIR; stdout holds
// one JSON row per cell and the summary.

import { createHash } from "node:crypto";
import { mkdir, readFile, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { z } from "zod";

const predecessor = "6cece6d2631cdcae657df24b08c873a9acc6e08d";
const comparison = "9e78cb990a2efe948a5a6f99921e11fcb0d1f243";
const producer = "c77946ca9f96311f1aa8a8563257c6586ae4c682";
const evidence = required("INLINE_CLIENTS_EVIDENCE_DIR");
const head = required("INLINE_CLIENTS_HEAD");
const servers = [
  {
    label: "serving-predecessor",
    commit: predecessor,
    binary: "INLINE_CLIENTS_PREDECESSOR_BIN",
    provenance:
      "the dispatch program production serves, as the producer change's owner reported it (since 2026-12-12T01:58:02Z); not observed by this run",
  },
  {
    label: "comparison-main",
    commit: comparison,
    binary: "INLINE_CLIENTS_COMPARISON_BIN",
    provenance: "main at the switch's base, a comparison build, not a deployed predecessor",
  },
  {
    label: "unmerged-producer-candidate",
    commit: producer,
    binary: "INLINE_CLIENTS_CANDIDATE_BIN",
    provenance: "the head of the unmerged pull request #9376, not a serving build",
  },
  {
    label: "switch",
    commit: head,
    binary: "INLINE_CLIENTS_SWITCH_BIN",
    provenance: "this checkout, an unreleased source build",
  },
];
const control = {
  label: "control-predecessor-as-switch",
  commit: predecessor,
  binary: "INLINE_CLIENTS_PREDECESSOR_BIN",
  provenance: "negative control: the serving predecessor's binary again, on a fresh database",
};
interface Client {
  label: string;
  build: string;
  argv: string[];
}
/** The matrix's four client builds, read where a matrix mode needs them: the continuation mode
 *  runs no client. */
function matrixClients(): Client[] {
  return [
    {
      label: "released-21.115.0",
      build: "@sjawhar/pi-envoy@21.115.0",
      argv: [required("INLINE_CLIENTS_RELEASED")],
    },
    {
      label: "predecessor",
      build: predecessor,
      argv: [process.execPath, required("INLINE_CLIENTS_PREDECESSOR_CLI")],
    },
    {
      label: "comparison-main",
      build: comparison,
      argv: [process.execPath, required("INLINE_CLIENTS_COMPARISON_CLI")],
    },
    {
      label: "switch",
      build: head,
      argv: [process.execPath, required("INLINE_CLIENTS_SWITCH_CLI")],
    },
  ];
}
// What each server's start gives it (start_server, lib/two-builds.sh), less its secrets.
const profile: Record<string, string> = {
  DISPATCH_IDENTITY: "cookie",
  DISPATCH_DEV_SIGNIN: "1",
  DISPATCH_INSECURE_COOKIE: "1",
  DISPATCH_NATS_DISABLED: "1",
  DISPATCH_LISTEN_HOST: "127.0.0.1",
  DISPATCH_WEB_DIST: "an empty directory",
  ENVOY_URL: "the fake Envoy listener",
  DISPATCH_AGENT_TOKEN: "one shared agent bearer (withheld)",
  DISPATCH_TEST_HOOKS: "unset",
  database: "the public schema emptied before this server, migrated by it from nothing",
};
// Each seed goes through every server's own writer (the round trip a new document's upload makes),
// and each distinct answer is an input whose provenance names every build that wrote those bytes.
const seeds = [
  {
    id: "empty-attribute",
    markdown: ':::callout{#note kind="note" title=""}\nBody.\n:::\n',
    source: "the PR's spelling list: a typed block's empty attribute",
  },
  {
    id: "escaped-caption",
    markdown: "![x<y>&z_1.png](https://example.com/shot.png)\n",
    source: "the PR's Behaviour differences: a picture caption holding HTML characters and `_`",
  },
  {
    id: "mention",
    markdown: "Ask [@session:abc](dispatch://agent/abc) about \\e.\n",
    source: "the PR's Behaviour differences: a mention link and an escaped `e`",
  },
  {
    id: "ask",
    markdown:
      ':::ask{#question urgency="med" multiple="false"}\nWhich path? Recommendation: First, since it is smaller.\n\n- First\n- Second\n:::\n',
    source: "a constructed ask block with options, for the effects on asks and block ids",
  },
];
// Constructed inputs whose outcome is the guard's or the server's own deliberate rule.
const controls = [
  {
    id: "star-bullets",
    markdown: "* alpha\n* beta\n",
    source: "a browser writer's `*` bullets, where the server writes `-`",
  },
  {
    id: "attribute-order",
    markdown: ':::callout{title="Control" kind="note" #note}\nBody.\n:::\n',
    source: "a typed block's attributes in another order than the server writes them",
  },
  { id: "missing-final-lf", markdown: "Inline body.", source: "a text with no final line feed" },
  {
    id: "invalid-ask",
    markdown:
      ':::ask{#question urgency="med" multiple="false"}\nWhich path?\n\n- First\n- Second\n\nParagraph after the options.\n:::\n',
    source: "an ask whose paragraph after its options breaks its content rule",
  },
  {
    id: "duplicate-id",
    markdown:
      ':::callout{#note kind="note" title="First"}\nFirst.\n:::\n\n:::callout{#note kind="note" title="Second"}\nSecond.\n:::\n',
    source: "one block id on two blocks, which a new document refuses",
  },
];

interface Wire {
  method: string;
  route: string;
  request: string;
  status: number;
  response: string;
}
// The answers of the server's reads, held to the members this driver reads; every other member
// passes through into the evidence.
const approvalSchema = z
  .object({ state: z.string(), latest_version: z.number(), version: z.number().nullish() })
  .passthrough();
const artifactSchema = z
  .object({
    id: z.string(),
    name: z.string(),
    versions: z.array(z.object({ number: z.number() }).passthrough()).optional(),
    approval: approvalSchema.nullish(),
  })
  .passthrough();
const askSchema = z
  .object({
    id: z.string(),
    block_id: z.string().nullish(),
    kind: z.string().optional(),
    state: z.string(),
  })
  .passthrough();
const textSchema = z
  .object({
    markdown: z.string(),
    asks: z
      .array(z.object({ block_id: z.string(), state: z.string().optional() }).passthrough())
      .optional(),
    blocks: z
      .array(
        z
          .object({
            id: z.string(),
            type: z.string(),
            from: z.number(),
            to: z.number(),
            attributes: z.array(z.unknown()).optional(),
          })
          .passthrough()
      )
      .optional(),
  })
  .passthrough();
type StoredApproval = z.infer<typeof approvalSchema>;
type StoredAsk = z.infer<typeof askSchema>;
type TextAsk = NonNullable<z.infer<typeof textSchema>["asks"]>[number];
interface RecordedBlock {
  id: string;
  type: string;
  from: number;
  to: number;
  typed: boolean;
  text: string;
}
interface Input {
  id: string;
  path: string;
  sha256: string;
  length: number;
  provenance: { builds: string[]; source: string; seed?: string; responses?: string[] };
}
interface Cell {
  input: string;
  input_provenance: Input["provenance"];
  input_sha256: string;
  input_length: number;
  client: string;
  client_build: string;
  server: string;
  server_build: string;
  effective_profile: Record<string, string>;
  command: string[];
  exit: number;
  refusal: string | null;
  routes: string[];
  issue: string;
  artifact: string | null;
  stored_sha256: string | null;
  stored_length: number;
  stored_equals_input: boolean | null;
  live_equals_stored: boolean | null;
  asks: StoredAsk[];
  text_asks: TextAsk[];
  blocks: RecordedBlock[];
  version: number | null;
  approval: StoredApproval | null;
  exit_disagrees_with_storage: boolean;
  evidence: string;
  class?: string;
  compatibility?: string;
}

function required(name: string): string {
  const value = process.env[name];
  if (!value) throw new Error(`${name} is required`);
  return value;
}
function sha256(bytes: string | Uint8Array): string {
  return createHash("sha256").update(bytes).digest("hex");
}
function need(ok: unknown, why: string): asserts ok {
  if (!ok) throw new Error(why);
}
async function readJSON<T>(path: string): Promise<T> {
  return JSON.parse(await readFile(join(evidence, path), "utf8")) as T;
}
async function save(path: string, value: unknown): Promise<void> {
  await writeFile(join(evidence, path), `${JSON.stringify(value, null, 2)}\n`);
}
const token = (await readFile(required("INLINE_CLIENTS_TOKEN_FILE"), "utf8")).trim();
function withheld(text: string): string {
  need(!text.includes(token), "an answer held the agent bearer, so it was not kept");
  return text;
}
async function request(route: string, method = "GET", body?: unknown, headers: HeadersInit = {}) {
  const answer = await fetch(required("INLINE_CLIENTS_URL") + route, {
    method,
    headers: {
      Authorization: `Bearer ${token}`,
      ...headers,
      ...(body === undefined ? {} : { "Content-Type": "application/json" }),
    },
    ...(body === undefined ? {} : { body: JSON.stringify(body) }),
    signal: AbortSignal.timeout(30_000),
  });
  return { status: answer.status, response: withheld(await answer.text()) };
}
async function get<T>(route: string, schema: z.ZodType<T>, headers?: HeadersInit): Promise<T> {
  const answer = await request(route, "GET", undefined, headers);
  need(answer.status === 200, `GET ${route} answered ${answer.status}: ${answer.response}`);
  return schema.parse(JSON.parse(answer.response));
}
function serverNamed(label: string) {
  const server = [...servers, control].find((row) => row.label === label);
  need(server, `no server is labelled ${label}`);
  return server;
}

async function builds(): Promise<void> {
  await save("builds.json", {
    servers: await Promise.all(
      [...servers, control].map(async (server) => ({
        ...server,
        binary_sha256: sha256(await readFile(required(server.binary))),
        effective_profile: profile,
      }))
    ),
    clients: await Promise.all(
      matrixClients().map(async (client) => ({
        ...client,
        bundle_sha256: sha256(await readFile(client.argv.at(-1) ?? "")),
      }))
    ),
    released_integrity: `sha512-${required("INLINE_CLIENTS_RELEASE_INTEGRITY")}`,
    bun: Bun.version,
  });
}

async function generate(label: string): Promise<void> {
  const server = serverNamed(label);
  await mkdir(join(evidence, "generators"), { recursive: true });
  await save(`generators/${label}-healthz.json`, await request("/healthz"));
  for (const seed of seeds) {
    const route = "/api/v1/markdown/round-trip";
    const body = { markdown: seed.markdown, new_document: true };
    const answer = await request(route, "POST", body);
    await save(`generators/${label}-${seed.id}.json`, {
      server,
      seed,
      route: `POST ${route}`,
      request: body,
      answer,
    });
    console.log(JSON.stringify({ writer: label, seed: seed.id, status: answer.status }));
  }
}

async function inputs(): Promise<void> {
  await mkdir(join(evidence, "inputs"), { recursive: true });
  const made: Input[] = [];
  const keep = async (id: string, markdown: string, provenance: Input["provenance"]) => {
    const path = `inputs/${id}.md`;
    await writeFile(join(evidence, path), markdown);
    made.push({
      id,
      path,
      sha256: sha256(markdown),
      length: Buffer.byteLength(markdown),
      provenance,
    });
  };
  for (const seed of seeds) {
    const written = new Map<string, { builds: string[]; responses: string[] }>();
    for (const server of servers) {
      const response = `generators/${server.label}-${seed.id}.json`;
      const record = await readJSON<{ answer: { status: number; response: string } }>(response);
      if (record.answer.status !== 200) continue;
      const { markdown } = z
        .object({ markdown: z.string() })
        .parse(JSON.parse(record.answer.response));
      const entry = written.get(markdown) ?? { builds: [], responses: [] };
      entry.builds.push(`${server.label} ${server.commit}`);
      entry.responses.push(response);
      written.set(markdown, entry);
    }
    need(
      [...written.values()].some((entry) => entry.builds[0]?.startsWith("serving-predecessor ")),
      `the serving predecessor's writer gave no bytes for ${seed.id}`
    );
    for (const [markdown, entry] of written) {
      const id = `${seed.id}@${entry.builds[0]?.split(" ")[0]}`;
      await keep(id, markdown, { ...entry, source: seed.source, seed: seed.markdown });
    }
  }
  for (const row of controls) {
    await keep(row.id, row.markdown, { builds: ["constructed"], source: row.source });
  }
  await save("inputs.json", made);
}

/** The artifacts and asks of ISSUE, by what a write changes of them. */
async function storage(issue: string) {
  // A Go handler answers an empty list as null where it never made the slice.
  const artifacts =
    (await get(`/api/v1/issues/${issue}/artifacts`, z.array(artifactSchema).nullable())) ?? [];
  const asks =
    (await get(`/api/v1/issues/${issue}/asks?state=all`, z.array(askSchema).nullable())) ?? [];
  return {
    artifacts: artifacts.map((row) => ({
      id: row.id,
      name: row.name,
      versions: row.versions?.length,
    })),
    raw_asks: asks,
    asks: asks.map((row) => ({
      id: row.id,
      block_id: row.block_id,
      kind: row.kind,
      state: row.state,
    })),
  };
}

/** The issue's storage once settlement has indexed every ask block of BLOCKS, the live text's
 *  blocks: an upload queues that settlement after its transaction commits, on a two-second timer,
 *  so a read right after the upload sees whichever side of the timer won. */
async function settledStorage(issue: string, blocks: readonly { id: string; type: string }[]) {
  let held = await storage(issue);
  const asks = blocks.filter((block) => block.type === "ask");
  const until = Date.now() + 30_000;
  while (
    !asks.every((block) => held.asks.some((ask) => ask.block_id === block.id)) &&
    Date.now() < until
  ) {
    await Bun.sleep(250);
    held = await storage(issue);
  }
  return held;
}

async function runCell(
  label: string,
  client: Client,
  input: Input,
  proxy: { url: string; wire: Wire[] }
): Promise<Cell> {
  const server = serverNamed(label);
  const markdown = await readFile(join(evidence, input.path), "utf8");
  const dir = `cells/${label}/${client.label}/${input.id}`;
  await mkdir(join(evidence, dir), { recursive: true });
  const created = await request("/api/v1/issues", "POST", {
    project: "INLN",
    title: `${label} ${client.label} ${input.id}`,
    force: true,
    actor: { kind: "session", id: "inline-client-proof" },
  });
  need(
    created.status === 201,
    `the cell's issue was refused: ${created.status} ${created.response}`
  );
  const { key: issue } = z.object({ key: z.string() }).parse(JSON.parse(created.response));
  const before = await storage(issue);
  proxy.wire.length = 0;
  const command = [
    ...client.argv,
    "artifact",
    "--issue",
    issue,
    "--name",
    "probe.md",
    "--content",
    markdown,
  ];
  const home = join(required("INLINE_CLIENTS_PRIVATE"), dir);
  await mkdir(home, { recursive: true });
  const child = Bun.spawn(command, {
    cwd: home,
    env: {
      PATH: process.env.PATH ?? "",
      HOME: home,
      TMPDIR: home,
      BUN_RUNTIME_TRANSPILER_CACHE_PATH: "0",
      DISPATCH_STATE_DIR: home,
      DISPATCH_HOST: "omp",
      DISPATCH_SESSION_ID: "inline-client-proof",
      DISPATCH_URL: proxy.url,
      DISPATCH_TOKEN: token,
    },
    stdout: "pipe",
    stderr: "pipe",
  });
  const timer = setTimeout(() => child.kill("SIGKILL"), 120_000);
  const [exit, stdout, stderr] = await Promise.all([
    child.exited,
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
  ]).finally(() => clearTimeout(timer));
  const wire = [...proxy.wire];
  let after = await storage(issue);
  const artifact = after.artifacts.find((row) => row.name === "probe.md");
  let stored: string | null = null;
  let live: z.infer<typeof textSchema> | null = null;
  let metadata: z.infer<typeof artifactSchema> | null = null;
  let storedVersion: number | null = null;
  if (artifact) {
    live = await get(`/api/v1/artifacts/${artifact.id}/text?blocks=true`, textSchema, {
      "Dispatch-Asks": "1",
    });
    after = await settledStorage(issue, live.blocks ?? []);
    live = await get(`/api/v1/artifacts/${artifact.id}/text?blocks=true`, textSchema, {
      "Dispatch-Asks": "1",
    });
    metadata = await get(`/api/v1/artifacts/${artifact.id}`, artifactSchema);
    const numbers = (metadata.versions ?? []).map((row) => row.number);
    const version = numbers.length > 0 ? Math.max(...numbers) : null;
    need(
      version !== null && Number.isInteger(version),
      `${dir}: the stored document lists no version`
    );
    const read = await request(
      `/api/v1/artifacts/${artifact.id}/versions/${version}?download=true`
    );
    need(read.status === 200, `${dir}: the stored bytes answered ${read.status}: ${read.response}`);
    stored = read.response;
    storedVersion = version;
    await writeFile(join(evidence, dir, "stored.md"), stored);
  } else {
    need(
      JSON.stringify({ artifacts: before.artifacts, asks: before.asks }) ===
        JSON.stringify({ artifacts: after.artifacts, asks: after.asks }),
      `${dir}: a call that stored no document changed the issue's documents or asks`
    );
  }
  const liveMarkdown = live?.markdown ?? "";
  const row: Cell = {
    input: input.id,
    input_provenance: input.provenance,
    input_sha256: input.sha256,
    input_length: input.length,
    client: client.label,
    client_build: client.build,
    server: label,
    server_build: server.commit,
    effective_profile: profile,
    command,
    exit,
    refusal: exit === 0 ? null : withheld(stdout + stderr),
    routes: wire.map((call) => `${call.method} ${call.route} ${call.status}`),
    issue,
    artifact: artifact?.id ?? null,
    stored_sha256: stored === null ? null : sha256(stored),
    stored_length: stored === null ? 0 : Buffer.byteLength(stored),
    stored_equals_input: stored === null ? null : stored === markdown,
    live_equals_stored: stored === null ? null : liveMarkdown === stored,
    asks: after.raw_asks,
    text_asks: live?.asks ?? [],
    blocks: (live?.blocks ?? []).map((block) => ({
      id: block.id,
      type: block.type,
      from: block.from,
      to: block.to,
      typed: Array.isArray(block.attributes),
      text: Buffer.from(liveMarkdown).subarray(block.from, block.to).toString(),
    })),
    version: storedVersion,
    approval: metadata?.approval ?? null,
    exit_disagrees_with_storage: (exit === 0) !== Boolean(artifact),
    evidence: dir,
  };
  await save(`${dir}/cell.json`, {
    ...row,
    stdout: withheld(stdout),
    stderr: withheld(stderr),
    wire,
    before,
    after,
    metadata,
    live,
  });
  return row;
}

async function cells(label: string): Promise<void> {
  const all = await readJSON<Input[]>("inputs.json");
  const rows = await Promise.all(
    matrixClients().map(async (client) => {
      const wire: Wire[] = [];
      const proxy = Bun.serve({
        hostname: "127.0.0.1",
        port: 0,
        async fetch(incoming) {
          const url = new URL(incoming.url);
          const route = url.pathname + url.search;
          const body = ["GET", "HEAD"].includes(incoming.method)
            ? undefined
            : await incoming.text();
          const headers = new Headers(incoming.headers);
          headers.delete("host");
          const answer = await fetch(required("INLINE_CLIENTS_URL") + route, {
            method: incoming.method,
            headers,
            body,
            redirect: "manual",
            signal: AbortSignal.timeout(60_000),
          });
          const response = withheld(await answer.text());
          wire.push({
            method: incoming.method,
            route,
            request: body ?? "",
            status: answer.status,
            response,
          });
          const kept = new Headers(answer.headers);
          kept.delete("content-length");
          kept.delete("content-encoding");
          return new Response(response, { status: answer.status, headers: kept });
        },
      });
      try {
        const done: Cell[] = [];
        for (const input of all) {
          done.push(await runCell(label, client, input, { url: proxy.url.origin, wire }));
        }
        return done;
      } finally {
        proxy.stop(true);
      }
    })
  );
  await save(`rows-${label}.json`, rows.flat());
  console.log(JSON.stringify({ server: label, cells: rows.flat().length }));
}

/** What a call left in storage, by the parts two builds' writes can be compared on: a block id
 *  the server mints for a block its text names none for is random, so only a typed block's id,
 *  which its opening line writes, is compared; an ask's own id is the server's, so its block id
 *  and state are. */
function effects(row: Cell): string {
  return JSON.stringify({
    stored: row.stored_sha256,
    version: row.version,
    asks: row.asks.map((ask) => [ask.block_id, ask.kind, ask.state]).sort(),
    text_asks: row.text_asks.map((ask) => [ask.block_id, ask.state]),
    blocks: row.blocks.map((block) => [
      block.type,
      block.from,
      block.to,
      block.typed ? block.id : null,
    ]),
    approval:
      row.approval === null
        ? null
        : [row.approval.state, row.approval.latest_version, row.approval.version],
  });
}
function classify(row: Cell, baseline: Cell): string {
  if (baseline.artifact === null) return row.artifact === null ? "class 1" : "class 3";
  if (row.artifact === null) return "class 2";
  return effects(row) === effects(baseline) ? "unchanged accepted" : "class 3";
}
function classified(rows: Cell[], baselines: Cell[]): Cell[] {
  return rows.map((row) => {
    const baseline = baselines.find(
      (base) => base.input === row.input && base.client === row.client
    );
    need(baseline, `no serving-predecessor cell ran ${row.input} through ${row.client}`);
    const kind = classify(row, baseline);
    return {
      ...row,
      class: kind,
      compatibility:
        kind === "class 2"
          ? "FAIL"
          : kind === "class 3"
            ? "changed; awaits the coordinated decision"
            : "unchanged",
    };
  });
}

/** The comparison of FILE's rows with the serving predecessor's: exit 0 where it finds no class 2
 *  or class 3 cell, 3 where the cells it finds are exactly EXPECTED (`<client> <input> <class>`),
 *  and 1 for any other finding or a run that could not compare. */
async function checkControl(file: string, expected: string[]): Promise<void> {
  const all = await readJSON<Input[]>("inputs.json");
  const baselines = await readJSON<Cell[]>("rows-serving-predecessor.json");
  const rows = classified(await readJSON<Cell[]>(file), baselines);
  need(rows.length === all.length * matrixClients().length, `${file} ran ${rows.length} cells`);
  const changed = rows
    .filter((row) => row.class === "class 2" || row.class === "class 3")
    .map((row) => `${row.client} ${row.input} ${row.class}`);
  console.log(JSON.stringify({ control: file, cells: rows.length, changed, expected }));
  if (changed.length === 0) return;
  process.exitCode = JSON.stringify(changed) === JSON.stringify(expected) ? 3 : 1;
}

async function report(): Promise<void> {
  const all = await readJSON<Input[]>("inputs.json");
  const baselines = await readJSON<Cell[]>("rows-serving-predecessor.json");
  const rows: Cell[] = [];
  for (const server of servers) {
    const read = await readJSON<Cell[]>(`rows-${server.label}.json`);
    need(
      read.length === all.length * matrixClients().length,
      `${server.label} ran ${read.length} cells`
    );
    rows.push(...classified(read, baselines));
  }
  const base = (client: string, input: string) => {
    const row = baselines.find((cell) => cell.client === client && cell.input === input);
    need(row, `no serving-predecessor cell ran ${input} through ${client}`);
    return row;
  };
  // The predecessor's own deliberate outcomes, through its own client: without them the matrix
  // did not exercise the guard it is about.
  const lf = base("predecessor", "missing-final-lf");
  need(
    lf.artifact !== null && lf.stored_length === lf.input_length + 1,
    "the final-line-feed control was not stored with its one line feed added"
  );
  const lfBytes = await readFile(join(evidence, lf.evidence, "stored.md"), "utf8");
  need(
    lfBytes === `${await readFile(join(evidence, "inputs/missing-final-lf.md"), "utf8")}\n`,
    "the final-line-feed control changed more than its final line feed"
  );
  const order = base("predecessor", "attribute-order");
  need(
    order.artifact !== null && order.stored_equals_input === false,
    "the attribute-order control was not stored in the server's order"
  );
  for (const refused of ["star-bullets", "invalid-ask", "duplicate-id"]) {
    need(
      base("predecessor", refused).artifact === null,
      `the predecessor stored ${refused}, which its guard or its server refuses`
    );
  }

  // The broken-comparison control writes one altered stored digest beside the real self-pairing
  // rows; the launcher requires check-control to find nothing in the real rows and exactly this
  // cell, as class 3, in these.
  const controlRows = await readJSON<Cell[]>(`rows-${control.label}.json`);
  const altered = controlRows.map((row) =>
    row.client === "predecessor" && row.input === "missing-final-lf"
      ? { ...row, stored_sha256: sha256(`${row.stored_sha256}\n`) }
      : row
  );
  await save("rows-control-altered-storage.json", altered);

  await save("matrix.json", rows);
  const lines = [
    "| Input | Provenance | Client | Server | Exit | Class | Stored SHA-256 | Bytes | Equals input | Asks (block:state) | Block ids | Version | Approval | Compatibility |",
    "|---|---|---|---|---:|---|---|---:|---|---|---|---:|---|---|",
  ];
  for (const row of rows) {
    const asks = row.asks.map((ask) => `${ask.block_id}:${ask.state}`).join(", ") || "none";
    const blocks = row.blocks.map((block) => block.id).join(", ") || "none";
    const approval =
      row.approval === null ? "none" : `${row.approval.state} v${row.approval.version ?? "-"}`;
    lines.push(
      `| ${row.input} | ${row.input_provenance.builds.join("; ")} | ${row.client} | ${row.server} | ${row.exit} | ${row.class} | ${row.stored_sha256 ?? "none"} | ${row.stored_length} | ${row.stored_equals_input ?? "n/a"} | ${asks} | ${blocks} | ${row.version ?? "none"} | ${approval} | ${row.compatibility} |`
    );
    console.log(
      JSON.stringify({
        input: row.input,
        input_provenance: row.input_provenance.builds,
        input_sha256: row.input_sha256,
        client: `${row.client} ${row.client_build}`,
        server: `${row.server} ${row.server_build}`,
        command: [...row.command.slice(0, -1), `<bytes of inputs/${row.input}.md>`],
        exit: row.exit,
        refusal: row.refusal,
        routes: row.routes,
        stored_sha256: row.stored_sha256,
        stored_length: row.stored_length,
        stored_equals_input: row.stored_equals_input,
        asks: row.asks,
        blocks: row.blocks.map((block) => `${block.id} ${block.type} ${block.from}-${block.to}`),
        version: row.version,
        approval: row.approval,
        exit_disagrees_with_storage: row.exit_disagrees_with_storage,
        class: row.class,
        compatibility: row.compatibility,
      })
    );
  }
  await writeFile(join(evidence, "matrix.md"), `${lines.join("\n")}\n`);
  const differs = (row: Cell) => {
    const baseline = base(row.client, row.input);
    return (
      (row.artifact === null) !== (baseline.artifact === null) || effects(row) !== effects(baseline)
    );
  };
  await save(
    "predecessor-rows-differences.json",
    rows.filter(
      (row) =>
        (row.server === "comparison-main" || row.server === "unmerged-producer-candidate") &&
        differs(row)
    )
  );
  const class2 = rows.filter((row) => row.class === "class 2");
  const class3 = rows.filter((row) => row.class === "class 3");
  await save(
    "boundaries.json",
    [...class2, ...class3].map((row) => ({
      cell: row,
      input: all.find((input) => input.id === row.input),
      baseline: base(row.client, row.input),
    }))
  );
  console.log(
    JSON.stringify({
      collection: "complete",
      cells: rows.length,
      class1: rows.filter((row) => row.class === "class 1").length,
      class2: class2.length,
      class3: class3.length,
      unchanged_accepted: rows.filter((row) => row.class === "unchanged accepted").length,
      compatibility:
        class2.length > 0
          ? "FAIL"
          : class3.length > 0
            ? "changed; awaits the coordinated decision"
            : "unchanged",
    })
  );
}

// The paragraph-continuation pair of pmdoc/testdata/typed-block-parity.json, by its case names,
// held to the bytes it had when the pair was chosen: a typed opening four columns into a quote's
// paragraph, with two spaces after its `}`, and the same line with none.
const continuationCases = [
  {
    id: "quote-two-spaces",
    case: "R1: a typed opening then two spaces, as a line continuing a paragraph four columns in, inside a quote, with a later line after it",
    sha256: "0c12ad39808d79d6838291ebdf6bd96d01f5962c59527c148c82e3b20ef3d6de",
  },
  {
    id: "quote-unspaced-control",
    case: "R1 control: a typed opening with nothing after it, as a line continuing a paragraph four columns in, inside a quote, with a later line after it",
    sha256: "2cbcbb3279318a48885276ff624d1f5a65e63a191f3f386f34c890de5ed86540",
  },
];

/** Each continuation input written once to the server under LABEL through its public upload,
 *  POST /api/v1/issues/{key}/artifacts with JSON content, with no client and no client guard,
 *  and what that write left in storage. */
async function continuation(label: string): Promise<void> {
  const server = serverNamed(label);
  const fixture = z
    .object({ rows: z.array(z.object({ case: z.string(), markdown: z.string() }).passthrough()) })
    .parse(
      JSON.parse(
        await readFile(
          join(
            import.meta.dir,
            "../../packages/envoy/internal/dispatch/pmdoc/testdata/typed-block-parity.json"
          ),
          "utf8"
        )
      )
    );
  const out = `continuation/${label}`;
  await mkdir(join(evidence, out), { recursive: true });
  await save(`${out}/healthz.json`, await request("/healthz"));
  const actor = { kind: "session", id: "inline-client-proof" };
  for (const input of continuationCases) {
    const rows = fixture.rows.filter((row) => row.case === input.case);
    need(rows.length === 1, `the fixture holds ${rows.length} rows named ${input.case}`);
    const markdown = rows[0]?.markdown ?? "";
    need(sha256(markdown) === input.sha256, `${input.id}'s fixture bytes are not the chosen ones`);
    await writeFile(join(evidence, out, `${input.id}.input.md`), markdown);
    const created = await request("/api/v1/issues", "POST", {
      project: "INLN",
      title: `${label} ${input.id}`,
      force: true,
      actor,
    });
    need(
      created.status === 201,
      `the input's issue was refused: ${created.status} ${created.response}`
    );
    const { key: issue } = z.object({ key: z.string() }).parse(JSON.parse(created.response));
    const before = await storage(issue);
    const route = `/api/v1/issues/${issue}/artifacts`;
    const body = { name: "probe.md", content: markdown, actor };
    const write = await request(route, "POST", body);
    let after = await storage(issue);
    const artifact = after.artifacts.find((row) => row.name === "probe.md");
    need(
      (write.status === 201) === Boolean(artifact),
      `${input.id}: the upload answered ${write.status} and the issue holds ${artifact ? "a" : "no"} document`
    );
    let effects: Record<string, unknown> = {};
    let stored: string | null = null;
    if (artifact) {
      const trees = { "Dispatch-Asks": "1", "Dispatch-Trees": "1" };
      let live = await get(`/api/v1/artifacts/${artifact.id}/text?blocks=true`, textSchema, trees);
      after = await settledStorage(issue, live.blocks ?? []);
      live = await get(`/api/v1/artifacts/${artifact.id}/text?blocks=true`, textSchema, trees);
      const metadata = await get(`/api/v1/artifacts/${artifact.id}`, artifactSchema);
      const numbers = (metadata.versions ?? []).map((row) => row.number);
      need(numbers.length > 0, `${input.id}: the stored document lists no version`);
      const version = Math.max(...numbers);
      const bytes = await request(
        `/api/v1/artifacts/${artifact.id}/versions/${version}?download=true`
      );
      need(bytes.status === 200, `${input.id}: the stored bytes answered ${bytes.status}`);
      stored = bytes.response;
      await writeFile(join(evidence, out, `${input.id}.stored.md`), stored);
      const versionRead = await request(
        `/api/v1/artifacts/${artifact.id}/versions/${version}?blocks=true`,
        "GET",
        undefined,
        trees
      );
      effects = { metadata, live, version, version_read: versionRead };
    } else {
      need(
        JSON.stringify(before) === JSON.stringify(after),
        `${input.id}: an upload that stored no document changed the issue's documents or asks`
      );
    }
    const record = {
      input: input.id,
      case: input.case,
      input_sha256: input.sha256,
      input_bytes: markdown,
      server: label,
      server_build: server.commit,
      effective_profile: profile,
      route: `POST ${route}`,
      request: body,
      status: write.status,
      response: write.response,
      stored_sha256: stored === null ? null : sha256(stored),
      stored_length: stored === null ? 0 : Buffer.byteLength(stored),
      stored_equals_input: stored === null ? null : stored === markdown,
      before,
      after,
      ...effects,
    };
    await save(`${out}/${input.id}.json`, record);
    console.log(
      JSON.stringify({
        continuation: label,
        build: server.commit,
        input: input.id,
        input_sha256: input.sha256,
        route: record.route,
        status: write.status,
        response: write.status === 201 ? "stored" : write.response,
        stored_sha256: record.stored_sha256,
        stored_length: record.stored_length,
        stored_equals_input: record.stored_equals_input,
        stored_bytes: stored,
        asks: after.asks,
      })
    );
  }
}

const normalized31 = '> a :::ask{urgency="med"}\\\n> b\n';
const normalized31SHA = "a7fc293b40005c3b3ce2565f658061a9c316ff70d8cad0316c2d36f20fa31a9b";
const normalizedDocumentSchema = z.object({ id: z.string(), slug: z.string(), name: z.string() });
const normalizedStateSchema = z.object({
  issue: z.string(),
  edit: normalizedDocumentSchema,
  save: normalizedDocumentSchema,
  comment: z.string(),
});
const normalizedBlocksSchema = z
  .array(
    z.object({ id: z.string(), type: z.string(), from: z.number(), to: z.number() }).passthrough()
  )
  .nullable();
const normalizedTargetsSchema = z
  .object({
    targets: z
      .array(z.object({ ref: z.string(), gone: z.boolean().optional() }).passthrough())
      .nullable(),
  })
  .passthrough();
const normalizedIndexRowsSchema = z.object({
  read_at: z.string(),
  latest_versions: z.record(z.string(), z.number()),
  document_block_versions: z.array(
    z
      .object({
        artifact_id: z.string(),
        version: z.number().nullable(),
        store_version: z.number().nullable(),
        store_owed_at: z.string().nullable(),
        windows_owed_at: z.string().nullable(),
      })
      .passthrough()
  ),
  document_blocks: z.array(
    z.object({ artifact_id: z.string(), block_id: z.string(), type: z.string() }).passthrough()
  ),
});
const owedDocumentArm =
  "packages/envoy/internal/dispatch/docs/block_index.go: ReconcileBlockIndex -> owedDocuments -> indexOwedDocument; its index write sets version and store_version and clears store_owed_at";
const normalizedOwedBy = {
  row: "the document_block_versions_owe trigger on artifact_versions (migrations 0122 and 20261108070000), which each version write fires",
  version: owedDocumentArm,
  store_version: owedDocumentArm,
  store_owed_at: owedDocumentArm,
  windows_owed_at:
    "packages/envoy/internal/dispatch/docs/block_index.go: windowDrift -> windowDocument -> packages/envoy/internal/dispatch/refs/blocks.go: WriteDocumentWindows, which clears windows_owed_at",
};

/** Record a public read or write without turning a route's refusal into a harness error. */
async function normalizedCall(
  name: string,
  route: string,
  method = "GET",
  body?: unknown,
  headers: HeadersInit = {}
) {
  const answer = await request(route, method, body, headers);
  await save(`normalized31/${name}.json`, {
    route,
    method,
    headers,
    request: body ?? null,
    ...answer,
  });
  console.log(JSON.stringify({ normalized31: name, route, method, status: answer.status }));
  return answer;
}

/** Read the live text, Latest tree, blocks, metadata, Version tree and exact stored bytes, and
 *  wait for the edit's queued settlement where the live text is not yet a stored version. */
async function normalizedStage(name: string, artifact: string) {
  const trees = { "Dispatch-Asks": "1", "Dispatch-Trees": "1" };
  const route = `/api/v1/artifacts/${artifact}/text?blocks=true`;
  let answer = await request(route, "GET", undefined, trees);
  const until = Date.now() + 30_000;
  while (answer.status === 200 && Date.now() < until) {
    const live = textSchema.parse(JSON.parse(answer.response));
    if (!live.unsettled) break;
    await Bun.sleep(250);
    answer = await request(route, "GET", undefined, trees);
  }
  await save(`normalized31/${name}-live.json`, {
    route,
    method: "GET",
    headers: trees,
    ...answer,
  });
  const plain = await normalizedCall(`${name}-plain-text`, `/api/v1/artifacts/${artifact}/text`);
  const metadata = await normalizedCall(`${name}-metadata`, `/api/v1/artifacts/${artifact}`);
  const blocks = await normalizedCall(`${name}-blocks`, `/api/v1/artifacts/${artifact}/blocks`);
  if (answer.status !== 200 || metadata.status !== 200) {
    return { text: null, stored: null, version: null, plain, blocks };
  }
  const live = textSchema.parse(JSON.parse(answer.response));
  const meta = artifactSchema.parse(JSON.parse(metadata.response));
  const versions = (meta.versions ?? []).map((row) => row.number);
  if (versions.length === 0)
    return { text: live.markdown, stored: null, version: null, plain, blocks };
  const version = Math.max(...versions);
  await normalizedCall(
    `${name}-version`,
    `/api/v1/artifacts/${artifact}/versions/${version}?blocks=true`,
    "GET",
    undefined,
    trees
  );
  const stored = await normalizedCall(
    `${name}-stored-bytes`,
    `/api/v1/artifacts/${artifact}/versions/${version}?download=true`
  );
  if (stored.status === 200) {
    await writeFile(join(evidence, "normalized31", `${name}.stored.md`), stored.response);
  }
  const result = {
    text: live.markdown,
    stored: stored.status === 200 ? stored.response : null,
    version,
    stored_sha256: stored.status === 200 ? sha256(stored.response) : null,
    stored_length: stored.status === 200 ? Buffer.byteLength(stored.response) : null,
    unsettled: live.unsettled,
    approval: meta.approval,
    blocks: live.blocks,
    tree: live.markdown_tree,
    keeps_original: live.markdown === normalized31,
  };
  await save(`normalized31/${name}-summary.json`, result);
  console.log(JSON.stringify({ normalized31_stage: name, ...result }));
  return result;
}

async function normalizedTargets(
  name: string,
  issue: string,
  document: z.infer<typeof normalizedDocumentSchema>,
  originalIds?: readonly string[]
) {
  const listed = await normalizedCall(`${name}-blocks`, `/api/v1/artifacts/${document.id}/blocks`);
  const blocks =
    (listed.status === 200 ? normalizedBlocksSchema.parse(JSON.parse(listed.response)) : null) ??
    [];
  const targets: { block_id: string; ref: string; status: number; resolved: boolean }[] = [];
  for (const [index, id] of (originalIds ?? blocks.map((block) => block.id)).entries()) {
    const ref = `dispatch://${issue}/artifact/${document.slug}#b-${id}`;
    const answer = await normalizedCall(
      `${name}-${index}`,
      `/api/v1/reference-targets?ref=${encodeURIComponent(ref)}`,
      "GET",
      undefined,
      { "Dispatch-Trees": "1" }
    );
    const resolved =
      answer.status === 200 &&
      (normalizedTargetsSchema.parse(JSON.parse(answer.response)).targets ?? []).some(
        (row) => row.ref === ref && row.gone === false
      );
    targets.push({ block_id: id, ref, status: answer.status, resolved });
  }
  return {
    blocks_status: listed.status,
    blocks: blocks.map(({ id, type, from, to }) => ({ id, type, from, to })),
    targets,
  };
}

async function normalizedP0() {
  need(sha256(normalized31) === normalized31SHA, "the normalized 31 bytes changed");
  await mkdir(join(evidence, "normalized31"), { recursive: true });
  await writeFile(join(evidence, "normalized31/input.md"), normalized31);
  await normalizedCall("p0-health", "/healthz");
  const actor = { kind: "session", id: "inline-client-proof" };
  const issueMade = await normalizedCall("p0-issue", "/api/v1/issues", "POST", {
    project: "INLN",
    title: "Normalized predecessor paragraph",
    force: true,
    actor,
  });
  need(issueMade.status === 201, "P0 did not make the fixture issue");
  const { key: issue } = z.object({ key: z.string() }).parse(JSON.parse(issueMade.response));
  const before = await storage(issue);
  // Two documents hold the same P0 version, so the edit and the unchanged save each start from it.
  const documents: Record<string, z.infer<typeof normalizedDocumentSchema>> = {};
  for (const [role, name] of [
    ["edit", "probe.md"],
    ["save", "probe-save.md"],
  ] as const) {
    const written = await normalizedCall(
      `p0-upload-${role}`,
      `/api/v1/issues/${issue}/artifacts`,
      "POST",
      {
        name,
        content: normalized31,
        actor,
      }
    );
    need(written.status === 201, `P0 refused the normalized predecessor text for ${role}`);
    const { artifact } = z
      .object({ artifact: z.object({ id: z.string(), slug: z.string() }) })
      .parse(JSON.parse(written.response));
    documents[role] = { id: artifact.id, slug: artifact.slug, name };
  }
  const commentMade = await normalizedCall(
    "p0-comment-for-body-display",
    `/api/v1/issues/${issue}/comments`,
    "POST",
    { body: normalized31, actor }
  );
  need(commentMade.status === 201, "P0 refused the body-display fixture");
  const { id: comment } = z.object({ id: z.string() }).parse(JSON.parse(commentMade.response));
  const state = normalizedStateSchema.parse({ issue, ...documents, comment });
  await save("normalized31/state.json", state);
  for (const role of ["edit", "save"] as const) {
    const stage = await normalizedStage(`p0-version-left-${role}`, state[role].id);
    need(
      stage.stored === normalized31,
      `P0 did not leave the exact 31 bytes in its ${role} version`
    );
  }
  await save("normalized31/p0-storage.json", { before, after: await storage(issue) });
}

async function normalizedH() {
  need(sha256(normalized31) === normalized31SHA, "the normalized 31 bytes changed");
  const state = normalizedStateSchema.parse(await readJSON<unknown>("normalized31/state.json"));
  const { issue } = state;
  await normalizedCall("h-health", "/healthz");
  await save("normalized31/h-storage-before.json", await storage(issue));
  const read = await normalizedStage("h-read-p0-version", state.edit.id);
  const saveRead = await normalizedStage("h-read-p0-version-save", state.save.id);
  await save("normalized31/h-step2-reads.json", {
    edit_text: read.text,
    save_text: saveRead.text,
    save_version: saveRead.version,
  });
  const comments = await normalizedCall(
    "h-body-display",
    `/api/v1/issues/${issue}/comments`,
    "GET",
    undefined,
    { "Dispatch-Trees": "1" }
  );
  await save("normalized31/h-body-display-source.json", {
    source_comment: state.comment,
    exact_body: normalized31,
    response: comments,
  });
  const searchRoute = "/api/v1/search?q=urgency";
  const found = (response: string) =>
    [state.edit.id, state.save.id, state.comment].some((id) => response.includes(id));
  let search = await request(searchRoute);
  const until = Date.now() + 120_000;
  while (search.status === 200 && !found(search.response) && Date.now() < until) {
    await Bun.sleep(500);
    search = await request(searchRoute);
  }
  await save("normalized31/h-search.json", { route: searchRoute, ...search });
  console.log(
    JSON.stringify({
      normalized31: "h-search",
      status: search.status,
      found_fixture: found(search.response),
      response: search.response,
    })
  );
  await normalizedTargets("h-index-target", issue, state.edit);
  const actor = { kind: "session", id: "inline-client-proof" };
  const edit = await normalizedCall("h-edit", `/api/v1/artifacts/${state.edit.id}/edits`, "POST", {
    ops: [{ op: "replace", find: "b", with: "c" }],
    actor,
  });
  const edited = await normalizedStage("h-after-edit", state.edit.id);
  const expected = normalized31.replace("> b\n", "> c\n");
  await save("normalized31/h-edit-result.json", {
    status: edit.status,
    expected,
    kept_rest: edited.stored === expected,
    actual: edited,
  });
}

/** The unchanged save: a whole-document upload of the text this server answered before the edit. */
async function normalizedSave() {
  const state = normalizedStateSchema.parse(await readJSON<unknown>("normalized31/state.json"));
  const { issue } = state;
  const reads = z
    .object({
      edit_text: z.string().nullable(),
      save_text: z.string().nullable(),
      save_version: z.number().nullable(),
    })
    .parse(await readJSON<unknown>("normalized31/h-step2-reads.json"));
  const actor = { kind: "session", id: "inline-client-proof" };
  if (reads.save_text !== null) {
    const saveRoute = `/api/v1/issues/${issue}/artifacts`;
    const saved = await normalizedCall("h-save", saveRoute, "POST", {
      name: state.save.name,
      content: reads.save_text,
      actor,
    });
    const afterSave = await normalizedStage("h-after-save", state.save.id);
    const versions = {
      write: `explicit whole-document upload of the unchanged text, POST ${saveRoute}`,
      version_before: reads.save_version,
      version_after: afterSave.version,
    };
    await save("normalized31/h-save-result.json", {
      status: saved.status,
      ...versions,
      saved_step2_text: reads.save_text,
      same_as_edit_document_read: reads.save_text === reads.edit_text,
      kept_step2_text: afterSave.stored === reads.save_text,
      actual: afterSave,
    });
    console.log(
      JSON.stringify({ normalized31: "h-save-versions", status: saved.status, ...versions })
    );
  }
  await save("normalized31/h-storage-after.json", await storage(issue));
}

/** Judge both documents after PHASE's write and wait: exit 0 with no finding, 3 with one. */
async function normalizedIndex(phase: string) {
  need(phase === "after-edit" || phase === "after-save", "the phase is after-edit or after-save");
  const state = normalizedStateSchema.parse(await readJSON<unknown>("normalized31/state.json"));
  const rows = normalizedIndexRowsSchema.parse(
    await readJSON<unknown>(`normalized31/h-${phase}-index-rows.json`)
  );
  const wait = z
    .object({ bound_seconds: z.number(), waited_seconds: z.number(), timed_out: z.boolean() })
    .parse(await readJSON<unknown>(`normalized31/h-${phase}-index-wait.json`));
  const writes = {
    edit: ["P0 upload, version 1", "H doc-edit: one replace of b with c"],
    save: [
      "P0 upload, version 1",
      ...(phase === "after-save"
        ? ["H explicit whole-document upload of the unchanged text it answered"]
        : []),
    ],
  };
  const documents = [];
  for (const role of ["edit", "save"] as const) {
    const document = state[role];
    const latest = rows.latest_versions[document.id];
    need(latest !== undefined, `the ${role} document holds no stored version`);
    const row = rows.document_block_versions.find((item) => item.artifact_id === document.id);
    const outstanding: { column: string; actual: unknown; expected: unknown; owed_by: string }[] =
      [];
    if (!row) {
      outstanding.push({
        column: "row",
        actual: null,
        expected: "a row",
        owed_by: normalizedOwedBy.row,
      });
    } else {
      const expected = {
        version: latest,
        store_version: latest,
        store_owed_at: null,
        windows_owed_at: null,
      };
      for (const column of Object.keys(expected) as (keyof typeof expected)[]) {
        if (row[column] !== expected[column]) {
          outstanding.push({
            column,
            actual: row[column],
            expected: expected[column],
            owed_by: normalizedOwedBy[column],
          });
        }
      }
    }
    const textRead = await normalizedCall(
      `h-${phase}-text-${role}`,
      `/api/v1/artifacts/${document.id}/text`
    );
    const text =
      textRead.status === 200
        ? z
            .object({ unsettled: z.boolean(), version: z.number().nullish() })
            .passthrough()
            .parse(JSON.parse(textRead.response))
        : null;
    const indexed = rows.document_blocks.filter((item) => item.artifact_id === document.id);
    const left = await readJSON<{ response: string }>(
      `normalized31/p0-version-left-${role}-blocks.json`
    );
    const originalBlocks = normalizedBlocksSchema.parse(JSON.parse(left.response)) ?? [];
    const ids = (given: string[]) => JSON.stringify(given.toSorted());
    const originalIds = originalBlocks.map((block) => block.id);
    const p0Ids = ids(originalIds);
    const publicRead = await normalizedTargets(
      `h-${phase}-targets-${role}`,
      state.issue,
      document,
      originalIds
    );
    documents.push({
      role,
      document,
      writes: writes[role],
      latest_version: latest,
      index_row: row ?? null,
      indexed_blocks: indexed,
      text_status: textRead.status,
      unsettled: text?.unsettled ?? null,
      text_version: text?.version ?? null,
      outstanding,
      kept_p0_block_ids:
        originalIds.length === 2 &&
        ids(publicRead.blocks.map((block) => block.id)) === p0Ids &&
        ids(indexed.map((block) => block.block_id)) === p0Ids,
      ...publicRead,
    });
  }
  const search = await normalizedCall(`h-${phase}-search`, "/api/v1/search?q=urgency");
  const results =
    search.status === 200
      ? (z
          .object({
            results: z.array(z.object({ id: z.string() }).passthrough()).nullable(),
          })
          .passthrough()
          .parse(JSON.parse(search.response)).results ?? [])
      : [];
  const fixtures = { edit: state.edit.id, save: state.save.id, comment: state.comment };
  const found = Object.fromEntries(
    Object.entries(fixtures).map(([name, id]) => [name, results.some((item) => item.id === id)])
  );
  const findings = [
    ...(wait.timed_out ? [`the wait reached its ${wait.bound_seconds}s bound`] : []),
    ...documents.flatMap((document) => [
      ...(document.unsettled === false ? [] : [`${document.role} text is not settled`]),
      ...document.outstanding.map((debt) => `${document.role} ${debt.column} still owed`),
      ...(document.kept_p0_block_ids ? [] : [`${document.role} block ids differ from P0's`]),
      ...(document.blocks_status === 200
        ? []
        : [`${document.role} blocks answered ${document.blocks_status}`]),
      ...document.targets
        .filter((target) => !target.resolved)
        .map((target) => `${document.role} target ${target.ref} did not resolve`),
    ]),
    ...Object.entries(found)
      .filter(([, hit]) => !hit)
      .map(([name]) => `the search for urgency did not find the ${name} fixture`),
  ];
  const result = {
    phase,
    read_at: rows.read_at,
    wait,
    findings,
    documents,
    search: { status: search.status, found },
  };
  await save(`normalized31/h-${phase}-index-result.json`, result);
  console.log(JSON.stringify({ normalized31_index: phase, findings, search: result.search }));
  if (findings.length > 0) process.exitCode = 3;
}

const [mode, label = "", ...rest] = process.argv.slice(2);
if (mode === "builds") await builds();
else if (mode === "generate") await generate(label);
else if (mode === "inputs") await inputs();
else if (mode === "cells") await cells(label);
else if (mode === "report") await report();
else if (mode === "check-control") await checkControl(label, rest);
else if (mode === "continuation") await continuation(label);
else if (mode === "normalized31-p0") await normalizedP0();
else if (mode === "normalized31-h") await normalizedH();
else if (mode === "normalized31-save") await normalizedSave();
else if (mode === "normalized31-index") await normalizedIndex(label);
else
  throw new Error(
    "the mode is builds, generate <server>, inputs, cells <server>, report, check-control <file> [<expected cell>...], continuation <server>, normalized31-p0, normalized31-h, normalized31-save or normalized31-index <after-edit|after-save>"
  );
