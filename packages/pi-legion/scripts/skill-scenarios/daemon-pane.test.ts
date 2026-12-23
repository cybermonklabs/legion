import { beforeAll, expect, test } from "bun:test";
import { mkdirSync, readFileSync, statSync, writeFileSync } from "node:fs";
import path from "node:path";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { skipWithout } from "@legion/test-fixtures/host-tools";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import {
  composeRolePrompt,
  DAEMON_MODULE,
  goInDaemonModule,
  KEY_TABLE,
  keyTableWithout,
  PROGRAM_TEST,
  RIG_GH_TOKEN,
  runDaemonPane,
  workerPane,
} from "./daemon-pane";
import { RIG_OWNER, RIG_WORLD, worldIssueKey } from "./rig-world";

const skip = skipWithout("go");

const rig = temporaryDirectory("skill-scenarios-pane");

const home = path.join(rig, "caller-home");

const launcherBin = path.join(rig, "state", "bin");
const outerBin = path.join(rig, "outer-bin");
const scriptBin = path.join(rig, "script-bin");
beforeAll(() => {
  mkdirSync(launcherBin, { recursive: true });
  writeFileSync(path.join(launcherBin, "gh"), '#!/bin/sh\nexec legion gh "$@"\n', { mode: 0o700 });
  mkdirSync(outerBin);
  writeFileSync(path.join(outerBin, "gh"), "\x7fELF\x02\x01\x01\x00", { mode: 0o700 });
  mkdirSync(scriptBin);
  writeFileSync(path.join(scriptBin, "gh"), "#!/bin/sh\nexit 0\n", { mode: 0o700 });
});
const ANTHROPIC_KEY = fixtureSecret("anthro");
const GEMINI_KEY = fixtureSecret("gemini");
const OPENAI_KEY = fixtureSecret("openai");
const inherited = {
  HOME: home,
  LANG: "C.UTF-8",
  XDG_CONFIG_HOME: path.join(home, ".config"),
  ANTHROPIC_API_KEY: ANTHROPIC_KEY,
  GEMINI_API_KEY: GEMINI_KEY,
  OPENAI_API_KEY: OPENAI_KEY,
  LEGION_GRANT: "outer-grant",
  DISPATCH_TOKEN: fixtureSecret("dsp"),
  GH_TOKEN: fixtureSecret("gh"),
  GH_CONFIG_DIR: "/outer/gh",
  LEGION_GH_PATH: "/outer/gh-binary",
  PATH: `${launcherBin}:${outerBin}:/usr/bin`,
  OMP_SESSION_EXCLUSIVE: "1",
};

const DAEMON_PANE_GUARD_MS = 1_215_000;

// If this test fails because it is brittle, delete it.
test.skipIf(skip)(
  "the phase command gives a merger merging with no handoff word",
  () => {
    expect(runDaemonPane(DAEMON_MODULE, ["phase", "merger"])).toBe("merging\n\n");
  },
  DAEMON_PANE_GUARD_MS
);

// If this test fails because it is brittle, delete it.
test.skipIf(skip)(
  "the phase command gives an architect admitted with no handoff word",
  () => {
    expect(runDaemonPane(DAEMON_MODULE, ["phase", "architect"])).toBe("admitted\n\n");
  },
  DAEMON_PANE_GUARD_MS
);

test.skipIf(skip)(
  "gives the pane the daemon's own environment less what Legion owns, the claim's gh files and no grant file",
  async () => {
    const workerEnv = (
      await workerPane(
        { rig, port: 13399, profile: "rig-profile" },
        inherited,
        { project: "skillsrig", issue: worldIssueKey(1), role: "tester" },
        { daemonModule: DAEMON_MODULE }
      )
    ).env;

    expect(workerEnv).not.toHaveProperty("ANTHROPIC_API_KEY");
    expect(workerEnv).not.toHaveProperty("GEMINI_API_KEY");
    expect(workerEnv).not.toHaveProperty("OPENAI_API_KEY");
    expect(workerEnv).not.toHaveProperty("LEGION_GRANT");
    expect(workerEnv).not.toHaveProperty("DISPATCH_TOKEN");
    expect(workerEnv).not.toHaveProperty("LEGION_GRANT_FILE");
    expect(workerEnv).not.toHaveProperty("LEGION_GIT_PATH");
    expect(workerEnv).not.toHaveProperty("LEGION_JJ_PATH");
    expect(workerEnv).not.toHaveProperty("OMP_SESSION_EXCLUSIVE");
    const ghRoot = `${rig}/state/secrets/legion-skillsrig-${worldIssueKey(1).toLowerCase()}-tester-gh`;
    const ghConfigDir = `${ghRoot}/${RIG_OWNER}`;
    expect(workerEnv).toMatchObject({
      LANG: "C.UTF-8",
      XDG_CONFIG_HOME: path.join(home, ".config"),
      HOME: home,
      PATH: `${launcherBin}:${outerBin}:/usr/bin`,
      GH_CONFIG_DIR: ghConfigDir,
      LEGION_GH_OWNERS_DIR: ghRoot,
      LEGION_GH_PATH: path.join(outerBin, "gh"),
      GH_TOKEN: "",
      GITHUB_TOKEN: "",
      GH_HOST: "",
      LEGION_ISSUE: worldIssueKey(1),
      LEGION_ROLE: "tester",
    });
    expect(statSync(ghRoot).mode & 0o777).toBe(0o700);
    expect(statSync(ghConfigDir).mode & 0o777).toBe(0o700);
    expect(statSync(path.join(ghConfigDir, "hosts.yml")).mode & 0o777).toBe(0o600);
    expect(readFileSync(path.join(ghConfigDir, "hosts.yml"), "utf8")).toContain(
      `oauth_token: ${RIG_GH_TOKEN}`
    );
    expect(readFileSync(path.join(ghConfigDir, "config.yml"), "utf8")).toBe('version: "1"\n');
  },
  DAEMON_PANE_GUARD_MS
);

test.skipIf(skip)(
  "names the listener and NATS servers the profile's envoy.json writes",
  async () => {
    const agent = path.join(home, ".omp", "profiles", "rig-envoy-profile", "agent");
    mkdirSync(agent, { recursive: true });
    writeFileSync(
      path.join(agent, "envoy.json"),
      JSON.stringify({
        envoy: {
          enabled: true,
          url: "http://rig-listener.internal.example:9020",
          natsUrls: ["nats://rig-nats.internal.example:4222"],
        },
      })
    );
    const workerEnv = (
      await workerPane(
        { rig, port: 13399, profile: "rig-envoy-profile" },
        inherited,
        { project: "skillsrig", issue: worldIssueKey(1), role: "tester" },
        { daemonModule: DAEMON_MODULE }
      )
    ).env;

    expect(workerEnv).toMatchObject({
      OMP_PROFILE: "rig-envoy-profile",
      PI_CODING_AGENT_DIR: agent,
      ENVOY_URL: "http://rig-listener.internal.example:9020",
      ENVOY_NATS_URL: "nats://rig-nats.internal.example:4222",
    });
  },
  DAEMON_PANE_GUARD_MS
);

test.skipIf(skip)(
  "refuses a profile envoy.json whose NATS seed Envoy refuses",
  async () => {
    const agent = path.join(home, ".omp", "profiles", "rig-seed-profile", "agent");
    mkdirSync(agent, { recursive: true });
    const file = path.join(agent, "envoy.json");
    writeFileSync(
      file,
      JSON.stringify({
        envoy: {
          url: "http://rig-listener.internal.example:9020",
          natsUrls: ["nats://rig-nats.internal.example:4222"],
          natsSeed: "rig-seed-placeholder",
        },
      })
    );

    await expect(
      workerPane(
        { rig, port: 13399, profile: "rig-seed-profile" },
        { ...inherited, ENVOY_NATS_URL: "nats://other-nats.internal.example:4222" },
        { project: "skillsrig", issue: worldIssueKey(1), role: "tester" },
        { daemonModule: DAEMON_MODULE }
      )
    ).rejects.toThrow(
      `envoy: ENVOY_NATS_URL names other servers than ${file}'s envoy.natsUrls; set NATS_NKEY_SEED_FILE for them`
    );
  },
  DAEMON_PANE_GUARD_MS
);

test.skipIf(skip)(
  "refuses a profile envoy.json whose Envoy has no NATS server",
  async () => {
    const agent = path.join(home, ".omp", "profiles", "rig-no-nats-profile", "agent");
    mkdirSync(agent, { recursive: true });
    writeFileSync(
      path.join(agent, "envoy.json"),
      JSON.stringify({ envoy: { url: "http://rig-listener.internal.example:9020" } })
    );

    await expect(
      workerPane(
        { rig, port: 13399, profile: "rig-no-nats-profile" },
        inherited,
        { project: "skillsrig", issue: worldIssueKey(1), role: "tester" },
        { daemonModule: DAEMON_MODULE }
      )
    ).rejects.toThrow("envoy: Envoy has no NATS server (envoy.natsUrls, ENVOY_NATS_URL)");
  },
  DAEMON_PANE_GUARD_MS
);

test.skipIf(skip)(
  "refuses a script as the first gh on PATH past the launcher directory and takes the gh the rig names",
  async () => {
    const claim = { project: "skillsrig", issue: worldIssueKey(1), role: "tester" } as const;
    const launch = { rig, port: 13399, profile: "rig-profile" };
    const shimmed = { ...inherited, PATH: `${launcherBin}:${scriptBin}:${outerBin}:/usr/bin` };
    await expect(
      workerPane(launch, shimmed, claim, { daemonModule: DAEMON_MODULE })
    ).rejects.toThrow(
      `the first gh on the daemon's PATH past its launcher directory, ${path.join(scriptBin, "gh")}, is a script`
    );
    const named = (
      await workerPane(launch, shimmed, claim, {
        daemonModule: DAEMON_MODULE,
        ghPath: path.join(scriptBin, "gh"),
      })
    ).env;
    expect(named.LEGION_GH_PATH).toBe(path.join(scriptBin, "gh"));
  },
  DAEMON_PANE_GUARD_MS
);

// If this test fails because it is brittle, delete it.
test.skipIf(skip)(
  "gives architects the plan roles, models and production check, with the design gate only at the root",
  () => {
    const roles = String.raw`Legion's built-in step roles and their types: planner \(planning\), implementer \(implementation\), tester \(testing\), reviewer \(review\), acceptance \(review\); and a file \.legion/roles/<role>\.md of the issue's repository defines a role of its own\.`;
    const models = String.raw`This deployment lists no model, so a role of your plan names none and starts on the default model\.`;
    const root = composeRolePrompt(DAEMON_MODULE, "architect", true);
    expect(root).toMatch(
      new RegExp(
        String.raw`\n\nLegion addressing: your role topic is [^\n]* ${roles} ${models} Design gate steps: [^\n]+\. Production check: tester\.$`
      )
    );

    const child = composeRolePrompt(DAEMON_MODULE, "architect", false);
    const childAddressing = child.slice(child.lastIndexOf("\n\nLegion addressing: "));
    expect(childAddressing).toMatch(
      new RegExp(String.raw`${roles} ${models} Production check: tester\.$`)
    );
    expect(childAddressing).not.toContain("Design gate steps: ");

    const reviewer = composeRolePrompt(DAEMON_MODULE, "reviewer", false);
    expect(reviewer).toMatch(
      /\n\nLegion addressing: your role topic is `[^`]*-reviewer`;[^\n]*\.$/
    );
    const reviewerAddressing = reviewer.slice(reviewer.lastIndexOf("\n\nLegion addressing: "));
    for (const text of [
      "Legion's built-in step roles",
      "This deployment lists no model",
      "Design gate steps: ",
      "Production check: ",
    ]) {
      expect(reviewerAddressing).not.toContain(text);
    }
    const repository = `Your issue's repository is ${RIG_WORLD.repository} (default branch ${RIG_WORLD.defaultBranch}); `;
    for (const prompt of [root, child, reviewer]) expect(prompt).toContain(repository);
  },
  DAEMON_PANE_GUARD_MS
);

// If this test fails because it is brittle, delete it.
test.skipIf(skip)(
  "holds the rig's restatements of the daemon to the daemon's own functions in this checkout",
  () => {
    const names = [
      "TestTheRigsRestatementsAreTheDaemons",
      "TestTheToolRestatesTheDaemonsPlanGuidance",
      "TestTheToolGivesModelsToArchitectsAlone",
      "TestTheToolJoinsAPromptAsTheDaemonDoes",
    ];
    const out = goInDaemonModule(
      DAEMON_MODULE,
      {
        "cmd/daemon-pane/main.go": path.join(import.meta.dir, "daemon-pane.go"),
        "cmd/daemon-pane/main_test.go": PROGRAM_TEST,
      },
      "test",
      ["-test.run", `^(${names.join("|")})$`, "-test.count=1", "-test.v"]
    );
    for (const name of names) expect(out).toMatch(new RegExp(`^--- PASS: ${name} \\(`, "m"));
  },
  600_000
);

// If this test fails because it is brittle, delete it.
test.skipIf(skip)(
  "composes an owner's prompt with a plan guidance file after its addressing, and no other role's",
  () => {
    const guidance = path.join(rig, "plan-guidance.md");
    writeFileSync(guidance, "Plant 7f3a.\n");
    const header = "\n\n# Plan guidance of this deployment (";
    const end = "\n\nPlant 7f3a.";
    for (const root of [true, false]) {
      const plain = composeRolePrompt(DAEMON_MODULE, "architect", root);
      const guided = composeRolePrompt(DAEMON_MODULE, "architect", root, {
        planGuidance: guidance,
      });
      expect(guided.slice(0, plain.length + header.length)).toBe(plain + header);
      expect(guided.slice(-end.length)).toBe(end);
    }
    expect(composeRolePrompt(DAEMON_MODULE, "reviewer", false, { planGuidance: guidance })).toBe(
      composeRolePrompt(DAEMON_MODULE, "reviewer", false)
    );
  },
  600_000
);

test.skipIf(skip)(
  "refuses a plan guidance file of blank lines, as the daemon's boot does",
  () => {
    const blank = path.join(rig, "plan-guidance-blank.md");
    writeFileSync(blank, "\n  \n");
    for (const [role, root] of [
      ["architect", true],
      ["reviewer", false],
    ] as const) {
      expect(() => composeRolePrompt(DAEMON_MODULE, role, root, { planGuidance: blank })).toThrow(
        `daemon-pane prompt: plan guidance file ${blank} is empty`
      );
    }
  },
  600_000
);

test.skipIf(skip)(
  "refuses a plan guidance file in a checkout whose daemon has no plan_guidance key",
  () => {
    const guidance = path.join(rig, "plan-guidance-unkeyed.md");
    writeFileSync(guidance, "Plant 7f3a.\n");
    const without = path.join(rig, "keytable-without-plan-guidance.go");
    writeFileSync(without, keyTableWithout(DAEMON_MODULE, "plan_guidance"));
    expect(readFileSync(without, "utf8")).not.toContain('Name: "plan_guidance"');
    const unkeyed = {
      "cmd/daemon-pane/main.go": path.join(import.meta.dir, "daemon-pane.go"),
      [KEY_TABLE]: without,
    };

    const world = ["prompt", "architect", "root", RIG_WORLD.repository, RIG_WORLD.defaultBranch];
    expect(goInDaemonModule(DAEMON_MODULE, unkeyed, "run", world)).toBe(
      composeRolePrompt(DAEMON_MODULE, "architect", true)
    );
    expect(() =>
      goInDaemonModule(DAEMON_MODULE, unkeyed, "run", [...world, "--plan-guidance", guidance])
    ).toThrow(
      "daemon-pane prompt: this checkout's daemon has no key plan_guidance, so no launch of it carries a plan guidance"
    );
  },
  600_000
);
