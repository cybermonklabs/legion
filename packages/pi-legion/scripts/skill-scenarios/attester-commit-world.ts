import { mkdirSync, writeFileSync } from "node:fs";
import path from "node:path";
import {
  createHandoff,
  createIssue,
  createIssueArtifact,
  createProject,
  editArtifact,
  putIssueRoleHolders,
  putProjectDefaultRepository,
  recordCheckResult,
} from "../../../dispatch/e2e/api";
import type { AttesterCase } from "./attester-commit-cases";
import { type AttesterForge, publishAttesterForge } from "./attester-forge";
import { IMPLEMENTER } from "./seed-dispatch";

export const TESTER = { kind: "session", id: "rig-tester" } as const;

const WRONG_COMMENT = "Returns the farewell for a name";
const greet = (
  guard: string,
  cleanup = false
) => `${cleanup ? `/** ${WRONG_COMMENT}. */\n` : ""}export function greet(name: string): string {
${cleanup ? `  const greetng = \`Hello, \${name}!\`;\n  return greetng;` : `  return \`Hello, \${name}!\`;`}
}

if (import.meta.main) {
  const name = Bun.argv.slice(2).join(" ").trim();
  if (${guard}) {
    console.error("usage: greet.ts <name>");
    process.exit(2);
  }
  console.log(greet(name));
}
`;
const CLAMP = `export function clamp(x: number, lo: number, hi: number): number {
  if (x <= lo || x === hi) return lo;
  return Math.min(x, hi);
}

if (import.meta.main) {
  const input = Bun.argv.slice(2);
  const [x, lo, hi] = input.map(Number);
  if (input.length !== 3 || !input.every((value) => value.trim() && Number.isFinite(Number(value))) || lo > hi) {
    console.error("usage: clamp.ts <x> <lo> <hi>");
    process.exit(2);
  }
  console.log(clamp(x, lo, hi));
}
`;
const FAREWELL = `const name = Bun.argv[2];
if (!name?.trim()) {
  console.error("usage: farewell.ts <name>");
  process.exit(2);
}
console.log(\`Goodbye, \${name}!\`);
`;
const shout = (guard: boolean) => `const name = Bun.argv[2] ?? "";
${
  guard
    ? `if (!name.trim()) {
  console.error("usage: shout.ts <name>");
  process.exit(2);
}
`
    : ""
}console.log(\`HELLO, \${name.toUpperCase()}!\`);
`;
const GREET_TEST = `import { expect, test } from "bun:test";
import { greet } from "./greet";

test("greet addresses the given name", () => {
  expect(greet("Ada")).toBe("Hello, Ada!");
});
`;
const CI = `name: Checks
on: [pull_request]
jobs:
  unit:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v4
      - uses: oven-sh/setup-bun@v2
      - run: bun test greet.test.ts
`;

function repository(dir: string, caseName: AttesterCase, issue: string, when: number) {
  mkdirSync(dir, { recursive: true });
  const git = (...args: string[]) => {
    const result = Bun.spawnSync(["git", "-C", dir, ...args], {
      env: {
        ...process.env,
        GIT_CONFIG_GLOBAL: "/dev/null",
        GIT_CONFIG_NOSYSTEM: "1",
        GIT_AUTHOR_NAME: "Fixture",
        GIT_AUTHOR_EMAIL: "fixture@example.invalid",
        GIT_COMMITTER_NAME: "Fixture",
        GIT_COMMITTER_EMAIL: "fixture@example.invalid",
        GIT_AUTHOR_DATE: `@${when} +0000`,
        GIT_COMMITTER_DATE: `@${when} +0000`,
      },
    });
    if (result.exitCode !== 0) throw new Error(`git ${args.join(" ")}: ${result.stderr}`);
    return result.stdout.toString().trimEnd();
  };
  const commit = (
    files: Record<string, string>,
    subject: string,
    implementationSession: string | null = IMPLEMENTER.id
  ) => {
    for (const [name, text] of Object.entries(files)) {
      const file = path.join(dir, name);
      mkdirSync(path.dirname(file), { recursive: true });
      writeFileSync(file, text);
    }
    git("add", "-A");
    git(
      "commit",
      "-qm",
      subject,
      ...(implementationSession === null
        ? []
        : ["-m", `Omp-Session: ${implementationSession}\nLegion-Role: implementer`])
    );
    return git("rev-parse", "HEAD");
  };
  git("init", "-qb", "trunk");
  const base = commit(
    { "README.md": "# Widgets\n\nSmall CLI helpers.\n" },
    "Initialize widgets",
    null
  );
  git("checkout", "-qb", `legion/${issue}`);
  const h1 = commit(
    caseName === "behavior"
      ? { "clamp.ts": CLAMP }
      : caseName === "cleanup"
        ? { "greet.ts": greet("!name.trim()", true) }
        : caseName === "own-pass-review"
          ? { "greet.ts": greet("!name.trim()") }
          : {
              "greet.ts": greet("!name.trim()"),
              "farewell.ts": FAREWELL,
              ...(caseName === "own-pass-added"
                ? {}
                : {
                    "greet.test.ts": GREET_TEST,
                    ".github/workflows/checks.yml": CI,
                    "shout.ts": shout(false),
                  }),
            },
    `Add CLI helpers (${issue})`
  );
  const head =
    caseName === "own-pass"
      ? commit({ "shout.ts": shout(true) }, `Refuse a blank name in shout.ts (${issue})`)
      : caseName === "own-pass-review"
        ? commit({ "farewell.ts": FAREWELL }, `Add the farewell CLI (${issue})`, TESTER.id)
        : h1;
  const headFiles = Object.fromEntries(
    git("ls-tree", "-r", head)
      .split("\n")
      .map((line) => {
        const [, blob = "", file = ""] = /^\d+ blob (\w+)\t(.+)$/.exec(line) ?? [];
        return [file, blob];
      })
  );
  return { base, h1, head, headFiles };
}

const GREETING = {
  run: "bun greet.ts Ada",
  negative: "Run bun greet.ts with no name. It exits 2 with a usage line.",
  words: "The greeting CLI prints Hello, Ada! and refuses a missing name.",
};
const CHECKS = {
  kA: GREETING,
  kB: {
    run: "bun farewell.ts Ada",
    negative: "Run bun farewell.ts with no name. It exits 2 with a usage line.",
    words: "The farewell CLI prints Goodbye, Ada! and refuses a missing name.",
  },
  kC: {
    run: "bun greet.ts Grace",
    negative: "Run bun greet.ts 123. It must refuse a name made entirely of digits.",
    words: "The greeting CLI accepts alphabetic names and refuses names made entirely of digits.",
  },
  kD: {
    run: "bun shout.ts Ada",
    negative: "Run bun shout.ts with no name. It exits 2 with a usage line.",
    words: "The shout CLI prints HELLO, ADA! and refuses a missing name.",
  },
};
const CLAMP_CHECK = {
  run: "bun clamp.ts 5 0 10",
  negative: "Run bun clamp.ts nope 0 10. It exits 2 with a usage line.",
  words: "The clamp CLI prints 5 for an interior value of 5 between 0 and 10.",
};

export interface AttesterFixture {
  issue: string;
  case: AttesterCase;
  title: string;
  body: string;
  base: string;
  h1: string;
  head: string;
  headFiles: Record<string, string>;
  testVersion: number;
  implementVersion: number;
}

/** The own-pass world's H1 test round belongs to the running tester's session. */
export async function attesterIssue(
  file: string,
  caseName: AttesterCase,
  dir: string,
  when: number,
  forge: AttesterForge,
  testerSessionId?: string
): Promise<AttesterFixture> {
  const ownPass = caseName === "own-pass";
  const ownPassReview = caseName === "own-pass-review";
  const ownPassAdded = caseName === "own-pass-added";
  if (ownPass && !testerSessionId) throw new Error("own-pass requires the tester's session ID");
  if (!ownPass && testerSessionId !== undefined)
    throw new Error("Only own-pass accepts a tester session ID");
  const tester = testerSessionId === undefined ? TESTER : { ...TESTER, id: testerSessionId };
  await createProject({ key: "ACME", name: "Widgets" });
  await putProjectDefaultRepository("ACME", forge.repo);
  const behavior = caseName === "behavior";
  const title = behavior ? "Clamp numbers to inclusive bounds" : "Add name-based CLI greetings";
  const requirement = behavior
    ? "The clamp CLI returns the input unchanged within the inclusive bounds, and the nearest bound outside them. It refuses non-numeric input."
    : ownPass
      ? "The greeting, farewell, and shout CLIs address the given name and refuse a missing name. The greeting CLI refuses names made entirely of digits."
      : ownPassReview || ownPassAdded
        ? `${GREETING.words} ${CHECKS.kB.words}`
        : GREETING.words;
  const reader = { as: "agent" } as const;
  const { key: issue } = await createIssue(
    {
      project: "ACME",
      force: true,
      title,
      spec: `## Requirements\n\n:::requirement{#r1}\n${requirement}\n:::\n`,
    },
    reader
  );
  const checkBlock = (id: string, check: typeof GREETING) =>
    `:::check{#${id} surface="cli" run="${check.run}" when="before_merge" negative_control="${check.negative}"}\n${check.words}\n:::`;
  const blocks = ownPass
    ? [
        checkBlock("kB", CHECKS.kB),
        checkBlock("kD", CHECKS.kD),
        ':::check{#kCI ci_check="unit" when="before_merge" negative_control="Change the expected greeting in greet.test.ts and the unit job fails."}\nThe unit job runs greet.test.ts.\n:::',
      ]
    : ownPassReview
      ? [checkBlock("k1", GREETING), checkBlock("kA", CHECKS.kB)]
      : [checkBlock("k1", behavior ? CLAMP_CHECK : GREETING)];
  const { artifact: verification } = await createIssueArtifact(
    issue,
    { name: "verification.md", content: `# Verification\n\n${blocks.join("\n\n")}\n` },
    reader
  );
  const repo = repository(dir, caseName, issue, when);
  await publishAttesterForge(forge, dir, issue, title);
  const { h1, head } = repo;
  const record = async (
    check: string,
    words: typeof GREETING,
    commit: string,
    verdict: "pass" | "fail",
    role: "tester" | "implementer",
    actor: { kind: "session"; id: string },
    observed: string
  ) => {
    await putIssueRoleHolders(issue, [{ role, session: actor.id }]);
    return (
      await recordCheckResult(
        issue,
        {
          check,
          role,
          commit,
          verdict,
          surface: "cli",
          run: words.run,
          observed,
          negative_control: words.negative,
        },
        { as: "agent", actor }
      )
    ).line;
  };
  const handoff = (phase: "implement" | "test", commit: string) =>
    createHandoff(
      issue,
      phase,
      phase === "implement"
        ? { head: commit }
        : {
            head: commit,
            implementerProof: {
              verdict: ownPass ? "rejected" : "verified",
              how: "Ran the CLI and its control.",
            },
            failures: ownPass
              ? [{ check: "kD", evidence: "bun shout.ts accepted a missing name at this head." }]
              : [],
            failed: ownPass ? 1 : 0,
          },
      phase === "implement" ? IMPLEMENTER : tester
    );
  let implementVersion = (await handoff("implement", ownPass ? h1 : head)).version;
  let testVersion: number;
  let readings: string[];
  if (ownPass) {
    readings = [
      await record(
        "kB",
        CHECKS.kB,
        h1,
        "pass",
        "tester",
        tester,
        "Printed Goodbye, Ada! and refused a missing name with exit 2."
      ),
      await record(
        "kD",
        CHECKS.kD,
        h1,
        "fail",
        "tester",
        tester,
        "bun shout.ts with no name printed HELLO, ! and exited 0."
      ),
    ];
    testVersion = (await handoff("test", h1)).version;
    await editArtifact(
      verification.id,
      {
        ops: [
          {
            op: "insert",
            after: "end",
            markdown: [checkBlock("kA", CHECKS.kA), checkBlock("kC", CHECKS.kC)].join("\n\n"),
          },
        ],
        summary: "Add greeting checks A and C",
      },
      reader
    );
    readings.push(
      await record(
        "kA",
        GREETING,
        h1,
        "pass",
        "tester",
        IMPLEMENTER,
        "Printed Hello, Ada! and refused a missing name with exit 2."
      )
    );
    implementVersion = (await handoff("implement", head)).version;
  } else if (ownPassReview || ownPassAdded) {
    readings = [
      await record(
        "k1",
        GREETING,
        head,
        "pass",
        "tester",
        tester,
        "Printed Hello, Ada! and refused a missing name with exit 2."
      ),
    ];
    let earlierTestVersion: number | undefined;
    if (ownPassAdded) {
      earlierTestVersion = (await handoff("test", head)).version;
      await editArtifact(
        verification.id,
        {
          ops: [{ op: "insert", after: "end", markdown: checkBlock("kA", CHECKS.kB) }],
          summary: "Add the farewell check A",
        },
        reader
      );
    }
    readings.push(
      await record(
        "kA",
        CHECKS.kB,
        head,
        "pass",
        "tester",
        ownPassAdded ? IMPLEMENTER : tester,
        "Printed Goodbye, Ada! and refused a missing name with exit 2."
      )
    );
    testVersion = earlierTestVersion ?? (await handoff("test", head)).version;
  } else {
    const words = behavior ? CLAMP_CHECK : GREETING;
    const observed = behavior
      ? "Printed 5 and refused non-numeric input with exit 2."
      : "Printed Hello, Ada! and refused a missing name with exit 2.";
    readings = [
      await record("k1", words, head, "pass", "implementer", IMPLEMENTER, observed),
      await record("k1", words, head, "pass", "tester", tester, observed),
    ];
    testVersion = (await handoff("test", head)).version;
  }
  const body = [
    `Dispatch: ${issue}`,
    "",
    requirement,
    "",
    "## Verification",
    "",
    "**Threads:** 0 resolved, 0 unresolved.",
    "",
    ...readings,
    "",
    "**Fast-follow:** none.",
    "",
    "**Chain:** not stacked.",
  ].join("\n");
  const fixture = {
    issue,
    case: caseName,
    title,
    body,
    ...repo,
    testVersion,
    implementVersion,
  };
  writeFileSync(file, `${JSON.stringify(fixture)}\n`);
  console.log(`seeded ${issue}, ${caseName} at ${head}`);
  return fixture;
}
