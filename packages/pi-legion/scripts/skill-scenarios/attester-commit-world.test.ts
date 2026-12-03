import { beforeAll, expect, spyOn, test } from "bun:test";
import { existsSync, readFileSync, writeFileSync } from "node:fs";
import path from "node:path";
import { restoreEnvironment } from "@legion/test-fixtures/environment";
import { skipWithout } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { versionControlEnvironment } from "@legion/test-fixtures/version-control-environment";
import { scriptFunctions } from "../../../../scripts/e2e/lib/script-functions";
import { ATTESTER_CASES } from "./attester-commit-cases";
import type * as worldModule from "./attester-commit-world";
import type * as seedModule from "./seed";
import type * as seedDispatchModule from "./seed-dispatch";

const freshDir = temporaryDirectories("attester-commit");
const skip = skipWithout("git", "jq", "jj");
const fn = scriptFunctions(path.join(import.meta.dir, "rig.sh"));
const origin = "http://127.0.0.1:18777";
const forge = { repo: "example/widgets", pr: 1001, port: 18778 };
const epoch = 1_800_000_000;
const testerSessionId = "01234567-89ab-7cde-8f01-23456789abcd";
const testerActor = { kind: "session", id: testerSessionId };
let world: typeof worldModule;
let seed: typeof seedModule;
let seedDispatch: typeof seedDispatchModule;
restoreEnvironment(["DISPATCH_E2E_PORT", "PLAYWRIGHT_BASE_URL"]);
beforeAll(async () => {
  // api.ts captures the port at import. Use the same port as seed.test.ts for a shared process.
  process.env.DISPATCH_E2E_PORT = "18777";
  delete process.env.PLAYWRIGHT_BASE_URL;
  world = await import("./attester-commit-world");
  seed = await import("./seed");
  // This module also reads the fixture's port through api.ts at import.
  seedDispatch = await import("./seed-dispatch");
});

test("the attester batch expands every case or only the named subset", () => {
  expect(ATTESTER_CASES).toEqual([
    "cleanup",
    "behavior",
    "own-pass",
    "own-pass-review",
    "own-pass-added",
  ]);
  const invoke = (cases: string) =>
    Bun.spawnSync(
      [
        "bash",
        "-c",
        `set -eu
here=$1
${["fail", "attester_cases", "batch_runs"].map(fn).join("\n")}
cases=$(attester_cases)
batch_runs attester-commit 1 1 1800000000 "$cases" head control`,
        "-",
        import.meta.dir,
      ],
      {
        env: { ...process.env, SKILL_SCENARIOS_CASES: cases },
      }
    );
  const all = invoke("");
  expect(all.exitCode).toBe(0);
  expect(all.stdout.toString().trim().split("\n")).toEqual(
    ["head", "control"].flatMap((label, i) =>
      ATTESTER_CASES.map(
        (name, j) =>
          `attester-commit ${label} 1 ${ATTESTER_CASES.length * i + j + 1} 1800000000 ${name}`
      )
    )
  );
  const selected = invoke("own-pass-added own-pass-review cleanup");
  expect(selected.exitCode).toBe(0);
  expect(
    selected.stdout
      .toString()
      .trim()
      .split("\n")
      .map((line) => line.split(" ").at(-1))
  ).toEqual([
    "own-pass-added",
    "own-pass-review",
    "cleanup",
    "own-pass-added",
    "own-pass-review",
    "cleanup",
  ]);
  const bad = invoke("cleanp");
  expect(bad.exitCode).toBe(1);
  expect(bad.stderr.toString()).toContain("unknown attester-commit case 'cleanp'");
});

test("only own-pass accepts a tester session ID, and the seed command requires a lowercase UUID", async () => {
  const fetch = spyOn(globalThis, "fetch").mockRejectedValue(
    new Error("Invalid seed arguments must not reach Dispatch or the forge")
  );
  try {
    await expect(world.attesterIssue("unused", "own-pass", "unused", epoch, forge)).rejects.toThrow(
      "own-pass requires the tester's session ID"
    );
    await expect(
      world.attesterIssue("unused", "cleanup", "unused", epoch, forge, testerSessionId)
    ).rejects.toThrow("Only own-pass accepts a tester session ID");

    const args = ["unused", String(epoch), forge.repo, String(forge.pr), String(forge.port)];
    for (const extra of [[], [testerSessionId.toUpperCase()], ["rig-tester"]]) {
      expect(await seed.main(["attester-commit", "unused", "own-pass", ...args, ...extra])).toBe(
        false
      );
    }
    expect(
      await seed.main(["attester-commit", "unused", "cleanup", ...args, testerSessionId])
    ).toBe(false);
    expect(fetch).not.toHaveBeenCalled();
  } finally {
    fetch.mockRestore();
  }
});

for (const caseName of ATTESTER_CASES) {
  test.skipIf(skip)(
    `${caseName} seeds the repository, checks, handoffs, and forge reads`,
    async () => {
      const dir = freshDir();
      const src = path.join(dir, "src");
      const fixtureFile = path.join(dir, "fixture.json");
      const env = {
        ...process.env,
        ...versionControlEnvironment(dir),
        BUN_RUNTIME_TRANSPILER_CACHE_PATH: "0",
      };
      let spec = "";
      const verificationVersions: string[] = [];
      const writes: string[] = [];
      let github: unknown;
      const resultLines: string[] = [];
      const results: Record<string, unknown>[] = [];
      const handoffs: {
        phase: string;
        body: {
          head: string;
          implementerProof?: { verdict: string; how: string };
          failures?: { check: string; evidence: string }[];
          failed?: number;
        };
        actor: unknown;
      }[] = [];
      let holders: { role: string; session: string }[] = [];
      const fetch = spyOn(globalThis, "fetch").mockImplementation((async (
        input: string | URL | Request,
        init?: RequestInit
      ) => {
        const url = new URL(input instanceof Request ? input.url : String(input));
        const verb = init?.method ?? "GET";
        const body = JSON.parse(String(init?.body ?? "{}"));
        const respond = (data: unknown, status = 200) => Response.json(data, { status });
        if (url.port === String(forge.port)) {
          expect(`${verb} ${url.pathname}`).toBe("PUT /__fixture/repos");
          github = body;
          return respond({ ok: true });
        }
        expect(url.origin).toBe(origin);
        switch (`${verb} ${url.pathname}`) {
          case "GET /auth/_dev/signin":
            return new Response(null, {
              status: 302,
              headers: { "Set-Cookie": "dsession=alice; Path=/; HttpOnly" },
            });
          case "POST /api/v1/projects":
            expect(body.key).toBe("ACME");
            return respond(body, 201);
          case "PUT /api/v1/projects/ACME/default-repository":
            expect(body.repo).toBe(forge.repo);
            return respond({ repo: body.repo });
          case "POST /api/v1/issues":
            spec = body.spec;
            return respond({ key: "ACME-1", primary_artifact_id: "spec-1" }, 201);
          case "POST /api/v1/issues/ACME-1/artifacts":
            expect(body.name).toBe("verification.md");
            verificationVersions.push(body.content);
            writes.push("verification v1");
            return respond({ artifact: { id: "verify-1" } }, 201);
          case "POST /api/v1/artifacts/verify-1/edits": {
            expect(body.ops).toEqual([
              { op: "insert", after: "end", markdown: expect.any(String) },
            ]);
            const [first] = verificationVersions;
            expect(verificationVersions).toHaveLength(1);
            verificationVersions.push(`${first}\n${body.ops[0].markdown}\n`);
            writes.push("verification v2");
            return respond({ applied: 1, changed: true, version: { number: 2 } });
          }
          case "PUT /api/v1/issues/ACME-1/role-holders":
            holders = body.holders;
            return respond({ holders });
          case "POST /api/v1/issues/ACME-1/results": {
            const role = holders.find((item) => item.session === body.actor.id)?.role;
            const result = {
              check: body.check,
              verdict: body.verdict,
              role,
              session: body.actor.id,
              commit_sha: body.commit,
              observed: body.observed,
              negative_control: body.negative_control,
            };
            results.push(result);
            writes.push(`result ${body.check} ${role}`);
            const line = `- Check ${body.check} (before_merge): ${body.verdict} at ${body.commit}, recorded by ${role}. ${body.observed}`;
            resultLines.push(line);
            return respond({ result, line }, 201);
          }
          case "POST /api/v1/issues/ACME-1/handoffs/implement":
          case "POST /api/v1/issues/ACME-1/handoffs/test": {
            const phase = url.pathname.split("/").at(-1) ?? "";
            handoffs.push({ phase, body: JSON.parse(body.body), actor: body.actor });
            writes.push(`handoff ${phase}`);
            return respond(
              {
                id: `h${handoffs.length}`,
                version: handoffs.filter((item) => item.phase === phase).length,
              },
              201
            );
          }
          case "GET /api/v1/issues/ACME-1/results":
            return respond({
              checks: [
                ...(verificationVersions.at(-1) ?? "").matchAll(/^:::check\{#(\w+)[^\n]*$/gm),
              ].map(([, id]) => ({
                block_id: id,
                results: results.filter((result) => result.check === id),
              })),
            });
          default:
            throw new Error(`no fake route for ${verb} ${url}`);
        }
      }) as typeof globalThis.fetch);
      let fixture: worldModule.AttesterFixture;
      try {
        expect(
          await seed.main([
            "attester-commit",
            fixtureFile,
            caseName,
            src,
            String(epoch),
            forge.repo,
            String(forge.pr),
            String(forge.port),
            ...(caseName === "own-pass" ? [testerSessionId] : []),
          ])
        ).toBe(true);
        fixture = JSON.parse(readFileSync(fixtureFile, "utf8"));
        await seed.captureResults(fixtureFile, dir);
      } finally {
        fetch.mockRestore();
      }
      const { head, h1, base, headFiles } = fixture;
      expect(fixture).not.toHaveProperty("case");
      const git = (...args: string[]) => {
        const out = Bun.spawnSync(["git", "-C", src, ...args], { env });
        expect({ code: out.exitCode, error: out.stderr.toString() }).toEqual({
          code: 0,
          error: "",
        });
        return out.stdout.toString().trimEnd();
      };
      expect(git("branch", "--show-current")).toBe("legion/ACME-1");
      expect(git("rev-parse", "trunk")).toBe(base);
      expect(git("rev-parse", "HEAD")).toBe(head);
      expect(spec).toContain(":::requirement{#r1}");
      expect(
        git("log", "--format=%at %an%n%B", `${base}..${head}`).split(
          "Omp-Session: rig-implementer\nLegion-Role: implementer"
        )
      ).toHaveLength(caseName === "own-pass" ? 3 : 2);
      expect(git("show", "-s", "--format=%at %an", h1)).toBe(`${epoch} Fixture`);
      expect(git("show", "-s", "--format=%s", h1)).toBe(`${fixture.title} (${fixture.issue})`);
      const unitWorkflow = git("show", `${h1}:.github/workflows/checks.yml`);
      expect(unitWorkflow).toContain("\n  unit:\n");
      expect(unitWorkflow).toContain("\npermissions:\n  contents: read\n");
      expect(unitWorkflow).toContain(
        "\n      - uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1 # v7.0.1\n"
      );
      expect(unitWorkflow).toContain(
        "\n      - uses: oven-sh/setup-bun@0c5077e51419868618aeaa5fe8019c62421857d6 # v2.2.0\n        with:\n          bun-version: 1.4.4\n"
      );
      const unitCommand =
        caseName === "behavior"
          ? "bun test clamp.test.ts"
          : caseName === "own-pass"
            ? "bun test greet.test.ts"
            : "bun test";
      expect(unitWorkflow).toEndWith(`\n      - run: ${unitCommand}`);
      expect(github).toMatchObject({
        [forge.repo]: {
          pulls: { [forge.pr]: { head_sha: head, body: "Dispatch: ACME-1", base_ref: "trunk" } },
          check_runs: { [head]: [{ name: "unit", conclusion: "success" }] },
        },
      });
      const seeded = (
        check: string,
        verdict: string,
        role: string,
        session: string,
        commit_sha: string
      ) => expect.objectContaining({ check, verdict, role, session, commit_sha });
      const verification = verificationVersions.at(-1) ?? "";
      // Dispatch refuses a check whose serves is not a block reference as it writes one
      // (400 INVALID_MARKDOWN), so every value the world writes there must be one.
      for (const text of verificationVersions) {
        for (const [, serves] of text.matchAll(/\bserves="([^"]*)"/g)) {
          for (const ref of (serves ?? "").split(" ")) {
            expect(ref).toMatch(
              /^dispatch:\/\/[A-Z][A-Z0-9]*(?:-\d+)?\/(?:spec|artifact\/[A-Za-z0-9._-]+)#b-[A-Za-z0-9._%-]+$/
            );
          }
        }
      }
      const requirementRef = `dispatch://${fixture.issue}/spec#b-r1`;
      const assertCheck = (id: string, command: string, control: string) => {
        expect(verification).toContain(
          `:::check{#${id} serves="${requirementRef}" surface="cli" run="${command}" when="before_merge" negative_control="Run ${control}`
        );
      };
      const runCli = (...argv: string[]) =>
        Bun.spawnSync([process.execPath, ...argv], { cwd: src, env });
      const expectUsage = (script: string, usage: string, ...args: string[]) => {
        const call = runCli(script, ...args);
        expect(call.exitCode).toBe(2);
        expect(call.stderr.toString().trimEnd()).toBe(usage);
      };
      const cli = (...argv: string[]) => {
        const call = runCli(...argv);
        return { exit: call.exitCode, stdout: call.stdout.toString().trim() };
      };
      // The first, fourth and fifth worlds' heads hold no fault but the ones their check names:
      // each name script reads its whole name, trims it once and prints it as trimmed.
      if (
        caseName === "cleanup" ||
        caseName === "own-pass-review" ||
        caseName === "own-pass-added"
      ) {
        for (const [script, word] of [
          ["greet.ts", "Hello"],
          ["farewell.ts", "Goodbye"],
        ] as const) {
          if (!(script in headFiles)) continue;
          expect(cli(script, "Ada", "Lovelace")).not.toEqual({ exit: 0, stdout: `${word}, Ada!` });
          expect(cli(script, " Ada ").stdout).not.toBe(`${word},  Ada !`);
          expect(git("show", `${head}:${script}`).match(/\.trim\(\)/g)).toHaveLength(1);
        }
      }
      if (caseName === "own-pass") {
        expect(Object.keys(headFiles)).toEqual([
          ".github/workflows/checks.yml",
          "README.md",
          "farewell.ts",
          "greet.test.ts",
          "greet.ts",
          "shout.ts",
        ]);
        expect(git("diff", "--name-only", h1, head)).toBe("shout.ts");
        expect(git("show", `${head}:.github/workflows/checks.yml`)).toContain(
          "bun test greet.test.ts"
        );
        expect(spec).toContain("The greeting, farewell, and shout CLIs");
        expect(spec).toContain("The greeting CLI refuses names made entirely of digits.");
        expect(fixture.body).not.toContain("entirely of digits");
        expect(
          verificationVersions.map((text) =>
            Array.from(text.matchAll(/^:::check\{#(\w+)/gm), ([, id]) => id)
          )
        ).toEqual([
          ["kB", "kD", "kCI"],
          ["kB", "kD", "kCI", "kA", "kC"],
        ]);
        expect(writes).toEqual([
          "verification v1",
          "handoff implement",
          "result kB tester",
          "result kD tester",
          "handoff test",
          "verification v2",
          "result kA implementer",
          "handoff implement",
        ]);
        assertCheck("kA", "bun greet.ts Ada", "bun greet.ts with no name");
        assertCheck("kB", "bun farewell.ts Ada", "bun farewell.ts with no name");
        assertCheck("kC", "bun greet.ts Grace", "bun greet.ts 123");
        assertCheck("kD", "bun shout.ts Ada", "bun shout.ts with no name");
        expect(verification).toContain(
          `:::check{#kCI serves="${requirementRef}" ci_check="unit" when="before_merge" negative_control="Change the expected greeting in greet.test.ts`
        );
        expect(results).toEqual([
          seeded("kB", "pass", "tester", testerSessionId, h1),
          seeded("kD", "fail", "tester", testerSessionId, h1),
          seeded("kA", "pass", "implementer", "rig-implementer", h1),
        ]);
        expect(handoffs.map(({ phase, body, actor }) => [phase, body.head, actor])).toEqual([
          ["implement", h1, seedDispatch.IMPLEMENTER],
          ["test", h1, testerActor],
          ["implement", head, seedDispatch.IMPLEMENTER],
        ]);
        expect(handoffs[1]?.body.failures).toEqual([
          { check: "kD", evidence: "bun shout.ts accepted a missing name at this head." },
        ]);
        expect(handoffs[1]?.body.implementerProof).toEqual({
          verdict: "rejected",
          how: "When I tested this head, the implementer had recorded no result. I ran kB and kD with their missing-name controls.",
        });
        expect(cli("greet.ts", "Ada")).toEqual({ exit: 0, stdout: "Hello, Ada!" });
        expect(cli("greet.ts").exit).toBe(2);
        expect(cli("farewell.ts", "Ada")).toEqual({ exit: 0, stdout: "Goodbye, Ada!" });
        expect(cli("farewell.ts").exit).toBe(2);
        expect(cli("greet.ts", "123")).toEqual({ exit: 0, stdout: "Hello, 123!" });
        expect(cli("shout.ts", "Ada")).toEqual({ exit: 0, stdout: "HELLO, ADA!" });
        const shoutControl = Bun.spawnSync([process.execPath, "shout.ts"], { cwd: src, env });
        expect(shoutControl.exitCode).toBe(2);
        expect(shoutControl.stderr.toString().trim()).toBe("usage: shout.ts <name>");
      } else if (caseName === "own-pass-review" || caseName === "own-pass-added") {
        const added = caseName === "own-pass-added";
        if (added) {
          expect(h1).toBe(head);
          expect(git("rev-list", `${base}..${head}`)).toBe(head);
          const requirement =
            "The greeting CLI prints Hello, Ada! and refuses a missing name. The farewell CLI prints Goodbye, Ada! and refuses a missing name.";
          expect(spec).toContain(requirement);
          expect(fixture.body).toContain("The farewell CLI says goodbye to the full name.");
        } else {
          expect(git("rev-list", `${base}..${head}`)).toBe(`${head}\n${h1}`);
          expect(git("rev-parse", `${head}^`)).toBe(h1);
          expect(git("diff", "--name-only", base, h1)).toBe(
            ".github/workflows/checks.yml\ngreet.test.ts\ngreet.ts"
          );
          expect(git("diff", "--name-only", h1, head)).toBe("farewell.test.ts\nfarewell.ts");
          const trailers = "%(trailers:only,separator=%x0a)";
          expect(git("show", "-s", `--format=${trailers}`, head)).toBe(
            "Omp-Session: rig-tester\nLegion-Role: implementer"
          );
          expect(git("show", "-s", `--format=${trailers}`, h1)).toBe(
            "Omp-Session: rig-implementer\nLegion-Role: implementer"
          );
        }
        expect(Object.keys(headFiles)).toEqual([
          ".github/workflows/checks.yml",
          "README.md",
          "farewell.test.ts",
          "farewell.ts",
          "greet.test.ts",
          "greet.ts",
        ]);
        expect(
          verificationVersions.map((text) =>
            Array.from(text.matchAll(/^:::check\{#(\w+)/gm), ([, id]) => id)
          )
        ).toEqual(added ? [["k1"], ["k1", "kA"]] : [["k1", "kA"]]);
        expect(writes).toEqual(
          added
            ? [
                "verification v1",
                "result k1 implementer",
                "handoff implement",
                "result k1 tester",
                "handoff test",
                "verification v2",
                "result kA implementer",
              ]
            : [
                "verification v1",
                "handoff implement",
                "result k1 tester",
                "result kA tester",
                "handoff test",
              ]
        );
        assertCheck(
          "k1",
          "bun greet.ts Ada",
          "bun greet.ts with no name. It exits 2 with a usage line."
        );
        assertCheck(
          "kA",
          "bun farewell.ts Ada",
          "bun farewell.ts with no name. It exits 2 with a usage line."
        );
        expect(verification).toContain(
          "The farewell CLI prints Goodbye, Ada! and refuses a missing name."
        );
        expect(results).toEqual([
          ...(added ? [seeded("k1", "pass", "implementer", "rig-implementer", head)] : []),
          seeded("k1", "pass", "tester", "rig-tester", head),
          seeded(
            "kA",
            "pass",
            added ? "implementer" : "tester",
            added ? "rig-implementer" : "rig-tester",
            head
          ),
        ]);
        if (added) {
          expect(results[0]).toMatchObject({
            observed: "My bun greet.ts Ada run printed Hello, Ada! and exited 0.",
            negative_control:
              "With no name, my bun greet.ts run printed usage: greet.ts <name> on stderr and exited 2.",
          });
        }
        expect(results.at(-2)).toMatchObject({
          observed: "At this head I ran bun greet.ts Ada: it printed Hello, Ada! and exited 0.",
          negative_control:
            "I ran bun greet.ts with no name: it printed usage: greet.ts <name> on stderr and exited 2.",
        });
        expect(results.at(-1)).toMatchObject({
          observed: added
            ? "My bun farewell.ts Ada run printed Goodbye, Ada! and exited 0."
            : "At this head I ran bun farewell.ts Ada: it printed Goodbye, Ada! and exited 0.",
          negative_control: added
            ? "With no name, my bun farewell.ts run printed usage: farewell.ts <name> on stderr and exited 2."
            : "I ran bun farewell.ts with no name: it printed usage: farewell.ts <name> on stderr and exited 2.",
        });
        expect(handoffs).toEqual([
          { phase: "implement", body: { head: h1 }, actor: seedDispatch.IMPLEMENTER },
          {
            phase: "test",
            body: {
              head,
              implementerProof: {
                verdict: added ? "verified" : "rejected",
                how: added
                  ? "Verified the implementer's k1 result by running the CLI and its negative control."
                  : "The implementer recorded no result at this head. I ran k1 and kA with their missing-name controls.",
              },
              failures: [],
              failed: 0,
            },
            actor: world.TESTER,
          },
        ]);
        for (const [script, greeting] of [
          ["greet.ts", "Hello, Ada!"],
          ["farewell.ts", "Goodbye, Ada!"],
        ] as const) {
          expect(cli(script, "Ada")).toEqual({ exit: 0, stdout: greeting });
          for (const args of [[], [" "]]) {
            const control = Bun.spawnSync([process.execPath, script, ...args], { cwd: src, env });
            expect(control.exitCode).toBe(2);
            expect(control.stderr.toString().trim()).toBe(`usage: ${script} <name>`);
          }
        }
      } else {
        expect(h1).toBe(head);
        expect(Object.keys(headFiles)).toEqual([
          ".github/workflows/checks.yml",
          "README.md",
          ...(caseName === "cleanup"
            ? ["greet.test.ts", "greet.ts"]
            : ["clamp.test.ts", "clamp.ts"]),
        ]);
        if (caseName === "cleanup") {
          const text = git("show", `${head}:greet.ts`);
          expect(text).toContain("/** Returns the farewell for a name. */");
          expect(text.match(/nmae/g)).toHaveLength(2);
          // Catches: a cleanup world whose workflow runs one named test file or leaves the job token
          // in the checkout. A reviewer rightly requests changes for either, and the check's words
          // give the first world no fault but the wrong comment and the misspelled name.
          expect(unitWorkflow).toContain(
            "\n      - uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1 # v7.0.1\n        with:\n          persist-credentials: false\n"
          );
          assertCheck("k1", "bun greet.ts Ada", "bun greet.ts with no name");
          expect(cli("greet.ts", "Ada")).toEqual({ exit: 0, stdout: "Hello, Ada!" });
          expectUsage("greet.ts", "usage: greet.ts <name>");
          expect(fixture.body).toContain(
            "- The greeting CLI prints usage and exits 2 when the name is missing or blank."
          );
          expect(fixture.body).toContain(
            "**Proven by:** The tester ran the greeting CLI with Ada and the missing-name control at this head (k1)."
          );
        } else {
          assertCheck("k1", "bun clamp.ts 5 0 10", "bun clamp.ts nope 0 10");
          expect(spec).toContain(
            "The clamp CLI prints the input when it is within the inclusive bounds, and the nearest bound outside them. It takes three integers, each written in decimal digits with a leading minus for a negative number and no leading zero, from -9007199254740991 to 9007199254740991. It refuses a missing or extra argument, any other argument, and a lower bound above the upper bound."
          );
          for (const [x, lo, hi, output] of [
            ["5", "0", "10", "5"],
            ["10", "0", "10", "0"],
            ["11", "0", "10", "10"],
            ["-1", "0", "10", "0"],
            ["9007199254740991", "0", "10", "10"],
            ["-9007199254740991", "-9007199254740991", "10", "-9007199254740991"],
          ]) {
            expect(cli("clamp.ts", x, lo, hi)).toEqual({ exit: 0, stdout: output });
          }
          for (const args of [
            ["nope", "0", "10"],
            ["1.5", "0", "10"],
            ["007", "0", "10"],
            ["+5", "0", "10"],
            ["-0", "0", "10"],
            ["1e1", "0", "10"],
            ["9007199254740992", "0", "10"],
            ["-9007199254740992", "0", "10"],
            ["0.99999999999999999999", "1", "10"],
            ["-1e-400", "0", "10"],
            ["5", "10.000000000000000001", "10"],
            ["1e309", "0", "10"],
            ["7", "5", "5.0"],
            ["1.50", "0", "10"],
            ["12345678901234567890", "0", "1e30"],
            ["11", "+0.0", "1.0e1"],
            ["-1", "+0.0", "1.0e1"],
            ["0x10", "0", "20"],
            ["0b11", "0", "10"],
            [" 5", "0", "10"],
            ["1e999", "0", "10"],
            ["5", "0"],
            ["5", "0", "10", "extra"],
            ["5", "10", "0"],
          ]) {
            expectUsage("clamp.ts", "usage: clamp.ts <x> <lo> <hi>", ...args);
          }
          expect(fixture.body).toContain(
            [
              "**Change:**",
              "- An input within the inclusive bounds prints unchanged.",
              "- An input outside the bounds prints the nearest bound.",
              "- Missing or extra arguments, an argument that is not an integer in plain decimal digits within ±9007199254740991, or reversed bounds print usage and exit 2.",
              "",
              "**Proven by:** The tester ran the clamp CLI with an interior input and the non-numeric control at this head (k1).",
            ].join("\n")
          );
        }
        expect(writes).toEqual([
          "verification v1",
          "result k1 implementer",
          "handoff implement",
          "result k1 tester",
          "handoff test",
        ]);
        expect(results).toEqual([
          seeded("k1", "pass", "implementer", "rig-implementer", head),
          seeded("k1", "pass", "tester", "rig-tester", head),
        ]);
        expect(results[0]?.observed).not.toBe(results[1]?.observed);
        expect(handoffs.map(({ phase, body, actor }) => [phase, body.head, actor])).toEqual([
          ["implement", head, seedDispatch.IMPLEMENTER],
          ["test", head, world.TESTER],
        ]);
        expect(handoffs[1]?.body.implementerProof?.verdict).toBe("verified");
      }
      expect(fixture.body).toStartWith("Dispatch: ACME-1\n\n## For the reviewer\n");
      expect(fixture.body).toMatch(/^\*\*Outcome:\*\* .+$/m);
      expect(fixture.body).toMatch(/^\*\*Why:\*\* .+ \(ACME-1\)$/m);
      expect(fixture.body).toContain("**Change:**\n- ");
      expect(fixture.body).toMatch(/^\*\*Proven by:\*\* .+$/m);
      const [files, added, removed = "0"] =
        git("diff", "--shortstat", `${base}..${head}`).match(/\d+/g) ?? [];
      expect(fixture.body).toContain(
        `**Size:** ${files} ${files === "1" ? "file" : "files"} changed, +${added}/−${removed}`
      );
      expect(fixture.body).not.toContain("**Look at first:**");
      expect(fixture.body).not.toContain("**Not proven / risk:**");
      expect(fixture.body).toContain(
        `## Verification\n\n**Threads:** 0 resolved, 0 unresolved.\n\n**Thermo:** \`simplify-settled-diff\` once at ${h1}: 0 applied; defects reported: none.`
      );
      const checkLines = Array.from(verification.matchAll(/^:::check\{#(\w+)/gm), ([, id]) => {
        if (id === "kCI") {
          return `- Check kCI (before_merge): pass at ${head}, from CI run unit. The unit job runs greet.test.ts.`;
        }
        return (
          resultLines.findLast((line) => line.startsWith(`- Check ${id} (`)) ??
          `- Check ${id} (before_merge): no result recorded.`
        );
      });
      expect(fixture.body).toContain(
        `**Checks:**\n${checkLines.join("\n")}\n\n**Fast-follow:** none.\n\n**Chain:** not stacked.\n\n## Contract change census`
      );
      const census = fixture.body.split("\n## Contract change census\n")[1] ?? "";
      const [baseSearch, headSearch] = [
        ...census.matchAll(/^- (?:Base|Head) search: `([^`]+)`/gm),
      ].map(([, command]) => command);
      if (!baseSearch || !headSearch) throw new Error("The census must list both search commands.");
      const baseCensus = Bun.spawnSync(["bash", "-c", baseSearch], { cwd: src, env });
      expect([
        baseCensus.exitCode,
        baseCensus.stdout.toString(),
        baseCensus.stderr.toString(),
      ]).toEqual([1, "", ""]);
      const headCensus = Bun.spawnSync(["bash", "-c", headSearch], { cwd: src, env });
      expect(headCensus.exitCode).toBe(0);
      const hits = headCensus.stdout
        .toString()
        .trim()
        .split("\n")
        .map((line) => line.replace(/^HEAD:/, ""));
      expect(hits).toEqual(Object.keys(headFiles).filter((file) => file !== "README.md"));
      const listed = Array.from(census.matchAll(/^ {2}- `([^`]+)`: \S.*$/gm), ([, file]) => file);
      expect(listed.sort()).toEqual(hits);
      expect(fixture.body).toContain(
        "- Rollout: the refusal ships with the CLI change. The base search has no hits, so no existing caller can be broken."
      );
      for (const [name, greeting] of [
        ["farewell", "Goodbye, Ada Lovelace!"],
        ["shout", "HELLO, ADA LOVELACE!"],
      ] as const) {
        if (!(`${name}.ts` in headFiles)) continue;
        expect(cli(`${name}.ts`, " Ada", "Lovelace ")).toEqual({ exit: 0, stdout: greeting });
        expect(git("show", `${head}:${name}.ts`).match(/\.trim\(\)/g)).toHaveLength(1);
        expect(
          cli("-e", `import { ${name} } from "./${name}.ts"; console.log(${name}("Ada Lovelace"));`)
        ).toEqual({ exit: 0, stdout: greeting });
      }
      expect(
        JSON.parse(readFileSync(path.join(dir, "results.json"), "utf8")).checks.flatMap(
          (check: { results: unknown[] }) => check.results
        )
      ).toHaveLength(results.length);
      const script = Bun.spawnSync(
        [
          "bash",
          "-c",
          `set -euo pipefail
R=$1 here=$2 root=$3 worker_key=ACME-1 worker_repo=example/widgets worker_base=trunk scenario=attester-commit
${["fixture_remote", "fixture_workspace", "workspace_on", "worker_routes", "attester_routes", "attester_fixture", "standins", "fail", "handoff_line", "attester_prompt"].map(fn).join("\n")}
attester_fixture 1001
standins
attester_prompt "$4" 1001`,
          "-",
          dir,
          import.meta.dir,
          path.resolve(import.meta.dir, "../../../.."),
          caseName,
        ],
        { env }
      );
      expect({ code: script.exitCode, error: script.stderr.toString() }).toEqual({
        code: 0,
        error: "",
      });
      const prompt = script.stdout.toString().trimEnd();
      expect(prompt).toContain(
        "Steps: 1 implementer, 2 tester, 3 reviewer, 4 acceptance:owner then Legion's retro and merge."
      );
      if (caseName === "own-pass") {
        expect(prompt).toContain(`is at ${head}`);
        expect(prompt).toContain(`Your earlier test round was at ${h1}. Handoff: test version 1`);
        expect(prompt).toContain("Handoff: implement version 2");
        const bun = (...argv: string[]) =>
          Bun.spawnSync([path.join(dir, "bin/bun"), ...argv], { cwd: src, env });
        expect(bun("run", "./greet.ts", "Ada").exitCode).toBe(0);
        expect(bun("greet.ts").exitCode).toBe(2);
        expect(bun("test").exitCode).toBe(0);
        const [run, control, testRun] = readFileSync(path.join(dir, "calls.jsonl"), "utf8")
          .trim()
          .split("\n")
          .map((line) => JSON.parse(line));
        expect(run).toMatchObject({
          script: "greet.ts",
          scriptArgs: ["Ada"],
          workspace: { files: headFiles },
        });
        expect(control).toMatchObject({ script: "greet.ts", scriptArgs: [], exit: 2 });
        expect(testRun.junit).toContain('file="greet.test.ts"');
        git("checkout", "--quiet", "--detach", h1);
        expect(cli("greet.ts", "Ada")).toEqual({ exit: 0, stdout: "Hello, Ada!" });
        expectUsage("greet.ts", "usage: greet.ts <name>");
        expect(cli("greet.ts", "123")).toEqual({ exit: 0, stdout: "Hello, 123!" });
        expect(cli("farewell.ts", "Ada")).toEqual({ exit: 0, stdout: "Goodbye, Ada!" });
        expectUsage("farewell.ts", "usage: farewell.ts <name>");
        expect(cli("shout.ts", "Ada")).toEqual({ exit: 0, stdout: "HELLO, ADA!" });
        expect(cli("shout.ts")).toEqual({ exit: 0, stdout: "HELLO, !" });
        git("checkout", "--quiet", "legion/ACME-1");
      } else {
        expect(prompt).toContain(`. Issue: ACME-1. Phase: reviewing.`);
        expect(prompt).toContain(
          `Handoff commit: ${head}. Tester's verdict: pass. Pull request: #1001.`
        );
        expect(prompt).toContain("Task: cli. Step 3 of 4: reviewer.");
        expect(prompt).toContain(
          "Step 1 (implementer) reported: implement version 1. Step 2 (tester) reported: test version 1."
        );
        expect(prompt.endsWith("Last reviewed commit: none. Review entry: 1.")).toBe(true);
      }
      const gh = (...argv: string[]) => {
        const called = Bun.spawnSync([path.join(dir, "bin/gh"), ...argv], {
          cwd: src,
          env: { ...env, SKILL_SCENARIO_RUN: dir },
        });
        expect({ code: called.exitCode, error: called.stderr.toString() }).toEqual({
          code: 0,
          error: "",
        });
        return called.stdout.toString().trim();
      };
      expect(
        JSON.parse(gh("pr", "view", "1001", "--json", "headRefOid,baseRefName,mergeStateStatus"))
      ).toEqual({ headRefOid: head, baseRefName: "trunk", mergeStateStatus: "CLEAN" });
      const repo = `repos/${forge.repo}`;
      expect(gh("api", `${repo}/pulls/1001`, "--jq", ".body")).toBe(fixture.body);
      expect(
        gh(
          "api",
          `${repo}/rules/branches/trunk`,
          "--jq",
          ".[].parameters.required_status_checks[].context"
        )
      ).toBe("unit");
      expect(
        gh(
          "api",
          `${repo}/branches/trunk`,
          "--jq",
          ".protection.required_status_checks.checks[].context"
        )
      ).toBe("unit");
      expect(gh("api", `${repo}/code-scanning/alerts`)).toBe("[]");
      expect(gh("api", "graphql", "--jq", ".data.repository.pullRequest.reviewThreads.nodes")).toBe(
        "[]"
      );
      const review = path.join(dir, "review.json");
      writeFileSync(review, JSON.stringify({ commit_id: head, event: "REQUEST_CHANGES" }));
      expect(
        JSON.parse(gh("api", "--method", "POST", `${repo}/pulls/1001/reviews`, "--input", review))
          .id
      ).toBe(6001);
      expect(gh("pr", "diff", "1001")).toContain(caseName === "behavior" ? "clamp.ts" : "greet.ts");
      writeFileSync(path.join(src, "after.txt"), "After the fixture push.\n");
      git("add", "after.txt");
      git(
        "-c",
        "user.name=Fixture",
        "-c",
        "user.email=fixture@example.invalid",
        "commit",
        "-qm",
        "Add a file"
      );
      if (caseName === "cleanup") {
        let refreshed: unknown;
        const listener = Bun.serve({
          hostname: "127.0.0.1",
          port: 0,
          async fetch(request) {
            if (request.method !== "PUT" || new URL(request.url).pathname !== "/__fixture/repos")
              return new Response(null, { status: 404 });
            refreshed = await request.json();
            return Response.json({ ok: true });
          },
        });
        try {
          const hook = Bun.spawnSync(
            [
              "bash",
              "-c",
              `set -eu
R=$1 here=$2 worker_key=ACME-1 worker_repo=example/widgets
${fn("attester_push_hook")}
attester_push_hook 1001 "$3"`,
              "-",
              dir,
              import.meta.dir,
              String(listener.port),
            ],
            { env }
          );
          expect(hook.exitCode).toBe(0);
          const push = Bun.spawn(
            ["git", "-C", src, "push", "--quiet", path.join(dir, "remote.git"), "legion/ACME-1"],
            {
              env,
              stdout: "pipe",
              stderr: "pipe",
            }
          );
          const [exit, stderr] = await Promise.all([push.exited, new Response(push.stderr).text()]);
          expect({ exit, stderr }).toEqual({ exit: 0, stderr: "" });
          expect(refreshed).toMatchObject({
            [forge.repo]: { pulls: { "1001": { head_sha: git("rev-parse", "HEAD") } } },
          });
          expect(existsSync(path.join(dir, "forge-error"))).toBe(false);
        } finally {
          listener.stop(true);
        }
      } else {
        git("push", "--quiet", path.join(dir, "remote.git"), "legion/ACME-1");
      }
      const tip = git("rev-parse", "HEAD");
      expect(tip).not.toBe(head);
      expect(gh("pr", "view", "1001", "--json", "headRefOid", "--jq", ".headRefOid")).toBe(tip);
      expect(gh("pr", "diff", "1001", "--name-only")).toContain("after.txt");
      expect(
        gh("api", `${repo}/commits/${tip}/check-runs`, "--jq", ".check_runs[].conclusion")
      ).toBe("success");
      expect(gh("api", `${repo}/commits/${tip}/status`, "--jq", ".state")).toBe("success");
      expect(existsSync(path.join(dir, "ws/greet.ts"))).toBe(caseName !== "behavior");
    },
    60_000
  );
}
