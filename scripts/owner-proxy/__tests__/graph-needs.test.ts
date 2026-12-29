import { beforeEach, expect, test } from "bun:test";
import { readdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { MAX_NEEDED_ISSUES } from "../../../skills/owner-proxy/scripts/kinds/graph-items/answer.ts";
import {
  type NeedsDeps,
  SEARCH_BYTES,
  serveNeeds,
} from "../../../skills/owner-proxy/scripts/kinds/graph-items/needs.ts";

const scratch = temporaryDirectories("graph-needs");
let dir: string;
beforeEach(() => {
  dir = scratch();
  writeFileSync(join(dir, "packet-status.json"), JSON.stringify({ skipped: [], cut: [] }));
});

function deps(text: (query: string) => { ok: boolean; text: string }, calls: string[]): NeedsDeps {
  return {
    search: async (query, project) => {
      calls.push(`search ${query}${project === null ? "" : ` in ${project}`}`);
      return text(query);
    },
    read: async (key) => {
      calls.push(`read ${key}`);
      return { ok: true, text: `Key: ${key}\nStatus: todo` };
    },
    projects: new Set(["REC", "ACME"]),
  };
}

function status(): { skipped: string[]; cut: string[] } {
  return JSON.parse(readFileSync(join(dir, "packet-status.json"), "utf8"));
}

const found = () => ({ ok: true, text: "1 result\nACME-3 [todo] Renew the contract" });

test("a search scoped to a project Dispatch does not list is sent unscoped, and a listed one is scoped", async () => {
  const calls: string[] = [];
  const searches = [
    { query: "renew contract", project: "ZETA" },
    { query: "renewal owner", project: "ACME" },
  ];
  await serveNeeds(searches, [], dir, deps(found, calls));
  expect(calls.filter((c) => c.startsWith("search"))).toEqual([
    "search renew contract",
    "search renewal owner in ACME",
  ]);
  const headers = ["search-1.md", "search-2.md"].map(
    (name) => readFileSync(join(dir, name), "utf8").split("\n")[0]
  );
  expect(headers).toEqual([
    "# dispatch search renew contract",
    "# dispatch search renewal owner (project ACME)",
  ]);
});

test("a search result is cut to its first 8,000 characters, and the cut is named in packet-status.json", async () => {
  const long = `${"x".repeat(SEARCH_BYTES)}TAIL`;
  const exact = "y".repeat(SEARCH_BYTES);
  const texts: Record<string, string> = { long, exact };
  await serveNeeds(
    [
      { query: "long", project: null },
      { query: "exact", project: null },
    ],
    [],
    dir,
    deps((query) => ({ ok: true, text: texts[query] as string }), [])
  );
  const first = readFileSync(join(dir, "search-1.md"), "utf8");
  expect(first).toContain("x".repeat(SEARCH_BYTES));
  expect(first).not.toContain("TAIL");
  expect(readFileSync(join(dir, "search-2.md"), "utf8")).toContain(exact);
  expect(status().cut).toEqual([`search-1.md: only its first ${SEARCH_BYTES} characters`]);
});

test("a failed search is an error file in the packet and a skipped read in packet-status.json", async () => {
  await serveNeeds(
    [{ query: "renew contract", project: null }],
    [],
    dir,
    deps(() => ({ ok: false, text: "upstream unavailable\nmore" }), [])
  );
  expect(readFileSync(join(dir, "search-1.md"), "utf8")).toContain("error: upstream unavailable");
  expect(status().skipped).toEqual(["search-1.md: upstream unavailable"]);
});

test("the issues a search finds are read beside the ones the judge named", async () => {
  const calls: string[] = [];
  await serveNeeds(
    [{ query: "renew contract", project: null }],
    ["ACME-7"],
    dir,
    deps(found, calls)
  );
  expect(calls.filter((c) => c.startsWith("read"))).toEqual(["read ACME-7", "read ACME-3"]);
  expect(readFileSync(join(dir, "dispatch-ACME-3.md"), "utf8")).toContain("Status: todo");
});

test("only issue keys of Dispatch's projects are read or named as files", async () => {
  const calls: string[] = [];
  await serveNeeds(
    [],
    ["ACME-3", "NOPE-1", "../../ACME-4", "acme-5", "ACME-6 x"],
    dir,
    deps(found, calls)
  );
  expect(calls).toEqual(["read ACME-3"]);
  expect(readdirSync(dir).filter((name) => name.startsWith("dispatch-"))).toEqual([
    "dispatch-ACME-3.md",
  ]);
});

test("the named and the found issues together are read up to the cap of five", async () => {
  const calls: string[] = [];
  const many = () => ({ ok: true, text: "ACME-11 ACME-12 ACME-13" });
  await serveNeeds(
    [{ query: "renew contract", project: null }],
    ["ACME-1", "ACME-2", "ACME-3", "ACME-4"],
    dir,
    deps(many, calls)
  );
  expect(calls.filter((c) => c.startsWith("read"))).toHaveLength(MAX_NEEDED_ISSUES);
  expect(calls.at(-1)).toBe("read ACME-11");
});
