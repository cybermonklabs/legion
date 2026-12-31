import { expect, setDefaultTimeout, test } from "bun:test";
import { mkdirSync, readFileSync, writeFileSync } from "node:fs";
import path from "node:path";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { main } from "./fetch-spec-sources";
import { fileRowLimit } from "./test-limit";

setDefaultTimeout(fileRowLimit());

const scratch = temporaryDirectory("fetch-spec-sources", { real: true });

function dir(name: string): string {
  const made = path.join(scratch, name);
  mkdirSync(made, { recursive: true });
  return made;
}

function io(fetch: (input: string) => Promise<Response>) {
  const stdout: string[] = [];
  const stderr: string[] = [];
  return {
    stdout,
    stderr,
    io: {
      env: {
        HOME: scratch,
        DISPATCH_URL: "http://dispatch.test",
        DISPATCH_TOKEN: fixtureSecret("dsp"),
      },
      cwd: scratch,
      fetch,
      sleep: async () => {},
      out: (line: string) => stdout.push(line),
      err: (line: string) => stderr.push(line),
    },
  };
}

// If this test fails because it is brittle, delete it.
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

test("an issue's spec and a project document are read on /api/v2, and a document no slug names is refused", async () => {
  const day = (date: number) => `2026-10-${date}T00:00:00Z`;
  const guide = {
    id: "art-guide",
    slug: "style-guide",
    name: "style guide.md",
    created_at: day(10),
    latest_version_at: day(12),
  };
  const answers: Readonly<Record<string, unknown>> = {
    "/api/v1/issues/ACME-7": { title: "Faster greetings", primary_artifact_id: "art-7" },
    "/api/v1/issues/ACME-7/messages": [],
    "/api/v1/issues/ACME-7/comments": [],
    "/api/v1/issues/ACME-7/asks": [],
    "/api/v2/artifacts/art-7?include=text": { id: "art-7", markdown: "# Old spec\n" },
    "/api/v2/projects/ACME/artifacts?issue=none&slug=style-guide&limit=200&offset=0": {
      items: [{ ...guide, id: "art-other", slug: "style-guide-2", name: "style-guide" }, guide],
      total: 2,
    },
    "/api/v2/projects/ACME/artifacts?issue=none&slug=lost&limit=200&offset=0": {
      items: [],
      total: 0,
    },
    "/api/v2/artifacts/art-guide?include=text": { ...guide, markdown: "Write plainly.\n" },
  };
  const fetch = async (input: string): Promise<Response> => {
    const { pathname, search } = new URL(input);
    const answer = answers[`${pathname}${search}`];
    return answer === undefined
      ? Response.json({ code: "NOT_FOUND", error: "not found" }, { status: 404 })
      : Response.json(answer);
  };
  const out = path.join(dir("documents"), "sources");
  const read = (...file: string[]) => readFileSync(path.join(out, ...file), "utf8");
  const both = io(fetch);
  expect(
    await main(["--out", out, "ACME-7", "dispatch://ACME/artifact/style-guide"], both.io)
  ).toBe(0);
  expect(both.stderr).toEqual([]);
  expect(read("acme-7", "old-spec.md")).toBe("# Old spec\n");
  expect(read("acme-style-guide", "title.txt")).toBe("style guide.md\n");
  expect(read("acme-style-guide", "messages.md")).toBe(
    `<!-- message ${day(12)} -->\nWrite plainly.\n`
  );
  const lost = io(fetch);
  expect(await main(["--out", out, "dispatch://ACME/artifact/lost"], lost.io)).toBe(1);
  expect(lost.stderr.join("\n")).toContain("project ACME has 0 documents that answer to lost");
});
