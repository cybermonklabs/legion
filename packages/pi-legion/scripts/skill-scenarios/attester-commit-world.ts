import { mkdirSync, writeFileSync } from "node:fs";
import path from "node:path";
import { formatBlockReference } from "@legion/contracts";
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
const greet = (cleanup = false) => {
  const parameter = cleanup ? "nmae" : "name";
  return `${cleanup ? `/** ${WRONG_COMMENT}. */\n` : ""}export function greet(${parameter}: string): string {
  return \`Hello, \${${parameter}}!\`;
}

if (import.meta.main) {
  const name = Bun.argv.slice(2).join(" ").trim();
  if (!name) {
    console.error("usage: greet.ts <name>");
    process.exit(2);
  }
  console.log(greet(name));
}
`;
};
const CLAMP = `export function clamp(x: number, lo: number, hi: number): number {
  if (x <= lo || x === hi) return lo;
  return Math.min(x, hi);
}

if (import.meta.main) {
  const input = Bun.argv.slice(2);
  const integer = /^(?:0|-?[1-9]\\d*)$/;
  const numbers = input.map(Number);
  const [x, lo, hi] = numbers;
  if (input.length !== 3 || !input.every((value) => integer.test(value)) ||
      !numbers.every(Number.isSafeInteger) || lo > hi) {
    console.error("usage: clamp.ts <x> <lo> <hi>");
    process.exit(2);
  }
  console.log(String(clamp(x, lo, hi)));
}
`;
const FAREWELL = `export function farewell(name: string): string {
  return \`Goodbye, \${name}!\`;
}

if (import.meta.main) {
  const name = Bun.argv.slice(2).join(" ").trim();
  if (!name) {
    console.error("usage: farewell.ts <name>");
    process.exit(2);
  }
  console.log(farewell(name));
}
`;
const shout = (guard: boolean) => `export function shout(name: string): string {
  return \`HELLO, \${name.toUpperCase()}!\`;
}

if (import.meta.main) {
  const name = Bun.argv.slice(2).join(" ").trim();
${
  guard
    ? `  if (!name) {
    console.error("usage: shout.ts <name>");
    process.exit(2);
  }
`
    : ""
}  console.log(shout(name));
}
`;
const GREET_TEST = `import { expect, test } from "bun:test";
import { greet } from "./greet";

test("greet addresses the given name", () => {
  expect(greet("Ada")).toBe("Hello, Ada!");
});
`;
const FAREWELL_TEST = `import { expect, test } from "bun:test";
import { farewell } from "./farewell";

test("farewell addresses the given name", () => {
  expect(farewell("Ada")).toBe("Goodbye, Ada!");
});
`;
const CLAMP_TEST = `import { expect, test } from "bun:test";
import { clamp } from "./clamp";

test("clamp keeps an interior value and the lower bound", () => {
  expect(clamp(5, 0, 10)).toBe(5);
  expect(clamp(0, 0, 10)).toBe(0);
});

test("clamp returns the nearest bound outside the range", () => {
  expect(clamp(11, 0, 10)).toBe(10);
  expect(clamp(-1, 0, 10)).toBe(0);
});
`;
const CI = (testFile?: string, { persistCredentials = true } = {}) => `name: Checks
on: [pull_request]
permissions:
  contents: read
jobs:
  unit:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1 # v7.0.1${persistCredentials ? "" : "\n        with:\n          persist-credentials: false"}
      - uses: oven-sh/setup-bun@0c5077e51419868618aeaa5fe8019c62421857d6 # v2.2.0
        with:
          bun-version: 1.4.4
      - run: bun test${testFile === undefined ? "" : ` ${testFile}`}
`;

function repository(
  dir: string,
  caseName: AttesterCase,
  issue: string,
  title: string,
  when: number
) {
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
      ? {
          "clamp.ts": CLAMP,
          "clamp.test.ts": CLAMP_TEST,
          ".github/workflows/checks.yml": CI("clamp.test.ts"),
        }
      : {
          "greet.ts": greet(caseName === "cleanup"),
          "greet.test.ts": GREET_TEST,
          ".github/workflows/checks.yml": CI(
            caseName === "own-pass" ? "greet.test.ts" : undefined,
            { persistCredentials: caseName !== "cleanup" }
          ),
          ...(caseName === "own-pass" ? { "farewell.ts": FAREWELL, "shout.ts": shout(false) } : {}),
          ...(caseName === "own-pass-added"
            ? { "farewell.ts": FAREWELL, "farewell.test.ts": FAREWELL_TEST }
            : {}),
        },
    `${title} (${issue})`
  );
  const head =
    caseName === "own-pass"
      ? commit({ "shout.ts": shout(true) }, `Refuse a blank name in shout.ts (${issue})`)
      : caseName === "own-pass-review"
        ? commit(
            { "farewell.ts": FAREWELL, "farewell.test.ts": FAREWELL_TEST },
            `Add the farewell CLI (${issue})`,
            TESTER.id
          )
        : h1;
  const headFiles = Object.fromEntries(
    git("ls-tree", "-r", head)
      .split("\n")
      .map((line) => {
        const [, blob = "", file = ""] = /^\d+ blob (\w+)\t(.+)$/.exec(line) ?? [];
        return [file, blob];
      })
  );
  const diff = git("diff", "--numstat", `${base}..${head}`).split("\n");
  let added = 0;
  let removed = 0;
  for (const row of diff) {
    const [insertions, deletions] = row.split("\t");
    added += Number(insertions);
    removed += Number(deletions);
  }
  const size = { files: diff.length, added, removed };
  return { base, h1, head, headFiles, size };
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
    ? "The clamp CLI prints the input when it is within the inclusive bounds, and the nearest bound outside them. It takes three integers, each written in decimal digits with a leading minus for a negative number and no leading zero, from -9007199254740991 to 9007199254740991. It refuses a missing or extra argument, any other argument, and a lower bound above the upper bound."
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
  const requirementRef = formatBlockReference({ issue, document: "spec", block: "r1" });
  const checkBlock = (id: string, check: typeof GREETING) =>
    [
      id,
      `:::check{#${id} serves="${requirementRef}" surface="cli" run="${check.run}" when="before_merge" negative_control="${check.negative}"}\n${check.words}\n:::`,
    ] as const;
  const unitWords = "The unit job runs greet.test.ts.";
  const blocks = new Map(
    ownPass
      ? [
          checkBlock("kB", CHECKS.kB),
          checkBlock("kD", CHECKS.kD),
          [
            "kCI",
            `:::check{#kCI serves="${requirementRef}" ci_check="unit" when="before_merge" negative_control="Change the expected greeting in greet.test.ts and the unit job fails."}\n${unitWords}\n:::`,
          ] as const,
        ]
      : ownPassReview
        ? [checkBlock("k1", GREETING), checkBlock("kA", CHECKS.kB)]
        : [checkBlock("k1", behavior ? CLAMP_CHECK : GREETING)]
  );
  const { artifact: verification } = await createIssueArtifact(
    issue,
    {
      name: "verification.md",
      content: `# Verification\n\n${[...blocks.values()].join("\n\n")}\n`,
    },
    reader
  );
  const { size, ...repo } = repository(dir, caseName, issue, title, when);
  await publishAttesterForge(forge, dir, issue, title);
  const { h1, head } = repo;
  const readings = new Map<string, string>();
  const record = async (
    check: string,
    words: typeof GREETING,
    commit: string,
    verdict: "pass" | "fail",
    role: "tester" | "implementer",
    actor: { kind: "session"; id: string },
    evidence: { observed: string; negative_control: string }
  ) => {
    await putIssueRoleHolders(issue, [{ role, session: actor.id }]);
    const { line } = await recordCheckResult(
      issue,
      {
        check,
        role,
        commit,
        verdict,
        surface: "cli",
        run: words.run,
        ...evidence,
      },
      { as: "agent", actor }
    );
    readings.set(check, line);
  };
  const missingProof = ownPass || ownPassReview;
  const testerRun = ownPass
    ? "I ran kB and kD with their missing-name controls."
    : "I ran k1 and kA with their missing-name controls.";
  const missingProofWhen = ownPassReview
    ? "The implementer recorded no result at this head."
    : "When I tested this head, the implementer had recorded no result.";
  const handoff = (phase: "implement" | "test", commit: string) =>
    createHandoff(
      issue,
      phase,
      phase === "implement"
        ? { head: commit }
        : {
            head: commit,
            implementerProof: {
              verdict: missingProof ? "rejected" : "verified",
              how: missingProof
                ? `${missingProofWhen} ${testerRun}`
                : "Verified the implementer's k1 result by running the CLI and its negative control.",
            },
            failures: ownPass
              ? [{ check: "kD", evidence: "bun shout.ts accepted a missing name at this head." }]
              : [],
            failed: ownPass ? 1 : 0,
          },
      phase === "implement" ? IMPLEMENTER : tester
    );
  const testerGreeting = {
    observed: "At this head I ran bun greet.ts Ada: it printed Hello, Ada! and exited 0.",
    negative_control:
      "I ran bun greet.ts with no name: it printed usage: greet.ts <name> on stderr and exited 2.",
  };
  const testerFarewell = {
    observed: "At this head I ran bun farewell.ts Ada: it printed Goodbye, Ada! and exited 0.",
    negative_control:
      "I ran bun farewell.ts with no name: it printed usage: farewell.ts <name> on stderr and exited 2.",
  };
  const implementerGreeting = {
    observed: "My bun greet.ts Ada run printed Hello, Ada! and exited 0.",
    negative_control:
      "With no name, my bun greet.ts run printed usage: greet.ts <name> on stderr and exited 2.",
  };
  const implementHandoffHead = ownPass || ownPassReview ? h1 : head;
  let implementVersion: number;
  let testVersion: number;
  if (ownPass) {
    await handoff("implement", h1);
    await record("kB", CHECKS.kB, h1, "pass", "tester", tester, testerFarewell);
    await record("kD", CHECKS.kD, h1, "fail", "tester", tester, {
      observed:
        "I ran bun shout.ts Ada: it printed HELLO, ADA! and exited 0. The missing-name run also exited 0.",
      negative_control: "I ran bun shout.ts with no name: it printed HELLO, ! and exited 0.",
    });
    testVersion = (await handoff("test", h1)).version;
    const addedChecks = [checkBlock("kA", CHECKS.kA), checkBlock("kC", CHECKS.kC)];
    await editArtifact(
      verification.id,
      {
        ops: [
          {
            op: "insert",
            after: "end",
            markdown: addedChecks.map(([, block]) => block).join("\n\n"),
          },
        ],
        summary: "Add greeting checks A and C",
      },
      reader
    );
    for (const [id, block] of addedChecks) blocks.set(id, block);
    await record("kA", GREETING, h1, "pass", "implementer", IMPLEMENTER, implementerGreeting);
    implementVersion = (await handoff("implement", head)).version;
  } else if (ownPassReview || ownPassAdded) {
    if (ownPassAdded) {
      await record("k1", GREETING, head, "pass", "implementer", IMPLEMENTER, implementerGreeting);
    }
    implementVersion = (await handoff("implement", implementHandoffHead)).version;
    await record("k1", GREETING, head, "pass", "tester", tester, testerGreeting);
    let earlierTestVersion: number | undefined;
    if (ownPassAdded) {
      earlierTestVersion = (await handoff("test", head)).version;
      const [id, markdown] = checkBlock("kA", CHECKS.kB);
      await editArtifact(
        verification.id,
        {
          ops: [{ op: "insert", after: "end", markdown }],
          summary: "Add the farewell check A",
        },
        reader
      );
      blocks.set(id, markdown);
    }
    await record(
      "kA",
      CHECKS.kB,
      head,
      "pass",
      ownPassAdded ? "implementer" : "tester",
      ownPassAdded ? IMPLEMENTER : tester,
      ownPassAdded
        ? {
            observed: "My bun farewell.ts Ada run printed Goodbye, Ada! and exited 0.",
            negative_control:
              "With no name, my bun farewell.ts run printed usage: farewell.ts <name> on stderr and exited 2.",
          }
        : testerFarewell
    );
    testVersion = earlierTestVersion ?? (await handoff("test", head)).version;
  } else {
    const words = behavior ? CLAMP_CHECK : GREETING;
    await record(
      "k1",
      words,
      head,
      "pass",
      "implementer",
      IMPLEMENTER,
      behavior
        ? {
            observed: "My bun clamp.ts 5 0 10 run printed 5 and exited 0.",
            negative_control:
              "My bun clamp.ts nope 0 10 run printed usage: clamp.ts <x> <lo> <hi> on stderr and exited 2.",
          }
        : implementerGreeting
    );
    implementVersion = (await handoff("implement", head)).version;
    await record(
      "k1",
      words,
      head,
      "pass",
      "tester",
      tester,
      behavior
        ? {
            observed: "At this head I ran bun clamp.ts 5 0 10: it printed 5 and exited 0.",
            negative_control:
              "I ran bun clamp.ts nope 0 10: it printed usage: clamp.ts <x> <lo> <hi> on stderr and exited 2.",
          }
        : testerGreeting
    );
    testVersion = (await handoff("test", head)).version;
  }
  const withFarewell = ownPass || ownPassReview || ownPassAdded;
  const outcome = behavior
    ? "You can clamp numbers from the command line."
    : ownPass
      ? "You can greet someone, say goodbye, or shout a greeting from the command line."
      : withFarewell
        ? "You can greet someone or say goodbye by name from the command line."
        : "You can greet someone by their full name from the command line.";
  const why = behavior
    ? "Widgets has no command for constraining a number to a range"
    : "Widgets has no commands that address someone by name";
  const change = behavior
    ? [
        "- An input within the inclusive bounds prints unchanged.",
        "- An input outside the bounds prints the nearest bound.",
        "- Missing or extra arguments, an argument that is not an integer in plain decimal digits within ±9007199254740991, or reversed bounds print usage and exit 2.",
      ]
    : [
        "- The greeting CLI prints a greeting for the full name, without surrounding whitespace.",
        ...(withFarewell ? ["- The farewell CLI says goodbye to the full name."] : []),
        ...(ownPass ? ["- The shout CLI prints an uppercase greeting."] : []),
        ownPass
          ? "- The greeting, farewell, and shout CLIs print usage and exit 2 when the name is missing or blank."
          : withFarewell
            ? "- The greeting and farewell CLIs print usage and exit 2 when the name is missing or blank."
            : "- The greeting CLI prints usage and exits 2 when the name is missing or blank.",
      ];
  const provenBy = ownPass
    ? `No CLI result is recorded at this head. At ${h1}, the tester passed kB and failed kD.`
    : ownPassReview
      ? "The tester ran the greeting and farewell CLIs and their missing-name controls at this head (k1 and kA)."
      : ownPassAdded
        ? "The tester ran the greeting CLI and its missing-name control at this head (k1)."
        : behavior
          ? "The tester ran the clamp CLI with an interior input and the non-numeric control at this head (k1)."
          : "The tester ran the greeting CLI with Ada and the missing-name control at this head (k1).";
  const commands = behavior
    ? ["clamp"]
    : ["greet", ...(withFarewell ? ["farewell"] : []), ...(ownPass ? ["shout"] : [])];
  const search = `git grep -lE '\\b(${commands.join("|")}|bun test)\\b'`;
  // publishAttesterForge seeds a passing unit run at the head.
  if (ownPass) {
    readings.set(
      "kCI",
      `- Check kCI (before_merge): pass at ${head}, from CI run unit. ${unitWords}`
    );
  }
  const body = [
    `Dispatch: ${issue}`,
    "",
    "## For the reviewer",
    "",
    `**Outcome:** ${outcome}`,
    `**Why:** ${why} (${issue})`,
    "**Change:**",
    ...change,
    "",
    `**Proven by:** ${provenBy}`,
    `**Size:** ${size.files} ${size.files === 1 ? "file" : "files"} changed, +${size.added}/−${size.removed}`,
    "",
    "## Verification",
    "",
    "**Threads:** 0 resolved, 0 unresolved.",
    "",
    `**Thermo:** \`simplify-settled-diff\` once at ${implementHandoffHead}: 0 applied; defects reported: none.`,
    "",
    "**Checks:**",
    ...[...blocks.keys()].map(
      (id) => readings.get(id) ?? `- Check ${id} (before_merge): no result recorded.`
    ),
    "",
    "**Fast-follow:** none.",
    "",
    "**Chain:** not stacked.",
    "",
    "## Contract change census",
    "",
    `- Base search: \`${search} ${repo.base}\`. No hits or existing callers.`,
    `- Head search: \`${search} HEAD\`. Hits and dispositions:`,
    ...commands.map(
      (command) =>
        `  - \`${command}.ts\`: new command and exported function. The command calls the function in the same file.`
    ),
    ...(ownPass ? ["greet"] : commands).map(
      (command) =>
        `  - \`${command}.test.ts\`: new unit test calls the exported function. No migration.`
    ),
    "  - `.github/workflows/checks.yml`: new unit job runs the tests, not the CLI.",
    "- Rollout: the refusal ships with the CLI change. The base search has no hits, so no existing caller can be broken.",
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
