import { readFileSync } from "node:fs";

type Answer = { status: number; body: string };
type Reader = { name: string; headers: Record<string, string> };
type RouteForm = { route: string; form: string; path: string; added?: string };

const cfg = JSON.parse(readFileSync(process.env.COMPARE_MANIFEST as string, "utf8"));
const agentToken = process.env.COMPARE_AGENT_TOKEN;

function cookieHeader(jarPath: string) {
  const pairs: string[] = [];
  for (const line of readFileSync(jarPath, "utf8").split(/\r?\n/)) {
    if (!line || (line.startsWith("#") && !line.startsWith("#HttpOnly_"))) continue;
    const fields = line.split("\t");
    if (fields.length >= 7) pairs.push(`${fields[5]}=${fields[6]}`);
  }
  if (pairs.length === 0) throw new Error(`no cookies in ${jarPath}`);
  return pairs.join("; ");
}

const readers: Reader[] = cfg.readers.map((r: { name: string; kind: string; jar: string }) => ({
  name: r.name,
  headers:
    r.kind === "cookie"
      ? { Cookie: cookieHeader(r.jar) }
      : { Authorization: `Bearer ${agentToken}` },
}));

const sample = cfg.sample === true;
const requests: RouteForm[] = [];
for (const key of cfg.issues) {
  requests.push({
    route: "GET /api/v1/issues/{key}/references",
    form: `${key} versions absent`,
    path: `/api/v1/issues/${key}/references`,
  });
  if (!sample) {
    requests.push({
      route: "GET /api/v1/issues/{key}/references",
      form: `${key} versions=latest`,
      path: `/api/v1/issues/${key}/references?versions=latest`,
    });
  }
  for (const rel of sample ? ["links", "linked_from"] : ["links", "linked_from", "members"]) {
    requests.push({
      route: "GET /api/v2/issues/{key}/references",
      form: `${key} relation=${rel}`,
      path: `/api/v2/issues/${key}/references?relation=${rel}`,
      added: `"relation":"${rel}",`,
    });
  }
}

const encSince = encodeURIComponent(cfg.sinceSeq);
for (const node of cfg.nodes) {
  const encRef = encodeURIComponent(node.ref);
  for (const dir of ["to", "from"]) {
    requests.push({
      route: "GET /api/v1/references",
      form: `${dir}=${node.ref} (${node.kind})`,
      path: `/api/v1/references?${dir}=${encRef}`,
    });
    if (!sample) {
      requests.push({
        route: "GET /api/v1/references",
        form: `${dir}=${node.ref} (${node.kind}) kind=mentions`,
        path: `/api/v1/references?${dir}=${encRef}&kind=mentions`,
      });
      requests.push({
        route: "GET /api/v1/references",
        form: `${dir}=${node.ref} (${node.kind}) since=${cfg.sinceSeq}`,
        path: `/api/v1/references?${dir}=${encRef}&since=${encSince}`,
      });
    }
    requests.push({
      route: "GET /api/v2/references",
      form: `${dir}=${node.ref} (${node.kind})`,
      path: `/api/v2/references?${dir}=${encRef}`,
    });
    if (!sample) {
      requests.push({
        route: "GET /api/v2/references",
        form: `${dir}=${node.ref} (${node.kind}) kind=mentions`,
        path: `/api/v2/references?${dir}=${encRef}&kind=mentions`,
      });
      requests.push({
        route: "GET /api/v2/references",
        form: `${dir}=${node.ref} (${node.kind}) after=${cfg.sinceSeq}`,
        path: `/api/v2/references?${dir}=${encRef}&after=${encSince}`,
      });
    }
  }
}

for (const art of cfg.artifacts) {
  for (const direction of ["in", "out"]) {
    requests.push({
      route: "GET /api/v2/artifacts/{id}/references",
      form: `direction=${direction} ${art.label} (${art.id})`,
      path: `/api/v2/artifacts/${art.id}/references?direction=${direction}`,
    });
  }
}

function prettyLines(raw: string) {
  try {
    return JSON.stringify(JSON.parse(raw), null, 2).split("\n");
  } catch {
    return raw.split("\n");
  }
}

function firstDiff(labelA: string, rawA: string, labelB: string, rawB: string) {
  const a = prettyLines(rawA);
  const b = prettyLines(rawB);
  const max = Math.max(a.length, b.length);
  let first = -1;
  for (let i = 0; i < max; i++) {
    if (a[i] !== b[i]) {
      first = i;
      break;
    }
  }
  if (first === -1) {
    return `raw bytes differed (key order or whitespace): ${labelA}=${rawA.slice(0, 200)} vs ${labelB}=${rawB.slice(0, 200)}`;
  }
  const start = Math.max(0, first - 2);
  const end = Math.min(max, first + 10);
  const lines = [`first difference at line ${first + 1}:`];
  for (let i = start; i < end; i++) {
    if (a[i] === b[i]) {
      lines.push(`  ${i + 1}: ${a[i] ?? ""}`);
    } else {
      if (i < a.length) lines.push(`- ${labelA} ${i + 1}: ${a[i]}`);
      if (i < b.length) lines.push(`+ ${labelB} ${i + 1}: ${b[i]}`);
    }
  }
  return lines.join("\n");
}

async function fetchOne(url: string, headers: Record<string, string>): Promise<Answer> {
  const res = await fetch(url, { headers, signal: AbortSignal.timeout(cfg.timeoutMs) });
  const body = await res.text();
  return { status: res.status, body };
}

function timedOut(res: Answer) {
  if (res.status !== 503) return false;
  try {
    return JSON.parse(res.body).code === "REFERENCES_TIMEOUT";
  } catch {
    return false;
  }
}

async function retryAtIdle(url: string, headers: Record<string, string>, res: Answer) {
  for (let attempt = 1; attempt <= 4 && timedOut(res); attempt++) {
    await Bun.sleep(attempt * 1000);
    res = await fetchOne(url, headers);
  }
  return res;
}

const initial = cfg.mode === "initial";

const work: { reader: Reader; req: RouteForm }[] = [];
for (const reader of readers) {
  for (const req of requests) {
    work.push({ reader, req });
  }
}

const nonVacuous = {
  pub2Links: 0,
  pub2LinkedFrom: 0,
  pub2Members: 0,
  alicePub2In: -1,
  bobPub2In: -1,
  notesOutgoing: 0,
  notesReferencedBy: 0,
};

let aliceEdges = 0;
function tallySample(reader: Reader, req: RouteForm, res: Answer) {
  if (
    reader.name.startsWith("alice@example.com") &&
    req.route === "GET /api/v1/references" &&
    res.status === 200
  ) {
    aliceEdges += (JSON.parse(res.body).edges ?? []).length;
  }
}

let idleItems = 0;
let idleAnswered = 0;

let failAt = work.length;
let failure = "";
function failed(i: number, message: string) {
  failAt = i;
  failure = message;
}

function judge(i: number, baseRes: Answer, headRes: Answer) {
  if (i >= failAt) return;
  const { reader, req } = work[i];
  const where = `stage=${cfg.stage} reader="${reader.name}" route="${req.route}" form="${req.form}": `;

  if (baseRes.status >= 500 || headRes.status >= 500) {
    const baseTimedOut = timedOut(baseRes);
    const headTimedOut = timedOut(headRes);
    const who =
      baseTimedOut && headTimedOut
        ? "base and head"
        : baseTimedOut
          ? "base"
          : headTimedOut
            ? "head"
            : "";
    const reason = who
      ? `REFERENCES_TIMEOUT at idle (${who} still timed out after 4 idle asks; base=${baseRes.status} head=${headRes.status}; ${idleItems} item(s) asked again at idle, ${idleAnswered} answered)`
      : `5xx answer (base=${baseRes.status} head=${headRes.status})`;
    return failed(
      i,
      where +
        `${reason}\n` +
        `base: ${baseRes.body.slice(0, 300)}\nhead: ${headRes.body.slice(0, 300)}`
    );
  }
  if (baseRes.status !== headRes.status) {
    return failed(
      i,
      where +
        `status differs (base=${baseRes.status} head=${headRes.status})\n` +
        firstDiff("base", baseRes.body, "head", headRes.body)
    );
  }
  const headBody =
    req.added !== undefined && !baseRes.body.includes(req.added)
      ? headRes.body.replaceAll(req.added, "")
      : headRes.body;
  if (baseRes.body !== headBody) {
    return failed(
      i,
      where +
        `base and head answers differ (status=${baseRes.status})\n` +
        firstDiff("base", baseRes.body, "head", headBody)
    );
  }
  if (!initial) return;

  if (sample) tallySample(reader, req, headRes);
  if (!sample && reader.name.startsWith("alice@example.com")) {
    if (
      req.route === "GET /api/v1/issues/{key}/references" &&
      req.form === "PUB-2 versions absent"
    ) {
      const parsed = JSON.parse(headRes.body);
      nonVacuous.pub2Links = (parsed.links ?? []).length;
      nonVacuous.pub2LinkedFrom = (parsed.linked_from ?? []).length;
      nonVacuous.pub2Members = (parsed.members ?? []).length;
    }
    if (req.route === "GET /api/v1/references" && req.form === "to=dispatch://PUB-2 (issue)") {
      nonVacuous.alicePub2In = (JSON.parse(headRes.body).edges ?? []).length;
    }
    if (
      req.route === "GET /api/v2/artifacts/{id}/references" &&
      req.form.includes(" PUB-1/notes-md ")
    ) {
      const { items } = JSON.parse(headRes.body);
      if (req.form.startsWith("direction=out")) nonVacuous.notesOutgoing = items.length;
      else nonVacuous.notesReferencedBy = items.length;
    }
  }
  if (!sample && reader.name.startsWith("bob@example.com")) {
    if (req.route === "GET /api/v1/references" && req.form === "to=dispatch://PUB-2 (issue)") {
      nonVacuous.bobPub2In = (JSON.parse(headRes.body).edges ?? []).length;
    }
  }
}

const concurrency = 8;
let cursor = 0;
let concurrentAsks = 0;
let concurrentTimeouts = 0;
const heldForIdle: { i: number; baseRes: Answer; headRes: Answer }[] = [];

async function worker() {
  while (true) {
    const idx = cursor++;
    if (idx >= work.length) return;
    const { reader, req } = work[idx];
    const [baseRes, headRes] = await Promise.all([
      fetchOne(cfg.baseUrl + req.path, reader.headers),
      fetchOne(cfg.headUrl + req.path, reader.headers),
    ]);
    concurrentAsks += 2;
    if (timedOut(baseRes)) concurrentTimeouts++;
    if (timedOut(headRes)) concurrentTimeouts++;
    if (timedOut(baseRes) || timedOut(headRes)) {
      heldForIdle.push({ i: idx, baseRes, headRes });
    } else {
      judge(idx, baseRes, headRes);
    }
  }
}

await Promise.all(Array.from({ length: concurrency }, () => worker()));

heldForIdle.sort((a, b) => a.i - b.i);
idleItems = heldForIdle.length;
for (const held of heldForIdle) {
  const { reader, req } = work[held.i];
  if (timedOut(held.baseRes)) {
    held.baseRes = await retryAtIdle(cfg.baseUrl + req.path, reader.headers, held.baseRes);
  }
  if (timedOut(held.headRes)) {
    held.headRes = await retryAtIdle(cfg.headUrl + req.path, reader.headers, held.headRes);
  }
  if (!timedOut(held.baseRes) && !timedOut(held.headRes)) idleAnswered++;
}
for (const held of heldForIdle) judge(held.i, held.baseRes, held.headRes);

if (failAt < work.length) {
  console.error(failure);
  process.exit(1);
}

if (initial && !sample) {
  if (
    nonVacuous.pub2Links === 0 ||
    nonVacuous.pub2LinkedFrom === 0 ||
    nonVacuous.pub2Members === 0
  ) {
    console.error(`stage=${cfg.stage}: vacuous PUB-2 closure: ${JSON.stringify(nonVacuous)}`);
    process.exit(1);
  }
  if (nonVacuous.notesOutgoing === 0 || nonVacuous.notesReferencedBy === 0) {
    console.error(
      `stage=${cfg.stage}: vacuous notes-md artifact references: ${JSON.stringify(nonVacuous)}`
    );
    process.exit(1);
  }
  if (!(nonVacuous.alicePub2In > nonVacuous.bobPub2In)) {
    console.error(
      `stage=${cfg.stage}: alice reads ${nonVacuous.alicePub2In} edges into PUB-2 and bob ${nonVacuous.bobPub2In}; ` +
        `the lens alice reserves on PUB-2 should give her at least one edge more than him`
    );
    process.exit(1);
  }
}
let sampleNote = "";
if (initial && sample) {
  if (aliceEdges === 0) {
    console.error(
      `stage=${cfg.stage}: vacuous sample: alice@example.com reads no edge of any sampled issue`
    );
    process.exit(1);
  }
  sampleNote = `; alice@example.com reads ${aliceEdges} edges of GET /api/v1/references`;
}

const retryNote =
  idleItems > 0
    ? `; ${concurrentAsks} concurrent asks (${concurrentTimeouts} REFERENCES_TIMEOUT), ${idleItems} item(s) asked again at idle (${idleAnswered} answered)`
    : `; ${concurrentAsks} concurrent asks (0 REFERENCES_TIMEOUT), 0 items asked again at idle`;
console.log(
  `${cfg.stage}: ${work.length} comparisons matched byte for byte ` +
    (sample
      ? `(${readers.length} readers x ${requests.length} forms over ${cfg.issues.length} sampled issues${sampleNote})`
      : `(${readers.length} readers x ${requests.length} forms, since/after=${cfg.sinceSeq})`) +
    retryNote
);
