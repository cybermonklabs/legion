import { expect, test } from "bun:test";
import { calls, daemon, rigScript, run, scenes } from "./rig-docker-harness";

// The rig's services (rig-services.sh, tmux-deployment.sh, workflow.sh): the tmux rig starts no
// container, even where the run chose Docker.

const scene = scenes("rig-services");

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
