import { writeFileSync } from "node:fs";
import { parseArgs } from "node:util";
import type { ArtifactText, ArtifactUploadResponse, ErrorBody, Issue } from "@legion/contracts";
import { testCall } from "@legion/test-fixtures/test-call";
import { maxDirectiveNesting } from "../../packages/proof-editor/src/directive-container.ts";
import { createHeadlessProof } from "../../packages/proof-editor/src/lib-headless.ts";
import {
  readingDigest,
  serverBlockSchema,
} from "../../packages/proof-editor/tests/block-schema-fixture.ts";

interface Row {
  readonly case: string;
  readonly markdown: string;
}

const table = new URL(
  "../../packages/envoy/internal/dispatch/pmdoc/testdata/typed-block-parity.json",
  import.meta.url
);
const { rows }: { readonly rows: readonly Row[] } = await Bun.file(table).json();

const NESTING_BOUND =
  `inside ${maxDirectiveNesting} typed blocks; ` +
  `a document nests at most ${maxDirectiveNesting} typed blocks`;

const NAMED_LINE = /\bline (\d+)\b/;

const CONTINUES =
  "continues a paragraph, so it is the paragraph's text rather than a typed block: " +
  "a typed block opens on a line of its own, " +
  "indented less than four columns past the lines around it";

const STRICT_CONTINUES = new RegExp(
  `^line (\\d+): (".*") ${CONTINUES}; put it in code to write it as text$`
);

const GO_CONTINUES = new RegExp(
  `\\bline (\\d+), (".*"), ${CONTINUES}, and inline text holds no block; ` +
    "put it in code to write it as text$"
);

const PERSON = "typed-block-parity@example.test";

const { values, positionals } = parseArgs({
  allowPositionals: true,
  options: { out: { type: "string" } },
});
const [dispatchUrl] = positionals;
if (dispatchUrl === undefined || positionals.length !== 1) {
  console.error("usage: bun scripts/e2e/typed-block-parity.ts <dispatch-url> [--out <file>]");
  process.exit(2);
}
const origin = new URL(dispatchUrl).origin;

function stop(why: string): never {
  console.error(`typed-block-parity: ${why}`);
  process.exit(2);
}

type Answer<T> =
  | { readonly kind: "answer"; readonly status: number; readonly body: T }
  | { readonly kind: "refusal"; readonly status: number; readonly body: ErrorBody }
  | { readonly kind: "not-json"; readonly status: number; readonly text: string };

async function reach(method: string, path: string, init: RequestInit): Promise<Response> {
  try {
    const headers = { ...Object.fromEntries(new Headers(init.headers)), ...testCall };
    return await fetch(`${origin}${path}`, { ...init, headers, method });
  } catch (error) {
    const why = error instanceof Error ? error.message : String(error);
    stop(`${method} ${path}: no answer: ${why}`);
  }
}

async function signIn(login: string): Promise<string> {
  const path = `/auth/_dev/signin?login=${encodeURIComponent(login)}`;
  const response = await reach("GET", path, { redirect: "manual" });
  const cookie = response.headers
    .getSetCookie()
    .find((header) => header.startsWith("dsession="))
    ?.split(";")[0];
  if (response.status !== 302 || cookie === undefined) {
    stop(`the sign-in: GET ${path}: ${response.status} ${await response.text()}`);
  }
  return cookie;
}

const personCookie = await signIn(PERSON);

async function call<T>(method: string, path: string, body?: unknown): Promise<Answer<T>> {
  const response = await reach(method, path, {
    headers: { Cookie: personCookie, Origin: origin, "Content-Type": "application/json" },
    body: body === undefined ? undefined : JSON.stringify(body),
  });
  const text = await response.text();
  let json: unknown;
  try {
    json = JSON.parse(text);
  } catch {
    return { kind: "not-json", status: response.status, text };
  }
  return response.ok
    ? { kind: "answer", status: response.status, body: json as T }
    : { kind: "refusal", status: response.status, body: json as ErrorBody };
}

function shown<T>(answer: Answer<T>): string {
  const body = answer.kind === "not-json" ? answer.text : JSON.stringify(answer.body);
  return `${answer.status} ${body}`;
}

const strict = await createHeadlessProof({ blockSchema: serverBlockSchema });

function strictAnswer(markdown: string): { digest: string } | { refusal: string } {
  try {
    return { digest: readingDigest(strict.parseMarkdown(markdown)) };
  } catch (error) {
    return { refusal: error instanceof Error ? error.message : String(error) };
  }
}

function refusedAlike(refusal: string, message: string): boolean {
  const reason = refusal.replace(/^line \d+: /, "");
  const strictContinues = STRICT_CONTINUES.exec(refusal);
  const goContinues = GO_CONTINUES.exec(message);
  return (
    message.includes(reason) ||
    (reason.includes(NESTING_BOUND) &&
      message.includes(NESTING_BOUND) &&
      NAMED_LINE.exec(refusal)?.[1] === NAMED_LINE.exec(message)?.[1]) ||
    (strictContinues !== null &&
      goContinues !== null &&
      strictContinues[1] === goContinues[1] &&
      strictContinues[2] === goContinues[2])
  );
}

const project = await call<unknown>("POST", "/api/v2/projects", {
  key: "TBP",
  name: "Typed-block parity",
});
if (project.status !== 201) stop(`the project: ${shown(project)}`);
const issue = await call<Issue>("POST", "/api/v2/issues", {
  project: "TBP",
  title: "Typed-block parity",
});
if (issue.kind !== "answer" || issue.status !== 201) stop(`the issue: ${shown(issue)}`);
const key = issue.body.key;

interface RecordRow {
  readonly case: string;
  readonly server: string;
  readonly stored?: string;
  readonly strict: string;
  readonly agree: boolean;
}

const record: RecordRow[] = [];

function keep(entry: RecordRow): void {
  record.push(entry);
  const verdict = entry.agree ? "agree" : "DISAGREE";
  console.log(
    `${verdict} | ${entry.case} | server ${entry.server} | strict reader ${entry.strict}`
  );
}

for (const [index, row] of rows.entries()) {
  const name = `row-${String(index).padStart(3, "0")}.md`;
  const uploading = call<ArtifactUploadResponse>("POST", `/api/v1/issues/${key}/artifacts`, {
    name,
    content: row.markdown,
  });
  const read = strictAnswer(row.markdown);
  const strictText = "digest" in read ? `reads ${read.digest}` : `refuses: ${read.refusal}`;
  const upload = await uploading;
  if (upload.kind === "answer") {
    const { slug } = upload.body.artifact;
    const text = await call<ArtifactText>("GET", `/api/v1/issues/${key}/artifacts/${slug}/text`);
    if (text.kind !== "answer" || text.status !== 200) {
      stop(`the stored text of ${slug} (${row.case}): ${shown(text)}`);
    }
    const stored = text.body.markdown;
    const back = strictAnswer(stored);
    const agree = "digest" in read && "digest" in back && back.digest === read.digest;
    keep({ case: row.case, server: "stores it", stored, strict: strictText, agree });
  } else {
    const message = upload.kind === "refusal" ? upload.body.error : upload.text;
    const code = upload.kind === "refusal" ? upload.body.code : "";
    keep({
      case: row.case,
      server: `refuses (${upload.status} ${code}): ${message}`,
      strict: strictText,
      agree: "refusal" in read && refusedAlike(read.refusal, message),
    });
  }
}

if (values.out !== undefined) writeFileSync(values.out, `${JSON.stringify(record, null, 1)}\n`);
const disagree = record.filter((row) => !row.agree).length;
const agreeing = record.length - disagree;
console.log(`typed-block-parity: ${record.length} rows, ${agreeing} agree, ${disagree} disagree`);
process.exit(disagree === 0 ? 0 : 1);
