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

// The run's Postgres container (start_docker_postgres) and its queries (rig_psql): their start,
// and their staying the run's own when the daemon stops answering. Two rows, since each starts many
// processes and a loaded host makes every one slow.

const scene = scenes("rig-containers");

test("the Postgres container the run chose starts through rig_docker while the daemon answers", () => {
  const dir = scene(daemon);
  const ran = run(
    dir,
    rigScript(
      dir,
      `touch "$STATE/up"
choose_rig_backend
start_docker_postgres
printf 'dsn %s\\n' "$(pg_dsn legion)" >>"$LOG"`,
      "5"
    )
  );
  const started = ran.lines.find((line) => line.startsWith("docker run "));
  expect({
    code: ran.code,
    stderr: ran.stderr,
    calls: calls(ran.lines),
    // No host port: the run reaches the container at its bridge address.
    network: started?.includes(" --network bridge ") && !/ -p /.test(started),
  }).toEqual({
    code: 0,
    stderr: "",
    calls: [
      "docker version",
      "docker context",
      "docker run",
      "docker exec",
      "docker inspect",
      "dial 172.17.0.2",
      "docker exec",
      "dsn postgres://legion:p@172.17.0.2:5432/legion?sslmode=disable",
      "end",
    ],
    network: true,
  });
});

// The calls the daemon answers come first, so their logged lines show what each call asked; the
// calls after it stops answering are read from rig_docker's notices, one per call its bound ended,
// and timed from the rig's own clock, apart from the answered calls a loaded host makes slow.
test("the run's container queries stay on its container, each call bounded, when the daemon stops answering", () => {
  const dir = scene(daemon);
  const ran = run(
    dir,
    rigScript(
      dir,
      `touch "$STATE/up"
choose_rig_backend
rig_psql legion -X -c 'select 1' >/dev/null
rig_psql -i legion -X <<<'select 1' >/dev/null
echo '-- silent' >>"$LOG"; echo "clock $EPOCHREALTIME" >>"$LOG"; touch "$STATE/silent"
rig_docker_wait=0.5
rig_psql legion -X -c 'select 1' >/dev/null || echo 'rig_psql failed' >>"$LOG"
rig_psql -i legion -X <<<'select 1' >/dev/null || echo 'rig_psql -i failed' >>"$LOG"
echo "clock $EPOCHREALTIME" >>"$LOG"`,
      "5"
    )
  );
  const silent = ran.lines.indexOf("-- silent");
  const answered = ran.lines.slice(0, silent);
  const execs = answered.filter((line) => line.startsWith("docker exec"));
  const clock = ran.lines
    .filter((line) => line.startsWith("clock "))
    .map((line) => Number(line.split(" ")[1]));
  expect({
    code: ran.code,
    silentPhaseWithinBounds: clock.length === 2 && clock[1] - clock[0] < ENDED_AT_BOUND_S,
    answered: calls(answered),
    // rig_psql keeps its stdin; with -i it hands the query on stdin to the container's psql.
    stdin: execs.map((line) => line.split(" ")[2]),
    afterSilence: ran.lines
      .slice(silent + 1)
      .filter((line) => !line.startsWith("docker ") && !line.startsWith("clock ")),
    bounded: ran.stderr.split("\n").filter((line) => namesCallAndBound(line, "docker exec", "0.5"))
      .length,
  }).toEqual({
    code: 0,
    silentPhaseWithinBounds: true,
    answered: ["docker version", "docker exec", "docker exec"],
    stdin: ["pg-test", "-i"],
    afterSilence: ["rig_psql failed", "rig_psql -i failed", "end"],
    bounded: 2,
  });
});
