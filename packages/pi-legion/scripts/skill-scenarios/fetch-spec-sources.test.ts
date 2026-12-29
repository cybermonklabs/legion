import { expect, setDefaultTimeout, test } from "bun:test";
import { existsSync, mkdirSync, readdirSync, readFileSync, writeFileSync } from "node:fs";
import path from "node:path";
import {
  type Artifact,
  DISPATCH_DOCUMENT_RETIRED_HEADER,
  DISPATCH_DOCUMENT_RETIRED_VALUE,
} from "@legion/contracts";
import { projectDocumentPage } from "@legion/envoy-client/test/project-document-page";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { main } from "./fetch-spec-sources";
import type { Fetch } from "./production-dispatch";
import { fileRowLimit } from "./test-limit";

setDefaultTimeout(fileRowLimit());

const scratch = temporaryDirectory("fetch-spec-sources", { real: true });
const DISPATCH_URL = "http://dispatch.test";
const DISPATCH_TOKEN = fixtureSecret("dsp");

const documentRef = "dispatch://ACME/artifact/requested-slug";
const projectInventory = "/api/v2/projects/ACME/artifacts";
const metadataPath = "/api/v1/projects/ACME/artifacts/requested-slug";
const textPath = "/api/v1/artifacts/45679a5e-8008-4fd4-b47a-3c4068255d29/text";

function dir(name: string): string {
  const made = path.join(scratch, name);
  mkdirSync(made, { recursive: true });
  return made;
}

function io(fetch: Fetch) {
  const stdout: string[] = [];
  const stderr: string[] = [];
  const waits: number[] = [];
  return {
    stdout,
    stderr,
    waits,
    io: {
      env: {
        HOME: scratch,
        DISPATCH_URL,
        DISPATCH_TOKEN,
      },
      cwd: scratch,
      fetch,
      sleep: async (ms: number) => {
        waits.push(ms);
      },
      out: (line: string) => stdout.push(line),
      err: (line: string) => stderr.push(line),
    },
  };
}

test("an --out inside a checkout, or a reference of another shape, exits 2 and reads nothing", async () => {
  const checkout = dir("checkout");
  mkdirSync(path.join(checkout, ".git"));
  writeFileSync(path.join(checkout, ".git", "HEAD"), "ref: refs/heads/main\n");
  const sent: string[] = [];
  const fetch = (input: string): Promise<Response> => {
    sent.push(input);
    return Promise.reject(new Error(`unexpected Dispatch read: ${input}`));
  };
  const inside = io(fetch);
  const out = path.join(checkout, "sources");
  expect(await main(["--out", out, "ACME-7"], inside.io)).toBe(2);
  expect(inside.stderr).toEqual([
    `fetch-spec-sources: Output directory ${out} is inside the checkout ${checkout}. Production text must stay out of a checkout, where git or jj can record it. Name a directory outside every checkout.`,
  ]);
  const bad = io(fetch);
  expect(await main(["--out", path.join(dir("bad"), "s"), "acme-7"], bad.io)).toBe(2);
  expect(bad.stderr).toEqual([
    "fetch-spec-sources: acme-7 is neither an issue key (ACME-1) nor a project document (dispatch://ACME/artifact/<slug>)",
  ]);
  expect(sent).toEqual([]);
});

function projectDocument(
  slug: string,
  {
    retired = false,
    transient = false,
    inventoryOnly = false,
  }: { retired?: boolean; transient?: boolean; inventoryOnly?: boolean } = {}
) {
  const author = { kind: "user", id: "writer@example.test" } as const;
  const artifact: Artifact = {
    id: "45679a5e-8008-4fd4-b47a-3c4068255d29",
    project: "ACME",
    issue_key: null,
    session_id: null,
    name: "requested-slug",
    slug,
    ref_key: `ACME/${slug}`,
    kind: "doc",
    primary: false,
    created_by: author,
    created_at: "2026-10-01T10:00:00Z",
    versions: [
      {
        number: 1,
        named: true,
        summary: null,
        authors: [author],
        created_at: "2026-10-01T11:00:00Z",
      },
    ],
  };
  const sent: { path: string; origin: string; init: RequestInit }[] = [];
  const subject = io(async (input, init) => {
    const url = new URL(input);
    const { pathname, origin } = url;
    const first = !sent.some(({ path }) => path === pathname);
    sent.push({ path: pathname, origin, init });
    if (transient && first && (pathname === metadataPath || pathname === textPath)) {
      return Response.json({ code: "UNAVAILABLE", error: "Try again." }, { status: 503 });
    }
    if (pathname === metadataPath) {
      if (inventoryOnly) {
        return Response.json({ code: "ARTIFACT_NOT_FOUND", error: "Not found." }, { status: 404 });
      }
      const response = Response.json(artifact);
      if (retired) {
        response.headers.set(DISPATCH_DOCUMENT_RETIRED_HEADER, DISPATCH_DOCUMENT_RETIRED_VALUE);
      }
      return response;
    }
    if (pathname === projectInventory) return projectDocumentPage(url, retired ? [] : [artifact]);
    if (pathname === textPath || pathname === `${metadataPath}/text`) {
      const markdown =
        pathname === textPath && slug === "requested-slug"
          ? "# Selected document\n"
          : "# Wrong document\n";
      return Response.json({ markdown, version: 1, token: "version-1", blocks: [] });
    }
    return Response.json({ code: "NOT_FOUND", error: "Unknown fixture route." }, { status: 404 });
  });
  return { ...subject, sent };
}

test("a title matching a different project document slug is refused without reading text or changing exports", async () => {
  const absent = path.join(scratch, "absent-export");
  const existing = dir("existing-export/acme-requested-slug");
  const saved = path.join(existing, "messages.md");
  writeFileSync(saved, "Already exported.\n");

  const create = projectDocument("another-slug");
  const overwrite = projectDocument("another-slug");
  const createStatus = await main(["--out", absent, documentRef], create.io);
  const overwriteStatus = await main(["--out", path.dirname(existing), documentRef], overwrite.io);
  expect(create.stderr.join("\n")).toContain('document "requested-slug" not found by slug');
  expect(overwrite.stderr).toEqual(create.stderr);

  for (const { sent, waits } of [create, overwrite]) {
    expect(sent.map(({ path }) => path)).toEqual([
      metadataPath,
      projectInventory,
      projectInventory,
    ]);
    expect(waits).toEqual([]);
  }
  expect({
    createStatus,
    overwriteStatus,
    textReads: [...create.sent, ...overwrite.sent]
      .map(({ path }) => path)
      .filter((path) => path.endsWith("/text")),
    createdOutput: existsSync(absent),
    existingFiles: readdirSync(existing),
    savedText: readFileSync(saved, "utf8"),
    stdout: [...create.stdout, ...overwrite.stdout],
  }).toEqual({
    createStatus: 1,
    overwriteStatus: 1,
    textReads: [],
    createdOutput: false,
    existingFiles: ["messages.md"],
    savedText: "Already exported.\n",
    stdout: [],
  });
});

test("an exact project slug exports the selected artifact ID's text even when retired", async () => {
  const out = path.join(scratch, "exact-export");
  const subject = projectDocument("requested-slug", { retired: true });

  expect(await main(["--out", out, documentRef], subject.io)).toBe(0);
  expect(subject.sent.map(({ path }) => path)).toEqual([metadataPath, textPath]);
  for (const { origin, init } of subject.sent) {
    expect(origin).toBe(DISPATCH_URL);
    expect(init.method).toBe("GET");
    expect(init.redirect).toBe("manual");
    expect(new Headers(init.headers).get("Authorization")).toBe(`Bearer ${DISPATCH_TOKEN}`);
  }
  expect(subject.stderr).toEqual([]);
  expect(readFileSync(path.join(out, "acme-requested-slug", "title.txt"), "utf8")).toBe(
    "requested-slug\n"
  );
  expect(readFileSync(path.join(out, "acme-requested-slug", "messages.md"), "utf8")).toBe(
    "<!-- message 2026-10-01T11:00:00Z -->\n# Selected document\n"
  );
});

test("a project inventory export dates the text from its latest version", async () => {
  const out = path.join(scratch, "inventory-export");
  const subject = projectDocument("requested-slug", { inventoryOnly: true });

  expect(await main(["--out", out, documentRef], subject.io)).toBe(0);
  expect(subject.sent.map(({ path }) => path)).toEqual([metadataPath, projectInventory, textPath]);
  expect(subject.stderr).toEqual([]);
  expect(readFileSync(path.join(out, "acme-requested-slug", "messages.md"), "utf8")).toBe(
    "<!-- message 2026-10-01T11:00:00Z -->\n# Selected document\n"
  );
});

test("project document export retries a temporary outage on both metadata and absolute text reads", async () => {
  const out = path.join(scratch, "retried-export");
  const subject = projectDocument("requested-slug", { transient: true });

  expect(await main(["--out", out, documentRef], subject.io)).toBe(0);
  expect(subject.sent.map(({ path }) => path)).toEqual([
    metadataPath,
    metadataPath,
    textPath,
    textPath,
  ]);
  expect(subject.waits).toEqual([1000, 1000]);
});

test("project document export refuses a metadata redirect without retrying or following it", async () => {
  const out = path.join(scratch, "redirected-export");
  const sent: { path: string; redirect: RequestInit["redirect"] }[] = [];
  const subject = io(async (input, init) => {
    sent.push({ path: new URL(input).pathname, redirect: init.redirect });
    return Response.redirect("http://other.test/document", 302);
  });

  expect(await main(["--out", out, documentRef], subject.io)).toBe(1);
  expect(sent).toEqual([{ path: metadataPath, redirect: "manual" }]);
  expect(subject.waits).toEqual([]);
  expect(existsSync(out)).toBe(false);
});
