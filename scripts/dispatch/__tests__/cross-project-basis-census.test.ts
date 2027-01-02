import { afterEach, expect, test } from "bun:test";
import { join } from "node:path";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { censusChildEnvironment } from "./census-child-environment.ts";

const script = join(import.meta.dir, "..", "cross-project-basis-census.ts");
const childHome = temporaryDirectory("cross-project-basis-census-home");
const servers: Array<{ stop: (force?: boolean) => void }> = [];

afterEach(() => {
  for (const server of servers.splice(0)) server.stop(true);
});

const LAST_ID = 1500;
const WRITTEN_DURING_THE_READ = LAST_ID + 1;

function opening(id: number): object {
  return {
    id,
    type: "comment.created",
    issue_key: "TEST-1",
    created_at: "2026-12-10T10:00:00.000Z",
    payload: {
      id: `comment-${id}`,
      body: "Design gate opened on an ancestor's approval.\n- The ancestor is OTHER-1.",
    },
  };
}

function stubDispatch(log: readonly { id: number }[]): { url: string; asked: string[] } {
  const asked: string[] = [];
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch(request) {
      const url = new URL(request.url);
      if (url.pathname !== "/api/v2/events") return new Response("not found", { status: 404 });
      asked.push(url.search);
      const limit = Number(url.searchParams.get("limit"));
      const after = Number(url.searchParams.get("after"));
      if (after > LAST_ID) return new Response("POSITION_INVALID", { status: 400 });
      const items =
        url.searchParams.get("sort") === "-id"
          ? log.filter(({ id }) => id <= LAST_ID).toReversed()
          : log.filter(({ id }) => id > after);
      return Response.json({ items: items.slice(0, limit), total: null, limit, offset: 0 });
    },
  });
  servers.push(server);
  return { url: `http://127.0.0.1:${server.port}`, asked };
}

async function census(url: string): Promise<{ stdout: string; stderr: string; exitCode: number }> {
  const window = ["--from", "2026-12-10T00:00:00Z", "--to", "2026-12-11T00:00:00Z"];
  const child = Bun.spawn([process.execPath, script, "--project", "TEST", ...window, "--json"], {
    env: censusChildEnvironment(childHome, { DISPATCH_URL: url, DISPATCH_TOKEN: "token" }),
    stdout: "pipe",
    stderr: "pipe",
  });
  const [stdout, stderr, exitCode] = await Promise.all([
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
    child.exited,
  ]);
  return { stdout, stderr, exitCode };
}

test("the census reads each page of the log up to the event that was newest when it began", async () => {
  const openings = [900, 1400, WRITTEN_DURING_THE_READ];
  const log = Array.from({ length: WRITTEN_DURING_THE_READ }, (_, index) => {
    const id = index + 1;
    if (openings.includes(id)) return { ...opening(id), id };
    const created_at = "2026-12-10T09:00:00.000Z";
    return { id, type: "issue.updated", issue_key: "TEST-1", created_at, payload: {} };
  });
  const { url, asked } = stubDispatch(log);

  const { stdout, stderr, exitCode } = await census(url);

  expect({ stderr, exitCode }).toEqual({ stderr: "", exitCode: 0 });
  const read: { openings: { message: string }[] } = JSON.parse(stdout);
  expect(read.openings.map(({ message }) => message)).toEqual(["comment-900", "comment-1400"]);
  expect(asked).toEqual([
    "?sort=-id&limit=1",
    "?after=0&limit=1000",
    "?after=1000&limit=1000",
  ]);
});

test("the census of an empty log reports nothing", async () => {
  const { url, asked } = stubDispatch([]);

  const { stdout, stderr, exitCode } = await census(url);

  expect({ stderr, exitCode }).toEqual({ stderr: "", exitCode: 0 });
  expect(JSON.parse(stdout)).toEqual({ asks: [], openings: [], pairs: [] });
  expect(asked).toEqual(["?sort=-id&limit=1"]);
});
