import { expect, test } from "bun:test";
import path from "node:path";
import { hostTool, skipWithout } from "@legion/test-fixtures/host-tools";
import {
  ENDED_AT_BOUND_S,
  namesCallAndBound,
  rigFunctions,
  run,
  scenes,
} from "./rig-docker-harness";

// rig_docker (rig-services.sh) on its own: it runs docker only where the run chose Docker, and
// ends each call at its bound, saying so.

const scene = scenes("rig-docker");

for (const [chose, backend] of [
  ["no backend", ""],
  ["host services", "host"],
] as const) {
  test(`rig_docker runs no docker where the run chose ${chose}`, () => {
    const dir = scene("exit 0");
    const ran = run(
      dir,
      `rig_backend=${backend} rig_docker_wait=5\n${rigFunctions("rig_docker")}\nrig_docker ps\necho "status $?" >>"$LOG"`
    );
    expect({ lines: ran.lines, namesTheChoice: ran.stderr.includes("choose_rig_backend") }).toEqual(
      {
        lines: ["status 2"],
        namesTheChoice: true,
      }
    );
  });
}

// A call its bound kills may die before the fake client logs it on a loaded host, so these rows
// read rig_docker's own status and notice, not the fake's log line of the killed call.
test("rig_docker ends a call the daemon does not answer at its bound, and says so", () => {
  const dir = scene("exec sleep 600");
  const ran = run(
    dir,
    `rig_backend=docker rig_docker_wait=0.5\n${rigFunctions("rig_docker")}\nrig_docker ps\necho "status $?" >>"$LOG"`
  );
  expect({
    status: ran.lines.filter((line) => line.startsWith("status")),
    withinBound: ran.seconds < ENDED_AT_BOUND_S,
    saysSo: namesCallAndBound(ran.stderr, "docker ps", "0.5"),
  }).toEqual({ status: ["status 137"], withinBound: true, saysSo: true });
});

test("rig_docker --within bounds the call by its own seconds", () => {
  const dir = scene("exec sleep 600");
  const ran = run(
    dir,
    `rig_backend=docker rig_docker_wait=600\n${rigFunctions("rig_docker")}\nrig_docker --within 0.5 logs x\necho "status $?" >>"$LOG"`
  );
  expect({
    status: ran.lines.filter((line) => line.startsWith("status")),
    withinBound: ran.seconds < ENDED_AT_BOUND_S,
    saysSo: namesCallAndBound(ran.stderr, "docker logs", "0.5"),
  }).toEqual({ status: ["status 137"], withinBound: true, saysSo: true });
});

// The real client against a socket that accepts the connection and never replies, the daemon
// that held the probes and the single-node rig's calls forever before this choke point.
test.skipIf(skipWithout("docker"))(
  "rig_docker and docker_daemon end at their bound with the real client and a daemon that never replies",
  () => {
    const dir = scene("");
    const socket = path.join(dir, "silent.sock");
    const listener = Bun.listen({ unix: socket, socket: { data() {} } });
    try {
      const client = path.dirname(hostTool("docker") as string);
      const env = { PATH: `${client}:/usr/bin:/bin`, DOCKER_HOST: `unix://${socket}`, HOME: dir };
      const call = run(
        dir,
        `rig_backend=docker rig_docker_wait=1\n${rigFunctions("rig_docker")}\nrig_docker version\necho "status $?" >>"$LOG"`,
        env
      );
      const probe = run(
        scene(""),
        `${rigFunctions("docker_daemon")}\ndocker_daemon 1\necho "probe $?" >>"$LOG"`,
        env
      );
      expect({
        call: call.lines,
        callWithinBound: call.seconds < ENDED_AT_BOUND_S,
        saysSo: namesCallAndBound(call.stderr, "docker version", "1"),
        probe: probe.lines,
        probeWithinBound: probe.seconds < ENDED_AT_BOUND_S,
      }).toEqual({
        call: ["status 137"],
        callWithinBound: true,
        saysSo: true,
        probe: ["probe 137"],
        probeWithinBound: true,
      });
    } finally {
      listener.stop(true);
    }
  }
);
