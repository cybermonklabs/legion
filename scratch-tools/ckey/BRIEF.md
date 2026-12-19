# Brief: the c-key trace reader (scratch tooling for INFRA-8856)

## Goal

Write `/legion/scratch/tmp/i8856/ckey/ckey-trace.py`, a Python 3 reader that judges one traced `bazel test` of one target by the rules of check `c-key` in Verification v19 of Dispatch issue INFRA-8856.
The check's full words are in `/legion/scratch/tmp/i8856/verification-now.md`, in the block that starts `:::check{#c-key`.
Read that block first: its "Traced run" sentences are the rules, and this brief only says how they map onto the data.
This is scratch tooling: it is never committed to the pull request, and you commit nothing.

## The data

The tester's traced run (GitHub run 50446141867, at head `d2eb981c`) is downloaded to `/legion/scratch/tmp/i8856/ttrace/`:

- `t-trace-host/` (a GitHub-hosted `ubuntu-24.04` runner, no container): targets `e2e_embedder` and `e2e_ask_card`.
- `t-trace-container/` (the same runner, in the browser container image, `--user 1001`): target `e2e_firefox_alone`.
- In each target's directory: `trace.txt.zst` (zstd; about 238 MiB once decompressed), `runfiles-MANIFEST` (the target's runfiles manifest: `<runfile path> <real path>` per line), `bep.json`, `test.log`, `status`.
- In each job directory: `info.txt` (`output_base`, `execution_root`, `install_base`, `RUNNER_TEMP`, `HOME`, `GITHUB_WORKSPACE`, `identity_file`), `host-runtime/*.json` (each external repository's `host-runtime.json` found in the output base), `runner-files.json`, `dpkg-S.txt`, `dpkg-query.tsv`, `dpkg-conffiles.txt`, `dpkg-db.tar.gz`, `realpaths.tsv`, `mountinfo.txt`, `name-service.txt`.
- `/legion/scratch/tmp/i8856/ttrace/emb.txt` is `e2e_embedder`'s trace, already decompressed.

The scripts that made the data are in commit `6525dd6b23bef72008451c41f1d0da3c8f873a85` of the repository at `/legion/workspaces/cybermonklabs/legion/infra-8856` (read with `git show 6525dd6b:scratch/t-trace/<file>`): `traced.sh` (strace of a fresh Bazel server: `strace -f --seccomp-bpf -ttt -y --decode-pids=comm,pidns -s 4096 -e trace=%file,%process,unshare,setns,fchdir`), `collect.sh`, `runner_files.py` (what `runner-files.json` holds: the runner key's files as `runtime-inputs`' runner mode hashes them, before #10275), `candidates.py`.
Read them; do not reuse their judgement, since the tester's reader is not there and this one must be the implementer's own.

Trace lines look like `PID<comm> TS syscall(args) = RET<resolved path>`; a syscall can be split across `<unfinished ...>` and `<... NAME resumed>` lines; `clone`, `clone3`, `fork` and `vfork` return the child as `= PID<comm>`; with `-y` an fd argument or result shows its path, e.g. `openat(AT_FDCWD</cwd>, "rel/path", ...) = 3</real/path>`.
The Bazel server spawns each sandboxed action through `jspawnhelper` exec'ing `<install_base>/linux-sandbox` with arguments that name the sandbox (`-w <output_base>/sandbox/linux-sandbox/<N>/execroot/_main`, its `_tmp`, `/tmp`, `/dev/shm`, `-M`/`-m` mounts, `-T <timeout>` on the test spawn).
In `emb.txt` sandbox 1 (with `-T 1800`) is the test spawn and sandbox 2 the `test.xml` spawn; find the test spawn by its arguments, not by its number.

## What the reader judges

The test spawn: the process tree of the `linux-sandbox` process that runs the target's test (its `test-setup.sh` command), every descendant included, from that exec on.
Report the `test.xml` spawn's opens apart, as information, without failing on them.
For each successful open (`open`, `openat`, `openat2`, `creat`, and each `execve`'s program) by a process of the test spawn, decide in this order:

1. `/proc`, `/sys`, `/dev`: pass.
2. The requested path (the path argument, made absolute against its dir fd or the process's cwd, normalized without following links) lies inside the test spawn's sandbox directory (`<output_base>/sandbox/linux-sandbox/<N>/`), or under `/tmp`, which the sandbox mounts hermetic: pass. A path requested inside the sandbox is a declared input or the test's own file, whatever it resolves to.
3. Otherwise judge the resolved path (strace's `<...>` after the result), with these places passing:
   - a real path of the target's runfiles (a right-hand side of `runfiles-MANIFEST`, or a file under one that is a directory): "a declared tool's runfiles". A file of `@bun_deps` passes only this way, as one of the files of `@bun_deps//:install` that the target declares; at `d2eb981c` the targets do not declare it, so the tester found 918 to 1,038 such opens fail per target.
   - a file that a `host-runtime.json` the target holds keys (the target holds it when its path is in `runfiles-MANIFEST`);
   - the runner key: before #10275, a file of `runner-files.json`, or a file for which `dpkg -S` names a package whose source package and version equal those of the package of a binary or library that `runner-files.json`'s executables come from, and that is not one of dpkg's conffiles; give the reader an option for the rule after #10275 instead: a file is in the key when it is a line of a `files.txt` the option names (the manifest `platform-identity.sh --manifest` writes; read its format on branch `INFRA-6469/batch-ci-fixes-9b` of that repository, `git show origin/INFRA-6469/batch-ci-fixes-9b:.github/scripts/platform-identity.sh`, after `jj -R <repo> git fetch` if it is missing; do not run `git fetch` in that workspace, use `git show` on what is there, and if the branch is not there, write the option from the check's words and say so);
   - a python3 `.pyc` whose source `.py` passes;
   - opens by a `file` or `ps` process that `test-setup.sh` started (Bazel 8.9.0, `tools/test/test-setup.sh:352-368`);
   - the run-identity file (`identity_file` in `info.txt`): the one exception;
   - for the container job, a path outside the job's bind mounts (`/__w`, `/__t`, `/__e`, `/github/home`; read the real set from `mountinfo.txt`): a file of the image.
   - the processes that are Bazel's own sandbox tooling before it execs the test command (`linux-sandbox`, `process-wrapper`, under `install_base`): report them as their own category, passing, and say so in the output, since the check's words do not name them.
4. `/etc/hosts` and `/etc/resolv.conf` (requested path, or the resolved path of either, `/etc/resolv.conf`'s target included): pass only when the opening process descends from the process that `own-network.sh`'s `unshare` made the mount namespace for, and opens it after that process's `mount --bind` over the path succeeded; every other open of either fails, whatever step 3 says.
5. Everything else fails.

Output per target: counts per passing category, and each failing open with its path, the requested path, the process (pid, comm, its chain of comms up to the test spawn) and the syscall; group failures by a path prefix so 1,000 `node_modules` opens read as one group with a count and examples.
Exit 1 when any open fails, 0 otherwise.

## Proof

Run the reader over the three traces, one at a time.
The control from real data: at `d2eb981c` each of the three targets fails on the `@bun_deps` `node_modules` opens (the tester's count: 918 to 1,038 per target).
Every other failure the reader reports, read it: either the rule is wrong for that data (fix the reader, and say which rule and why) or it is a real input outside every place (report it with its evidence; do not widen a rule to make it pass).
Planted controls on a copy of a trace slice (`emb.txt` cut to the test spawn's lines): a process outside `own-network.sh`'s namespace that opens `/etc/hosts` fails; the same open from a process inside, after the bind, passes; an open of a host file that no place holds (e.g. `/usr/share/doc/<x>/copyright`) fails; an open by `file` that `test-setup.sh` started passes.

## Limits

The issue's pod is shared by several agents with 2.5 CPUs.
Run one command at a time, each under 3 minutes of work; stream each trace (never load 238 MiB into memory at once); decompress at most one trace at a time beside `emb.txt` and delete what you decompressed, by its exact path, when you are done.
No Bazel, no `go build`, no GitHub calls beyond reading git objects already fetched.
Writable paths: `/legion/scratch/tmp/i8856/ckey/` only.

## Comments

A comment says why, and only where the code cannot show it: it never restates the code, narrates the change, records history or an incident, quotes a Dispatch issue or leaves a TODO.

## Report

The reader's path, its options, each run's output summary (counts and failure groups per target), each planted control's result, every rule you had to decide that the check's words do not settle, and anything in the data that surprised you.
