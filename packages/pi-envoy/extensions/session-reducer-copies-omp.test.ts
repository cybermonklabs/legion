import { afterEach, expect, test } from "bun:test";
import { createHash } from "node:crypto";
import { existsSync, lstatSync, readdirSync, realpathSync } from "node:fs";
import { link, mkdir, readdir, readFile, symlink, writeFile } from "node:fs/promises";
import * as path from "node:path";
import { everyRowSkills } from "@legion/pi-shared/role-skills";
import {
  type Cleanup,
  messageStream,
  ompRoot,
  serveStandin,
  spawnRpc,
  writeStandinProfile,
} from "@legion/pi-shared/test/omp-harness";

// The existing answers case (l) loads hard-linked source entries. These cases also give each
// copy its own bundled pi-shared and reducer objects. The wrappers call the actual plugin
// factories and forward every registration/read to the actual host; none is a mock registry or
// fold. The later copy must hand the host the first copy's object, not its local lookalike.
const omp = process.env.LEGION_TEST_OMP;
const onActions = process.env.GITHUB_ACTIONS === "true";
const cleanup: Cleanup = [];
afterEach(async () => {
  for (const close of cleanup.splice(0).reverse()) await close();
});

const role = {
  role: "reducer-copy-seeded-role",
  session_id: "seeded-session",
  client_instance_id: "seeded-client",
};
const stall = {
  state: "active",
  count: 7,
  reported: true,
  reportKey: "seeded-report",
  lastMessage: "A nonempty phase record retained by the first Legion copy.",
};
const reducerIds = [
  "pi-envoy.answers",
  "pi-envoy.answers-takes",
  "pi-envoy.branch-started",
  "pi-envoy.card-reads",
  "pi-envoy.card-times",
  "pi-envoy.command-receipts",
  "pi-envoy.consumer-state",
  "pi-envoy.handled-attempts",
  "pi-envoy.held-notices",
  "pi-envoy.legion-managed",
  "pi-envoy.live-context",
  "pi-envoy.replay-ledger",
  "pi-envoy.role-record",
  "pi-envoy.user-turn-origins",
  "pi-legion.controller-records",
  "pi-legion.phase-stall",
  "pi-legion.trial-journal",
  "pi-legion.workspace-notices",
];

interface Registration {
  readonly copy: string;
  readonly id: string;
}
interface Attempt extends Registration {
  /** Whether the copy handed the object the shared interface already held under the id. */
  readonly shared: boolean;
}
interface Refusal extends Registration {
  readonly code: string | null;
  readonly message: string;
}
interface RegistrationAudit {
  readonly attempts: readonly Attempt[];
  readonly registrations: readonly Registration[];
  readonly refusals: readonly Refusal[];
}
interface Report extends RegistrationAudit {
  readonly copy: string;
  readonly role: typeof role;
  readonly stall: typeof stall;
  readonly localRoleIsCanonical: boolean;
  readonly localStallIsCanonical: boolean;
  readonly reads: readonly { readonly id: string; readonly canonical: boolean }[];
  readonly factories: readonly string[];
  readonly loadErrors: readonly unknown[];
  readonly publishers: readonly string[];
  readonly sharedIds: readonly string[];
}

const envoyReducerIds = reducerIds.filter((id) => id.startsWith("pi-envoy."));

/** How the host answers a copy's handoff of an object another owner registered. */
type OtherOwner = "registered" | "refused";

/**
 * A host with the join registers another owner's shared object for the copy that hands it; one
 * that predates the join refuses it, which the plugin catches. The pinned host decides which.
 */
function otherOwnerOutcome(audit: RegistrationAudit): OtherOwner {
  return audit.refusals.length === 0 ? "registered" : "refused";
}

/**
 * One plugin copy's attempts in `audit` to register the reducers `ids` the shared interface
 * already held: it handed the host each held object, never its own lookalike. The host registers
 * them for the owner that registered them, and answers another owner as `otherOwner` says: a
 * refusal is the older host's uncoded ownership error for that id and nothing else.
 */
function expectHandoff(
  audit: RegistrationAudit,
  copy: string,
  ids: readonly string[],
  outcome: OtherOwner
): void {
  const attempts = audit.attempts.filter((attempt) => attempt.copy === copy);
  expect(attempts.map(({ id }) => id).sort()).toEqual([...ids].sort());
  expect(attempts.every(({ shared }) => shared)).toBe(true);
  const registered = audit.registrations.filter((registration) => registration.copy === copy);
  const refused = audit.refusals.filter((refusal) => refusal.copy === copy);
  if (outcome === "registered") {
    expect(registered.map(({ id }) => id)).toEqual(attempts.map(({ id }) => id));
    expect(refused).toEqual([]);
    return;
  }
  expect(registered).toEqual([]);
  expect(
    refused.map(({ id, code, message }) => ({
      id,
      code,
      owned:
        message.startsWith(`Session reducer "${id}" belongs to "`) &&
        message.endsWith('" cannot register it'),
    }))
  ).toEqual(attempts.map(({ id }) => ({ id, code: null, owned: true })));
}

/** The first copy registered its own objects under every id, before the interface held any. */
function expectFirstRegistrations(audit: RegistrationAudit): void {
  const own = audit.attempts.filter(({ copy }) => copy === "first");
  expect(own.map(({ id }) => id).sort()).toEqual(reducerIds);
  expect(own.every(({ shared }) => !shared)).toBe(true);
  expect(audit.registrations.filter(({ copy }) => copy === "first").map(({ id }) => id)).toEqual(
    own.map(({ id }) => id)
  );
}

/** At most this many host error records go into one failure, so a host that logs in a loop
 *  cannot flood the test log. */
const HOST_ERRORS_SHOWN = 20;

/**
 * The error records the child host logged under its own home (`<home>/.omp/logs`). When a probe
 * writes no report, they are the only trace of why it never ran, and the case's cleanup deletes
 * that home unless OMP_TEST_EVIDENCE_DIR keeps it (`ompRoot`), as CI does not. It never throws: a
 * log it cannot read is named as unavailable, so the case's own failure stays the one reported.
 */
async function hostErrors(home: string): Promise<string> {
  const logs = path.join(home, ".omp", "logs");
  let files: string[];
  try {
    files = (await readdir(logs)).sort();
  } catch (error) {
    if ((error as NodeJS.ErrnoException).code === "ENOENT") {
      return `The child host wrote no log directory at ${logs}.`;
    }
    return `The child host's log directory ${logs} is unavailable: ${String(error)}`;
  }
  const records: string[] = [];
  const unavailable: string[] = [];
  for (const file of files) {
    let text: string;
    try {
      text = await readFile(path.join(logs, file), "utf8");
    } catch (error) {
      unavailable.push(`The child host's log ${file} is unavailable: ${String(error)}`);
      continue;
    }
    for (const line of text.split("\n")) {
      let record: unknown;
      try {
        record = JSON.parse(line);
      } catch {
        continue;
      }
      const isError =
        typeof record === "object" &&
        record !== null &&
        "level" in record &&
        record.level === "error";
      if (isError) records.push(line);
    }
  }
  const shown = records.slice(0, HOST_ERRORS_SHOWN);
  const rest = records.length - shown.length;
  return [
    records.length === 0
      ? `The child host logged no error under ${logs}.`
      : `The child host's error records under ${logs}:`,
    ...shown,
    ...(rest > 0 ? [`(${rest} more not shown)`] : []),
    ...unavailable,
  ].join("\n");
}

/** A probe's report file; a missing one fails with its own error and the host's records. */
async function readProbeReport(file: string, home: string): Promise<string> {
  try {
    return await readFile(file, "utf8");
  } catch (error) {
    if ((error as NodeJS.ErrnoException).code !== "ENOENT") throw error;
    throw new Error(`${(error as Error).message}\n${await hostErrors(home)}`, { cause: error });
  }
}

/** A probe compiled INTO each plugin copy, sharing that copy's real imports and read helper. */
function copyEntry(): string {
  const source = (relative: string) => JSON.stringify(path.resolve(import.meta.dir, relative));
  return `
import { appendFileSync } from "node:fs";
import { logger } from "@oh-my-pi/pi-utils";
import envoy from ${source("envoy.ts")};
import legion from ${source("../../pi-legion/extensions/legion.ts")};
import { envoyPluginInterface } from ${source("../../pi-shared/src/interface.ts")};
import { readReducer } from ${source("../../pi-shared/src/session-reducers.ts")};
import { ROLE_CLAIM_ENTRY, ROLE_RECORD } from ${source("../src/session-records.ts")};
import { PHASE_STALL } from ${source("../../pi-legion/src/session-reducers.ts")};
import { PHASE_STALL_ENTRY } from ${source("../../pi-shared/src/phase-stall.ts")};
const copy = new URL(import.meta.url).pathname.endsWith("/later.js") ? "later" : "first";
const key = Symbol.for("legion.test.session-reducer-copies");
const audit = globalThis[key] ??= {
  attempts: [], registrations: [], refusals: [], factories: [], loadErrors: []
};
export default async function (pi) {
  if (typeof pi.registerSessionReducer !== "function") {
    throw new Error("This case requires the actual session-reducer host");
  }
  if (copy === "first") {
    const stop = logger.registerLogSink((event) => {
      if (event.message === "Failed to load extension" || event.message === "Failed to bind extension") {
        audit.loadErrors.push(event);
      }
    });
    pi.on("session_shutdown", stop);
  }
  const observed = new Proxy(pi, {
    get(target, name) {
      if (name !== "registerSessionReducer") return Reflect.get(target, name, target);
      return (reducer, settings) => {
        const shared = reducer === envoyPluginInterface().sessionReducers.get(reducer.id);
        audit.attempts.push({ copy, id: reducer.id, shared });
        let result;
        try {
          // Not a stand-in: let the compiled host enforce its owner rule and register this object.
          result = pi.registerSessionReducer(reducer, settings);
        } catch (error) {
          audit.refusals.push({ copy, id: reducer.id, code: error?.code ?? null, message: String(error?.message) });
          throw error;
        }
        audit.registrations.push({ copy, id: reducer.id });
        return result;
      };
    }
  });
  await envoy(observed);
  legion(observed);
  audit.factories.push(copy);
  pi.registerCommand("reducer-copy-" + copy, {
    description: "Read this bundled copy's seeded plugin reducers on the actual host",
    handler: async (_args, ctx) => {
      if (copy === "first") {
        pi.appendEntry(ROLE_CLAIM_ENTRY, ${JSON.stringify(role)});
        pi.appendEntry(PHASE_STALL_ENTRY, ${JSON.stringify(stall)});
      }
      const actual = ctx.sessionManager;
      if (typeof actual.readReducer !== "function") throw new Error("The actual manager has no reducer reader");
      const reads = [];
      const manager = {
        getEntries: () => actual.getEntries(),
        getBranch: () => actual.getBranch(),
        readReducer(reducer, query) {
          reads.push({
            id: reducer.id,
            canonical: reducer === envoyPluginInterface().sessionReducers.get(reducer.id)
          });
          // Keep the real manager's receiver, file and branch. No state is supplied by the probe.
          return actual.readReducer(reducer, query);
        }
      };
      const iface = envoyPluginInterface();
      const report = {
        copy,
        role: readReducer(manager, ROLE_RECORD, undefined),
        stall: readReducer(manager, PHASE_STALL, undefined),
        localRoleIsCanonical: ROLE_RECORD === iface.sessionReducers.get(ROLE_RECORD.id),
        localStallIsCanonical: PHASE_STALL === iface.sessionReducers.get(PHASE_STALL.id),
        reads,
        factories: audit.factories,
        attempts: audit.attempts,
        registrations: audit.registrations,
        refusals: audit.refusals,
        loadErrors: audit.loadErrors,
        publishers: iface.publishers,
        sharedIds: [...iface.sessionReducers.keys()].sort()
      };
      appendFileSync(process.env.LEGION_REDUCER_COPY_REPORT, JSON.stringify(report) + "\\n");
    }
  });
}
`;
}

interface LifetimeBinding {
  readonly id: number;
  readonly sessionID: string;
}

type LifetimeClaim =
  | { readonly outcome: "resolved" }
  | { readonly outcome: "rejected"; readonly name: string; readonly message: string };

interface LifetimeSnapshot extends RegistrationAudit {
  readonly kind: "snapshot";
  readonly phase: string;
  readonly sessionID: string;
  readonly instances: readonly LifetimeBinding[];
  readonly exitListeners: number;
  readonly sharedIds: readonly string[];
}

type LifetimeReport =
  | LifetimeSnapshot
  | { readonly kind: "evaluation"; readonly copy: string }
  | { readonly kind: "factory"; readonly copy: string; readonly factory: string }
  | {
      readonly kind: "factory-failed";
      readonly copy: string;
      readonly factory: string;
      readonly before: readonly LifetimeBinding[];
      readonly after: readonly LifetimeBinding[];
      readonly name: string;
      readonly message: string;
    }
  | {
      readonly kind: "resources";
      readonly copy: string;
      readonly factory: string;
      readonly agent: string;
      readonly sessionID: string;
      readonly skillPaths: readonly string[];
    }
  | {
      readonly kind: "stopped";
      readonly copy: string;
      readonly factory: string;
      readonly agent: string;
      readonly sessionID: string;
      readonly instances: readonly LifetimeBinding[];
    }
  | {
      readonly kind: "claims";
      readonly phase: string;
      readonly sessionID: string;
      readonly role: string;
      readonly instances: readonly LifetimeBinding[];
      readonly own: LifetimeClaim;
      readonly other: LifetimeClaim;
    }
  | {
      readonly kind: "host-error";
      readonly message: string;
      readonly path: string;
      readonly error: string;
    };

function lifetimeEntry(): string {
  const source = (relative: string) => JSON.stringify(path.resolve(import.meta.dir, relative));
  return `
import { appendFileSync } from "node:fs";
import { logger } from "@oh-my-pi/pi-utils";
import envoy from ${source("envoy.ts")};
import legion from ${source("../../pi-legion/extensions/legion.ts")};
import { envoyPluginInterface } from ${source("../../pi-shared/src/interface.ts")};
import { claimEnvoyRole } from ${source("../../pi-shared/src/role-claim-bridge.ts")};
const copy = new URL(import.meta.url).pathname.split("/").at(-1).slice(0, -3);
const key = Symbol.for("legion.test.plugin-copy-lifetime");
const audit = globalThis[key] ??= {
  factories: new Map(), attempts: [], registrations: [], refusals: [],
  bindings: new WeakMap(), nextBinding: 0, stops: new Map(), children: []
};
function report(value) {
  appendFileSync(process.env.LEGION_PLUGIN_LIFETIME_REPORT, JSON.stringify(value) + "\\n");
}
function instances() {
  return envoyPluginInterface().roleClaim.instances.map((binding) => {
    let id = audit.bindings.get(binding);
    if (id === undefined) audit.bindings.set(binding, id = ++audit.nextBinding);
    return { id, sessionID: binding.sessionID() };
  });
}
function stops(sessionID) {
  let found = audit.stops.get(sessionID);
  if (found === undefined) {
    found = {
      first: Promise.withResolvers(), later: Promise.withResolvers(), before: Promise.withResolvers()
    };
    audit.stops.set(sessionID, found);
  }
  return found;
}
async function claim(sessionID, role) {
  try {
    await claimEnvoyRole(sessionID, role);
    return { outcome: "resolved" };
  } catch (error) {
    return { outcome: "rejected", name: error.name, message: error.message };
  }
}
async function claims(phase, context) {
  const sessionID = context.sessionManager.getSessionId();
  const role = "resource-lifetime-role";
  const own = await claim(sessionID, role);
  const other = await claim("lifetime-other-session", role);
  report({ kind: "claims", phase, sessionID, role, own, other, instances: instances() });
}
report({ kind: "evaluation", copy });
export default async function (pi) {
  if (typeof pi.registerSessionReducer !== "function") {
    throw new Error("This case requires the actual session-reducer host");
  }
  const generation = (audit.factories.get(copy) ?? 0) + 1;
  audit.factories.set(copy, generation);
  const factory = copy + ":" + generation;
  report({ kind: "factory", copy, factory });
  if (copy === "first" && generation === 1) {
    audit.stopLog = logger.registerLogSink((event) => {
      if (["Failed to load extension", "Failed to bind extension", "Extension error",
           "Extension handler timed out"].includes(event.message)) {
        report({
          kind: "host-error", message: event.message,
          path: event.context?.path ?? event.context?.extensionPath,
          error: event.context?.error
        });
      }
    });
  }
  if (copy === "later") {
    pi.on("session_shutdown", async (_event, context) => {
      if (context.agent.kind !== "main") return;
      const ended = stops(context.sessionManager.getSessionId());
      await ended.first.promise;
      await claims("before-later-stop", context);
      ended.before.resolve();
    });
  }
  let plugin = "envoy";
  const observed = new Proxy(pi, {
    get(target, name) {
      if (name === "registerTool" && copy === "failing") {
        return () => { throw new Error("lifetime probe refused tool registration"); };
      }
      if (name === "registerSessionReducer") {
        return (reducer, settings) => {
          const shared = reducer === envoyPluginInterface().sessionReducers.get(reducer.id);
          audit.attempts.push({ copy, id: reducer.id, shared });
          let result;
          try {
            result = pi.registerSessionReducer(reducer, settings);
          } catch (error) {
            audit.refusals.push({ copy, id: reducer.id, code: error?.code ?? null, message: String(error?.message) });
            throw error;
          }
          audit.registrations.push({ copy, id: reducer.id });
          return result;
        };
      }
      if (name === "on") {
        return (event, handler) => {
          const owner = plugin;
          if (event === "resources_discover" && owner === "legion") {
            return pi.on(event, async (value, context) => {
              const result = await handler(value, context);
              report({
                kind: "resources", copy, factory, agent: context.agent.kind,
                sessionID: context.sessionManager.getSessionId(), skillPaths: result?.skillPaths ?? []
              });
              return result;
            });
          }
          if (event === "session_shutdown" && owner === "envoy") {
            return pi.on(event, async (value, context) => {
              const sessionID = context.sessionManager.getSessionId();
              const ended = stops(sessionID);
              // The host starts shutdown handlers concurrently; gate only this test's interleaving.
              if (copy === "later" && context.agent.kind === "main") await ended.before.promise;
              const result = await handler(value, context);
              report({
                kind: "stopped", copy, factory, agent: context.agent.kind, sessionID,
                instances: instances()
              });
              ended[copy].resolve();
              return result;
            });
          }
          return pi.on(event, handler);
        };
      }
      return Reflect.get(target, name, target);
    }
  });
  const before = instances();
  try {
    await envoy(observed);
  } catch (error) {
    report({
      kind: "factory-failed", copy, factory, before, after: instances(),
      name: error.name, message: error.message
    });
    throw error;
  }
  plugin = "legion";
  legion(observed);
  pi.on("session_start", (_event, context) => {
    if (copy === "first" && context.agent.kind === "sub") {
      const ended = stops(context.sessionManager.getSessionId());
      audit.children.push(Promise.all([ended.first.promise, ended.later.promise]));
    }
  });
  if (copy === "later") {
    pi.on("session_shutdown", async (_event, context) => {
      if (context.agent.kind !== "main") return;
      const ended = stops(context.sessionManager.getSessionId());
      await Promise.all([ended.first.promise, ended.later.promise]);
      await claims("after-both-stops", context);
      audit.stopLog();
    });
  }
  pi.registerCommand("plugin-lifetime-" + copy, {
    description: "Read live plugin resources after the host finishes the requested lifecycle step",
    handler: async (phase, context) => {
      if (phase === "after-child") {
        if (audit.children.length !== 1) throw new Error("Expected one task subagent session");
        await Promise.all(audit.children);
      }
      report({
        kind: "snapshot", phase, sessionID: context.sessionManager.getSessionId(),
        instances: instances(), exitListeners: process.listenerCount("exit"),
        attempts: audit.attempts, registrations: audit.registrations, refusals: audit.refusals,
        sharedIds: [...envoyPluginInterface().sessionReducers.keys()].sort()
      });
    }
  });
}
`;
}

for (const copies of ["independent-bundles", "hard-linked-bundles"] as const) {
  test.skipIf(omp === undefined && !onActions)(
    `two real plugin copies share canonical reducer ownership and seeded reads: ${copies}`,
    async () => {
      if (omp === undefined) throw new Error("LEGION_TEST_OMP is unset on GitHub Actions");
      const { home, workspace, sessions, root } = await ompRoot(
        omp,
        "reducer-copies-omp-",
        cleanup
      );
      // The bundle reads the actual checkout contract fixtures and shipped skills.
      await symlink(path.resolve(import.meta.dir, "../.."), path.join(root, "packages"), "dir");
      await symlink(
        path.resolve(import.meta.dir, "../../../skills"),
        path.join(root, "skills"),
        "dir"
      );
      const output = process.env.LEGION_REDUCER_COPIES_OUTPUT;
      const evidence = output === undefined ? root : path.join(output, copies);
      await mkdir(evidence, { recursive: true });
      const entry = path.join(root, "copy-entry.js");
      await writeFile(entry, copyEntry());
      const extensions = [path.join(root, "first.js"), path.join(root, "later.js")] as const;
      for (const [index, outfile] of extensions.entries()) {
        if (index === 1 && copies === "hard-linked-bundles") {
          await link(extensions[0], outfile);
        } else {
          const built = await Bun.build({
            entrypoints: [entry],
            target: "bun",
            format: "esm",
            external: ["@oh-my-pi/*"],
          });
          const [bundle] = built.outputs;
          if (!built.success || built.outputs.length !== 1 || bundle === undefined) {
            throw new Error(`Plugin copy build failed: ${built.logs.join("\n")}`);
          }
          await Bun.write(outfile, bundle);
        }
      }
      const bundles = [];
      for (const file of extensions) {
        const bytes = await readFile(file);
        bundles.push({
          file,
          size: bytes.length,
          sha256: createHash("sha256").update(bytes).digest("hex"),
        });
      }
      await writeFile(path.join(evidence, "bundles.json"), `${JSON.stringify(bundles, null, 2)}\n`);
      const reportFile = path.join(evidence, "reads.jsonl");
      const { base } = serveStandin(cleanup, (url) =>
        url.pathname === "/anthropic/v1/messages"
          ? new Response(messageStream([{ type: "text", text: "Done." }], "msg_copy_probe"), {
              headers: { "content-type": "text/event-stream" },
            })
          : Response.json({ data: [] })
      );
      await writeStandinProfile(home, base);
      const errors: object[] = [];
      const rpc = spawnRpc(
        omp,
        {
          extensions,
          home,
          workspace,
          sessions,
          env: { LEGION_REDUCER_COPY_REPORT: reportFile },
          onFrame: (frame) => {
            if ("type" in frame && frame.type === "extension_error") errors.push(frame);
          },
        },
        cleanup
      );
      await rpc.prompt("/reducer-copy-first");
      const [first] = (await readProbeReport(reportFile, home))
        .trim()
        .split("\n")
        .map((line) => JSON.parse(line) as Report);
      if (first === undefined) {
        throw new Error(`The first plugin copy wrote no reducer report\n${await hostErrors(home)}`);
      }
      // Checked BEFORE sending the later command: the double-registration control must fail on
      // the host's duplicate-owner refusal, not on an unknown command or a missing later report.
      expect(first.loadErrors, "the actual host must load both plugin copies").toEqual([]);
      expect(first.factories).toEqual(["first", "later"]);
      expect(first.attempts).toHaveLength(2 * reducerIds.length);
      expectFirstRegistrations(first);
      expectHandoff(first, "later", reducerIds, otherOwnerOutcome(first));
      expect(first.sharedIds).toEqual(reducerIds);
      expect(first.publishers).toHaveLength(2);
      expect(first.role).toEqual(role);
      expect(first.stall).toEqual(stall);
      expect(first.localRoleIsCanonical).toBe(true);
      expect(first.localStallIsCanonical).toBe(true);

      await rpc.prompt("/reducer-copy-later");
      const reports = (await readProbeReport(reportFile, home))
        .trim()
        .split("\n")
        .map((line) => JSON.parse(line) as Report);
      expect(reports).toHaveLength(2);
      const later = reports[1];
      if (later === undefined) {
        throw new Error(`The later plugin copy wrote no reducer report\n${await hostErrors(home)}`);
      }
      expect(later.copy).toBe("later");
      // Distinct local objects prove that shared imports cannot make this equality pass.
      expect(later.localRoleIsCanonical).toBe(false);
      expect(later.localStallIsCanonical).toBe(false);
      expect(later.role).toEqual(role);
      expect(later.role).toEqual(first.role);
      expect(later.stall).toEqual(stall);
      expect(later.stall).toEqual(first.stall);
      for (const report of reports) {
        expect(report.reads).toEqual([
          { id: "pi-envoy.role-record", canonical: true },
          { id: "pi-legion.phase-stall", canonical: true },
        ]);
        // A read registers nothing.
        expect(report.registrations).toEqual(first.registrations);
        expect(report.refusals).toEqual(first.refusals);
      }
      await rpc.end();
      expect(errors).toEqual([]);
    }
  );
}

test.skipIf(omp === undefined && !onActions)(
  "real plugin copies keep shared resources for live consumers and release failed and finished ones: independent-bundles",
  async () => {
    if (omp === undefined) throw new Error("LEGION_TEST_OMP is unset on GitHub Actions");
    const { home, workspace, sessions, root } = await ompRoot(omp, "plugin-lifetime-omp-", cleanup);
    // Both entries locate checkout skills relative to their package's extensions directory.
    const fixturePackage = path.join(root, "packages", "pi-legion");
    const extensionDirectory = path.join(fixturePackage, "extensions");
    await mkdir(extensionDirectory, { recursive: true });
    await symlink(
      path.resolve(import.meta.dir, "../../contracts"),
      path.join(root, "packages", "contracts"),
      "dir"
    );
    await symlink(
      path.resolve(import.meta.dir, "../../../skills"),
      path.join(root, "skills"),
      "dir"
    );
    const output = process.env.LEGION_REDUCER_COPIES_OUTPUT;
    const evidence =
      output === undefined ? root : path.join(output, "lifetime-independent-bundles");
    await mkdir(evidence, { recursive: true });
    const entry = path.join(root, "lifetime-entry.js");
    await writeFile(entry, lifetimeEntry());
    const extensions = ["first", "later", "failing"].map((copy) =>
      path.join(extensionDirectory, `${copy}.js`)
    );
    const bundles = [];
    for (const outfile of extensions) {
      const built = await Bun.build({
        entrypoints: [entry],
        target: "bun",
        format: "esm",
        external: ["@oh-my-pi/*"],
      });
      const [bundle] = built.outputs;
      if (!built.success || built.outputs.length !== 1 || bundle === undefined) {
        throw new Error(`Plugin copy build failed: ${built.logs.join("\n")}`);
      }
      await Bun.write(outfile, bundle);
      const bytes = await readFile(outfile);
      bundles.push({
        file: outfile,
        size: bytes.length,
        sha256: createHash("sha256").update(bytes).digest("hex"),
      });
    }
    await writeFile(path.join(evidence, "bundles.json"), `${JSON.stringify(bundles, null, 2)}\n`);
    const reportFile = path.join(evidence, "lifetime.jsonl");
    const readReports = async (): Promise<LifetimeReport[]> =>
      (await readProbeReport(reportFile, home))
        .trim()
        .split("\n")
        .map((line) => JSON.parse(line) as LifetimeReport);
    const parentPrompt = "Run the lifetime child.";
    const assignment = "Return LIFETIME-CHILD-DONE in one line.";
    let delegated = false;
    let childRequests = 0;
    let answered = 0;
    const { base, requests } = serveStandin(cleanup, (url, body) => {
      if (url.pathname !== "/anthropic/v1/messages") return Response.json({ data: [] });
      let blocks: Parameters<typeof messageStream>[0] = [{ type: "text", text: "Done." }];
      const messages = JSON.stringify(body.messages);
      if (Array.isArray(body.tools) && body.tools.length > 0) {
        if (messages.includes(assignment) && !messages.includes(parentPrompt)) {
          childRequests += 1;
        } else if (!delegated && messages.includes(parentPrompt)) {
          delegated = true;
          blocks = [
            {
              type: "tool_use",
              name: "task",
              input: {
                i: "Checking a finished consumer",
                context: "One lifecycle check; do not call tools.",
                tasks: [
                  { name: "LifetimeChild", task: assignment, solutionSpace: "Reply in one line." },
                ],
              },
            },
          ];
        }
      }
      return new Response(messageStream(blocks, `msg_lifetime_${++answered}`), {
        headers: { "content-type": "text/event-stream" },
      });
    });
    await writeStandinProfile(home, base, [
      "async:",
      "  enabled: false",
      "task:",
      "  workerThreads: 0",
      "  agentIdleTtlMs: 1",
    ]);
    const frames: object[] = [];
    const errors: object[] = [];
    cleanup.push(async () => {
      await writeFile(path.join(evidence, "frames.json"), `${JSON.stringify(frames, null, 2)}\n`);
      await writeFile(
        path.join(evidence, "requests.json"),
        `${JSON.stringify(requests, null, 2)}\n`
      );
    });
    const rpc = spawnRpc(
      omp,
      {
        extensions,
        home,
        workspace,
        sessions,
        env: {
          LEGION_PLUGIN_LIFETIME_REPORT: reportFile,
          ENVOY_URL: base,
        },
        onFrame: (frame) => {
          frames.push(frame);
          if ("type" in frame && frame.type === "extension_error") errors.push(frame);
        },
      },
      cleanup
    );
    await rpc.prompt("/plugin-lifetime-first before-child");
    const loaded = await readReports();
    const before = loaded.find(
      (report): report is LifetimeSnapshot =>
        report.kind === "snapshot" && report.phase === "before-child"
    );
    if (before === undefined) {
      throw new Error(`The parent wrote no initial lifetime report\n${await hostErrors(home)}`);
    }
    expect(before.sessionID).not.toBe("");
    expect(before.instances).toHaveLength(2);
    expect(before.instances.map(({ sessionID }) => sessionID)).toEqual([
      before.sessionID,
      before.sessionID,
    ]);
    expect(new Set(before.instances.map(({ id }) => id)).size).toBe(2);
    expect(loaded.filter((report) => report.kind === "factory")).toEqual([
      { kind: "factory", copy: "first", factory: "first:1" },
      { kind: "factory", copy: "later", factory: "later:1" },
      { kind: "factory", copy: "failing", factory: "failing:1" },
    ]);
    const initialFailures = loaded.filter((report) => report.kind === "factory-failed");
    expect(initialFailures).toHaveLength(1);
    expect(initialFailures[0]).toMatchObject({
      copy: "failing",
      factory: "failing:1",
      before: before.instances.map(({ id }) => ({ id, sessionID: "" })),
      after: before.instances.map(({ id }) => ({ id, sessionID: "" })),
      name: "Error",
      message: "lifetime probe refused tool registration",
    });
    const parentResources = loaded.filter(
      (report): report is Extract<LifetimeReport, { kind: "resources" }> =>
        report.kind === "resources" && report.agent === "main"
    );
    expect(parentResources.map(({ copy }) => copy)).toEqual(["first", "later"]);
    const collection = parentResources[0]?.skillPaths[0];
    if (collection === undefined) throw new Error("The parent's Legion copy gave no collection");
    expect(parentResources.map(({ skillPaths }) => skillPaths)).toEqual([
      [collection],
      [collection],
    ]);
    const expectedSkills = [...everyRowSkills().legion].sort();
    expect(readdirSync(collection).sort()).toEqual(expectedSkills);
    const targets = expectedSkills.map((name) => {
      expect(lstatSync(path.join(collection, name)).isSymbolicLink()).toBe(true);
      return realpathSync(path.join(collection, name, "SKILL.md"));
    });
    const otherOwner = otherOwnerOutcome(before);
    expect(before.attempts).toHaveLength(2 * reducerIds.length + envoyReducerIds.length);
    expectFirstRegistrations(before);
    expectHandoff(before, "later", reducerIds, otherOwner);
    // The failing copy hands Envoy's objects before its tool registration throws.
    expectHandoff(before, "failing", envoyReducerIds, otherOwner);
    expect(before.sharedIds).toEqual(reducerIds);

    await rpc.prompt(parentPrompt);
    await rpc.prompt("/plugin-lifetime-later after-child");
    const finished = await readReports();
    const after = finished.find(
      (report): report is LifetimeSnapshot =>
        report.kind === "snapshot" && report.phase === "after-child"
    );
    if (after === undefined) throw new Error("The parent wrote no post-disposal lifetime report");
    expect(delegated).toBe(true);
    expect(childRequests).toBe(1);
    expect(after.instances).toEqual(before.instances);
    expect(after.exitListeners).toBe(before.exitListeners);
    // The task subagent binds each copy again: each hands the objects the interface holds, which
    // the host registers again for the owner that registered them.
    const child: RegistrationAudit = {
      attempts: after.attempts.slice(before.attempts.length),
      registrations: after.registrations.slice(before.registrations.length),
      refusals: after.refusals.slice(before.refusals.length),
    };
    expect(after.attempts.slice(0, before.attempts.length)).toEqual([...before.attempts]);
    expect(after.registrations.slice(0, before.registrations.length)).toEqual([
      ...before.registrations,
    ]);
    expect(after.refusals.slice(0, before.refusals.length)).toEqual([...before.refusals]);
    expect(child.attempts).toHaveLength(2 * reducerIds.length + envoyReducerIds.length);
    expectHandoff(child, "first", reducerIds, "registered");
    expectHandoff(child, "later", reducerIds, otherOwner);
    expectHandoff(child, "failing", envoyReducerIds, otherOwner);
    expect(after.sharedIds).toEqual(reducerIds);
    expect(existsSync(collection)).toBe(true);
    expect(readdirSync(collection).sort()).toEqual(expectedSkills);
    expect(
      expectedSkills.map((name) => realpathSync(path.join(collection, name, "SKILL.md")))
    ).toEqual(targets);
    const childResources = finished.filter(
      (report): report is Extract<LifetimeReport, { kind: "resources" }> =>
        report.kind === "resources" && report.agent === "sub"
    );
    expect(childResources.map(({ factory }) => factory)).toEqual(["first:2", "later:2"]);
    expect(childResources.map(({ skillPaths }) => skillPaths)).toEqual([
      [collection],
      [collection],
    ]);
    const childSessionID = childResources[0]?.sessionID;
    expect(childSessionID).toBeString();
    expect(childSessionID).not.toBe(before.sessionID);
    expect(childResources.map(({ sessionID }) => sessionID)).toEqual([
      childSessionID,
      childSessionID,
    ]);
    const childStops = finished.filter(
      (report): report is Extract<LifetimeReport, { kind: "stopped" }> =>
        report.kind === "stopped" && report.agent === "sub"
    );
    expect(childStops.map(({ factory }) => factory).sort()).toEqual(["first:2", "later:2"]);
    expect(childStops.map(({ sessionID }) => sessionID)).toEqual([childSessionID, childSessionID]);
    expect(
      finished
        .filter((report) => report.kind === "evaluation")
        .map(({ copy }) => copy)
        .sort()
    ).toEqual(["failing", "first", "later"]);
    expect(finished.filter((report) => report.kind === "factory")).toHaveLength(6);
    const failures = finished.filter((report) => report.kind === "factory-failed");
    expect(failures.map(({ factory }) => factory)).toEqual(["failing:1", "failing:2"]);
    for (const failure of failures) {
      expect(failure.copy).toBe("failing");
      expect(failure.after).toEqual(failure.before);
      expect(failure.message).toBe("lifetime probe refused tool registration");
    }

    await rpc.end();
    await rpc.closed.catch(() => undefined);
    expect(await rpc.exited).toBe(0);
    const ended = await readReports();
    const claims = ended.filter((report) => report.kind === "claims");
    expect(claims.map(({ phase }) => phase)).toEqual(["before-later-stop", "after-both-stops"]);
    const [live, stopped] = claims;
    if (live === undefined || stopped === undefined)
      throw new Error("Missing shutdown claim reports");
    expect(live.own).toMatchObject({
      outcome: "rejected",
      message: expect.stringContaining("inbound messages are off for this session:"),
    });
    expect(live.own).not.toMatchObject({ name: "RoleClaimStoppingError" });
    expect(live.other).toEqual({
      outcome: "rejected",
      name: "Error",
      message: "Envoy has no active session for Legion role claim: lifetime-other-session",
    });
    expect(live.instances).toHaveLength(2);
    expect(live.instances[1]).toEqual(before.instances[1]);
    expect(live.instances.some(({ id }) => id === before.instances[0]?.id)).toBe(false);
    expect(stopped.own).toEqual({
      outcome: "rejected",
      name: "RoleClaimStoppingError",
      message: expect.stringContaining("resource-lifetime-role"),
    });
    expect(stopped.other).toEqual(live.other);
    expect(stopped.instances).toHaveLength(2);
    expect(stopped.instances.map(({ sessionID }) => sessionID)).toEqual([
      before.sessionID,
      before.sessionID,
    ]);
    for (const { id } of before.instances) {
      expect(stopped.instances.some((binding) => binding.id === id)).toBe(false);
    }
    expect(
      ended
        .filter(
          (report): report is Extract<LifetimeReport, { kind: "stopped" }> =>
            report.kind === "stopped" && report.agent === "main"
        )
        .map(({ factory }) => factory)
    ).toEqual(["first:1", "later:1"]);
    expect(ended.filter((report) => report.kind === "host-error")).toEqual([
      {
        kind: "host-error",
        message: "Failed to load extension",
        path: extensions[2],
        error: "Failed to load extension: lifetime probe refused tool registration",
      },
      {
        kind: "host-error",
        message: "Failed to bind extension",
        path: extensions[2],
        error: "Failed to load extension: lifetime probe refused tool registration",
      },
    ]);
    expect(errors).toEqual([]);
    expect(existsSync(collection)).toBe(false);
    for (const target of targets) expect(existsSync(target)).toBe(true);
  }
);
