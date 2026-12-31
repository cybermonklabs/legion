import {
  appendFileSync,
  closeSync,
  mkdirSync,
  openSync,
  readFileSync,
  readSync,
  rmSync,
  writeSync,
} from "node:fs";
import { dirname, join } from "node:path";
import { StringDecoder } from "node:string_decoder";
import { parseArgs } from "node:util";
import { isAttachment, outage } from "../../packages/contracts/src/http-status";
import { everyRow, type ListPage } from "../../packages/contracts/src/whole-list";
import type { ActiveDispatchConfig } from "../../packages/envoy-client/src/dispatch-config";
import { DISPATCH_TOOL_DEADLINE_MS } from "../../packages/envoy-client/src/dispatch-http";
import { formatDispatchWarning } from "../../packages/envoy-client/src/dispatch-warning";
import {
  sessionConfigFile,
  sessionDispatchSettings,
} from "../../packages/envoy-client/src/session-settings";

const REPO = join(import.meta.dir, "..", "..");
const ENGINE_READER = join(REPO, "packages/envoy/internal/dispatch/pmdoc/gen/differential.ts");
const GO_MODULE = join(REPO, "packages/envoy");
const GO_PACKAGE = "./internal/dispatch/pmdoc";
const DEFAULT_RATE = 5;
const IN_FLIGHT = 8;
const ATTEMPTS = 5;
const MIN_STORED_PARAGRAPH = 64;

const GROUPS = [
  "comment",
  "message",
  "ask-question",
  "ask-option-label",
  "ask-option-description",
  "ask-answer",
  "ask-resolution",
  "approval-reason",
  "component-prose",
  "document-version",
] as const;

type Group = (typeof GROUPS)[number];

const CLASSES = [
  "the two agree",
  "format differs",
  "the browser lost text",
  "Go loses text",
  "the text differs both ways",
  "the browser cannot read it",
  "Go cannot read it",
] as const;

type TextClass = (typeof CLASSES)[number];

function readingMode(group: Group): "latest" | "version" {
  return group === "document-version" ? "version" : "latest";
}

type DispatchConfig = Pick<ActiveDispatchConfig, "url" | "credential">;

interface StoredText {
  readonly id: string;
  readonly group: Group;
  readonly markdown: string;
}

interface VersionRef {
  readonly artifact: string;
  readonly number: number;
}

interface UnitRecord {
  readonly unit: string;
  readonly texts: readonly StoredText[];
  readonly issues?: readonly string[];
  readonly versions?: readonly VersionRef[];
  readonly served?: "markdown" | "file";
  readonly error?: string;
  readonly requests: number;
  readonly at: number;
  readonly ms: number;
}

interface PmNode {
  readonly type: string;
  readonly text?: string;
  readonly attrs?: Record<string, unknown>;
  readonly marks?: readonly PmMark[];
  readonly content?: readonly PmNode[];
}

interface PmMark {
  readonly type: string;
  readonly attrs?: Record<string, unknown>;
}

interface TextReading {
  readonly go: PmNode | null;
  readonly browser: PmNode | null;
  readonly browserError?: string;
}

interface ClassedText {
  readonly id: string;
  readonly group: Group;
  readonly class: TextClass;
}

interface ClassCount {
  readonly class: TextClass;
  readonly texts: number;
  readonly groups: Readonly<Partial<Record<Group, number>>>;
}

interface CensusReport {
  readonly texts: number;
  readonly requests: number;
  readonly readSeconds: number;
  readonly classSeconds: number;
  readonly failedUnits: number;
  readonly classes: readonly ClassCount[];
  readonly groups: readonly { group: Group; texts: number }[];
  readonly defects: readonly ClassedText[];
}

interface RunOptions {
  readonly json: boolean;
  readonly fetch: boolean;
  readonly fetchOnly: boolean;
  readonly projects: readonly string[];
  readonly corpus: string;
  readonly work: string;
  readonly rate: number;
  readonly checkFiles: readonly string[];
}

function text(id: string, group: Group, markdown: unknown): StoredText[] {
  return typeof markdown === "string" && markdown !== "" ? [{ id, group, markdown }] : [];
}

interface ApiComment {
  readonly id: string;
  readonly body?: string;
}

interface ApiMessageThread {
  readonly message?: ApiComment;
  readonly replies?: readonly ApiComment[];
}

interface ApiAsk {
  readonly id: string;
  readonly question?: string;
  readonly options?: readonly { id?: string; label?: string; description?: string }[] | null;
  readonly answer?: { text?: string | null } | null;
  readonly resolution?: { reason?: string } | null;
}

interface ApiArtifact {
  readonly id: string;
  readonly kind?: string;
  readonly latest_version: number | null;
  readonly approval?: { reason?: string | null } | null;
}

interface ApiComponentTree {
  readonly components?: readonly { id?: string; prose?: string }[] | null;
}

function commentTexts(comments: readonly ApiComment[]): StoredText[] {
  return comments.flatMap((comment) => text(`comment/${comment.id}`, "comment", comment.body));
}

function messageTexts(threads: readonly ApiMessageThread[]): StoredText[] {
  return threads.flatMap((thread) =>
    [thread.message, ...(thread.replies ?? [])].flatMap((message) =>
      message === undefined ? [] : text(`message/${message.id}`, "message", message.body)
    )
  );
}

function askTexts(asks: readonly ApiAsk[]): StoredText[] {
  return asks.flatMap((ask) => [
    ...text(`ask/${ask.id}/question`, "ask-question", ask.question),
    ...(ask.options ?? []).flatMap((option, index) => {
      const name = option.id ?? String(index);
      return [
        ...text(`ask/${ask.id}/option/${name}/label`, "ask-option-label", option.label),
        ...text(
          `ask/${ask.id}/option/${name}/description`,
          "ask-option-description",
          option.description
        ),
      ];
    }),
    ...text(`ask/${ask.id}/answer`, "ask-answer", ask.answer?.text),
    ...text(`ask/${ask.id}/resolution`, "ask-resolution", ask.resolution?.reason),
  ]);
}

function approvalTexts(artifacts: readonly ApiArtifact[]): StoredText[] {
  return artifacts
    .filter((artifact) => artifact.kind === "doc")
    .flatMap((artifact) =>
      text(`approval/${artifact.id}`, "approval-reason", artifact.approval?.reason)
    );
}

function componentTexts(tree: ApiComponentTree, project: string): StoredText[] {
  return (tree.components ?? []).flatMap((component, index) =>
    text(`component/${project}/${component.id ?? index}`, "component-prose", component.prose)
  );
}

function artifactVersions(artifacts: readonly ApiArtifact[]): VersionRef[] {
  return artifacts
    .filter((artifact) => artifact.kind === "doc")
    .flatMap((artifact) =>
      Array.from({ length: artifact.latest_version ?? 0 }, (_, index) => ({
        artifact: artifact.id,
        number: index + 1,
      }))
    );
}

class Rate {
  private next = 0;
  private readonly gap: number;

  constructor(rate: number) {
    this.gap = 1000 / rate;
  }

  async take(): Promise<void> {
    const now = Date.now();
    const at = Math.max(now, this.next);
    this.next = at + this.gap;
    if (at > now) await Bun.sleep(at - now);
  }
}

class HttpError extends Error {
  constructor(
    readonly status: number,
    message: string
  ) {
    super(message);
  }
}

class StoredFileError extends HttpError {}

interface Spend {
  requests: number;
}

async function get<T>(config: DispatchConfig, path: string, rate: Rate, spend: Spend): Promise<T> {
  let last = "";
  for (let attempt = 1; attempt <= ATTEMPTS; attempt++) {
    await rate.take();
    spend.requests += 1;
    try {
      const url = `${config.url}${path}`;
      const deadline = AbortSignal.timeout(DISPATCH_TOOL_DEADLINE_MS);
      const response = await fetch(url, {
        headers: await config.credential.headers("GET", url, undefined, deadline),
        signal: deadline,
      });
      if (response.ok) {
        if (!isAttachment(response.headers)) return (await response.json()) as T;
        await response.body?.cancel();
        throw new StoredFileError(
          response.status,
          `${response.status} a stored file's bytes (Content-Disposition: attachment), not JSON`
        );
      }
      const body = (await response.text()).slice(0, 200);
      if (!outage(response.status)) {
        throw new HttpError(response.status, `${response.status} ${body}`);
      }
      last = `${response.status} ${body}`;
    } catch (error) {
      if (error instanceof HttpError) throw error;
      last = String(error);
    }
    await Bun.sleep(Math.min(30_000, 500 * 2 ** attempt));
  }
  throw new HttpError(0, `GET ${path}: ${ATTEMPTS} attempts failed: ${last}`);
}

let requests = 0;

async function everyArtifact(
  config: DispatchConfig,
  path: string,
  rate: Rate,
  spend: Spend
): Promise<ApiArtifact[]> {
  const artifacts: ApiArtifact[] = [];
  while (true) {
    const page = await get<{ items: ApiArtifact[]; total: number }>(
      config,
      `${path}?limit=200&offset=${artifacts.length}`,
      rate,
      spend
    );
    artifacts.push(...page.items);
    if (page.items.length === 0 || artifacts.length >= page.total) return artifacts;
  }
}

interface Unit {
  readonly unit: string;
  read(
    config: DispatchConfig,
    rate: Rate,
    spend: Spend
  ): Promise<Omit<UnitRecord, "unit" | "requests" | "at" | "ms">>;
}

function projectUnits(project: string): Unit[] {
  const encoded = encodeURIComponent(project);
  return [
    {
      unit: `project-issues/${project}`,
      async read(config, rate, spend) {
        const issues = await get<{ key: string }[]>(
          config,
          `/api/v1/issues?project=${encoded}`,
          rate,
          spend
        );
        return { texts: [], issues: issues.map((issue) => issue.key) };
      },
    },
    {
      unit: `project-architecture/${project}`,
      async read(config, rate, spend) {
        try {
          const tree = await get<ApiComponentTree>(
            config,
            `/api/v2/projects/${encoded}/architecture`,
            rate,
            spend
          );
          return { texts: componentTexts(tree, project) };
        } catch (error) {
          if (error instanceof HttpError && error.status === 404) return { texts: [] };
          throw error;
        }
      },
    },
    {
      unit: `project-artifacts/${project}`,
      async read(config, rate, spend) {
        const artifacts = await everyArtifact(
          config,
          `/api/v2/projects/${encoded}/artifacts`,
          rate,
          spend
        );
        return { texts: approvalTexts(artifacts), versions: artifactVersions(artifacts) };
      },
    },
  ];
}

function issueUnits(key: string): Unit[] {
  const encoded = encodeURIComponent(key);
  return [
    {
      unit: `issue-comments/${key}`,
      async read(config, rate, spend) {
        const comments = await get<ApiComment[] | null>(
          config,
          `/api/v1/issues/${encoded}/comments`,
          rate,
          spend
        );
        return { texts: commentTexts(comments ?? []) };
      },
    },
    {
      unit: `issue-messages/${key}`,
      async read(config, rate, spend) {
        const threads = await get<ApiMessageThread[] | null>(
          config,
          `/api/v1/issues/${encoded}/messages`,
          rate,
          spend
        );
        return { texts: messageTexts(threads ?? []) };
      },
    },
    {
      unit: `issue-asks/${key}`,
      async read(config, rate, spend) {
        const asks = await get<ApiAsk[] | null>(
          config,
          `/api/v1/issues/${encoded}/asks`,
          rate,
          spend
        );
        return { texts: askTexts(asks ?? []) };
      },
    },
    {
      unit: `issue-artifacts/${key}`,
      async read(config, rate, spend) {
        const artifacts = await everyArtifact(
          config,
          `/api/v2/issues/${encoded}/artifacts`,
          rate,
          spend
        );
        return { texts: approvalTexts(artifacts), versions: artifactVersions(artifacts) };
      },
    },
  ];
}

function versionUnit(version: VersionRef): Unit {
  const unit = `version/${version.artifact}/${version.number}`;
  return {
    unit,
    async read(config, rate, spend) {
      try {
        const read = await get<{ markdown?: string }>(
          config,
          `/api/v2/artifacts/${version.artifact}/versions/${version.number}`,
          rate,
          spend
        );
        return { texts: text(unit, "document-version", read.markdown), served: "markdown" };
      } catch (error) {
        if (error instanceof StoredFileError) return { texts: [], served: "file" };
        throw error;
      }
    },
  };
}

type UnitSummary = Omit<UnitRecord, "texts">;

function* jsonLines<T>(path: string): Generator<T> {
  const handle = openSync(path, "r");
  try {
    const chunk = Buffer.allocUnsafe(1 << 20);
    const decoder = new StringDecoder("utf8");
    let buffer = "";
    while (true) {
      const read = readSync(handle, chunk, 0, chunk.length, null);
      if (read === 0) break;
      buffer += decoder.write(chunk.subarray(0, read));
      let start = 0;
      let newline = buffer.indexOf("\n", start);
      while (newline !== -1) {
        const line = buffer.slice(start, newline);
        if (line.trim() !== "") yield JSON.parse(line) as T;
        start = newline + 1;
        newline = buffer.indexOf("\n", start);
      }
      buffer = buffer.slice(start);
    }
    buffer += decoder.end();
    if (buffer.trim() !== "") yield JSON.parse(buffer) as T;
  } finally {
    closeSync(handle);
  }
}

function unverifiedVersion(line: UnitRecord): boolean {
  return line.unit.startsWith("version/") && line.served === undefined && line.texts.length > 0;
}

function* storedTexts(path: string): Generator<StoredText> {
  const seen = new Set<string>();
  for (const unit of jsonLines<UnitRecord>(path)) {
    if (unverifiedVersion(unit)) continue;
    for (const stored of unit.texts) {
      if (seen.has(stored.id)) continue;
      seen.add(stored.id);
      yield stored;
    }
  }
}

class Corpus {
  readonly done = new Map<string, UnitSummary>();
  readonly unverified = new Set<string>();

  constructor(readonly path: string) {
    mkdirSync(dirname(path), { recursive: true });
    try {
      for (const line of jsonLines<UnitRecord>(path)) {
        const { texts: _texts, ...summary } = line;
        if (unverifiedVersion(line)) {
          this.unverified.add(summary.unit);
          continue;
        }
        this.unverified.delete(summary.unit);
        this.done.set(summary.unit, summary);
      }
    } catch (error) {
      if ((error as NodeJS.ErrnoException).code !== "ENOENT") throw error;
    }
  }

  record(unit: UnitRecord): void {
    const { texts: _texts, ...summary } = unit;
    this.unverified.delete(summary.unit);
    this.done.set(summary.unit, summary);
    appendFileSync(this.path, `${JSON.stringify(unit)}\n`);
  }
}

function refuseUnverified(corpus: Corpus): void {
  const count = corpus.unverified.size;
  if (count === 0) return;
  throw new Error(
    `${corpus.path} holds ${count} document version${count === 1 ? "" : "s"} with a text and ` +
      "no `served`, whose text may be the bytes of a stored file, so no run reads the texts of " +
      "this corpus. Run the census without --no-fetch to read those versions again: the corpus " +
      "keeps every other unit."
  );
}

async function readUnits(
  config: DispatchConfig,
  corpus: Corpus,
  units: readonly Unit[],
  rate: Rate,
  label: string
): Promise<void> {
  const pending = units.filter((unit) => !corpus.done.has(unit.unit));
  console.error(`${label}: ${pending.length} of ${units.length} units left to read`);
  let next = 0;
  let done = 0;
  const started = Date.now();
  const reader = async (): Promise<void> => {
    while (next < pending.length) {
      const unit = pending[next++];
      const spend: Spend = { requests: 0 };
      const opened = Date.now();
      try {
        const read = await unit.read(config, rate, spend);
        corpus.record({
          unit: unit.unit,
          requests: spend.requests,
          at: Date.now(),
          ms: Date.now() - opened,
          ...read,
        });
      } catch (error) {
        corpus.record({
          unit: unit.unit,
          texts: [],
          requests: spend.requests,
          at: Date.now(),
          ms: Date.now() - opened,
          error: String(error),
        });
      }
      done += 1;
      requests += spend.requests;
      if (done % 250 === 0 || done === pending.length) {
        const seconds = (Date.now() - started) / 1000;
        const left = ((pending.length - done) * seconds) / done;
        console.error(
          `${label}: ${done}/${pending.length} units, ${requests} requests, ` +
            `${seconds.toFixed(0)}s elapsed, ~${left.toFixed(0)}s left`
        );
      }
    }
  };
  await Promise.all(Array.from({ length: Math.min(IN_FLIGHT, pending.length) }, reader));
}

function recordedIssues(corpus: Corpus, projects: readonly string[]): string[] {
  return projects.flatMap((project) => [
    ...(corpus.done.get(`project-issues/${project}`)?.issues ?? []),
  ]);
}

function recordedVersions(corpus: Corpus): VersionRef[] {
  const seen = new Set<string>();
  const all: VersionRef[] = [];
  for (const unit of corpus.done.values()) {
    for (const version of unit.versions ?? []) {
      const key = `${version.artifact}/${version.number}`;
      if (seen.has(key)) continue;
      seen.add(key);
      all.push(version);
    }
  }
  return all;
}

function versionOrder(versions: readonly VersionRef[]): VersionRef[] {
  const byArtifact = new Map<string, number[]>();
  for (const version of versions) {
    const numbers = byArtifact.get(version.artifact);
    if (numbers === undefined) byArtifact.set(version.artifact, [version.number]);
    else numbers.push(version.number);
  }
  const queues = [...byArtifact].map(([artifact, numbers]) => ({
    artifact,
    numbers: [...numbers].sort((left, right) => right - left),
  }));
  const rounds = Math.max(0, ...queues.map((queue) => queue.numbers.length));
  const ordered: VersionRef[] = [];
  for (let round = 0; round < rounds; round++) {
    for (const queue of queues) {
      const number = queue.numbers[round];
      if (number !== undefined) ordered.push({ artifact: queue.artifact, number });
    }
  }
  return ordered;
}

async function readCorpus(
  config: DispatchConfig,
  corpus: Corpus,
  projects: readonly string[],
  rate: Rate
): Promise<void> {
  await readUnits(config, corpus, projects.flatMap(projectUnits), rate, "projects");
  const issues = recordedIssues(corpus, projects);
  await readUnits(config, corpus, issues.flatMap(issueUnits), rate, "issues");
  await readUnits(
    config,
    corpus,
    versionOrder(recordedVersions(corpus)).map(versionUnit),
    rate,
    "versions"
  );
}

const BLOCK_ID = "blockId";

function canonicalAttrs(
  attrs: Record<string, unknown> | undefined
): Record<string, unknown> | undefined {
  if (attrs === undefined) return undefined;
  const keys = Object.keys(attrs)
    .filter((key) => key !== BLOCK_ID && attrs[key] !== null && attrs[key] !== undefined)
    .sort();
  if (keys.length === 0) return undefined;
  const out: Record<string, unknown> = {};
  for (const key of keys) out[key] = attrs[key];
  return out;
}

function canonicalMarks(marks: readonly PmMark[] | undefined): PmMark[] | undefined {
  if (marks === undefined || marks.length === 0) return undefined;
  const canonical = marks.map((mark) => ({
    type: mark.type,
    ...(canonicalAttrs(mark.attrs) === undefined ? {} : { attrs: canonicalAttrs(mark.attrs) }),
  }));
  canonical.sort((left, right) => JSON.stringify(left).localeCompare(JSON.stringify(right)));
  return canonical;
}

function padShortRows(node: PmNode): PmNode {
  const content = node.content?.map(padShortRows);
  if (node.type !== "table" || content === undefined || content.length === 0) {
    return content === undefined ? node : { ...node, content };
  }
  const header = content[0];
  const width = header.content?.length ?? 0;
  const rows = content.map((row, index) => {
    const cells = row.content ?? [];
    if (index === 0 || cells.length === 0 || cells.length >= width) return row;
    const padded = [...cells];
    while (padded.length < width) {
      padded.push({
        type: "table_cell",
        attrs: {
          alignment: header.content?.[padded.length]?.attrs?.alignment ?? null,
          colspan: 1,
          colwidth: null,
          rowspan: 1,
        },
        content: [{ type: "paragraph" }],
      });
    }
    return { ...row, content: padded };
  });
  return { ...node, content: rows };
}

function canonicalNode(node: PmNode): unknown {
  const attrs = canonicalAttrs(node.attrs);
  const marks = canonicalMarks(node.marks);
  return {
    type: node.type,
    ...(node.text === undefined || node.text === "" ? {} : { text: node.text }),
    ...(attrs === undefined ? {} : { attrs }),
    ...(marks === undefined ? {} : { marks }),
    ...(node.content === undefined || node.content.length === 0
      ? {}
      : { content: node.content.map(canonicalNode) }),
  };
}

function canonicalTree(node: PmNode): string {
  return JSON.stringify(canonicalNode(padShortRows(node)));
}

function visibleText(node: PmNode): string {
  const parts: string[] = [];
  const walk = (current: PmNode): void => {
    if (typeof current.text === "string") parts.push(current.text);
    for (const child of current.content ?? []) walk(child);
  };
  walk(node);
  return parts.join("");
}

function isSubsequence(part: string, whole: string): boolean {
  let index = 0;
  for (const character of whole) {
    if (index >= part.length) return true;
    if (part.startsWith(character, index)) index += character.length;
  }
  return index >= part.length;
}

function classify(reading: TextReading): TextClass {
  if (reading.browser === null) return "the browser cannot read it";
  if (reading.go === null) return "Go cannot read it";
  if (canonicalTree(reading.go) === canonicalTree(reading.browser)) return "the two agree";
  const go = visibleText(reading.go);
  const browser = visibleText(reading.browser);
  if (go === browser) return "format differs";
  if (isSubsequence(browser, go)) return "the browser lost text";
  if (isSubsequence(go, browser)) return "Go loses text";
  return "the text differs both ways";
}

async function run(
  command: readonly string[],
  cwd: string,
  log: string,
  environment: Readonly<Record<string, string>> = {}
): Promise<void> {
  const handle = openSync(log, "w");
  try {
    const child = Bun.spawn([...command], {
      cwd,
      stdout: handle,
      stderr: handle,
      env: { ...process.env, ...environment },
    });
    const code = await child.exited;
    if (code !== 0) {
      throw new Error(`${command.join(" ")} exited ${code}; see ${log}`);
    }
  } finally {
    closeSync(handle);
  }
}
interface TextPlace {
  readonly id: string;
  readonly group: Group;
}

function textPlaces(corpus: string): TextPlace[] {
  const places: TextPlace[] = [];
  for (const stored of storedTexts(corpus)) places.push({ id: stored.id, group: stored.group });
  return places;
}

interface Shard {
  readonly dir: string;
  readonly places: TextPlace[];
}

const SHARD_BYTES = 64 << 20;

function writeShards(batch: string, corpus: string, wanted: ReadonlySet<string>): Shard[] {
  const shards: Shard[] = [];
  let handle: number | undefined;
  let bytes = 0;
  try {
    for (const stored of storedTexts(corpus)) {
      if (!wanted.has(stored.id)) continue;
      if (handle === undefined || bytes >= SHARD_BYTES) {
        if (handle !== undefined) closeSync(handle);
        const dir = join(batch, `shard-${String(shards.length).padStart(3, "0")}`);
        mkdirSync(dir, { recursive: true });
        shards.push({ dir, places: [] });
        handle = openSync(join(dir, "reader-corpus.jsonl"), "w");
        bytes = 0;
      }
      const line = `${JSON.stringify({ id: stored.id, md: stored.markdown })}\n`;
      const length = Buffer.byteLength(line);
      if (writeSync(handle, line) !== length) throw new Error("short write to a shard");
      bytes += length;
      shards[shards.length - 1].places.push({ id: stored.id, group: stored.group });
    }
  } finally {
    if (handle !== undefined) closeSync(handle);
  }
  return shards;
}

interface EngineLine {
  readonly id: string;
  readonly md?: { pm?: PmNode; err?: string } | null;
  readonly md_readonly?: { pm?: PmNode; err?: string } | null;
}

interface DumpLine {
  readonly id: string;
  readonly display?: PmNode;
  readonly display_version?: PmNode;
}

function engineReading(reading: EngineLine["md"]): PmNode | { error: string } {
  if (reading === null || reading === undefined) return { error: "no reading" };
  if (reading.err !== undefined) return { error: reading.err };
  return reading.pm ?? { error: "no reading" };
}

function classifyBatch(
  places: readonly TextPlace[],
  batch: string,
  visit?: (stored: TextPlace, reading: TextReading) => void
): ClassedText[] {
  const editingLines = jsonLines<EngineLine>(join(batch, "engine.jsonl"));
  const readOnlyLines = jsonLines<EngineLine>(join(batch, "engine-readonly.jsonl"));
  const dumpLines = jsonLines<DumpLine>(join(batch, "go-dump.jsonl"));
  const classed: ClassedText[] = [];
  try {
    for (const stored of places) {
      const edit = editingLines.next().value;
      const shown = readOnlyLines.next().value;
      const go = dumpLines.next().value;
      if (edit?.id !== stored.id || shown?.id !== stored.id || go?.id !== stored.id) {
        throw new Error(`the readers do not follow the corpus at ${stored.id}`);
      }
      const version = readingMode(stored.group) === "version";
      const browser = engineReading(version ? edit.md : shown.md_readonly);
      const tree = version ? go.display_version : go.display;
      const reading: TextReading = {
        go: tree ?? null,
        browser: "error" in browser ? null : browser,
        ...("error" in browser ? { browserError: browser.error } : {}),
      };
      visit?.(stored, reading);
      classed.push({ ...stored, class: classify(reading) });
    }
  } finally {
    editingLines.return(undefined);
    readOnlyLines.return(undefined);
    dumpLines.return(undefined);
  }
  return classed;
}

function readVerdicts(path: string): Map<string, TextClass> {
  const verdicts = new Map<string, TextClass>();
  try {
    for (const verdict of jsonLines<ClassedText>(path)) verdicts.set(verdict.id, verdict.class);
  } catch (error) {
    if ((error as NodeJS.ErrnoException).code !== "ENOENT") throw error;
  }
  return verdicts;
}

async function classifyCorpus(corpus: string, work: string): Promise<ClassedText[]> {
  const verdictsPath = join(work, "verdicts.jsonl");
  const verdicts = readVerdicts(verdictsPath);
  const places = textPlaces(corpus);
  const pending = places.filter((place) => !verdicts.has(place.id));
  console.error(
    `readers: ${places.length} texts, ${verdicts.size} already classed, ${pending.length} to read`
  );
  if (pending.length > 0) {
    const batch = join(work, `batch-${new Date().toISOString().replace(/[:.]/gu, "-")}`);
    const shards = writeShards(batch, corpus, new Set(pending.map((place) => place.id)));
    console.error(`readers: ${pending.length} texts in ${shards.length} shards under ${batch}`);
    for (const [index, shard] of shards.entries()) {
      const readerCorpus = join(shard.dir, "reader-corpus.jsonl");
      const editing = join(shard.dir, "engine.jsonl");
      await run(
        ["bun", ENGINE_READER, readerCorpus, editing, "md"],
        REPO,
        join(shard.dir, "engine.log")
      );
      await run(
        [
          "bun",
          ENGINE_READER,
          "--read-only",
          readerCorpus,
          join(shard.dir, "engine-readonly.jsonl"),
          "md",
        ],
        REPO,
        join(shard.dir, "engine-readonly.log")
      );
      await run(
        [
          "go",
          "test",
          "-tags",
          "testhooks",
          GO_PACKAGE,
          "-run",
          "^TestDifferentialDump$",
          "-count=1",
          "-timeout",
          "0",
        ],
        GO_MODULE,
        join(shard.dir, "go.log"),
        {
          PMDOC_DIFF_CORPUS: readerCorpus,
          PMDOC_DIFF_ENGINE: editing,
          PMDOC_DIFF_OUT: join(shard.dir, "go-dump.jsonl"),
        }
      );
      const read = classifyBatch(shard.places, shard.dir);
      appendFileSync(verdictsPath, read.map((one) => `${JSON.stringify(one)}\n`).join(""));
      for (const one of read) verdicts.set(one.id, one.class);
      rmSync(shard.dir, { recursive: true, force: true });
      console.error(
        `readers: shard ${index + 1} of ${shards.length}, ${read.length} texts classed`
      );
    }
  }
  return places.map((place) => ({
    ...place,
    class: verdicts.get(place.id) as TextClass,
  }));
}

function censusReport(
  classed: readonly { id: string; group: Group; class: TextClass }[],
  spent: readonly UnitSummary[],
  classSeconds: number
): CensusReport {
  const classes = CLASSES.map((name) => {
    const rows = classed.filter((row) => row.class === name);
    const groups: Partial<Record<Group, number>> = {};
    for (const row of rows) groups[row.group] = (groups[row.group] ?? 0) + 1;
    return { class: name, texts: rows.length, groups };
  });
  const empty: readonly TextClass[] = [
    "Go loses text",
    "the text differs both ways",
    "Go cannot read it",
  ];
  const ends = spent.map((unit) => unit.at);
  return {
    texts: classed.length,
    requests: spent.reduce((total, unit) => total + unit.requests, 0),
    readSeconds:
      spent.length === 0
        ? 0
        : (Math.max(...ends) - Math.min(...spent.map((unit) => unit.at - unit.ms))) / 1000,
    classSeconds,
    failedUnits: spent.filter((unit) => unit.error !== undefined).length,
    classes,
    groups: GROUPS.map((group) => ({
      group,
      texts: classed.filter((row) => row.group === group).length,
    })),
    defects: classed.filter((row) => empty.includes(row.class)),
  };
}

function printReport(report: CensusReport): void {
  console.log(
    `texts: ${report.texts}  requests: ${report.requests}  ` +
      `reading: ${report.readSeconds.toFixed(0)}s  classing: ${report.classSeconds.toFixed(0)}s  ` +
      `units the server would not answer: ${report.failedUnits}`
  );
  console.log("Classes");
  console.table(
    report.classes.map((count) => ({
      class: count.class,
      texts: count.texts,
      ...count.groups,
    }))
  );
  console.log("Groups");
  console.table(report.groups);
  console.log("Texts in a class that must be empty");
  console.table(report.defects);
}

function normalizeParagraph(paragraph: string): string {
  return paragraph.replace(/\s+/gu, " ").trim();
}

function paragraphs(markdown: string): string[] {
  return markdown
    .split(/\n[ \t]*\n/u)
    .map(normalizeParagraph)
    .filter((paragraph) => paragraph.length >= MIN_STORED_PARAGRAPH);
}

interface StoredParagraph {
  readonly id: string;
  readonly group: Group;
}

function storedParagraphs(texts: Iterable<StoredText>): Map<string, StoredParagraph[]> {
  const index = new Map<string, StoredParagraph[]>();
  for (const stored of texts) {
    for (const paragraph of paragraphs(stored.markdown)) {
      const head = paragraph.slice(0, MIN_STORED_PARAGRAPH);
      const holders = index.get(head);
      if (holders === undefined) index.set(head, [{ id: stored.id, group: stored.group }]);
      else if (!holders.some((holder) => holder.id === stored.id)) {
        holders.push({ id: stored.id, group: stored.group });
      }
    }
  }
  return index;
}

interface StoredTextHit {
  readonly path: string;
  readonly id: string;
  readonly group: Group;
  readonly offset: number;
}

function storedTextIn(
  path: string,
  content: string,
  index: ReadonlyMap<string, readonly StoredParagraph[]>
): StoredTextHit[] {
  const normalized = normalizeParagraph(content);
  const hits: StoredTextHit[] = [];
  const seen = new Set<string>();
  for (let offset = 0; offset + MIN_STORED_PARAGRAPH <= normalized.length; offset++) {
    const holders = index.get(normalized.slice(offset, offset + MIN_STORED_PARAGRAPH));
    if (holders === undefined) continue;
    for (const stored of holders) {
      if (seen.has(stored.id)) continue;
      seen.add(stored.id);
      hits.push({ path, id: stored.id, group: stored.group, offset });
    }
  }
  return hits;
}

function checkNoStoredText(files: readonly string[], corpus: string): number {
  const index = storedParagraphs(storedTexts(corpus));
  const hits = files.flatMap((path) => storedTextIn(path, readFileSync(path, "utf8"), index));
  for (const hit of hits) {
    console.error(
      `${hit.path}: holds a paragraph of the stored text ${hit.id} (${hit.group}), ` +
        `at character ${hit.offset} of the file's text`
    );
  }
  console.log(
    `--check-no-stored-text: ${files.length} file${files.length === 1 ? "" : "s"} against ` +
      `${index.size} stored paragraphs ` +
      `of at least ${MIN_STORED_PARAGRAPH} characters, from ${corpus}: ` +
      `${hits.length === 0 ? "no stored text" : `${hits.length} hits`}`
  );
  return hits.length === 0 ? 0 : 1;
}

function parseArguments(argv: readonly string[]): RunOptions {
  const { values } = parseArgs({
    args: [...argv],
    options: {
      project: { type: "string", multiple: true },
      corpus: { type: "string" },
      work: { type: "string" },
      rate: { type: "string" },
      json: { type: "boolean" },
      "no-fetch": { type: "boolean" },
      "fetch-only": { type: "boolean" },
      "check-no-stored-text": { type: "string", multiple: true },
    },
    strict: true,
  });
  const work = values.work ?? join(process.env.TMPDIR ?? "/tmp", "display-read-census");
  const rate = values.rate === undefined ? DEFAULT_RATE : Number(values.rate);
  if (!Number.isFinite(rate) || rate <= 0 || rate > DEFAULT_RATE) {
    throw new Error(
      `--rate must be a positive number of requests a second, at most ${DEFAULT_RATE}`
    );
  }
  const checkFiles = values["check-no-stored-text"] ?? [];
  if (checkFiles.includes("")) throw new Error("--check-no-stored-text requires a file path");
  return {
    json: values.json === true,
    fetch: values["no-fetch"] !== true && checkFiles.length === 0,
    fetchOnly: values["fetch-only"] === true,
    projects: values.project ?? [],
    corpus: values.corpus ?? join(work, "corpus.jsonl"),
    work,
    rate,
    checkFiles,
  };
}

async function dispatchConfig(): Promise<DispatchConfig> {
  const { dispatch: resolution, warnings } = await sessionDispatchSettings(
    sessionConfigFile("command", process.env),
    process.env,
    { cwd: process.cwd() }
  );
  for (const warning of warnings) console.error(formatDispatchWarning(warning));
  if (!resolution.enabled) {
    throw new Error(
      resolution.error === null
        ? `Dispatch is not configured: ${resolution.notice}`
        : `dispatch config: ${resolution.error}`
    );
  }
  return resolution;
}

async function main(options: RunOptions): Promise<number> {
  mkdirSync(options.work, { recursive: true });
  const corpus = new Corpus(options.corpus);
  if (options.checkFiles.length > 0) {
    refuseUnverified(corpus);
    return checkNoStoredText(options.checkFiles, options.corpus);
  }
  if (options.fetch) {
    const config = await dispatchConfig();
    const rate = new Rate(options.rate);
    const projects =
      options.projects.length > 0
        ? options.projects
        : (
            await everyRow(
              ({ limit, offset }) =>
                get<ListPage<{ key: string }>>(
                  config,
                  `/api/v2/projects?limit=${limit}&offset=${offset}`,
                  rate,
                  { requests: 0 }
                ),
              (project) => project.key,
              "The projects kept changing while they were read. Run the census again."
            )
          ).map((project) => project.key);
    console.error(`census: ${projects.length} projects into ${options.corpus}`);
    await readCorpus(config, corpus, projects, rate);
  }
  if (options.fetchOnly) {
    const spent = [...corpus.done.values()];
    console.error(
      `census: ${spent.length} units, ` +
        `${spent.reduce((total, unit) => total + unit.requests, 0)} requests, in ${options.corpus}`
    );
    return 0;
  }
  refuseUnverified(corpus);
  const started = Date.now();
  const classed = await classifyCorpus(options.corpus, options.work);
  const report = censusReport(classed, [...corpus.done.values()], (Date.now() - started) / 1000);
  if (options.json) console.log(JSON.stringify(report));
  else printReport(report);
  return 0;
}

if (import.meta.main) process.exit(await main(parseArguments(Bun.argv.slice(2))));
