// The driver of typed-block-parity.sh: it uploads each row of pmdoc's typed-block parity table
// (packages/envoy/internal/dispatch/pmdoc/testdata/typed-block-parity.json) to a running Dispatch
// and sets the server's answer beside the strict reader's answer for the same markdown, at the
// commit it runs from.
//
//   bun scripts/e2e/typed-block-parity.ts <dispatch-url> [--out <record.json>]
//
// The server runs with dev sign-in, as the shell script starts it. The driver signs one person in
// through `GET /auth/_dev/signin` and sends that person's session cookie, with the dashboard
// origin every cookie write needs, on each request. It makes one project and one issue, and uploads
// each row as one document, as `dispatch artifact --content-file` sends it:
// `POST /api/v1/issues/{key}/artifacts` with `{name, content}`. For each upload the server stores,
// it reads the stored text back (`GET /api/v1/issues/{key}/artifacts/{slug}/text`). Each upload is
// sent before the strict reader reads the same row, so the server's work and the parse overlap.
//
// The strict reader is `createHeadlessProof` with the block schema the server serves (pmdoc's
// `schema/blocks.json`, as packages/proof-editor/tests/block-schema-fixture.ts reads it) and no
// `readOnly`. A row agrees when the server stores it and the strict reader reads both the row and
// the stored text as one tree (block ids aside), or when both refuse it and the server's refusal
// holds the strict reader's reason, or both refuse it at the typed-block nesting bound on the same
// line, or both refuse a typed block's opening that continues a paragraph, which the two word
// otherwise, naming the same line and quoting the same opening. A row that names its control in
// `sameAs` (an R1 or Mixed row: a typed block's opening that spaces or a tab end) is the one
// exception: Dispatch reads that opening as no opening, as every build serving its database does,
// where the strict reader reads it as the same opening with nothing after it, so such a row agrees
// when the server answers it as the table's `goRefusal` says, refusing it with a message that holds
// `goRefusal`, or storing it where the row gives none. The driver prints one line for each row and
// a last line with the count of each. Once it has read every row it writes the rows as JSON to
// `--out`, then exits 1 where a row disagrees and 0 where none does. It exits 2 on a wrong call,
// and where the server does not sign the person in, does not take the project or the issue, does
// not give back a text it stored, or does not answer at all.
import { writeFileSync } from "node:fs";
import { parseArgs } from "node:util";
// Erased before the driver runs: the root package does not depend on @legion/contracts, so bun
// would resolve no value from it here.
import type { ArtifactText, ArtifactUploadResponse, ErrorBody, Issue } from "@legion/contracts";
import { maxDirectiveNesting } from "../../packages/proof-editor/src/directive-container.ts";
import { createHeadlessProof } from "../../packages/proof-editor/src/lib-headless.ts";
import {
  readingDigest,
  serverBlockSchema,
} from "../../packages/proof-editor/tests/block-schema-fixture.ts";

interface Row {
  readonly case: string;
  readonly markdown: string;
  /** The control row of an R1 or Mixed row. */
  readonly sameAs?: string;
  /** Go's own refusal of an R1 or Mixed row, which Go stores where this is absent. */
  readonly goRefusal?: string;
}

/** pmdoc's parity table, which Go's reader and the strict reader's own table test read too. */
const table = new URL(
  "../../packages/envoy/internal/dispatch/pmdoc/testdata/typed-block-parity.json",
  import.meta.url
);
const { rows }: { readonly rows: readonly Row[] } = await Bun.file(table).json();

/** The nesting bound's words in both readers' refusals: Go's `typedBlockBound`, and the strict
 *  reader's `unsupportedDirectiveReason` past `maxDirectiveNesting`. */
const NESTING_BOUND =
  `inside ${maxDirectiveNesting} typed blocks; ` +
  `a document nests at most ${maxDirectiveNesting} typed blocks`;

/** The line a refusal names, as both readers name it. */
const NAMED_LINE = /\bline (\d+)\b/;

/** The words both readers give a typed block's opening that continues a paragraph, after the
 *  line they name and the opening they quote, up to where their wordings part. */
const CONTINUES =
  "continues a paragraph, so it is the paragraph's text rather than a typed block: " +
  "a typed block opens on a line of its own, " +
  "indented less than four columns past the lines around it";

/** The strict reader's refusal of that opening (`typedOpeningReason` in
 *  packages/proof-editor/src/paragraph-lines.ts): the line, then the opening as `JSON.stringify`
 *  quotes it. */
const STRICT_CONTINUES = new RegExp(
  `^line (\\d+): (".*") ${CONTINUES}; put it in code to write it as text$`
);

/** Go's refusal of that opening (`paragraphDirectiveReason` in pmdoc's directive.go), which ends
 *  the server's message: the line, then the opening as `%q` quotes it. `%q` quotes an opening as
 *  `JSON.stringify` does where each of its characters is one `strconv.IsPrint` takes, a tab, a
 *  backspace or a form feed, which both write as `\t`, `\b` and `\f`; on any other character the
 *  two quotations differ, and so do the two answers. */
const GO_CONTINUES = new RegExp(
  `\\bline (\\d+), (".*"), ${CONTINUES}, and inline text holds no block; ` +
    "put it in code to write it as text$"
);

/** The person the driver signs in as. */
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

/** Ends the run with status 2, naming the step the server did not answer as it must. */
function stop(why: string): never {
  console.error(`typed-block-parity: ${why}`);
  process.exit(2);
}

/** One answer of the server: the success body `T` for a 2xx status, the v1 error body
 *  `{code, error}` for any other, and the text itself for a body that is not JSON. */
type Answer<T> =
  | { readonly kind: "answer"; readonly status: number; readonly body: T }
  | { readonly kind: "refusal"; readonly status: number; readonly body: ErrorBody }
  | { readonly kind: "not-json"; readonly status: number; readonly text: string };

/** One request on the server; a request the server does not answer at all stops the run. */
async function reach(method: string, path: string, init: RequestInit): Promise<Response> {
  try {
    return await fetch(`${origin}${path}`, { ...init, method });
  } catch (error) {
    const why = error instanceof Error ? error.message : String(error);
    stop(`${method} ${path}: no answer: ${why}`);
  }
}

/** Signs `login` in through the dev sign-in route, and returns its session cookie
 *  (`dsession=<value>`). A sign-in the server does not answer with that cookie stops the run. */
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

/** One request as the person, with its JSON body: the session cookie, and the dashboard origin
 *  every cookie write needs. */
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

/** An answer as one line of the run's output. */
function shown<T>(answer: Answer<T>): string {
  const body = answer.kind === "not-json" ? answer.text : JSON.stringify(answer.body);
  return `${answer.status} ${body}`;
}

const strict = await createHeadlessProof({ blockSchema: serverBlockSchema });

/** The strict reader's answer: the digest of its reading, or its refusal. */
function strictAnswer(markdown: string): { digest: string } | { refusal: string } {
  try {
    return { digest: readingDigest(strict.parseMarkdown(markdown)) };
  } catch (error) {
    return { refusal: error instanceof Error ? error.message : String(error) };
  }
}

/** Whether the server's refusal `message` is the strict reader's `refusal`: it holds the strict
 *  reader's reason, its `line N: ` taken off, or both refuse at the nesting bound and name the
 *  same line, or both refuse a typed block's opening that continues a paragraph, naming the same
 *  line and quoting the opening alike. */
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

const project = await call<unknown>("POST", "/api/v1/projects", {
  key: "TBP",
  name: "Typed-block parity",
});
if (project.status !== 201) stop(`the project: ${shown(project)}`);
const issue = await call<Issue>("POST", "/api/v1/issues", {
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

/** Keeps a row's answers in the record, and prints its line. */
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
    const agree =
      row.sameAs !== undefined
        ? row.goRefusal === undefined
        : "digest" in read && "digest" in back && back.digest === read.digest;
    keep({ case: row.case, server: "stores it", stored, strict: strictText, agree });
  } else {
    const message = upload.kind === "refusal" ? upload.body.error : upload.text;
    const code = upload.kind === "refusal" ? upload.body.code : "";
    keep({
      case: row.case,
      server: `refuses (${upload.status} ${code}): ${message}`,
      strict: strictText,
      agree:
        row.sameAs !== undefined
          ? row.goRefusal !== undefined && message.includes(row.goRefusal)
          : "refusal" in read && refusedAlike(read.refusal, message),
    });
  }
}

if (values.out !== undefined) writeFileSync(values.out, `${JSON.stringify(record, null, 1)}\n`);
const disagree = record.filter((row) => !row.agree).length;
const agreeing = record.length - disagree;
console.log(`typed-block-parity: ${record.length} rows, ${agreeing} agree, ${disagree} disagree`);
process.exit(disagree === 0 ? 0 : 1);
