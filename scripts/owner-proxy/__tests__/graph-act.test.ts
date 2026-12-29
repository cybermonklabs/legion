import { expect, test } from "bun:test";
import { performAct } from "../../../skills/owner-proxy/scripts/kinds/graph-items/act.ts";
import {
  type GraphAct,
  type GraphEntry,
  parseGraphEntry,
} from "../../../skills/owner-proxy/scripts/kinds/graph-items/entry.ts";
import { A, CLOSE, config, entry, LINK, NOW, work } from "./fixtures/graph-kind.ts";

const ITEM = work(A, { mode: "decide" });
const GUARD = ["write", "--path", A, "--expect-sha256", ITEM.revision, "--entry", ITEM.entry_id];
const AFTER = "b".repeat(64);
const OTHER = "c".repeat(64);
const MADE = "https://dispatch.example/issues/REC-9";
const HELD = "https://dispatch.example/issues/ACME-3";
const ASK_ID = "01930000-0000-7000-8000-00000000000a";
const DAY = "owner-proxy-record-2026-12-10-md";
const ASK_REF = `dispatch://REC/artifact/${DAY}/ask/${ASK_ID}`;
const MARKER = `Owner proxy graph item: ${A}`;
const SAID: Record<string, string> = {
  issue: `Created REC-9: About a → b → ${MADE}; unassigned\n`,
  ask: `Asked ${ASK_ID} on REC/${DAY} (urgency med): Renew?\n`,
};

const HAND_ON = { type: "hand_on", via: "issue", url: "", to: "legion", tracked_by: "" };
const COMMENT = { ...HAND_ON, via: "comment", url: HELD };
const ASK = {
  type: "ask",
  ask_id: null,
  project: "REC",
  reused: false,
  tracked_by: null,
  question: `Renew?\n\n${MARKER}`,
  options: [{ label: "Done", description: "Renewed." }],
  drafts: ["Hi Grace.\nOwner proxy graph item: questions/b.md"],
};
const ASKED = { ...ASK, ask_id: ASK_ID, tracked_by: ASK_REF };
const WROTE = ["plan", "in_progress", "write", "final"];
const making = (run: string) => ["read", "unknown", run, "in_progress", ...WROTE];

interface Stub {
  begun?: boolean;
  read?: { code?: number; sha256?: string; front?: unknown; github?: string[] };
  write?: { code: number; json: Record<string, unknown> };
  plan?: { code: number; json: Record<string, unknown> };
  dispatch?: { code: number; stdout: string };
  dryRunAsks?: boolean;
  killed?: boolean;
}

let appended: GraphEntry[] = [];

async function perform(given: unknown, stub: Stub = {}) {
  const act = given as GraphAct;
  const judged = { verdict: act.type, act, evidence: ["slack:C1/1"], reason: "Tracked." };
  const state = stub.begun ? "in_progress" : "final";
  const order: string[] = [];
  const entries: GraphEntry[] = [];
  appended = entries;
  const sent = { write: [] as string[], dispatch: [] as string[], stdin: "" };
  const last = await performAct(
    entry({ id: ITEM.entry_id, mode: "decide", state, ...judged }),
    ITEM,
    config({ mode: "decide" }),
    {
      graph: async (argv) => {
        order.push(String(argv[0]));
        const { code = 0, ...json } = stub.read ?? {};
        if (argv[0] === "read") return { code, json: { sha256: ITEM.revision, ...json } };
        if (argv.at(-1) === "--dry-run") {
          order[order.length - 1] = "plan";
          return (
            stub.plan ?? {
              code: 0,
              json: { result: "planned", sha_expected: AFTER, reverse: "undo" },
            }
          );
        }
        sent.write = argv;
        return stub.write ?? { code: 0, json: { sha_after: AFTER, reverse: "undo" } };
      },
      dispatch: async (argv, stdin = "") => {
        order.push(String(argv[0]));
        Object.assign(sent, { dispatch: argv, stdin });
        if (stub.killed) throw new Error("the dispatch process was killed");
        return stub.dispatch ?? { code: 0, stdout: SAID[String(argv[0])] ?? "" };
      },
      appendEntry: async (e) => {
        order.push(e.state);
        entries.push(parseGraphEntry(e));
      },
      now: () => NOW,
      repoProjects: new Map([["acme/app", "ACME"]]),
    },
    { dryRunAsks: stub.dryRunAsks ?? false }
  );
  expect(entries.at(-1)).toEqual(last);
  return {
    ...sent,
    last,
    order,
    first: entries.find((e) => e.state === "in_progress")?.act as unknown,
  };
}

test("a link act writes its URLs with the judged hash and adds a final entry", async () => {
  const r = await perform(LINK.act);
  expect(r.order).toEqual(["read", ...WROTE]);
  expect(r.write.slice(0, -1)).toEqual([...GUARD, "--tracked-by", HELD, "--note"]);
  expect(r.write.at(-1)).toContain("slack:C1/1");
  expect(r.last).toMatchObject({ sha_after: AFTER, reverse: "undo" });
});

test("a close act writes its status and its quote", async () => {
  const quote = ["--quote", "Decided: yes.", "--source", "slack:C1/1", "--tier", "1"];
  const { write } = await perform(CLOSE.act);
  expect(write.slice(0, -1)).toEqual([...GUARD, "--status", "answered", ...quote, "--note"]);
});

test.each([
  ["changed", { sha256: OTHER }],
  ["missing", { code: 5 }],
])("a %s record gives a retry entry and no Dispatch act", async (_, read) => {
  const r = await perform(COMMENT, { read });
  expect(r.order).toEqual(["read", "retry"]);
  expect(r.last.act).toBeNull();
});

test("the same link act with a hash that does not match makes no graph.ts write call", async () => {
  expect((await perform(LINK.act)).order).toContain("write");
  expect((await perform(LINK.act, { read: { sha256: OTHER } })).order).not.toContain("write");
});

test("a hand_on act makes its Dispatch issue first and records its URL in an in_progress entry before the graph write", async () => {
  const r = await perform({ ...HAND_ON, url: HELD });
  expect(r.order).toEqual(making("issue"));
  expect(r.dispatch.join(" ")).toMatch(/^issue --project REC .*--label legion/);
  expect(r.stdin).toContain(A);
  expect(r.first).toEqual({ ...HAND_ON, url: MADE, tracked_by: MADE });
  expect(r.last.act as unknown).toEqual(r.first);
  expect(r.write).toContain(MADE);
  const { dispatch } = await perform({ ...HAND_ON, to: "grace@example.org" });
  expect(dispatch.join(" ")).toContain("--assignee grace@example.org");
  expect(dispatch).not.toContain("--label");
});

test("a hand_on comment goes on the held issue", async () => {
  const r = await perform(COMMENT);
  expect(r.order).toEqual(making("comment"));
  expect(r.dispatch[2]).toBe("ACME-3");
  expect((await perform({ ...COMMENT, url: "" })).order).toEqual(["read", "retry"]);
});

test.each([
  ["issue", { ...HAND_ON, url: MADE }, MADE],
  ["comment", COMMENT, HELD],
  ["ask", ASKED, ASK_REF],
])(
  "a resumed act reuses the URL of its in_progress entry and makes no second %s",
  async (_, act, url) => {
    const r = await perform(act, { begun: true });
    expect(r.order).toEqual(["read", ...WROTE]);
    expect(r.write.slice(0, -1)).toEqual([...GUARD, "--tracked-by", url, "--note"]);
    const { write } = await perform(act, { begun: true, read: { front: { tracked_by: [url] } } });
    expect(write).toEqual([...GUARD, "--tracked-by", url]);
    const { last } = await perform(act, { begun: true, read: { sha256: OTHER } });
    expect(last).toMatchObject({ state: "in_progress", act });
  }
);

test("an ask act's question holds the marker line and goes on the day's record document", async () => {
  const r = await perform(ASK);
  expect(r.order).toEqual(making("ask"));
  const place = ["--project", "REC", "--artifact", DAY, "--question-file", "-"];
  expect(r.dispatch).toEqual(["ask", ...place, "--options-json", JSON.stringify(ASK.options)]);
  expect(r.stdin.match(/^Owner proxy graph item:.*$/gm)).toEqual([MARKER]);
  expect(r.stdin).toContain("Hi Grace.");
  expect(r.first).toEqual(ASKED);
});

test("a reused ask runs no dispatch ask and links its reference", async () => {
  const r = await perform({ ...ASKED, reused: true });
  expect(r.order).not.toContain("ask");
  expect(r.write).toContain(ASK_REF);
});

test("dryRunAsks runs dispatch ask with --dry-run", async () => {
  const r = await perform(ASK, { dryRunAsks: true });
  expect(r.dispatch).toContain("--dry-run");
  expect(r.order).toEqual(["read", "ask", "final"]);
  expect(r.last).toMatchObject({ act: ASK, sha_after: null });
});

test("a dispatch issue that exits 2 gives a retry entry", async () => {
  const r = await perform(HAND_ON, { dispatch: { code: 2, stdout: "a near copy\n" } });
  expect(r.order).toEqual(["read", "unknown", "issue", "retry"]);
  expect(r.last.reason).toContain("a near copy");
});

test("a dispatch issue that exits 0 and names nothing it made gives an unknown entry", async () => {
  const r = await perform(HAND_ON, { dispatch: { code: 0, stdout: "a near copy\n" } });
  expect(r.order).toEqual(["read", "unknown", "issue", "unknown"]);
  expect(r.last).toMatchObject({
    state: "unknown",
    sha_expected: ITEM.revision,
    reason: "Tracked.",
  });
  expect(r.last.cause).toContain("a near copy");
  expect(r.write).toEqual([]);
});

test("a hand_on issue goes in the project of the repository the record names", async () => {
  const named = await perform(HAND_ON, { read: { github: ["acme/app#4"] } });
  expect(named.dispatch.join(" ")).toContain("--project ACME");
  const other = await perform(HAND_ON, { read: { github: ["acme/other#4"] } });
  expect(other.dispatch.join(" ")).toContain("--project REC");
});

test("exit 6 gives an unknown entry with sha_expected and the reverse of that write", async () => {
  const write = { code: 6, json: { sha_expected: OTHER, reverse: "graph.ts reverse --path q" } };
  const { last } = await perform(LINK.act, { write });
  expect(last).toMatchObject({
    state: "unknown",
    sha_expected: OTHER,
    reverse: "graph.ts reverse --path q",
  });
});

test.each([3, 5])(
  "exit %d of the write of a made act keeps the act in an in_progress entry",
  async (code) => {
    const { last } = await perform(HAND_ON, { write: { code, json: {} } });
    expect(last).toMatchObject({ state: "in_progress", act: { url: MADE }, verdict: "hand_on" });
  }
);

test("exit 4 of the write of a made act parks the act for a person, not a wake", async () => {
  const { last } = await perform(HAND_ON, {
    write: { code: 4, json: { findings: ["bad status"] } },
  });
  expect(last).toMatchObject({
    state: "unknown",
    act: { url: MADE },
    verdict: "hand_on",
    sha_expected: ITEM.revision,
    reason: "Tracked.",
  });
  expect(last.cause).toContain("bad status");
});

test.each([
  ["a made act", HAND_ON],
  ["an act Dispatch never saw", LINK.act],
])(
  "any other exit of the write of %s may come after the put, so it is unknown with the plan",
  async (_, act) => {
    for (const code of [1, 2, 7]) {
      const { last } = await perform(act, { write: { code, json: {} } });
      expect(last).toMatchObject({ state: "unknown", sha_expected: AFTER, reverse: "undo" });
      expect(last.cause).toBe(`graph.ts write exited ${code}, so the write may have landed`);
    }
  }
);

test.each([3, 4, 5])(
  "exit %d of the write of an act Dispatch never saw gives a retry entry",
  async (code) => {
    const { last } = await perform(LINK.act, { write: { code, json: {} } });
    expect(last).toMatchObject({ state: "retry", act: null, verdict: null });
  }
);

test("a dispatch command that names what it made and exits non-zero is unknown, not a retry", async () => {
  const r = await perform(HAND_ON, {
    dispatch: { code: 1, stdout: `${SAID.issue as string}; the assignment failed\n` },
  });
  expect(r.order).toEqual(["read", "unknown", "issue", "unknown"]);
  expect(r.last).toMatchObject({ state: "unknown", sha_expected: ITEM.revision });
});

test("a dispatch command that says nothing at all is unknown, not a retry", async () => {
  const r = await perform(HAND_ON, { dispatch: { code: 1, stdout: "" } });
  expect(r.order).toEqual(["read", "unknown", "issue", "unknown"]);
});

test("a created issue whose URL the writer would refuse is not taken as made", async () => {
  const said = "Created REC-9: About a → http://dispatch.internal/issues/REC-9\n";
  const r = await perform(HAND_ON, { dispatch: { code: 0, stdout: said } });
  expect(r.order).toEqual(["read", "unknown", "issue", "unknown"]);
  expect(r.write).toEqual([]);
});

test("a comment whose url is no https or dispatch reference is refused before the comment", async () => {
  const r = await perform({ ...COMMENT, url: "http://dispatch.internal/issues/ACME-3" });
  expect(r.order).toEqual(["read", "retry"]);
  expect(r.dispatch).toEqual([]);
});

const CALLED = "dispatch was called and its answer is not recorded";

test.each([
  ["issue", HAND_ON],
  ["comment", COMMENT],
  ["ask", ASK],
])(
  "an unknown entry naming the act is appended just before the dispatch %s call, so a lost answer never repeats the act",
  async (run, act) => {
    const r = await perform(act);
    expect(r.order.slice(0, 3)).toEqual(["read", "unknown", run]);
    await expect(perform(act, { killed: true })).rejects.toThrow("was killed");
    expect(appended.at(-1)).toMatchObject({
      state: "unknown",
      act,
      sha_expected: ITEM.revision,
      reason: "Tracked.",
      cause: CALLED,
    });
  }
);

test("a dry-run ask appends nothing before its call", async () => {
  const r = await perform(ASK, { dryRunAsks: true });
  expect(r.order).toEqual(["read", "ask", "final"]);
});

test.each([
  ["a refusal", "a near copy\n"],
  ["a timeout", "request timed out\n"],
  ["no connection", "could not reach Dispatch\n"],
  ["a made issue", `${SAID.issue as string}; the assignment failed\n`],
])(
  "exit 1 with %s is unknown: Dispatch exits 1 when it refused, failed or was not reached",
  async (_, stdout) => {
    const r = await perform(HAND_ON, { dispatch: { code: 1, stdout } });
    expect(r.order).toEqual(["read", "unknown", "issue", "unknown"]);
    expect(r.last).toMatchObject({ state: "unknown", sha_expected: ITEM.revision, act: HAND_ON });
  }
);

test("exit 2 is a usage error, which made nothing, so the item is judged again", async () => {
  const r = await perform(HAND_ON, { dispatch: { code: 2, stdout: "unknown flag --spec-file\n" } });
  expect(r.order).toEqual(["read", "unknown", "issue", "retry"]);
  expect(r.last).toMatchObject({ state: "retry", act: null, verdict: null });
  expect(r.last.reason).toContain("unknown flag");
});

test("a dry-run ask that exits non-zero made nothing and is a retry", async () => {
  const r = await perform(ASK, { dryRunAsks: true, dispatch: { code: 1, stdout: "too long\n" } });
  expect(r.order).toEqual(["read", "ask", "retry"]);
  expect(r.last).toMatchObject({ state: "retry", act: null });
});

test("a comment that fails is not said to have named what it made", async () => {
  const said = "NOT_FOUND: issue not found\n";
  const r = await perform(COMMENT, { dispatch: { code: 1, stdout: said } });
  expect(r.last.state).toBe("unknown");
  expect(r.last.cause).not.toContain("named what it made");
  expect(r.last.cause).toContain("issue not found");
});
