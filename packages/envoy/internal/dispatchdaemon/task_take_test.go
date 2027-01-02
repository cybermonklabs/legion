package dispatchdaemon

import "testing"

const taskWritePath = "/legion/v1/tasks/take"
const taskBody = `{"issue":"DSP-2","task":"build"}`

func takeBuild() TaskTakeOptions { return TaskTakeOptions{Issue: "DSP-2", Task: "build"} }

func TestTaskTake(t *testing.T) {
	cli, _, daemon, dispatch := setupClient(t, nil)
	answer, err := cli.TaskTake(t.Context(), takeBuild())
	if err != nil {
		t.Error(err)
	}
	wantJSON(t, answer, `{"issue":"DSP-2","task":"build","attempt":"attempt-7"}`)
	dispatch.noCalls(t)
	wantCall(t, daemon, taskWritePath, taskBody)
}

func TestTaskTakeDryRun(t *testing.T) {
	cli, env, daemon, dispatch := setupClient(t, nil)
	delete(env, "AGENT_SECRETS_KEY_DIR")
	options := takeBuild()
	options.DryRun = true
	answer, err := cli.TaskTake(t.Context(), options)
	if err != nil {
		t.Error(err)
	}
	wantJSON(t, answer, `{"method":"POST","path":"/legion/v1/tasks/take","body":`+taskBody+`}`)
	dispatch.noCalls(t)
	daemon.check(t, 0, 0)
}

func TestTaskTakeWithLauncher(t *testing.T) {
	cli, env, daemon, dispatch := setupClient(t, nil)
	checkLauncher(t, func(path string) {
		env["ENVOY_LAUNCHER_SOCKET"] = path
		if _, err := cli.TaskTake(t.Context(), takeBuild()); err != nil {
			t.Error(err)
		}
	})
	dispatch.noCalls(t)
	wantCall(t, daemon, taskWritePath, taskBody)
}
