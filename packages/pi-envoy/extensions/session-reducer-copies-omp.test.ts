import { afterEach, expect, test } from "bun:test";
import { createHash } from "node:crypto";
import { link, mkdir, readFile, symlink, writeFile } from "node:fs/promises";
import * as path from "node:path";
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
  "pi-envoy.askgate-experiment",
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
  "pi-legion.phase-stall",
  "pi-legion.workspace-notices",
];

interface Registration {
  readonly copy: string;
  readonly id: string;
}
interface Report {
  readonly copy: string;
  readonly role: typeof role;
  readonly stall: typeof stall;
  readonly localRoleIsCanonical: boolean;
  readonly localStallIsCanonical: boolean;
  readonly reads: readonly { readonly id: string; readonly canonical: boolean }[];
  readonly factories: readonly string[];
  readonly attempts: readonly Registration[];
  readonly registrations: readonly Registration[];
  readonly loadErrors: readonly unknown[];
  readonly publishers: readonly string[];
  readonly sharedIds: readonly string[];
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
  attempts: [], registrations: [], factories: [], loadErrors: []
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
        audit.attempts.push({ copy, id: reducer.id });
        // Not a stand-in: let the compiled host enforce its owner rule and register this object.
        const result = pi.registerSessionReducer(reducer, settings);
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
      const [first] = (await readFile(reportFile, "utf8"))
        .trim()
        .split("\n")
        .map((line) => JSON.parse(line) as Report);
      if (first === undefined) throw new Error("The first plugin copy wrote no reducer report");
      // Checked BEFORE sending the later command: the double-registration control must fail on
      // the host's duplicate-owner refusal, not on an unknown command or a missing later report.
      expect(first.loadErrors, "the actual host must load both plugin copies").toEqual([]);
      expect(first.factories).toEqual(["first", "later"]);
      expect(first.attempts).toEqual(first.registrations);
      expect(first.registrations.map(({ id }) => id).sort()).toEqual(reducerIds);
      expect(first.registrations.every(({ copy }) => copy === "first")).toBe(true);
      expect(first.sharedIds).toEqual(reducerIds);
      expect(first.publishers).toHaveLength(2);
      expect(first.role).toEqual(role);
      expect(first.stall).toEqual(stall);
      expect(first.localRoleIsCanonical).toBe(true);
      expect(first.localStallIsCanonical).toBe(true);

      await rpc.prompt("/reducer-copy-later");
      const reports = (await readFile(reportFile, "utf8"))
        .trim()
        .split("\n")
        .map((line) => JSON.parse(line) as Report);
      expect(reports).toHaveLength(2);
      const later = reports[1];
      if (later === undefined) throw new Error("The later plugin copy wrote no reducer report");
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
        expect(report.registrations.filter(({ id }) => id === "pi-envoy.role-record")).toEqual([
          { copy: "first", id: "pi-envoy.role-record" },
        ]);
        expect(report.registrations.filter(({ id }) => id === "pi-legion.phase-stall")).toEqual([
          { copy: "first", id: "pi-legion.phase-stall" },
        ]);
      }
      await rpc.end();
      expect(errors).toEqual([]);
    }
  );
}
