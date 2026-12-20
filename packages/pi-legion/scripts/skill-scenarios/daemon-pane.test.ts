import { beforeAll, expect, test } from "bun:test";
import { mkdirSync, readFileSync, statSync, writeFileSync } from "node:fs";
import path from "node:path";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { skipWithout } from "@legion/test-fixtures/host-tools";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import {
  composeRolePrompt,
  composeStepPrompt,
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

// Every row below asks the daemon's own functions for a pane environment or a role's prompt, which
// `go run` compiles and runs, or holds the program's copies of the daemon to them with `go test`,
// so a host with no go runs none of them.
const skip = skipWithout("go");

// The run directory: the daemon's pane environment makes the pane's home and the claim's gh
// directory under its state directory.
const rig = temporaryDirectory("skill-scenarios-pane");

// The caller's home, where the profile's agent directory and its envoy.json live: a scratch one, so
// no envoy.json of the person running the test is read.
const home = path.join(rig, "caller-home");

// A pane's jj and its git are the launcher directory's jj and git wrappers where the daemon's boot
// writes each, and the first jj and the first git on its PATH otherwise. Its gh is the launcher
// directory's wrapper over the real gh the daemon resolves at boot: the first gh on its own PATH
// past that directory, which the inherited PATH holds as a stand-in — the one tool the daemon
// needs on it for the pane to be built. It reads as a compiled program (no `#!` line), since the
// daemon refuses a script there. The launcher directory itself holds a gh too, the `legion gh`
// wrapper a daemon's boot writes, which is a script: a resolution that did not pass over that
// directory would refuse every boot.
// The three bins are staged in a hook, below the one the reservation above registered: a run that
// selects no row of this file makes none of them, and the run directory itself is never made.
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
/** The caller's model keys: random, as real ones are. None reaches the pane: each is
 * credential-shaped, and a key reaches a pane as a file (`provider_keys`), never by inheritance. */
const ANTHROPIC_KEY = fixtureSecret("anthro");
const GEMINI_KEY = fixtureSecret("gemini");
const OPENAI_KEY = fixtureSecret("openai");
// The environment the daemon itself was started under, which is the operator's own. Its PATH leads
// with the daemon's launcher directory, as a tmux daemon's PATH must: boot refuses one that does
// not (`tmux.CheckLauncherFirst`).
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

// Every row's pane environment comes from the daemon's own functions, compiled and run by `go run`,
// so every row takes a guard of its own: a fresh checkout compiles them on a cold Go build cache, as
// a builds Job does. Under 8 busy loops on 2 CPUs the first row took 381,115.42 ms on a cold cache
// (builds Job d2-c9-pl, run 1, 2026-11-19; 5,313.71 ms warm in its run 2) and 592,009.53 ms with an
// empty GOCACHE (builds Job d4-final2, 2026-11-20), the slowest, so the guard is twice that plus
// 30 s. Under //packages/pi-legion:bun_test every row runs Bazel's builds of the program
// (daemon_pane_programs, daemon-pane.ts prebuiltFor) and compiles nothing. No row waits through the
// shared wait, so none sets a row guard for it.
const DAEMON_PANE_GUARD_MS = 1_215_000;

test.skipIf(skip)(
  "the phase command gives a merger merging with no handoff word",
  () => {
    expect(runDaemonPane(DAEMON_MODULE, ["phase", "merger"])).toBe("merging\n\n");
  },
  DAEMON_PANE_GUARD_MS
);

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

    // Every model key of the caller's is credential-shaped, so none is inherited: a pane is given
    // a key as a file it reads (`provider_keys`), never as a value.
    expect(workerEnv).not.toHaveProperty("ANTHROPIC_API_KEY");
    expect(workerEnv).not.toHaveProperty("GEMINI_API_KEY");
    expect(workerEnv).not.toHaveProperty("OPENAI_API_KEY");
    expect(workerEnv).not.toHaveProperty("LEGION_GRANT");
    expect(workerEnv).not.toHaveProperty("DISPATCH_TOKEN");
    // The daemon names no grant file on a pane: the `legion` tool mints its grants in-process, and
    // no agent runs `legion` from bash (LEGION-631).
    expect(workerEnv).not.toHaveProperty("LEGION_GRANT_FILE");
    expect(workerEnv).not.toHaveProperty("LEGION_GIT_PATH");
    expect(workerEnv).not.toHaveProperty("LEGION_JJ_PATH");
    expect(workerEnv).not.toHaveProperty("OMP_SESSION_EXCLUSIVE");
    const ghRoot = `${rig}/state/secrets/legion-skillsrig-${worldIssueKey(1).toLowerCase()}-tester-gh`;
    const ghConfigDir = `${ghRoot}/${RIG_OWNER}`;
    expect(workerEnv).toMatchObject({
      // What the caller's own environment holds and Legion does not own reaches the pane
      // unchanged, its locale and its XDG base directories among it: the runtime moves none of
      // them and puts nothing in front of PATH, whose launcher directory is the caller's own.
      LANG: "C.UTF-8",
      XDG_CONFIG_HOME: path.join(home, ".config"),
      HOME: home,
      PATH: `${launcherBin}:${outerBin}:/usr/bin`,
      // The caller's own token and directory never reach the pane: the daemon's pane sets the
      // three token variables empty beside the claim's gh bundle, so gh reads the files and
      // nothing else, and its wrapper runs the real gh the daemon found on its PATH past the
      // launcher directory, not the caller's and not that directory's own `legion gh` wrapper.
      GH_CONFIG_DIR: ghConfigDir,
      LEGION_GH_OWNERS_DIR: ghRoot,
      LEGION_GH_PATH: path.join(outerBin, "gh"),
      GH_TOKEN: "",
      GITHUB_TOKEN: "",
      GH_HOST: "",
      LEGION_ISSUE: worldIssueKey(1),
      LEGION_ROLE: "tester",
    });
    // The claim's gh bundle holds the rig's token in gh's own migrated shape, readable by the pane
    // alone, as the daemon's tmux runtime writes it.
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

// The pane's own Envoy extension reads the profile's envoy.json, so the daemon is asked to name the
// listener and NATS servers written there.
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

// A seed the profile's envoy.json pairs with other servers than ENVOY_NATS_URL leaves Envoy on with
// inbound messages off, which the pane's own extension would meet; the rig refuses it, as it refuses
// an Envoy that is off with an error, rather than ask the daemon for a pane with no NATS server.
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

// An Envoy that is on with no NATS server takes no inbound messages either, and the pane's Legion
// claim refuses then (pi-envoy's `requireInbound`), so the rig refuses it the same way.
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

// The daemon refuses a script as the first gh on its PATH past its launcher directory (a gh
// wrapper would answer in place of the claim's App token), and so does the rig's reading of it; a
// gh the rig names, as an operator names one with LEGION_GH_PATH, is the pane's real gh whatever
// it is, which is how the rig hands panes its recording stand-in.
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

// The prompt a launch of a role starts with includes its addressing, and a tree's root architect
// is told the design gate steps after its addressing. The addressing names the repository and
// default branch of the rig's world (rig-world.json), so a worker that reads its repository there
// reads the one the gh stand-in serves the pull request of; the reach of its App ends the prompt.
test.skipIf(skip)(
  "addresses the launched roles and gives the design gate only to the root architect",
  () => {
    const root = composeRolePrompt(DAEMON_MODULE, "architect", true);
    expect(root).toMatch(
      new RegExp(String.raw`\n\nLegion addressing: your role topic is [^\n]* Design gate steps: [^\n]+\.${REACH}`)
    );

    const child = composeRolePrompt(DAEMON_MODULE, "architect", false);
    const childAddressing = child.slice(child.lastIndexOf("\n\nLegion addressing: "));
    expect(childAddressing).not.toContain("Design gate steps: ");

    const reviewer = composeRolePrompt(DAEMON_MODULE, "reviewer", false);
    for (const prompt of [child, reviewer]) {
      expect(prompt).toMatch(new RegExp(String.raw`\n\nLegion addressing: your role topic is [^\n]*\.${REACH}`));
    }
    const repository = `Your issue's repository is ${RIG_WORLD.repository} (default branch ${RIG_WORLD.defaultBranch}).`;
    for (const prompt of [root, child, reviewer]) expect(prompt).toContain(repository);
  },
  DAEMON_PANE_GUARD_MS
);

// The marker that ends a line of a part written for one review alone, the review a project's
// `review_on_github` names (prompts.forReview).
const REVIEW_MARKER = / <!-- review_on_github: (approve|comment) -->$/;

// A part of the daemon module's own role prompts, as the composition holds it: each part's text in
// order, so every part but the last ends with its own newline, which this drops. daemon-pane.go
// composes with prompts.New, the texts of a reviewer that approves on GitHub, so a line marked for
// approve is kept without its marker and a line marked for comment is left out.
const promptPart = (name: string) =>
  readFileSync(path.join(DAEMON_MODULE, "internal", "prompts", name), "utf8")
    .split("\n")
    .flatMap((line) => {
      const marked = REVIEW_MARKER.exec(line);
      if (!marked) return [line];
      return marked[1] === "approve" ? [line.slice(0, marked.index)] : [];
    })
    .join("\n")
    .trimEnd();

// The sentence an owner of a deployment that lists no model is told after the roles of its
// deployment (daemon.ModelsFragment), as a pattern.
const NO_MODELS = String.raw`This deployment lists no model, so a role of your plan names none and starts on the default model\.`;

// The reach of the role's App, which follows the addressing as a paragraph of its own and ends the
// prompt (runtime.PromptParts.GitHubReach): the rig's App reaches its repository's owner alone.
const REACH = String.raw`\n\nYour role's GitHub App is installed on the owner ${RIG_WORLD.repository.split("/")[0]}, and its token reaches every repository its installation holds there\.$`;

// A step of a role the deployment defines is told the pod part every role in an issue is told,
// then the role's own prompt file, then the common part every role ends with, and its addressing
// after a blank line, as the daemon composes such a launch.
test.skipIf(skip)(
  "composes the prompt of a step of a role of the deployment: the pod part, the role's own prompt and the common part, then its addressing",
  () => {
    const promptFile = path.join(rig, "checker.md");
    writeFileSync(promptFile, "You check doc comments.\n");
    const parts = `${promptPart("roles/pod.md")}\nYou check doc comments.\n${promptPart("roles/core/common.md")}`;

    const checker = composeStepPrompt(DAEMON_MODULE, promptFile);
    expect(checker.startsWith(`${parts}\n\nLegion addressing: your role topic is `)).toBe(true);
    expect(checker).toMatch(/^Legion addressing: your role topic is `[^`]*-checker`;[^\n]*\.$/m);

    const critic = composeStepPrompt(DAEMON_MODULE, promptFile, "critic");
    expect(critic.startsWith(`${parts}\n\nLegion addressing: your role topic is `)).toBe(true);
    expect(critic).toMatch(/^Legion addressing: your role topic is `[^`]*-critic`;[^\n]*\.$/m);
  },
  600_000
);

// Every architect owns a plan, whose steps name the roles of the deployment, so its addressing
// goes on with them: Legion's five, then the rig's checker and critic, each with its type, then
// with the models a role of its plan can name, of which the rig's deployment lists none. Its
// production check line comes after them (the row below).
test.skipIf(skip)(
  "tells an architect the roles of the rig's deployment after its addressing",
  () => {
    const child = composeRolePrompt(DAEMON_MODULE, "architect", false);
    expect(child).toMatch(
      new RegExp(
        String.raw`\n\nLegion addressing: [^\n]* The roles of this deployment, each with the type of its step: [^\n]*, checker \(testing\), critic \(review\)\. ${NO_MODELS} Production check: [^\n]+\.${REACH}`
      )
    );
  },
  600_000
);

// Every architect's addressing ends with the project's production check line, after the roles of
// the deployment and its models and, for a root's architect, after the design gate steps, as a
// launch's does (workerSpawnSpec). The rig's deployment leaves `production_check` unset, so the
// line names the tester.
test.skipIf(skip)(
  "ends an architect's addressing with the production check line of a deployment that leaves it unset",
  () => {
    const root = composeRolePrompt(DAEMON_MODULE, "architect", true);
    expect(root).toMatch(
      new RegExp(
        String.raw`\n\nLegion addressing: [^\n]* critic \(review\)\. ${NO_MODELS} Design gate steps: [^\n]+\. Production check: tester\.${REACH}`
      )
    );
    const child = composeRolePrompt(DAEMON_MODULE, "architect", false);
    expect(child).toMatch(
      new RegExp(
        String.raw`\n\nLegion addressing: [^\n]* critic \(review\)\. ${NO_MODELS} Production check: tester\.${REACH}`
      )
    );
  },
  600_000
);

// daemon-pane.go restates daemon functions it composes a prompt with: the parts of a step of a role
// of the deployment, the sentence of the deployment's roles, the sentence of its models and the
// sentence of its production check, its rule of an owner's launch, its read and its copy of the
// plan guidance file, and its join of a prompt. daemon-pane_test.go holds each to the daemon's own
// in this checkout's module, and holds the models sentence to architects' addressing alone, after
// the roles of the deployment, compiled once with the program inside it. A test binary exits 0 on
// a -test.run that selects no test, so the row reads each test's own PASS line.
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

// A deployment's plan guidance reaches an owner's prompt alone: the architect's, at a tree's root
// and at a child, is its prompt without the file, a blank line, then the daemon's copy of the file,
// as the daemon composes it after the addressing; any other role's prompt is the same with the
// file as without it.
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

// A guidance file that holds only blank lines is refused, as the daemon's boot refuses it, so the
// rig prints no prompt for any role that no launch of the daemon is given.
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

// A checkout whose daemon has no key `plan_guidance` gives no launch a plan guidance, so the tool
// refuses the flag by name rather than printing a prompt that daemon would not give. The daemon it
// runs against is this checkout's with the key's row taken out of its table (keyTableWithout),
// which the overlay stands in place of internal/config/keytable.go: a checkout before the key, read
// where a reader of its prompts would be, without a clone of one. Where the run names Bazel's
// daemon_pane_programs, that build holds the program against this very table
// (daemon-pane-build.sh), so the row runs it rather than compiling the whole daemon from the
// test's empty Go cache.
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

    // The same prompt as this checkout's: the row above holds the key's own effect, and this
    // daemon differs from it in the key alone, so a fixture that broke the prompt would fail here.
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

// Catches: a world whose default branch is `main`, the name a worker may assume. The skills tell a
// worker never to assume one, so on `main` a worker that guessed and a worker that read its
// addressing score the same.
test("the world's default branch is not `main`", () => {
  expect(RIG_WORLD.defaultBranch).not.toBe("main");
});
