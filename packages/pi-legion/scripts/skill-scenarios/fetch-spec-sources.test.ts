import { expect, setDefaultTimeout, test } from "bun:test";
import { mkdirSync } from "node:fs";
import path from "node:path";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { main } from "./fetch-spec-sources";
import { fileRowLimit } from "./test-limit";

// Each row reads and writes its files in this process, which a loaded machine stretches: each test
// and hook gets the limit test-limit.ts computes from the bounds of what they wait for.
fileRowLimit();
setDefaultTimeout(60_000);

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

test("an --out inside a checkout, or a reference of another shape, exits 2 and reads nothing", async () => {
  const checkout = dir("checkout");
  mkdirSync(path.join(checkout, ".git"));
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
