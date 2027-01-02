import { expect, test } from "bun:test";
import path from "node:path";
import { calls, daemon, namesCallAndBound, rigScript, run, scenes } from "./rig-docker-harness";
import { scriptFunctions } from "./script-functions";

// The rig's services (rig-services.sh, tmux-deployment.sh, workflow.sh): the tmux rig starts no
// container, and every Docker call of start_docker_postgres goes through rig_docker, where a call
// the daemon does not answer is never read as success.

const scene = scenes("rig-services");
const untilTrue = scriptFunctions(path.join(import.meta.dir, "rig.sh"))("until_true");

test("the tmux rig's Postgres and NATS start no container even where the run chose Docker", () => {
  const dir = scene(daemon);
  const ran = run(
    dir,
    rigScript(
      dir,
      `touch "$STATE/up"
choose_rig_backend
start_postgres
start_nats
db_value 'select 1' >/dev/null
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
      "psql -X",
      "legion-testpg stop",
      "stop_tree 4242",
      "end",
    ],
  });
});

test("a run that chose no backend stops no container and rig_psql refuses its database reads", () => {
  const dir = scene(daemon);
  const ran = run(
    dir,
    rigScript(
      dir,
      `touch "$STATE/up"
stop_rig_services
rig_psql legion -X -c 'select 1'`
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
test("the wait for Postgres's readiness stops at the first docker exec its bound ends, naming it", () => {
  const dir = scene(`case $1 in
  exec) exec sleep 600 ;;
  context) echo unix:///var/run/docker.sock ;;
  run) echo cid ;;
esac`);
  // The answered calls share rig_docker_wait with the silent poll, so the bound leaves a loaded
  // host's process start room.
  const ran = run(
    dir,
    rigScript(dir, `rig_backend=docker\n${untilTrue}\nstart_docker_postgres`, "5")
  );
  const failed = ran.lines.filter((line) => line.startsWith("fail:")).join("\n");
  const readinessCalls = ran.lines.filter((line) => line.startsWith("docker exec "));
  expect({
    code: ran.code,
    calls: readinessCalls.length,
    deadline: /\bdeadline\b/.test(failed) && /\b137\b/.test(failed),
    namesIt: namesCallAndBound(failed, "docker exec", "5"),
  }).toEqual({ code: 1, calls: 1, deadline: true, namesIt: true });
});

// start_docker_postgres reads two answers it acts on: the Docker context's endpoint, which decides
// whether the run may reach the container at all, and the container's bridge address, which the
// run dials and names in every DSN.
for (const [read, call, answer, next] of [
  ["the Docker context's endpoint", "docker context", "unix:///var/run/docker.sock", "docker run"],
  ["the bridge address", "docker inspect", "172.17.0.2", "dial"],
] as const) {
  for (const [how, end, bound] of [
    ["exit", "exit 137", "5"],
    ["signal", '(kill -KILL "$$")', "5"],
    ["deadline", "exec sleep 600", "2"],
  ] as const) {
    test(`start_docker_postgres rejects ${read} with status 137 from ${how}`, () => {
      const verb = call.split(" ")[1];
      const dir = scene(`case $1 in
  run) echo cid ;;
  exec) exit 0 ;;
  context) ${verb === "context" ? `echo ${answer}; echo answer-written >>"$LOG"; ${end}` : `echo unix:///var/run/docker.sock`} ;;
  inspect) ${verb === "inspect" ? `echo ${answer}; echo answer-written >>"$LOG"; ${end}` : "echo 172.17.0.2"} ;;
esac`);
      const ran = run(
        dir,
        rigScript(
          dir,
          `rig_backend=docker\nif start_docker_postgres; then echo accepted >>"$LOG"; fi`,
          bound
        )
      );
      expect({
        code: ran.code,
        wroteAnswer: ran.lines.includes("answer-written"),
        reachedNext: ran.lines.some((line) => line.startsWith(`${next} `)),
        namesTheBound: namesCallAndBound(ran.lines.join("\n"), call, bound),
      }).toEqual({ code: 1, wroteAnswer: true, reachedNext: false, namesTheBound: true });
      expect(ran.lines.find((line) => line.startsWith("fail:"))).toContain(`137 (${how},`);
    });
  }
}
