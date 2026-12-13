# lib/pane-stub.py

The stub Oh My Pi of [`lib/pane-rig.sh`](./pane-rig.md#libpane-rigsh): the boot gate's probe, and a pane's agent.
Python 3, standard library only.
It is no program of its own: `pane_rig_write_stub` writes the stub every pane of a run launches from it, a `#!/usr/bin/env python3` line, the line `INSTRUCTIONS = '<path>'` that names the run's instructions, and this file after them.
Under a pane user the stub runs as that user, which reads the stub the rig wrote under the run's own directory and never this file.

It answers the gate's load probe and the gate's one read of its `--help`, whose two lines define `--resume-in-cwd` and `--session-id`, as `stage1-skeleton.sh`'s stub does, and nothing else.
Started as a pane's agent it writes a report of what it is and of what it could read, and sleeps.
The stub of a hostile pane (`pane_rig_hostile`) plants entries of its own where the daemon makes and reads directories the pane user writes, and then runs a loop that does what the run's word says (`pane_rig_hostile_act`), with a record of each thing it did beside its report:

- `stop` and `flood`

  SIGSTOP to each helper of the boot gate's op (`legion worker-shim host gate`) of its own user that it finds by its `/proc/<pid>/cmdline`, or a flood of long lines on that helper's output through `/proc/<pid>/fd/1`, while the gate's load probe answers late, so the loop finds the helper alive

- `stop-fixup` and `kill-probe`

  SIGSTOP to each helper of the boot's credential fix-up (`configure-credential`), and SIGKILL to each helper of the boot probe of the pane user (`self-test` and `can-read`), reading `/proc` again with no pause, since such a helper answers within milliseconds of its start

- `long-version`, `right-contract`, `put-back` and `clones`

  each once: a version of a MiB and a contract no daemon speaks in its own pi-legion manifest, the contract put back, the manifest put back as it was, and forty clones of its own below `repos/github.com`, which git reads as repositories, so the next boot's credential fix-up has work that keeps its helper running for a second or more

- `end`

  ends the loop, and the first other word after it starts the loop again
