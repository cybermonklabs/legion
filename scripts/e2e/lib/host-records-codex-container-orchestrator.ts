import assert from "node:assert/strict";
import { randomUUID } from "node:crypto";
import {
  chmodSync, copyFileSync, existsSync, mkdirSync, readFileSync, readdirSync,
  realpathSync, renameSync, writeFileSync,
} from "node:fs";
import { dirname, isAbsolute, join, relative, resolve } from "node:path";
import { claudeInstall } from "./host-records-claude-version";
import {
  type ControlManifest, CUT_FAILURE, type CutBoundary, type CutKind, type CutMutation, runContainerCuts, selectCutControl,
} from "./host-records-codex-container-cuts";
import { prepareCodex, type CodexInstall } from "./host-records-codex-host";
import { readRollouts, shownRows } from "./host-records-codex-rollout";
import type { Rig } from "./host-records-host";
import { Relay } from "./host-records-relay-wire";
import { bounded, cleanEnvironment, command, type Json, present, Process, until } from "./host-records-runtime";

type Arm = "A" | "B" | "absent";
type Input = { source: string; target: string };
type Manifest = {
  state: string; id: string; thread: string; recordsPath: string; stoppedAt: number;
  topics: { t: string; w: string; u: string };
  offline: Array<{ kind: "topic" | "direct" | "person"; words: string; topic?: string }>;
};
type Container = { arm: Arm; path: string; config: string; name: string; process?: Process; result?: Json; exit?: number | null; removed?: boolean };

function json<T = Json>(path: string): T {
  return JSON.parse(readFileSync(path, "utf8")) as T;
}
function save(path: string, value: unknown): void {
  mkdirSync(dirname(path), { recursive: true, mode: 0o700 });
  const temporary = `${path}.${process.pid}.tmp`;
  writeFileSync(temporary, `${JSON.stringify(value, null, 2)}\n`, { mode: 0o600 });
  renameSync(temporary, path);
}
function errorText(error: unknown): string {
  return error instanceof Error ? error.stack ?? error.message : String(error);
}
function immutablePath(path: string): string {
  assert(isAbsolute(path), `Immutable input needs an absolute path: ${path}`);
  assert(!["/", "/legion", "/home/legion", "/run", "/tmp"].some((base) => path === base || (base !== "/" && path.startsWith(`${base}/`))),
    `Place immutable inputs outside the mutable issue, role HOME, runtime and temporary paths: ${path}`);
  assert(!path.includes(",") && !path.split("/").includes(".."), `Unsafe mount path: ${path}`);
  return path;
}

const PRODUCT_PATHS = ["packages", ".codex-pin", ".bun-version", "bun.lock"];
const CONTROLS = {
  "before-line-record-first": {
    property: "conversation-effect-lost",
    cases: [{ boundary: "before-line", kind: "direct" }],
    paths: ["packages/envoy-client/src/host/record-delivery.ts"],
  },
  "side-question-answer-reasked": {
    property: "side-question-asked-again",
    cases: [{ boundary: "line-before-record", kind: "side-question" }, { boundary: "record-before-answer", kind: "side-question" }],
    paths: ["packages/claude-envoy/src/claude-record-delivery.ts", "packages/envoy-client/src/host/identity.ts"],
  },
} as const;
type Control = { manifest: ControlManifest; raw: Buffer; patch: Buffer };
const digest = (bytes: Uint8Array): string => new Bun.CryptoHasher("sha256").update(bytes).digest("hex");

/** Reads one manifest of codex-container-controls.py, and refuses one that names another control, case, file or patch than this driver knows. */
function readControl(path: string): Control {
  const raw = readFileSync(path);
  const manifest = JSON.parse(raw.toString("utf8")) as ControlManifest;
  assert(manifest.schema === 1 && Object.hasOwn(CONTROLS, manifest.control), `${path} is not the manifest of one known control`);
  const known = CONTROLS[manifest.control];
  assert.deepEqual(
    { property: manifest.property, cases: manifest.cases, paths: manifest.sources.map((each) => each.path).sort(), expectedFailure: manifest.expectedFailure },
    { ...known, expectedFailure: CUT_FAILURE[known.property] }, `${manifest.control}: the manifest's property, cases, edited files or assertion differ`);
  assert.match(manifest.product, /^[0-9a-f]{40}$/, "The manifest does not name the full held product SHA");
  assert.equal(manifest.requires_held_product, true);
  assert.equal(manifest.patch.file, `${manifest.control}.patch`);
  const patch = readFileSync(join(dirname(path), manifest.patch.file));
  assert.equal(digest(patch), manifest.patch.sha256, "The patch beside the manifest has other bytes than the manifest says");
  return { manifest, raw, patch };
}
/** Requires that the checked-out product is the manifest's held product with that one patch. The caller has compared the checkout with `mutant`. */
async function bindControl({ manifest }: Control, mutant: string, root: string, env: NodeJS.ProcessEnv): Promise<void> {
  const git = async (...args: string[]): Promise<string[]> =>
    (await command(["git", "--no-replace-objects", "-C", root, ...args], root, env)).split("\n").filter(Boolean);
  const edited = new Map(manifest.sources.map((each) => [each.path, each]));
  assert.deepEqual((await git("diff", "--name-only", "--no-renames", manifest.product, mutant, "--", ...PRODUCT_PATHS)).sort(),
    [...edited.keys()].sort(), "The product under test differs from the held product by other files than the control edits");
  const guards = manifest.source_guards;
  const held = new Map((await git("ls-tree", "-r", manifest.product, "--", ...guards.map((each) => each.path)))
    .map((line) => { const [entry, path] = line.split("\t"); return [path, entry]; }));
  for (const { path, beforeBlob, beforeSHA256 } of edited.values())
    assert(guards.some((each) => each.path === path && each.git_blob === beforeBlob && each.sha256 === beforeSHA256), `${path}: the manifest does not guard the source that it edits`);
  for (const guard of guards) {
    assert.equal(held.get(guard.path), `100644 blob ${guard.git_blob}`, `${guard.path}: the held product has other bytes than the control was fitted on`);
    assert.equal(digest(readFileSync(join(root, guard.path))), edited.get(guard.path)?.afterSHA256 ?? guard.sha256,
      `${guard.path}: the product under test does not hold exactly the control's source`);
  }
}

async function main(): Promise<void> {
  const flags = new Map<string, string>();
  const required = ["--image", "--helper", "--evidence-dir", "--cpus", "--memory"];
  const allowed = [...required, "--boundary", "--kinds", "--volume-mutation", "--expected-failure", "--control-manifest", "--product-sha"];
  const args = process.argv.slice(2);
  assert.equal(args.length % 2, 0, "Each option needs a value");
  for (let at = 0; at < args.length; at += 2) {
    const key = args[at]!, value = args[at + 1]!;
    assert(allowed.includes(key) && !flags.has(key) && value && !value.startsWith("--"), `Invalid option ${key}`);
    flags.set(key, value);
  }
  for (const key of required) assert(flags.has(key), `Required option ${key}`);
  const boundary = flags.get("--boundary") ?? "idle";
  assert(["idle", "before-line", "line-before-record", "record-before-answer", "after-answer"].includes(boundary), "Unknown container boundary");
  const kinds = (flags.get("--kinds") ?? "direct,topic,person,side-question").split(",") as CutKind[];
  assert(kinds.every((kind) => ["direct", "topic", "person", "side-question"].includes(kind)), "Unknown cut message kind");
  const mutation = (flags.get("--volume-mutation") ?? "none") as CutMutation;
  assert(["none", "hide-card-keep-record", "hide-card-drop-record"].includes(mutation), "Unknown copied-volume mutation");
  assert(boundary !== "idle" || ["--kinds", "--volume-mutation", "--expected-failure", "--control-manifest"].every((key) => !flags.has(key)),
    "Cut-only options do not apply to idle baseline");
  const productSHA = flags.get("--product-sha");
  if (boundary !== "idle") assert(productSHA && /^[0-9a-f]{40}$/.test(productSHA), "Cut run needs full --product-sha of its plain or held product");
  const expectedFailure = flags.get("--expected-failure");
  const control = flags.has("--control-manifest") ? readControl(resolve(flags.get("--control-manifest")!)) : undefined;
  const cutSelection = { boundary: boundary as CutBoundary, kinds, mutation,
    ...(expectedFailure === undefined ? {} : { expectedFailure }), ...(control === undefined ? {} : { controlManifest: control.manifest }) };
  if (boundary !== "idle") selectCutControl(cutSelection);
  const image = flags.get("--image")!;
  assert.match(image, /^(?:[^\s]+@)?sha256:[0-9a-f]{64}$/);
  const cpus = Number(flags.get("--cpus"));
  assert(Number.isFinite(cpus) && cpus > 0, "--cpus must be positive");
  const memory = flags.get("--memory")!;
  assert.match(memory, /^[1-9][0-9]*(?:[bkmgBKMG])?$/);
  assert.equal(process.platform, "linux");
  assert.equal(process.arch, "x64");
  assert(process.getuid && process.getgid);
  const uid = process.getuid(), gid = process.getgid();
  assert(uid > 0 && gid > 0, "Run as the non-root runner uid/gid, not sudo");
  assert(process.env.LEGION_TEST_PG_DSN, "LEGION_TEST_PG_DSN must name the isolated loopback test PostgreSQL");
  assert(!process.env.CODEX_HOME, "The parent controller must not inherit CODEX_HOME");
  const root = immutablePath(realpathSync(resolve(import.meta.dir, "../../..")));
  const bun = immutablePath(process.execPath);
  const helper = realpathSync(resolve(flags.get("--helper")!));
  const evidence = resolve(flags.get("--evidence-dir")!);
  const evidenceRelative = relative(root, evidence);
  assert(evidenceRelative === ".." || evidenceRelative.startsWith("../") || isAbsolute(evidenceRelative), "Evidence must be outside the checkout");
  assert(!existsSync(evidence) || readdirSync(evidence).length === 0, "Evidence directory must be new or empty");
  mkdirSync(evidence, { recursive: true, mode: 0o700 });
  chmodSync(evidence, 0o700);
  assert(existsSync(join(root, "node_modules")), "Install the qualified checkout's frozen Bun workspace first");
  const stageScript = join(root, "scripts/e2e/lib/host-records-codex-container-stage.ts");
  assert(existsSync(stageScript) && existsSync(join(root, "scripts/e2e/lib/host-records-codex-layout.ts")), "Apply the qualified tester stage/layout overlays first");
  const claude = claudeInstall();
  const run = randomUUID();
  const claim = `p-${run.slice(0, 12)}`;
  let sessionId: string | undefined;
  const binding = `/legion/scratch/state/implementer/codex/${claim}/1`;
  const manifestPath = "/legion/container-proof/manifest.json";
  const finishPath = "/legion/container-proof/finish.json";
  const inputs = join(evidence, "fixture-inputs");
  mkdirSync(inputs, { recursive: true, mode: 0o700 });
  const containers: Container[] = (["A", "B", "absent"] as const).map((arm) => ({
    arm, path: join(evidence, arm), config: join(evidence, "configuration", `${arm}.container.json`),
    name: `hr-codex-${run}-${arm.toLowerCase()}`,
  }));
  const errors: Array<{ phase: string; error: string }> = [];
  const outcomes: Json = {};
  let stack: Process | undefined, relay: Relay | undefined, stackExit: number | null | undefined;
  let install: CodexInstall | undefined, source: Json | undefined, negative: Json | undefined;
  const transportEnv = cleanEnvironment({ TMPDIR: process.env.TMPDIR });
  const transport = (args: string[], ms = 180_000): Promise<string> => command(["bash", helper, ...args], root, transportEnv, ms);
  const issuePath = (container: Container, path: string): string => {
    assert(path.startsWith("/legion/"));
    return join(container.path, "issue", path.slice("/legion/".length));
  };
  const captureExit = async (container: Container, expected: string, timeout = 600_000): Promise<Json> => {
    assert(container.process);
    container.exit = await bounded(`stage ${container.arm} native controller exit`, container.process.exited, timeout, () => container.process!.observed());
    save(join(evidence, "processes", container.arm, "exit.json"), { exit: container.exit, signal: container.process.child.signalCode, at: Date.now() });
    assert.equal(container.exit, 0, `Stage ${container.arm} controller exited ${container.exit}; see ${container.process.dir}`);
    assert.equal(container.process.child.signalCode, null, `Stage ${container.arm} was signalled`);
    const result = json<Json>(issuePath(container, `/legion/container-proof/evidence/${container.arm}/result.json`));
    assert.equal(result.status, expected, `Stage ${container.arm} produced no ${expected} observation`);
    container.result = result;
    outcomes[container.arm] = result;
    return result;
  };
  const launch = (container: Container): void => {
    container.process = new Process(["bash", helper, "exec", container.path, bun, stageScript,
      container.arm === "A" ? "a" : container.arm === "B" ? "b" : "absent",
      `/fixture-inputs/${container.arm}/stage.json`], join(evidence, "processes", container.arm), transportEnv, root);
    container.process.exited.catch(() => {});
    container.process.child.stdin.end();
  };
  const remove = async (container: Container): Promise<void> => {
    if (container.removed || !existsSync(join(container.path, "container.json"))) return;
    await transport(["remove", container.path]);
    container.removed = true;
  };
  try {
    if (productSHA) await command(["git", "-C", root, "diff", "--exit-code", productSHA, "--", ...PRODUCT_PATHS], root, transportEnv);
    if (control !== undefined) {
      writeFileSync(join(evidence, `${control.manifest.control}.manifest.json`), control.raw, { mode: 0o600 });
      writeFileSync(join(evidence, control.manifest.patch.file), control.patch, { mode: 0o600 });
      await bindControl(control, productSHA!, root, transportEnv);
    }
    source = {
      commit: (await command(["git", "-C", root, "rev-parse", "HEAD"], root, transportEnv)).trim(),
      bun: Bun.version, bunPath: bun, image, helperSHA256: digest(readFileSync(helper)),
      stageSHA256: digest(readFileSync(stageScript)),
      productSHA: productSHA ?? null,
      cutsSHA256: digest(readFileSync(join(import.meta.dir, "host-records-codex-container-cuts.ts"))),
      orchestratorSHA256: digest(readFileSync(import.meta.path)),
      control: control === undefined ? null : { name: control.manifest.control, heldProduct: control.manifest.product,
        manifestSHA256: digest(control.raw), patchSHA256: control.manifest.patch.sha256, generatorSHA256: control.manifest.generator_sha256 },
    };
    save(join(evidence, "source.json"), source);
    stack = new Process(["bash", join(root, "scripts/e2e/lib/host-records-stack.sh"), join(evidence, "stack")],
      join(evidence, "stack-process"), cleanEnvironment({
        LEGION_TEST_PG_DSN: process.env.LEGION_TEST_PG_DSN,
        HOST_RECORDS_PREBUILT_DIR: process.env.HOST_RECORDS_PREBUILT_DIR,
        HOST_RECORDS_HOSTS: "codex", HOST_RECORDS_PLACEMENT: "local",
        HOST_RECORDS_BIND_HOST: "127.0.0.1", HOST_RECORDS_ADVERTISE_HOST: "127.0.0.1",
        HOST_RECORDS_CLAUDE_VERSION: claude.version, HOST_RECORDS_CLAUDE_PACKAGE: claude.packageFiles,
        TMPDIR: process.env.TMPDIR,
      }), root);
    stack.exited.catch(() => {});
    const rig = await until("the actual isolated host-records stack", () => {
      if (stack!.child.exitCode !== null || stack!.child.signalCode !== null)
        throw new Error(`Stack ended before rig.json; see ${stack!.dir}`);
      const raw = present(join(evidence, "stack/rig.json"));
      return raw ? JSON.parse(raw) as Rig : undefined;
    }, 1_800_000, () => stack!.observed());
    assert.equal(realpathSync(rig.root), root, "Stack and controller use different checkouts");
    assert(rig.accessBroker && rig.natsMonitor && rig.agentToken, "Stack did not provide scoped Codex auth fixtures");
    install = await prepareCodex(rig);
    relay = await Relay.open(rig, join(evidence, "parent-relay.jsonl"));
    const scopedRig = Object.fromEntries(["root", "listener", "dispatch", "nats", "localNats", "natsMonitor", "accessBroker", "agentToken"]
      .map((key) => [key, rig[key as keyof Rig]]));
    const readonlyInputs: Input[] = [
      { source: root, target: root },
      { source: realpathSync(bun), target: bun },
      { source: immutablePath(realpathSync(join(rig.work, "codex-artifacts/cli"))), target: immutablePath(join(rig.work, "codex-artifacts/cli")) },
      { source: immutablePath(realpathSync(install.head.work)), target: immutablePath(install.head.work) },
      { source: realpathSync(inputs), target: "/fixture-inputs" },
    ];
    assert.equal(new Set(readonlyInputs.map(({ target }) => target)).size, readonlyInputs.length);
    assert(readonlyInputs.some(({ target }) => install!.binary.startsWith(`${target}/`)), "Pinned CLI binary is outside its declared immutable installation");
    save(join(evidence, "readonly-inputs.json"), readonlyInputs);
    save(join(evidence, "codex-install.json"), install);
    if (boundary !== "idle") {
      const cut = await runContainerCuts({
        ...cutSelection,
        root, bun, helper, evidence, inputs, image, uid, gid, cpus, memory, claim, binding,
        rig, scopedRig, install, readonlyInputs, relay, transportEnv, transport,
      });
      outcomes.cuts = cut;
      sessionId = cut.sessionId;
      return;
    }
    for (const container of containers) {
      const dir = join(inputs, container.arm);
      mkdirSync(dir, { recursive: true, mode: 0o700 });
      const layout = { root: "/run/legion/fixture", home: "/home/legion", codexHome: binding,
        cwd: "/legion/workspaces/proof", tmp: "/legion/scratch/tmp", proofDir: "/legion/scratch/proof", restore: container.arm !== "A" };
      const stage = {
        rigFile: `/fixture-inputs/${container.arm}/rig.json`, installFile: `/fixture-inputs/${container.arm}/install.json`,
        layoutFile: `/fixture-inputs/${container.arm}/layout.json`, manifestFile: manifestPath,
        evidenceDir: `/legion/container-proof/evidence/${container.arm}`,
        ...(container.arm === "A" ? { finishFile: finishPath } : container.arm === "B"
          ? { offlineFile: "/fixture-inputs/B/offline.json" } : { expectationFile: "/fixture-inputs/absent/expectation.json" }),
      };
      save(join(dir, "layout.json"), layout);
      save(join(dir, "stage.json"), stage);
      save(join(dir, "rig.json"), scopedRig);
      save(join(dir, "install.json"), install);
      const envFile = join(dir, "environment");
      writeFileSync(envFile, `HOST_RECORDS_CONTAINER_STAGE=${container.arm}\nLANG=C.UTF-8\nPATH=${dirname(bun)}:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin\n`, { mode: 0o600 });
      save(container.config, { image, name: container.name, network: "host", uid, gid, cpus, memory,
        slot: "implementer", claim, homeGeneration: 1, environmentFile: envFile, readonlyInputs });
    }
    const [a, b, absent] = containers as [Container, Container, Container];
    await transport(["create", a.config, a.path]);
    launch(a);
    await until("actual stage A ready.json", () => {
      if (a.process!.child.exitCode !== null || a.process!.child.signalCode !== null)
        throw new Error(`A exited before readiness; see ${a.process!.dir}`);
      const raw = present(issuePath(a, "/legion/container-proof/evidence/A/ready.json"));
      return raw ? JSON.parse(raw) as Json : undefined;
    }, 600_000, () => a.process!.observed());
    save(issuePath(a, finishPath), { operation: "finish" });
    await captureExit(a, "stage-a-prepared");
    const manifest = json<Manifest>(issuePath(a, manifestPath));
    assert.equal(manifest.state, "stopped-preserving-issue-volume");
    assert.equal(manifest.id, manifest.thread, "The native thread must be the Envoy session; no pod-session identity override");
    sessionId = manifest.id;
    await transport(["evidence", a.path, "stage-a-finished"]);
    await remove(a);
    assert(json(join(a.path, "removed.json")).removed, "A was not removed before offline publication");
    const interestsUrl = `${rig.listener}/v1/interests/${encodeURIComponent(sessionId)}`;
    const beforeInterests = await fetch(interestsUrl, { signal: AbortSignal.timeout(10_000) });
    const beforeInterestsBody = await beforeInterests.text();
    assert(beforeInterests.ok || beforeInterests.status === 404, `Read A interests: ${beforeInterests.status}`);
    await relay.deleteInterestRow(sessionId);
    const emptyInterests = await until("the listener to forget A's followed topics", async () => {
      const answer = await fetch(interestsUrl, { signal: AbortSignal.timeout(10_000) });
      const raw = await answer.text();
      if (answer.status === 404) return { status: answer.status, body: raw, at: Date.now() };
      assert(answer.ok, `Read emptied interests: ${answer.status}: ${raw}`);
      const held = JSON.parse(raw) as Json;
      return (held.topics ?? []).length === 0 ? { status: answer.status, body: held, at: Date.now() } : undefined;
    }, 60_000);
    save(join(evidence, "listener-interests-reset.json"), {
      sessionId, before: { status: beforeInterests.status, body: beforeInterestsBody },
      deletion: { operation: "deleteInterestRow", keptConsumerFilters: true }, after: emptyInterests,
    });
    copyFileSync(issuePath(a, manifestPath), join(inputs, "absent/expectation.json"));
    chmodSync(join(inputs, "absent/expectation.json"), 0o600);
    const unfollowedWords = `HOST-RECORDS-new-container-offline-unfollowed-${randomUUID()}`;
    const unfollowed = await relay.publish(sessionId, unfollowedWords, {}, manifest.topics.u);
    negative = { topic: manifest.topics.u, words: unfollowedWords, id: unfollowed.envelope.event_id, publication: unfollowed };
    save(join(evidence, "offline-unfollowed.json"), negative);
    const offline: Json[] = [];
    for (const planned of manifest.offline) {
      const receipt = planned.kind === "person" ? await relay.person(sessionId, planned.words)
        : await relay.publish(sessionId, planned.words, {}, planned.topic);
      offline.push({ ...planned, id: planned.kind === "person" ? receipt.id : receipt.envelope.event_id });
      save(join(evidence, "offline-publications.json"), offline);
    }
    save(join(inputs, "B/offline.json"), offline);
    for (const container of [b, absent]) {
      try {
        await transport(["replace", a.path, container.config, container.path, container === b ? "kept" : "absent"]);
        launch(container);
        await captureExit(container, container === b ? "observed-pass" : "negative-control-observed");
        await transport(["evidence", container.path, "stage-finished"]);
        if (container === b) {
          const localHome = issuePath(b, binding);
          const shown = shownRows(readRollouts(localHome), unfollowedWords);
          const records = present(issuePath(b, manifest.recordsPath));
          const delivered: Json[] = relay.deliveries.filter((row: Json) => row.session === sessionId && row.data.includes(unfollowedWords));
          const stageRelay = present(issuePath(b, "/legion/container-proof/evidence/B/relay.jsonl"));
          assert.equal(shown.length, 0, "B showed the unfollowed U post");
          assert(!records.includes(unfollowed.envelope.event_id), "B completed the unfollowed U post");
          assert.equal(delivered.length, 0, "The relay delivered the unfollowed U post");
          assert(!stageRelay.includes(unfollowedWords), "B's relay observed the unfollowed U post");
          negative = { ...negative, status: "absence-observed-after-B-final-barrier", shownRows: shown.length, deliveries: delivered.length };
          save(join(evidence, "offline-unfollowed.json"), negative);
          assert(existsSync(join(b.path, "transfer.json")), "Kept arm has no whole-volume transfer evidence");
        }
      } catch (error) {
        errors.push({ phase: container.arm, error: errorText(error) });
      } finally {
        await remove(container).catch((error) => errors.push({ phase: `${container.arm}-removal`, error: errorText(error) }));
      }
    }
  } catch (error) {
    errors.push({ phase: "orchestration", error: errorText(error) });
  } finally {
    for (const container of containers) {
      await remove(container).catch((error) => errors.push({ phase: `${container.arm}-cleanup-evidence`, error: errorText(error) }));
      if (existsSync(join(container.path, "container.json")) && !container.removed) {
        try {
          await command(["docker", "rm", "-f", "-v", json(join(container.path, "container.json")).id], root, transportEnv, 60_000);
          container.removed = true;
          save(join(container.path, "emergency-removal.json"), { removed: true, at: Date.now() });
        } catch (error) { errors.push({ phase: `${container.arm}-emergency-removal`, error: errorText(error) }); }
      }
      if (container.process && container.process.child.exitCode === null && container.process.child.signalCode === null)
        await container.process.kill().catch((error) => errors.push({ phase: `${container.arm}-controller-cleanup`, error: errorText(error) }));
    }
    await relay?.close().catch((error) => errors.push({ phase: "relay-cleanup", error: errorText(error) }));
    if (stack) {
      if (stack.child.exitCode === null && stack.child.signalCode === null) stack.child.stdin.end("stop\n");
      try { stackExit = await bounded("actual stack shutdown", stack.exited, 180_000, () => stack!.observed()); }
      catch (error) {
        errors.push({ phase: "stack-cleanup", error: errorText(error) });
        await stack.kill().catch((failure) => errors.push({ phase: "stack-kill", error: errorText(failure) }));
        stackExit = stack.child.exitCode;
      }
      if (stackExit !== 0) errors.push({ phase: "stack-exit", error: `Stack exited ${stackExit}; signal ${stack.child.signalCode}` });
    }
    const complete = (boundary === "idle"
      ? outcomes.A?.status === "stage-a-prepared" && outcomes.B?.status === "observed-pass"
        && outcomes.absent?.status === "negative-control-observed"
        && negative?.status === "absence-observed-after-B-final-barrier" && containers.every((container) => container.removed)
      : outcomes.cuts?.complete === true) && stackExit === 0;
    const verdict = complete && errors.length === 0 ? "pass" : "fail";
    save(join(evidence, "main.json"), { verdict, complete, boundary, kinds, mutation, source, install, sessionId, binding, outcomes,
      offlineUnfollowed: negative, stackExit, errors, containers: boundary === "idle"
        ? containers.map(({ arm, path, removed, exit }) => ({ arm, path, removed: removed ?? false, exit }))
        : outcomes.cuts?.containers ?? [], endedAt: Date.now() });
    process.exitCode = verdict === "pass" ? 0 : 1;
    console.log(JSON.stringify({ verdict, evidence, report: join(evidence, "main.json") }));
  }
}

await main().catch((error) => { console.error(errorText(error)); process.exitCode = 1; });
