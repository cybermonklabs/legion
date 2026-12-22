import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { githubToken, mainAtFrom } from "./case-patch";
import type { Fetch } from "./production-dispatch";

// GitHub's push records, newest first: before, after, timestamp and activity type.
const pushes = readFileSync(
  new URL("./testdata/main-pushes-2026-11-16.txt", import.meta.url),
  "utf8"
)
  .trimEnd()
  .split("\n")
  .map((line) => {
    const [before, after, timestamp, activity_type] = line.split(" ");
    return { before, after, ref: "refs/heads/main", timestamp, activity_type };
  });
const PAGE = 4;
const pageUrl = (page: number) =>
  `https://api.github.com/repositories/1/activity?ref=refs%2Fheads%2Fmain&per_page=100&after=page-${page}`;

function githubActivity(): Fetch {
  const pages = Math.ceil(pushes.length / PAGE);
  return async (url) => {
    const read = new URL(url);
    const page =
      read.pathname === "/repos/cybermonklabs/legion/activity" &&
      read.searchParams.get("ref") === "refs/heads/main"
        ? 0
        : [...Array(pages).keys()].find((index) => index > 0 && url === pageUrl(index));
    if (page === undefined) return new Response('{"message":"Not Found"}', { status: 404 });
    const links = [`<${pageUrl(page + 1)}>; rel="next"`, `<${pageUrl(page - 1)}>; rel="prev"`];
    return Response.json(pushes.slice(page * PAGE, (page + 1) * PAGE), {
      headers: { link: (page + 1 === pages ? links.slice(1) : links).join(", ") },
    });
  };
}

// GitHub answers 60 reads an hour from one address with no token and 5,000 on one, and the stage
// reads a page of main's activity for each case it stages.
// Control: mainAtFrom sends the same headers whatever the environment holds.
test("the read of main's activity carries the environment's GitHub token, and no authorization where it sets none", async () => {
  const sentBy = async (env: Record<string, string | undefined>) => {
    const sent: (string | null)[] = [];
    const answer = githubActivity();
    const read: Fetch = async (url, init) => {
      sent.push(new Headers(init.headers).get("authorization"));
      return answer(url, init);
    };
    await mainAtFrom(read, githubToken(env))("2026-11-16T15:45:00Z");
    return sent;
  };
  const own = fixtureSecret("gh");
  const actions = fixtureSecret("actions");
  expect(await sentBy({ GH_TOKEN: own, GITHUB_TOKEN: actions })).toEqual(
    Array(5).fill(`Bearer ${own}`)
  );
  expect(await sentBy({ GH_TOKEN: "", GITHUB_TOKEN: actions })).toEqual(
    Array(5).fill(`Bearer ${actions}`)
  );
  expect(await sentBy({})).toEqual(Array(5).fill(null));
});
