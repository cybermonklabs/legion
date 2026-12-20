import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { githubToken, MAIN_ACTIVITY, MainAtRefusal, mainAtFrom } from "./case-patch";
import type { Fetch } from "./production-dispatch";

type Push = {
  before: string;
  after: string;
  ref: string;
  timestamp: string;
  activity_type: string;
};

/** The pushes to main that the fixture `name` holds, newest first: real pushes as GitHub's
 * repository activity of refs/heads/main lists them, one per line, `<before> <after> <timestamp>
 * <activity_type>`. */
function pushesIn(name: string): Push[] {
  return readFileSync(new URL(`./testdata/${name}`, import.meta.url), "utf8")
    .trimEnd()
    .split("\n")
    .map((line) => {
      const [before = "", after = "", timestamp = "", activity_type = ""] = line.split(" ");
      return { before, after, ref: "refs/heads/main", timestamp, activity_type };
    });
}

/** 2026-11-16 14:37:30Z to 2026-11-17 02:00:36Z. The push at 17:25:00Z landed four first-parent
 * commits on main, committed from 15:32:36Z to 16:09:24Z. */
const NOV_16 = pushesIn("main-pushes-2026-11-16.txt");
/** 2026-11-25 15:01:26Z to 17:46:15Z. GitHub's activity holds no push that moved main from
 * 0c169a8d, where the push at 15:52:36Z left it, to d41b74eb, where the push at 16:40:41Z starts. */
const NOV_25 = pushesIn("main-pushes-2026-11-25.txt");

const PAGE = 4;
const pageUrl = (page: number) =>
  `https://api.github.com/repositories/1/activity?ref=refs%2Fheads%2Fmain&per_page=100&after=page-${page}`;

/**
 * GitHub's REST answer of main's activity over `pushes`, newest first: the first page at
 * `GET /repos/cybermonklabs/legion/activity?ref=refs/heads/main`, then pages of PAGE pushes, each
 * but the last linking the next by its `link` header beside a `prev` link, as GitHub's pages do.
 * `answers` replaces the answer of a page, by its index. Each URL read is added to `asked`; a URL
 * no page is at answers 404.
 */
function githubActivity(
  pushes: readonly unknown[],
  { asked = [], answers = {} }: { asked?: string[]; answers?: Record<number, Response> } = {}
): Fetch {
  const pages = Math.max(1, Math.ceil(pushes.length / PAGE));
  return async (url) => {
    asked.push(url);
    const read = new URL(url);
    const page =
      read.pathname === "/repos/cybermonklabs/legion/activity" &&
      read.searchParams.get("ref") === "refs/heads/main"
        ? 0
        : [...Array(pages).keys()].find((index) => index > 0 && url === pageUrl(index));
    if (page === undefined) return new Response('{"message":"Not Found"}', { status: 404 });
    const replaced = answers[page];
    if (replaced !== undefined) return replaced;
    const links = [`<${pageUrl(page + 1)}>; rel="next"`, `<${pageUrl(page - 1)}>; rel="prev"`];
    return Response.json(pushes.slice(page * PAGE, (page + 1) * PAGE), {
      headers: { link: (page + 1 === pages ? links.slice(1) : links).join(", ") },
    });
  };
}

/** What mainAt answers at `at` over `pushes`: the tip, or what it threw. */
const answerOf = (pushes: readonly unknown[], at: string) =>
  mainAtFrom(githubActivity(pushes))(at).catch((error: unknown) => error);

// Real moments, each with the commit main stood at then. In each, the newest first-parent commit
// of main whose committer time is at or before the moment is another commit, because GitHub's
// merge queue lands a commit on main after its committer time.
// Control: mainAtFrom answers the after of the oldest push later than the moment.
test.each([
  // Pushed at 23:22:55Z. 4055c4a5, committed at 22:29:13Z, reached main at 23:53:00Z.
  ["2026-11-16T23:29:31Z", "ea2f5f93f242e293ed20e75a4ff9eff3685558d7"],
  // Pushed at 16:12:41Z, before the four-commit push at 17:25:00Z, whose newest commit, 6d098bbb,
  // was committed at 16:09:24Z.
  ["2026-11-16T16:30:00Z", "c8a44f97466feacfa6f46cc3c75469967896ab23"],
  // Pushed at 14:57:36Z. 86c6ffce, committed at 15:38:41Z and second of that four-commit push, was
  // never main's tip.
  ["2026-11-16T15:45:00Z", "dccaf8369449723ff2fe3e3e39faae8c737854ee"],
])("main at %s is %s, the tip that the newest push before the moment left", async (at, tip) => {
  expect(await mainAtFrom(githubActivity(NOV_16))(at)).toBe(tip);
});

// Three planted pushes, each a push of main alone, as GitHub's activity holds them: the fixture
// names no commit of them, so the moment falls between two pushes and nothing but their times
// and hashes can answer it.
// Control: mainAtFrom answers the after of the oldest push later than the moment.
test("main at a moment between two pushes is the tip the earlier of them left", async () => {
  const [z, a, b, c] = ["0", "a", "b", "c"].map((digit) => digit.repeat(40));
  const pushed = (before = "", after = "", timestamp = "") => ({
    before,
    after,
    ref: "refs/heads/main",
    timestamp,
    activity_type: "merge_queue_merge",
  });
  const planted = [
    pushed(b, c, "2026-11-20T12:00:00Z"),
    pushed(a, b, "2026-11-20T11:00:00Z"),
    pushed(z, a, "2026-11-20T09:00:00Z"),
  ];
  expect(await mainAtFrom(githubActivity(planted))("2026-11-20T10:30:00Z")).toBe(a);
});

// GitHub records a push's time to the second, so a push it records at a second may have come at
// any instant within a second of it.
// Control: mainAtFrom compares the moment with each push's recorded time alone.
test.each([
  ["2026-11-16T23:22:55Z", "2026-11-16T23:22:55Z"],
  ["2026-11-16T23:22:55.999999Z", "2026-11-16T23:22:55Z"],
  ["2026-11-16T23:52:59.000001Z", "2026-11-16T23:53:00Z"],
])("main at %s, within a second of the push GitHub records at %s, is refused", async (at, near) => {
  const refused = await answerOf(NOV_16, at);
  expect(refused).toBeInstanceOf(MainAtRefusal);
  expect(String(refused)).toContain(
    `main's push at ${near}, which GitHub records to the second, is within a second of the moment ${at}`
  );
});

// Control: mainAtFrom refuses a moment one second from a push's recorded time.
test("main one second after a push and one second before the next is the tip of the first", async () => {
  const mainAt = mainAtFrom(githubActivity(NOV_16));
  expect(await mainAt("2026-11-16T23:22:56Z")).toBe("ea2f5f93f242e293ed20e75a4ff9eff3685558d7");
  expect(await mainAt("2026-11-16T23:52:59Z")).toBe("ea2f5f93f242e293ed20e75a4ff9eff3685558d7");
});

// GitHub's own record of 2026-11-25 lacks the push that moved main from 0c169a8d to d41b74eb.
// Control: mainAtFrom checks no pair of pushes.
test("a moment between two pushes that do not chain is refused, naming both", async () => {
  const at = "2026-11-25T16:00:00Z";
  const refused = await answerOf(NOV_25, at);
  expect(refused).toBeInstanceOf(MainAtRefusal);
  expect(String(refused)).toContain(
    `GitHub's activity of main holds no push between its push at 2026-11-25T15:52:36Z, which left it at 0c169a8ddd4968266f2231e5b833b1494267179a, and its push at 2026-11-25T16:40:41Z, which starts at d41b74eb4b50230aa76c49acaa26efa717063dc2, so its tip at the moment ${at} is unknown`
  );
});

// The read passes that same break on its way back to the moment, and the two pushes around the
// moment chain.
// Control: mainAtFrom checks each pair of pushes it reads, not only the pair around the moment.
test("a break in the record later than the moment leaves main's tip at the moment known", async () => {
  expect(await mainAtFrom(githubActivity(NOV_25))("2026-11-25T15:40:00Z")).toBe(
    "9b00265256d8272835bce41ab2c5b25ebe1d2ef5"
  );
});

// Control: mainAtFrom answers the before of the oldest push where the pages end.
test("a moment older than GitHub's oldest push of main is refused, naming that push", async () => {
  const at = "2026-11-16T14:00:00Z";
  const refused = await answerOf(NOV_16, at);
  expect(refused).toBeInstanceOf(MainAtRefusal);
  expect(String(refused)).toContain(
    `GitHub's activity of main reaches back only to its push at 2026-11-16T14:37:30Z, after the moment ${at}`
  );
  const none = await answerOf([], at);
  expect(none).toBeInstanceOf(MainAtRefusal);
  expect(String(none)).toContain(`GitHub's activity of main holds no push`);
});

// A failed read is no fact of the case, so it is no MainAtRefusal: rebuild records it as unavailable.
// Control: mainAtFrom reads an answer that is not 2xx as the last page.
test("a page GitHub does not answer 2xx stops the read, naming it and its status", async () => {
  const limited = new Response('{"message":"API rate limit exceeded"}', { status: 403 });
  const failed = await mainAtFrom(githubActivity(NOV_16, { answers: { 2: limited } }))(
    "2026-11-16T15:45:00Z"
  ).catch((error: unknown) => error);
  expect(failed).toBeInstanceOf(Error);
  expect(failed).not.toBeInstanceOf(MainAtRefusal);
  expect(String(failed)).toContain(`GET ${pageUrl(2)} answered 403`);
});

// Control: mainAtFrom takes a push of any ref.
test("a page that lists a push of another ref stops the read", async () => {
  const other = { ...NOV_16[0], ref: "refs/heads/feature" };
  const failed = await answerOf([other, ...NOV_16], "2026-11-16T23:29:31Z");
  expect(failed).toBeInstanceOf(Error);
  expect(failed).not.toBeInstanceOf(MainAtRefusal);
  expect(String(failed)).toContain(`GET ${MAIN_ACTIVITY} answered no page of main's pushes`);
});

// A page the read cannot take is a failed read too, so it is no MainAtRefusal: rebuild records it
// as unavailable.
// Control: MainPush takes a timestamp that is no RFC 3339 time as the epoch.
test("a page that lists a push whose timestamp is no RFC 3339 time stops the read", async () => {
  const unreadable = { ...NOV_16[0], timestamp: "yesterday" };
  const failed = await answerOf([unreadable, ...NOV_16.slice(1)], "2026-11-16T23:29:31Z");
  expect(failed).toBeInstanceOf(Error);
  expect(failed).not.toBeInstanceOf(MainAtRefusal);
  expect(String(failed)).toContain(`GET ${MAIN_ACTIVITY} answered no page of main's pushes`);
  expect(String(failed)).toContain("not an RFC 3339 time");
});

// GitHub answers few reads with no token, so the read stops at the page that holds the push at or
// before the moment.
// Control: mainAtFrom reads every page before it answers.
test("mainAt reads the pages back to the moment and no further", async () => {
  const asked: string[] = [];
  const mainAt = mainAtFrom(githubActivity(NOV_16, { asked }));
  await mainAt("2026-11-16T23:29:31Z");
  expect(asked).toEqual([MAIN_ACTIVITY]);
  asked.length = 0;
  await mainAt("2026-11-16T15:45:00Z");
  expect(asked).toEqual([MAIN_ACTIVITY, pageUrl(1), pageUrl(2), pageUrl(3), pageUrl(4)]);
});

// GitHub answers 60 reads an hour from one address with no token and 5,000 on one, and the stage
// reads a page of main's activity for each case it stages.
// Control: mainAtFrom sends the same headers whatever the environment holds.
test("the read of main's activity carries the environment's GitHub token, and no authorization where it sets none", async () => {
  const sentBy = async (env: Record<string, string | undefined>) => {
    const sent: (string | null)[] = [];
    const answer = githubActivity(NOV_16);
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
