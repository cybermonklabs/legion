// The run tokens a seed makes (claude-served-rows.sh --token-seed): two runs given one seed that
// run the same rows make the same tokens in the same order, so the Messages stand-in sends both
// the same answer bytes; within a run each token is distinct and of the form TOKEN finds. And the
// screenshots of the states a person sees: a row that kept none of a state it names is at fault,
// and a page holding a hidden value long enough to be a secret is named by that value's name, as a
// file the run keeps holds it.
import { expect, test } from "bun:test";
import {
  missingScreenshots,
  privateIn,
  seedTokens,
  TOKEN,
  token,
  withoutPrivate,
} from "./served-rows-stack";

function seededRun(seed: string): string[] {
  seedTokens(seed);
  return ["anchor", "F", "anchor", "F"].map(token);
}

test("two runs given one seed make the same tokens, each distinct and of the run's form", () => {
  const first = seededRun("compare");
  expect(seededRun("compare")).toEqual(first);
  expect(new Set(first).size).toBe(first.length);
  for (const made of first) expect(made.match(TOKEN)).toEqual([made]);
  expect(first[1]).toStartWith("SRF-");
});

test("another seed makes other tokens", () => {
  expect(seededRun("other")).not.toEqual(seededRun("compare"));
});

test("a row that kept a screenshot of each state it names has no fault", () => {
  expect(
    missingScreenshots({ "cannot-tell": { at: 1, file: "cannot-tell.png" } }, ["cannot-tell"])
  ).toBeUndefined();
  expect(missingScreenshots({}, [])).toBeUndefined();
});

test("a row that kept no screenshot of a state it names is at fault, naming the state and why", () => {
  expect(missingScreenshots({}, ["session-gone"])).toBe(
    "no screenshot of session-gone (never taken)"
  );
  expect(
    missingScreenshots(
      {
        "stop-could-not-stop": { at: 1, error: "the page shows the Dispatch agent token" },
        "undecided-held-line": { at: 1, file: "undecided-held-line.png" },
      },
      ["stop-could-not-stop", "undecided-held-line", "cannot-tell"]
    )
  ).toBe(
    "no screenshot of stop-could-not-stop (the page shows the Dispatch agent token); cannot-tell (never taken)"
  );
});

test("a page holding a hidden value is named by that value's name, never by the value", () => {
  const hidden = [
    { name: "the Dispatch agent token", value: "fake-token-0123456789" },
    { name: "this machine's host name", value: "pod-7f" },
    { name: "the session store's password", value: "Xq7-pL2v9w", password: true },
  ];
  const found = privateIn(
    "Held: the session fake-token-0123456789 on pod-7f, its store password Xq7-pL2v9w",
    hidden
  );
  expect(found).toEqual([
    "the Dispatch agent token",
    "this machine's host name",
    "the session store's password",
  ]);
  expect(found.join(" ")).not.toContain("Xq7-pL2v9w");
  expect(
    privateIn("Held: the session has not confirmed whether this message arrived.", hidden)
  ).toEqual([]);
});

test("a password too short to be a secret is not looked for, since ordinary words hold it", () => {
  const hidden = [
    { name: "the session store's password", value: "ci", password: true },
    { name: "the Envoy listener token", value: "" },
  ];
  expect(privateIn("Prefer the specific tool, and say so explicitly.", hidden)).toEqual([]);
});

test("a kept file holds each hidden value it found by that value's name, and short passwords as written", () => {
  const hidden = [
    { name: "the run's work directory", value: "/work/tmp/sr.8i0soa" },
    { name: "the session store's password", value: "ci", password: true },
    { name: "the Envoy listener token", value: "" },
  ];
  const kept = withoutPrivate(
    '{"cwd":"/work/tmp/sr.8i0soa/s5/w","specific":"ci"}\n{"path":"/work/tmp/sr.8i0soa/claude"}\n',
    hidden
  );
  expect(kept).toBe(
    '{"cwd":"<the run\'s work directory>/s5/w","specific":"ci"}\n{"path":"<the run\'s work directory>/claude"}\n'
  );
  expect(privateIn(kept, hidden)).toEqual([]);
});

test("a kept file holds none of a path that holds another hidden value, whatever their order", () => {
  const hidden = [
    { name: "this machine's host name", value: "pod-7f" },
    { name: "the run's work directory", value: "/work/pod-7f/sr.8i0soa" },
  ];
  const kept = withoutPrivate('{"cwd":"/work/pod-7f/sr.8i0soa/s5/w","host":"pod-7f"}', hidden);
  expect(kept).toBe(
    '{"cwd":"<the run\'s work directory>/s5/w","host":"<this machine\'s host name>"}'
  );
  expect(kept).not.toContain("sr.8i0soa");
  expect(privateIn(kept, hidden)).toEqual([]);
});

test("a hidden value is found and put out where a JSON string escapes it", () => {
  const hidden = [{ name: "the run's work directory", value: 'C:\\work\\"sr"' }];
  const line = JSON.stringify({ cwd: 'C:\\work\\"sr"\\s5' });
  expect(line).not.toContain('C:\\work\\"sr"');
  expect(privateIn(line, hidden)).toEqual(["the run's work directory"]);
  const kept = withoutPrivate(line, hidden);
  expect(kept).toBe('{"cwd":"<the run\'s work directory>\\\\s5"}');
  expect(privateIn(kept, hidden)).toEqual([]);
});
