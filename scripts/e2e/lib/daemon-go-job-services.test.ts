import { expect } from "bun:test";
import { writeFileSync } from "node:fs";
import { join } from "node:path";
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

function select(routes: Record<string, Route[]>, names: string[]) {
  if (python === null) throw new Error("python3 is not on this host");
  const file = join(scratch(), "routes.json");
  writeFileSync(file, JSON.stringify(routes));
  const program = join(import.meta.dir, "daemon-go-job-fixtures.py");
  const result = Bun.spawnSync([python, program, "--select", file], {
    stdin: Buffer.from(JSON.stringify(names)),
    env: { ...process.env, PYTHONDONTWRITEBYTECODE: "1" },
  });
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
  const result = select({ "./store": [service, unsupported, pure], "./other": [] }, [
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
