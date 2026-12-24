import { expect } from "bun:test";
import { mkdirSync, realpathSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { hostGate, hostTool } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

const gate = hostGate({ programs: ["python3"] });
const python = hostTool("python3");
const scratch = temporaryDirectories("job-select");

interface Route {
  label: string;
  tests: string[];
  declared_services: string[];
  requires: { tags: string[]; services: string[] };
  run: string | null;
  skip: string | null;
}

const clickhouse = "//bazel/clickhouse:server";
const eventNats = "//bazel/nats:server_event_store";
const replicas = "//bazel/clickhouse:replicas";

function route(label: string, tests: string[], services: string[], missing: string[] = []): Route {
  return {
    label,
    tests,
    declared_services: services,
    requires: { tags: [], services: missing },
    run: null,
    skip: null,
  };
}

function select(routes: Record<string, Route[] | null>, names: string[], supportsExchange = true) {
  if (python === null) throw new Error("python3 is not on this host");
  const root = scratch();
  const file = join(root, "routes.json");
  writeFileSync(file, JSON.stringify(routes));
  const program = join(import.meta.dir, "daemon-go-job-fixtures.py");
  const result = Bun.spawnSync(
    [
      python,
      "-c",
      `
import runpy, sys
from pathlib import Path
from unittest.mock import patch
sys.argv = sys.argv[1:]
sys.path.insert(0, str(Path(sys.argv[0]).parent))
runpy.run_path(sys.argv[0])
with patch('daemon_go_job_test_selection.clickhouse_exchange_supported', return_value=${supportsExchange ? "True" : "False"}):
    runpy.run_path(sys.argv[0], run_name='__main__')
`,
      program,
      "--select",
      file,
      root,
      ...Object.keys(routes),
    ],
    {
      stdin: Buffer.from(JSON.stringify(names)),
      env: { ...process.env, PYTHONDONTWRITEBYTECODE: "1" },
    }
  );
  expect(result.stderr.toString()).toBe("");
  expect(result.exitCode).toBe(0);
  return JSON.parse(result.stdout.toString());
}

gate.test("selected tests start only their own services and keep ordinary alternatives", () => {
  const service = route(
    "//store:event_store",
    ["TestReal", "TestAlsoPure", "TestOtherReal"],
    [clickhouse, eventNats]
  );
  const unsupported = route(
    "//store:replica_store",
    ["TestReplica"],
    [eventNats, replicas],
    [replicas]
  );
  const pure = route("//store:pure", ["TestAlsoPure"], []);
  const result = select({ "./store": [service, unsupported, pure], "./other": null }, [
    "TestReal",
    "TestReplica",
    "TestAlsoPure",
    "TestOtherReal",
  ]);
  expect(result.groups).toEqual(
    expect.arrayContaining([
      { packages: ["./store"], tests: ["TestReal"], declared_services: [clickhouse, eventNats] },
      {
        packages: ["./store"],
        tests: ["TestOtherReal"],
        declared_services: [clickhouse, eventNats],
      },
      { packages: ["./store"], tests: ["TestAlsoPure"], declared_services: [] },
      {
        packages: ["./other"],
        tests: ["TestReal", "TestReplica", "TestAlsoPure", "TestOtherReal"],
        declared_services: [],
      },
    ])
  );
  expect(result.groups).toHaveLength(4);
  expect(result.ci_only).toEqual({
    TestReplica: [
      {
        package: "./store",
        targets: [{ label: "//store:replica_store", requires: { tags: [], services: [replicas] } }],
      },
    ],
  });
});

gate.test("disabled NATS does not start ClickHouse for a blocked test", () => {
  const result = select(
    {
      "./store": [route("//store:event_store", ["TestReal"], [clickhouse, eventNats], [eventNats])],
    },
    ["TestReal"]
  );
  expect(result.groups).toEqual([]);
  expect(result.ci_only.TestReal[0].targets[0].requires.services).toEqual([eventNats]);
});

gate.test(
  "a ClickHouse capability failure leaves pure alternatives and other services runnable",
  () => {
    const result = select(
      {
        "./store": [
          route(
            "//store:volume",
            ["TestVolume", "TestAlsoPure"],
            ["//bazel/clickhouse:server_volume"]
          ),
          route("//store:pure", ["TestAlsoPure"], []),
          route("//store:nats", ["TestNats"], [eventNats]),
        ],
      },
      ["TestVolume", "TestAlsoPure", "TestNats"],
      false
    );
    expect(result.groups).toEqual([
      { packages: ["./store"], tests: ["TestNats"], declared_services: [eventNats] },
      { packages: ["./store"], tests: ["TestAlsoPure"], declared_services: [] },
    ]);
    expect(Object.keys(result.ci_only)).toEqual(["TestVolume"]);
    expect(result.ci_only.TestVolume[0].targets[0].requires.capabilities[0].operation).toBe(
      "renameat2 RENAME_EXCHANGE"
    );
  }
);

for (const ownConfig of [false, true]) {
  gate.test(
    `service input lookup ${ownConfig ? "keeps the checkout's" : "uses the staged"} downloader config`,
    () => {
      if (python === null) throw new Error("python tool missing");
      const root = scratch();
      const program = join(import.meta.dir, "daemon-go-job-fixtures.py");
      const stagedConfig = join(
        dirname(realpathSync(program)),
        "../../../.github/actions/setup-bazel/downloader.cfg"
      );
      if (ownConfig) {
        writeFileSync(join(root, ".bazelrc"), "common --downloader_config=local.cfg\n");
      }
      const result = Bun.spawnSync(
        [
          python,
          "-c",
          `
import json, runpy, sys
from pathlib import Path
from types import SimpleNamespace
program = Path(sys.argv[1])
sys.path.insert(0, str(program.parent))
service_inputs = runpy.run_path(str(program))["service_inputs"]
service = ${JSON.stringify(eventNats)}
rules = {service: SimpleNamespace(attrs={"env": {"stringDictValue": []}})}
scope = service_inputs.__globals__
scope["RuleGraph"] = SimpleNamespace(load=lambda **_: SimpleNamespace(rules=rules))
def build_outputs(bazel, flags, targets):
    assert targets == ["//bazel/redpanda:connect", "//bazel/tools:nats_server_2_15_4"], targets
    print(json.dumps(flags))
    paths = {}
    for target in targets:
        path = Path.cwd() / target.split(":")[1]
        path.write_text("#!/bin/sh\\nexit 0\\n")
        path.chmod(0o755)
        paths[target] = path
    return paths, Path.cwd()
scope["build_outputs"] = build_outputs
service_inputs(Path.cwd() / "service-inputs.json", [service])
`,
          program,
        ],
        { cwd: root, env: { PATH: process.env.PATH, PYTHONDONTWRITEBYTECODE: "1" } }
      );
      expect(result.stderr.toString()).toContain("Bazel service input preparation:");
      expect(result.exitCode).toBe(0);
      expect(JSON.parse(result.stdout.toString())).toEqual(
        ownConfig ? [] : [`--downloader_config=${stagedConfig}`]
      );
    }
  );
}

function sampleMemory(statuses: string[], cgroupFiles: Record<string, number> = {}) {
  if (python === null) throw new Error("python3 is not on this host");
  const root = scratch();
  const program = join(import.meta.dir, "daemon-go-job-event-store.py");
  const cgroup = join(root, "cgroup");
  for (const [name, value] of Object.entries(cgroupFiles)) {
    const path = join(cgroup, name);
    mkdirSync(dirname(path), { recursive: true });
    writeFileSync(path, `${value}\n`);
  }
  const result = Bun.spawnSync(
    [
      python,
      "-c",
      `
import json, runpy, sys
from pathlib import Path
measurements = runpy.run_path(sys.argv[1])['Measurements'](Path(sys.argv[2]), {})
proc = Path(sys.argv[2]) / '42'
proc.mkdir()
for status in json.load(sys.stdin):
    (proc / 'status').write_text(status)
    measurements.sample_process(proc, 'test server', 'service')
measurements.sample_cgroup(Path(sys.argv[2]) / 'cgroup')
print(json.dumps({'processes': measurements.process_readings(), 'cgroup': measurements.cgroup_readings()}))
`,
      program,
      root,
    ],
    { stdin: Buffer.from(JSON.stringify(statuses)) }
  );
  if (result.exitCode !== 0) throw new Error(result.stderr.toString());
  return JSON.parse(result.stdout.toString());
}

gate.test("reports UNKNOWN when a process has no resident memory fields", () => {
  const { processes } = sampleMemory(["Name:\ttest server\nThreads:\t1\n"]);
  expect(processes).toEqual([
    {
      group: "service",
      pid: 42,
      process: "test server",
      peak: "UNKNOWN",
      reason: "Neither VmHWM nor VmRSS is readable in the process status.",
    },
  ]);
});

gate.test(
  "labels a sampled resident memory maximum separately from a kernel high-water mark",
  () => {
    const samples = ["VmRSS:\t40 kB\n", "VmRSS:\t65 kB\n", "VmRSS:\t45 kB\n"];
    const sampled = sampleMemory(samples);
    expect(sampled.processes[0]).toMatchObject({ peak: 65, source: "sampled VmRSS" });
    const peak = sampleMemory([...samples, "VmHWM:\t70 kB\nVmRSS:\t50 kB\n"]);
    expect(peak.processes[0]).toMatchObject({ peak: 70, source: "VmHWM" });
  }
);

gate.test("does not count a current cgroup reading as a kernel high-water mark", () => {
  const v2 = sampleMemory([], { "memory.peak": 200, "memory.current": 100 });
  expect(v2.cgroup.high_water).toEqual({ bytes: 200, source: "memory.peak" });
  expect(v2.cgroup.sampled).toEqual({ bytes: 100, source: "sampled memory.current" });
  const v1 = sampleMemory([], { "memory/memory.max_usage_in_bytes": 300 });
  expect(v1.cgroup.high_water).toEqual({
    bytes: 300,
    source: "memory/memory.max_usage_in_bytes",
  });
  const sampled = sampleMemory([], { "memory.current": 100 });
  expect(sampled.cgroup.high_water).toMatchObject({ bytes: "UNKNOWN", reason: expect.any(String) });
  expect(sampled.cgroup.sampled).toEqual({ bytes: 100, source: "sampled memory.current" });
  expect(sampled.processes).toEqual([
    { peak: "UNKNOWN", reason: "No service process was visible during sampling." },
  ]);
});
