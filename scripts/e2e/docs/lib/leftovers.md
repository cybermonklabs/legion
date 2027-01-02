# lib/leftovers.sh

A driver that dies with no chance to clean up (SIGKILL, a crashed host) leaves its daemon, listener, agents and containers running.
`refuse_leftovers PREFIX` is how the next run of the same stage notices:
`multi-task-release.sh` (`legion-e2emt`) and `single-node-acceptance.sh` (`legion-sna`) run it before they start anything.

```sh
. "$root/scripts/e2e/lib/rig-services.sh"  # choose_rig_backend, rig_docker
. "$root/scripts/e2e/lib/leftovers.sh"     # sourced, never run
choose_rig_backend
refuse_leftovers legion-e2ecc
```

Everything a run starts carries its driver's pid:
each container is named `<prefix>-<role>-<pid>`, and every process of the run holds its work directory, `<TMPDIR>/<prefix>.<pid>.<random>` in whatever directory the driver's `TMPDIR` names, in its argv, its working directory (an agent) or its environment (a bridge handed the run's state directories).
The check fails, through the caller's `fail`, naming each container and process whose driver is no longer alive and the command that removes it (`docker rm -f -v <name>`, `kill <pid>`).
It lists containers only where the run chose Docker (`rig_backend`, set by [`choose_rig_backend`](./rig-services.md#librig-servicessh)).
On the host route the daemon was unavailable to the probe, so the rig does not claim the container listing was read.
A failed or incomplete listing refuses with status 2 rather than counting as empty.
A listed container whose inspect fails also refuses unless the client exited normally with status 1, delivered all output, and reported that the container no longer exists.
A driver counts as alive only while its pid is a live, non-zombie process that started no later than the container or process it would own, since pids are reused.
Only processes in the caller's own pid namespace are read, since a pid means nothing across namespaces (an agent box's run is its own).
What a live run started is left alone, so two lanes may run at once.
It reads `${proc_root:-/proc}`, each process's command line and environment in the shell itself and the working directories of the processes neither names a run in through one `find`, so it starts no program for each process.
A proc root that lists no process, and a `find` that failed, that a signal ended or that is too old for `-files0-from`, are reported through `fail`, naming them, with 2, also from an `EXIT` trap after `exit 0`; a working directory of another user's process, or of one that ended during the walk, is no complaint ([`proc_walk_complaint`](./process-tree.md#libprocess-treesh)).
