import { expect, test } from "bun:test";
import { daemonLaunchedRole } from "./daemon-launched";

const bootToken = { LEGION_BOOT_TOKEN_FILE: "/var/run/legion/private/g1/LEGION_BOOT_TOKEN" };

test("a phase worker, a root architect and the daemon's controller are daemon-launched", () => {
  expect(daemonLaunchedRole({ ...bootToken, LEGION_ROLE: "tester" })).toBe(true);
  expect(daemonLaunchedRole({ ...bootToken, LEGION_ROLE: "architect" })).toBe(true);
  expect(daemonLaunchedRole({ ...bootToken, LEGION_CONTROLLER: "1" })).toBe(true);
  // The daemon hands the token as a value where it cannot hand a file.
  expect(daemonLaunchedRole({ LEGION_BOOT_TOKEN: "t", LEGION_ROLE: "merger" })).toBe(true);
});

test("the operator's controller and a person's own session are not", () => {
  // `legion controller start` drops the boot token from what it inherits, so a controller at a
  // terminal carries none: it keeps the interactive ask tool and the dispatch-first text.
  expect(daemonLaunchedRole({ LEGION_CONTROLLER: "1" })).toBe(false);
  expect(daemonLaunchedRole({})).toBe(false);
  // A person's shell under a worker's environment, with no Legion marker of its own.
  expect(daemonLaunchedRole(bootToken)).toBe(false);
  // A blank value is no marker: the daemon sets neither.
  expect(daemonLaunchedRole({ LEGION_BOOT_TOKEN: "", LEGION_ROLE: "tester" })).toBe(false);
  expect(daemonLaunchedRole({ ...bootToken, LEGION_ROLE: "" })).toBe(false);
});
