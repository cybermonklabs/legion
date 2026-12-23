package testwait

import (
	"bytes"
	"os"
	"os/exec"
	"testing"
	"time"
)

const childWaitDelay = 10 * time.Second

func SetUpDone(t testing.TB) {
	t.Helper()
	end, bounded := GiveUpAt(t)
	if !bounded {
		t.Fatalf("testwait: %s: SetUpDone has no moment to give up at: the child has no deadline, and a child its parent runs (RunChild) takes the hang guard its parent gives it as its -timeout", t.Name())
	}
	useStepClock(t, end, end.Add(margin))
}

func RunChild(t testing.TB, binary string, guard time.Duration, run string, env ...string) (stdout, stderr string, err error) {
	t.Helper()
	ctx := Context(t)
	child := exec.CommandContext(ctx, binary, "-test.run="+run, "-test.v", "-test.timeout="+guard.String())
	child.Env = append(os.Environ(), env...)
	child.WaitDelay = childWaitDelay
	var out, errOut bytes.Buffer
	child.Stdout, child.Stderr = &out, &errOut
	err = child.Run()
	if ctx.Err() != nil {
		t.Fatalf("testwait: %s: the child running %s under -timeout %s was still running where this test's waits give up, so it was killed (%v):\n%s\nstderr:\n%s",
			t.Name(), run, guard, err, &out, &errOut)
	}
	return out.String(), errOut.String(), err
}
