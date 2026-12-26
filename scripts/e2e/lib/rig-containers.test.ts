import { expect, test } from "bun:test";
import {
  calls,
  daemon,
  ENDED_AT_BOUND_S,
  namesCallAndBound,
  rigScript,
  run,
  scenes,
} from "./rig-docker-harness";

// Containers the run chose: their start, and their staying the run's services when the daemon stops
// answering. Two rows, since each starts many processes and a loaded host makes every one slow.

const scene = scenes("rig-containers");

test("containers the run chose start and stop through rig_docker while the daemon answers", () => {
  const dir = scene(daemon);
  const ran = run(
    dir,
    rigScript(
      dir,
      `touch "$STATE/up"
choose_rig_backend
start_postgres
start_nats
stop_rig_services`,
      "5"
    )
  );
  expect({ code: ran.code, stderr: ran.stderr, calls: calls(ran.lines) }).toEqual({
    code: 0,
    stderr: "",
    calls: [
      "docker version",
      "docker run",
      "docker port",
      "docker exec",
      "docker exec",
      "docker run",
      "docker port",
      "docker logs",
      "docker rm",
      "end",
    ],
  });
});

// The calls the daemon answers come first, so their logged lines show what each call asked; the
// calls after it stops answering are read from rig_docker's notices, one per call its bound ended,
// and timed from the rig's own clock, apart from the answered calls a loaded host makes slow.
test("containers the run chose stay its services, each call bounded, when the daemon stops answering", () => {
  const dir = scene(daemon);
  const ran = run(
    dir,
    rigScript(
      dir,
      `touch "$STATE/up"
choose_rig_backend
db_value 'select 1' >/dev/null
rig_psql -i legion -X <<<'select 1' >/dev/null
echo '-- silent' >>"$LOG"; echo "clock $EPOCHREALTIME" >>"$LOG"; touch "$STATE/silent"
rig_docker_wait=0.5
db_value 'select 1' >/dev/null || echo 'db_value failed' >>"$LOG"
rig_psql -i legion -X <<<'select 1' >/dev/null || echo 'rig_psql failed' >>"$LOG"
stop_rig_services
echo "clock $EPOCHREALTIME" >>"$LOG"`,
      "5"
    )
  );
  const silent = ran.lines.indexOf("-- silent");
  const answered = ran.lines.slice(0, silent);
  const execs = answered.filter((line) => line.startsWith("docker exec"));
  const notices = (call: string) =>
    ran.stderr.split("\n").filter((line) => namesCallAndBound(line, call, "0.5")).length;
  const clock = ran.lines
    .filter((line) => line.startsWith("clock "))
    .map((line) => Number(line.split(" ")[1]));
  expect({
    code: ran.code,
    silentPhaseWithinBounds: clock.length === 2 && clock[1] - clock[0] < ENDED_AT_BOUND_S,
    answered: calls(answered),
    // db_value keeps its stdin; rig_psql -i hands the query on stdin to the container's psql.
    stdin: execs.map((line) => line.split(" ")[2]),
    afterSilence: ran.lines
      .slice(silent + 1)
      .filter((line) => !line.startsWith("docker ") && !line.startsWith("clock ")),
    bounded: { exec: notices("docker exec"), rm: notices("docker rm") },
    // Cleanup that could not remove the containers says which, for the operator and the next run.
    warnsOfBoth: ran.stderr
      .split("\n")
      .some((line) => line.includes("pg-test") && line.includes("nats-test")),
  }).toEqual({
    code: 0,
    silentPhaseWithinBounds: true,
    answered: ["docker version", "docker exec", "docker exec"],
    stdin: ["pg-test", "-i"],
    afterSilence: ["db_value failed", "rig_psql failed", "end"],
    bounded: { exec: 2, rm: 1 },
    warnsOfBoth: true,
  });
});
