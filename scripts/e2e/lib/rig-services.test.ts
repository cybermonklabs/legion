import { expect, test } from "bun:test";
import path from "node:path";
import { calls, daemon, namesCallAndBound, rigScript, run, scenes } from "./rig-docker-harness";
import { scriptFunctions } from "./script-functions";

// The rig's services (rig-services.sh, tmux-deployment.sh, workflow.sh) on the backend the run
// chose: their Docker calls always go through rig_docker, and a call the daemon does not answer is
// never read as success.

const scene = scenes("rig-services");
const untilTrue = scriptFunctions(path.join(import.meta.dir, "rig.sh"))("until_true");

test("host services the run chose stay its services when a Docker daemon starts answering", () => {
  const dir = scene(daemon);
  const ran = run(
    dir,
    rigScript(
      dir,
      `choose_rig_backend
start_postgres
start_nats
echo '-- answers' >>"$LOG"; touch "$STATE/up"
db_value 'select 1' >/dev/null
rig_psql -i legion -X <<<'select 1' >/dev/null
stop_rig_services`
    )
  );
  expect({ code: ran.code, stderr: ran.stderr, calls: calls(ran.lines) }).toEqual({
    code: 0,
    stderr: "",
    calls: [
      "docker version",
      "legion-testpg ensure",
      "psql -X",
      "start_process nats",
      "-- answers",
      "psql -X",
      "psql -X",
      "legion-testpg stop",
      "stop_tree 4242",
      "end",
    ],
  });
});

test("a run that chose no backend stops no container and refuses its database reads", () => {
  const dir = scene(daemon);
  const ran = run(
    dir,
    rigScript(
      dir,
      `touch "$STATE/up"
stop_rig_services
db_value 'select 1'`
    )
  );
  expect({
    code: ran.code,
    servicesCalled: ran.lines.filter((line) => /^(docker|psql|legion-testpg) /.test(line)),
    namesTheChoice: ran.lines.some(
      (line) => line.startsWith("fail:") && line.includes("choose_rig_backend")
    ),
  }).toEqual({ code: 1, servicesCalled: [], namesTheChoice: true });
});

// until_true (lib/rig.sh) silences each poll, so a Docker call its bound ends must stop the wait
// itself: the next poll would wait on the same daemon, up to rig_service_wait.
for (const [what, start, silentCall] of [
  ["Postgres's readiness", "start_postgres", "exec"],
  ["NATS's readiness", "start_nats", "logs"],
] as const) {
  test(`the wait for ${what} stops at the first docker ${silentCall} its bound ends, naming it`, () => {
    const dir = scene(`case $1 in
  ${silentCall}) exec sleep 600 ;;
  run) echo cid ;;
  port) echo 127.0.0.1:5432 ;;
esac`);
    // The answered docker port shares rig_docker_wait with the silent poll, so the bound leaves a
    // loaded host's process start room.
    const ran = run(dir, rigScript(dir, `rig_backend=docker\n${untilTrue}\n${start}`, "5"));
    const failed = ran.lines.filter((line) => line.startsWith("fail:")).join("\n");
    // until_true's refusal counts its polls: one, not one per rig_service_wait's worth of them. The
    // run ending on its own (code 1) is the bound: without it the silent call holds the run until
    // SPAWN_LIMIT_MS kills it (code null), however slow the host is at the answered calls before.
    expect({
      code: ran.code,
      polls: Number(/after (\d+) polls/.exec(failed)?.[1]),
      namesIt: namesCallAndBound(failed, `docker ${silentCall}`, "5"),
    }).toEqual({ code: 1, polls: 1, namesIt: true });
  });
}

for (const [start, readiness] of [
  ["start_postgres", "docker exec"],
  ["start_nats", "docker logs"],
] as const) {
  for (const [how, end, bound] of [
    ["exit", "exit 137", "5"],
    ["signal", '(kill -KILL "$$")', "5"],
    ["deadline", "exec sleep 600", "2"],
  ] as const) {
    test(`${start} rejects the same port with status 137 from ${how}`, () => {
      const dir = scene(`case $1 in
  run) echo cid ;;
  port) echo 127.0.0.1:5432; echo port-written >>"$LOG"; ${end} ;;
  logs) echo 'Server is ready' ;;
esac`);
      const ran = run(
        dir,
        rigScript(dir, `rig_backend=docker\nif ${start}; then echo accepted >>"$LOG"; fi`, bound)
      );
      expect({
        code: ran.code,
        wrotePort: ran.lines.includes("port-written"),
        reachedReadiness: calls(ran.lines).includes(readiness),
        namesTheBound: namesCallAndBound(ran.lines.join("\n"), "docker port", bound),
      }).toEqual({ code: 1, wrotePort: true, reachedReadiness: false, namesTheBound: true });
      expect(ran.lines.find((line) => line.startsWith("fail:"))).toContain(`137 (${how},`);
    });
  }
}
