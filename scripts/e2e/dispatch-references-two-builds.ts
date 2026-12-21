// The comparison of dispatch-references-two-builds.sh, which runs it once for each stage: it asks
// both builds every route form of the manifest for every reader in it, compares each item's two
// answers byte for byte, and prints the stage's note, or the first item in work order that failed
// and exits 1. The script's header says what is compared, how a REFERENCES_TIMEOUT is asked again
// and what the snapshot holds.
//
//   COMPARE_MANIFEST=<manifest.json> COMPARE_AGENT_TOKEN=<token> \
//     bun scripts/e2e/dispatch-references-two-builds.ts
//
// The manifest is the one compare_all writes; the agent bearer comes through the environment, so
// no process's arguments hold it.
import { createHash } from "node:crypto";
import { closeSync, openSync, readFileSync, readSync, writeSync } from "node:fs";

type Answer = { status: number; body: string };
type Reader = { name: string; headers: Record<string, string> };
type RouteForm = { route: string; form: string; path: string };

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

// The sample mode reads, of each sampled issue, the forms a sample comparison needs: the
// issue read with versions absent and with relation=links and linked_from, and to= and from=
// the issue, bare.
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
  requests.push({
    route: "GET /api/v1/artifacts/{id}/references",
    form: `${art.label} (${art.id})`,
    path: `/api/v1/artifacts/${art.id}/references`,
  });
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

// A read of an issue references that reaches its time bound (referencesClosureBound in
// api/references.go, 2s) answers 503 REFERENCES_TIMEOUT, which tells the caller to ask again
// later: the load of the moment decides it, not the rule a build reads by, so it is no answer
// to compare. In the concurrent pass (16 reads in flight), asking again under the same load
// times out again, so each build is asked once; any item where base or head answered
// REFERENCES_TIMEOUT is kept aside and asked again once the concurrent pass finishes, one item
// at a time and one build at a time, up to four more times a second longer apart each time,
// before the answers are compared. A build that still answers REFERENCES_TIMEOUT at idle fails
// the comparison and its failure says it timed out at idle.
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

// writeAll writes all of text to fd, however many writes the kernel takes for it.
function writeAll(fd: number, text: string) {
  const bytes = Buffer.from(text);
  for (let at = 0; at < bytes.length; ) at += writeSync(fd, bytes, at);
}

// digestOf is what the snapshot keeps of an answer body: its length in bytes and its sha256.
function digestOf(body: string) {
  return {
    length: Buffer.byteLength(body),
    sha256: createHash("sha256").update(body).digest("hex"),
  };
}

// firstLines prints the first ten lines of an answer as firstDiff prints lines.
function firstLines(raw: string) {
  return prettyLines(raw)
    .slice(0, 10)
    .map((line, i) => `  ${i + 1}: ${line}`)
    .join("\n");
}

// snapshotLines yields the lines of the file at path one at a time, reading it a MiB at a
// time, so no string of the whole file is ever built.
function* snapshotLines(path: string) {
  const fd = openSync(path, "r");
  try {
    const chunk = Buffer.alloc(1 << 20);
    let pending: Buffer[] = [];
    while (true) {
      const n = readSync(fd, chunk, 0, chunk.length, null);
      if (n <= 0) break;
      const data = chunk.subarray(0, n);
      let start = 0;
      while (true) {
        const nl = data.indexOf(10, start);
        if (nl === -1) break;
        pending.push(data.subarray(start, nl));
        const line = Buffer.concat(pending).toString("utf8");
        pending = [];
        yield line;
        start = nl + 1;
      }
      if (start < n) pending.push(Buffer.from(data.subarray(start)));
    }
    if (pending.length > 0) yield Buffer.concat(pending).toString("utf8");
  } finally {
    closeSync(fd);
  }
}

const initial = cfg.mode === "initial";

// check-unchanged holds each item to the status, length and sha256 of the answer the initial
// stage saved, read back one line at a time.
const before = cfg.mode === "check-unchanged" ? new Map() : null;
if (before !== null) {
  for (const line of snapshotLines(cfg.snapshot)) {
    const { key, ...answer } = JSON.parse(line);
    before.set(key, answer);
  }
}
const snapshotFd = initial ? openSync(cfg.snapshot, "w") : null;

// Build work list in deterministic order so the first mismatch reported is deterministic.
const work: { reader: Reader; req: RouteForm; key: string }[] = [];
for (const reader of readers) {
  for (const req of requests) {
    work.push({ reader, req, key: `${reader.name}\t${req.route}\t${req.form}` });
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

// Non-vacuity in the sample mode: alice reads edges of GET /api/v1/references at all.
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

// judge compares one item as soon as both builds have answered it, and keeps nothing of its
// answers: an item that passes writes its snapshot line (initial) or is held to its saved one
// (check-unchanged), and of the items that fail only the first in work order is kept, as its
// message (failAt, failure), whatever order the answers come in. An item at or after failAt
// cannot change the report and is not judged.
let failAt = work.length;
let failure = "";
function failed(i: number, message: string) {
  failAt = i;
  failure = message;
}

function judge(i: number, baseRes: Answer, headRes: Answer) {
  if (i >= failAt) return;
  const { reader, req, key } = work[i];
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
  if (baseRes.body !== headRes.body) {
    return failed(
      i,
      where +
        `base and head answers differ (status=${baseRes.status})\n` +
        firstDiff("base", baseRes.body, "head", headRes.body)
    );
  }
  if (before === null && !initial) return;

  const answer = { status: baseRes.status, ...digestOf(baseRes.body) };
  if (before !== null) {
    const prev = before.get(key);
    if (!prev) return failed(i, `stage=${cfg.stage}: missing baseline snapshot for ${key}`);
    if (
      prev.status !== answer.status ||
      prev.length !== answer.length ||
      prev.sha256 !== answer.sha256
    ) {
      return failed(
        i,
        where +
          `base answer changed after planting reserved links (before=${prev.status} after=${answer.status})\n` +
          `before: length=${prev.length} sha256=${prev.sha256}\n` +
          `after: length=${answer.length} sha256=${answer.sha256}\n` +
          `the snapshot keeps the digest of each answer, not its body, so these are the first lines of the answer after:\n` +
          firstLines(baseRes.body)
      );
    }
  }

  if (initial) {
    writeAll(snapshotFd as number, JSON.stringify({ key, ...answer }) + "\n");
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
        req.route === "GET /api/v1/artifacts/{id}/references" &&
        req.form.startsWith("PUB-1/notes-md")
      ) {
        const parsed = JSON.parse(headRes.body);
        nonVacuous.notesOutgoing = (parsed.outgoing ?? []).length;
        nonVacuous.notesReferencedBy = (parsed.referenced_by ?? []).length;
      }
    }
    if (!sample && reader.name.startsWith("bob@example.com")) {
      if (req.route === "GET /api/v1/references" && req.form === "to=dispatch://PUB-2 (issue)") {
        nonVacuous.bobPub2In = (JSON.parse(headRes.body).edges ?? []).length;
      }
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

// Ask every item whose base or head answered REFERENCES_TIMEOUT again at idle, one item at a
// time and one build at a time, in deterministic work order, then judge those items.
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
      `stage=${cfg.stage}: reserved nodes not visible to author alice (${nonVacuous.alicePub2In}) ` +
        `above other reader bob (${nonVacuous.bobPub2In})`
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
if (initial) closeSync(snapshotFd as number);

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
