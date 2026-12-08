import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { readFileSync, rmSync } from "node:fs";
import { join, resolve } from "node:path";
import { captureEnvironment, type EnvironmentRestore } from "@legion/test-fixtures/environment";
import {
  FIXTURE_REGISTER,
  fileId,
  loadRegister,
} from "../packages/contracts/scripts/contracts-register";
import { fixtureSuite, write } from "./contracts/fixture";
import { formatProblems } from "./contracts/problems";
import { replayProblems } from "./contracts/replay";
import { checkContracts } from "./contracts/run";

const root = resolve(import.meta.dir, "..");
const ID = "contracts-test-replay";
const REGISTER = `packages/envoy/contracttest/testdata/register/${ID}.yaml`;
const PIN = `packages/envoy/contracttest/testdata/register/${ID}.pin`;
const RECORDING = `contracts/replay/${ID}/fixture_replay_test_2/answer.json`;

// These rows run the replay check of contracts:check through the fixture register.
// The fixture suite commits both recordings before pointing origin/main at that commit.
describe("replay recordings follow the fixture register", () => {
  const files = Object.fromEntries(
    [REGISTER, PIN, `contracts/replay/${ID}/fixture_replay_test_1/answer.json`, RECORDING].map(
      (path) => [path, readFileSync(join(root, path), "utf8")]
    )
  );
  const suite = fixtureSuite("contracts-replay", files);
  const hostVersionControl = Object.keys(process.env).filter((name) => /^(GIT|JJ)_/.test(name));
  let restore: EnvironmentRestore | undefined;
  beforeAll(() => {
    restore = captureEnvironment([...Object.keys(suite.environment), ...hostVersionControl]);
    for (const name of hostVersionControl) delete process.env[name];
    Object.assign(process.env, suite.environment);
  });
  afterAll(() => restore?.());

  function check(tree: string) {
    return replayProblems(tree, loadRegister(tree, FIXTURE_REGISTER), FIXTURE_REGISTER);
  }

  function failsNaming(tree: string, ...named: string[]) {
    const problems = check(tree);
    const output = formatProblems(problems);
    expect(problems.length).toBeGreaterThan(0);
    for (const part of named) expect(output).toContain(part);
    console.error(output);
  }

  test("passes on the head's recordings and pin, apart from the production register", () => {
    const tree = suite.copy();
    expect(loadRegister(tree).map(fileId)).not.toContain(ID);
    expect(check(tree)).toEqual([]);
  });

  test("passes on added recordings", () => {
    const tree = suite.copy();
    write(tree, `contracts/replay/${ID}/fixture_replay_test_3/answer.json`, "{}\n");
    expect(check(tree)).toEqual([]);
  });

  test("fails naming a pin with no recording directory", () => {
    const tree = suite.copy();
    write(tree, PIN, "fixture:replay/test@3\n");
    failsNaming(tree, PIN, `contracts/replay/${ID}/fixture_replay_test_3`);
  });

  test("fails naming one changed byte of a committed recording", () => {
    const tree = suite.copy();
    const bytes = readFileSync(join(tree, RECORDING));
    bytes[0] = (bytes[0] ?? 0) ^ 1;
    write(tree, RECORDING, bytes.toString("utf8"));
    failsNaming(tree, RECORDING, "changed");
  });

  test("fails naming a deleted recording", () => {
    const tree = suite.copy();
    rmSync(join(tree, RECORDING));
    failsNaming(tree, RECORDING, "deleted");
  });

  // The full command path must call the same rule, not only these rows.
  test("contracts:check includes the replay rule", async () => {
    const tree = suite.copy();
    write(tree, PIN, "fixture:replay/test@3\n");
    expect(await checkContracts(tree, { register: FIXTURE_REGISTER })).toContainEqual(
      expect.objectContaining({ kind: "replay", message: expect.stringContaining(PIN) })
    );
  }, 120_000);
});
