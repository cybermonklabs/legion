package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
)

// The model is the pinned implementation's timings/deal, not a Go translation. The checks
// around it refuse missing timings and retain the source-parity witness before comparing.
const raceProgram = `import sys, pathlib, json, math
import go_legs, go_legs_groups as g
names = [l for l in pathlib.Path(sys.argv[1]).read_text().splitlines() if go_legs.TEST_NAME.match(l)]
if not names or len(names) != len(set(names)):
    raise SystemExit("test list is empty or repeats names")
s, p = g.timings(sys.argv[5:])
missing = sorted(set(names) - set(s))
if missing or not any(s.get(n, 0) > 0 for n in names) or any(not math.isfinite(s[n]) or s[n] < 0 for n in names):
    raise SystemExit("missing or invalid measured timings: " + repr(missing))
test = sys.argv[2]
if test not in names or test not in p:
    raise SystemExit("parity witness is not a listed parallel test")
parent_passed = False
passed = []
# test2json framing: -test.v=test2json prefixes each verbose line with \x16, which the log keeps.
for line in pathlib.Path(sys.argv[3]).read_text().splitlines():
    line = line.lstrip("\x16")
    match = g.RESULT_LINE.match(line)
    if match and line.lstrip().startswith("--- PASS:"):
        name = match.group(1)
        if name == test:
            parent_passed = True
            passed.append(float(match.group(2)))
        elif name.startswith(test + "/"):
            passed.append(float(match.group(2)))
if not parent_passed or not passed or s[test] != max(passed):
    raise SystemExit("timings seconds do not equal the named parallel test's raw PASS line")
d, load = g.deal(names, s, p, 3, 8)
model = sum(load.values())
result = {"groups": d, "load": load, "seconds": s, "parallel": sorted(p), "names": names,
          "model_seconds": model, "limit_seconds": 1265.0, "slots": 8,
          "parity_test": test, "pass_seconds": passed, "parity_seconds": s[test]}
pathlib.Path(sys.argv[4]).write_text(json.dumps(result, indent=2) + "\n")
print(model, flush=True)
raise SystemExit(0 if model <= 1265.0 else 1)
`

func runRaceReader(ctx context.Context, m *proofManifest, files *sourceFiles, reports []string, work, output string, record *invocation) (int, error) {
	list, err := files.get(m.Race.TestList)
	if err != nil {
		return -1, err
	}
	passLog, err := files.get(m.Race.PassLog)
	if err != nil {
		return -1, err
	}
	if files.specs[m.Race.TestList.Source].HeadSHA != m.HeadSHA {
		return -1, fmt.Errorf("test list is not bound to the exact head")
	}
	witness := false
	for _, r := range m.Reports {
		if r.BEP != nil && r.BEP.Log == m.Race.PassLog {
			witness = true
		}
	}
	if !witness {
		return -1, fmt.Errorf("parity PASS log is not an executed input report's own log")
	}
	dir := filepath.Join(work, ".github", "scripts")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return -1, err
	}
	for i, source := range [][]byte{raceLegs, raceGroups} {
		pin := racePins[i]
		if err := validateReader(pin, source); err != nil {
			return -1, err
		}
		if err := writePrivate(filepath.Join(dir, pin.Filename), source); err != nil {
			return -1, err
		}
	}
	args := []string{"-c", raceProgram, list, m.Race.ParallelTest, passLog, filepath.Join(output, "race.json")}
	args = append(args, reports...)
	record.Readers, record.Arguments = racePins, append([]string{"python3"}, args...)
	if err := record.save(); err != nil {
		return -1, err
	}
	if err := writePrivate(filepath.Join(output, "race.json"), nil); err != nil {
		return -1, err
	}
	out, err := openPrivate(filepath.Join(output, "report.txt"))
	if err != nil {
		return -1, err
	}
	stderr, err := openPrivate(filepath.Join(output, "reader.stderr"))
	if err != nil {
		return -1, errors.Join(err, out.Close())
	}
	for _, pin := range racePins {
		content, readErr := os.ReadFile(filepath.Join(dir, pin.Filename))
		if readErr == nil {
			readErr = validateReader(pin, content)
		}
		if readErr != nil {
			return -1, errors.Join(readErr, out.Close(), stderr.Close())
		}
	}
	cmd := exec.CommandContext(ctx, "python3", args...)
	cmd.Dir, cmd.Stdout, cmd.Stderr = work, out, stderr
	// go_legs.py imports yaml: the caller's PYTHONPATH stays after the readers' directory, so a
	// PyYAML the caller put on PYTHONPATH is the one it reads. No Bazel test runs this reader.
	pythonPath := dir
	if caller := os.Getenv("PYTHONPATH"); caller != "" {
		pythonPath += string(os.PathListSeparator) + caller
	}
	cmd.Env = childEnv("PYTHONPATH="+pythonPath, "PYTHONDONTWRITEBYTECODE=1", "PYTHONNOUSERSITE=1")
	err = cmd.Run()
	status := -1
	var exit *exec.ExitError
	if err == nil {
		status = 0
	} else if errors.As(err, &exit) && exit.ExitCode() >= 0 {
		status, err = exit.ExitCode(), nil
	}
	return status, errors.Join(err, out.Close(), stderr.Close())
}
