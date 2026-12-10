# Plugin start memory

`plugin-start-memory.ts` measures how much anonymous memory the two Oh My Pi plugins, pi-envoy and pi-legion, add to an `omp` process at start.
It starts `omp` under fixed conditions with no plugin, with one or with both, reads each process's memory at the same moment after its start, and prints the readings, each arm's median and the difference the two plugins make.
Use the same machine conditions when comparing commits; the program records the binary hash, plugin versions and options so comparisons can identify changes in the inputs.

It needs Linux (`/proc/self/smaps`), Bun and an executable `omp`.
Commit mode also needs git, tar, bash, jq and access to the dependency registry or a populated Bun cache.
Set `TMPDIR` to the scratch directory to use.

## What it measures

Each run starts one `omp`, and `probe.ts`, an Oh My Pi extension, is the last extension it loads.
25 000 ms after the spawn the probe runs a full garbage collection (`Bun.gc(true)`), then reads `/proc/self/smaps` and `heapStats()` of `bun:jsc`, and writes one reading as JSON:

- `anonKiB`: the sum of every mapping's `Anonymous:` line, the memory the process holds that no file backs.
  This is the number the program compares.

- `rssKiB`: the sum of every `Rss:` line, file-backed pages included.

- `anonByMapping`: the anonymous KiB of each mapping name (the pathname of the mapping's header line, `(unnamed)` when it has none), largest first, for the names that hold 1 MiB or more.

- `heapSize`, `heapCapacity`, `extraMemorySize` and `objectCount` from `heapStats()`, in bytes and cells, `functions` (its `objectTypeCounts.Function`) and `topTypes`, the 15 most numerous object types.

- `takenAtMs`, the moment of the reading (after the collection, before smaps is read), and `msAfterSpawn`, its distance from the spawn.

The probe imports only node builtins and `bun:jsc`, since `omp` parses it as it parses any extension: its own cost is the same in every arm.

## The conditions

- **The process.**
  `<omp> --mode rpc --no-session --no-extensions --model anthropic/claude-opus-5-5 [-e <plugin dir>]... -e <abs path of probe.ts>`.
  `--no-extensions` keeps out every extension the arm does not name.
  The harness sends no RPC requests.
  `omp` can still make startup requests, including local model discovery and skill-description compression.
  The dummy API key does not authorize Anthropic calls; observed compression requests returned HTTP 401.

- **The arms.**
  `none` loads the probe alone, `envoy` pi-envoy, `legion` pi-legion, and `both` pi-envoy then pi-legion, in that order; the probe loads after them in each.

- **The environment**, built from nothing: `PATH` from the caller, `HOME` and `TMPDIR` both set to a new empty directory, `ANTHROPIC_API_KEY=x`, and the probe's two variables, `PLUGIN_START_MEMORY_SPAWNED_AT` (the spawn's epoch ms) and `PLUGIN_START_MEMORY_OUT` (where it writes).
  Nothing else passes, so no role configuration and no `LEGION_*`, `ENVOY_*` or `DISPATCH_*` variable reaches `omp`, and Envoy is unreachable: both plugins start as they do when they find no Envoy.

- **The directory.**
  The new directory, `<TMPDIR>/psm-XXXXXX`, holds `omp`'s stdout and stderr, the probe's reading and an empty `work/` that is the working directory, so no repository's files are read.
  It is removed after the run.

- **Stdin** is a pipe the program keeps open and never writes: `omp`'s RPC mode runs while its stdin is open.

- **The end.**
  The program polls every 200 ms for the reading, for up to 60 000 ms after the spawn or until `omp` exits, then sends SIGTERM, SIGKILL 5 s later if `omp` is still alive, and waits for its exit.

- **One `omp` at a time.**
  The runs go round by round, the arms interleaved: run 1 of every arm, then run 2 of every arm, and so on, so a drift of the machine's load spreads over every arm alike.

## The parse cache

Oh My Pi's extension loader keeps a parse cache under HOME, `.omp/cache/legacy-pi-extension-cache.db`.
Without `--warm-parse-cache` each run starts from an empty HOME, so the cache is empty and the loader parses every extension.
With `--warm-parse-cache`, each run of an arm that loads a plugin first primes the cache:

1. `omp` starts with the same extensions in a HOME of its own, and its probe reads as soon as it has loaded (the probe is told the spawn was 25 000 ms earlier).
   Once that reading is there the program ends that `omp` and waits for its exit.
   The priming run fails as a measured run does when an extension does not load or no reading comes.

2. Only `.omp/cache/legacy-pi-extension-cache.db`, with its `-wal` and `-shm` files when present, is copied into the measured run's own empty HOME.
   Everything else the first start wrote under its HOME stays behind and is removed: the extracted native module under `.omp/natives/`, the databases under `.omp/agent/` and the logs.

3. The measured run starts as without the flag.

So the warm arm measures the start with that cache already filled, which changes that one thing and no other.
The cache then holds the probe's entry too.
The `none` arm loads no plugin and is never primed.

## Where the plugins come from

Exactly one of:

- `--plugins <dir>` uses `<dir>/pi-envoy` and `<dir>/pi-legion` as they are: `/opt/legion` in a worker pod, or a directory an earlier `--keep-plugins` wrote.

- `--commit <rev>` packs both plugins from that commit of the repository this script lives in, with the steps of the worker image's plugin stage (`packages/daemon/docker/worker.Dockerfile`):
  the revision is resolved to its full sha (`git rev-parse --verify <rev>^{commit}`), `git archive <sha> | tar -x` writes its tree into a new `<TMPDIR>/psm-build-XXXXXX/tree`, and `bun install --frozen-lockfile --ignore-scripts` installs it, the image's install, which runs no lifecycle script.
  Then for each of `packages/pi-envoy` and `packages/pi-legion` its `package.json` gets `omp.extensions` set to `["dist/envoy.js"]` or `["dist/legion.js"]`, pi-legion's also `legion.daemonApiVersion` set to the number `bash scripts/daemon-contract.sh` prints from that tree, `bun pm pack` runs in the package's directory, and the tarball is unpacked with `tar xzf <tgz> -C <stage>/<pi-envoy|pi-legion> --strip-components=1`.
  The tree, with its `node_modules`, is removed once both are unpacked, and the staged plugins are removed when the program exits.
  The release's version labels are not applied: each plugin keeps the version its committed `package.json` names.

The output names the commit (`none (--plugins)` for a plugins directory), each plugin's `name@version` from its `package.json` and its directory, and the sha256 of the `omp` binary.

## Options

- `--omp <path>`

  The `omp` binary.
  Default `/opt/omp/bin/omp.real`, the release binary; `/opt/omp/bin/omp` is a wrapper script and measures that script's launch too.
  Refused unless it is an executable file.

- `--commit <rev>`

  Pack the plugins from this commit; see above.
  Refused when git resolves it to no commit.

- `--plugins <dir>`

  Use the plugins in `<dir>/pi-envoy` and `<dir>/pi-legion`.
  Refused when either has no `package.json`, no nonempty `omp.extensions` list, or an extension entry that does not name a file.
  Oh My Pi can silently skip a missing manifest entry without printing a load error, so the program checks these entries before it starts any arm.

- `--keep-plugins <dir>`

  With `--commit` only: copy the two packed plugins into `<dir>/pi-envoy` and `<dir>/pi-legion` as soon as they are built, and measure them there, so a later run can pass `--plugins <dir>` and skip the build.
  `<dir>` must not exist or be empty.

- `--runs <n>`

  Runs of each arm, an integer from 1 to 20.
  Default 3.

- `--arms <list>`

  A comma list of arms from `none`, `envoy`, `legion` and `both`, each at most once.
  Default `none,both`.

- `--warm-parse-cache`

  Prime the parse cache before each measured run of an arm that loads a plugin; see above.

- `--json <file>`

  Also write the whole result as JSON to `<file>`, whose directory must exist.

The program refuses an unknown option, a missing value or a bad value with a message naming the option, before it builds or starts anything.

## The output

Progress (each build step, each run as it starts) goes to stderr; the result goes to stdout, as plain text:

```text
omp: /opt/omp/bin/omp.real sha256 <hex>
commit: none (--plugins)
pi-envoy: @sjawhar/pi-envoy@<version> /opt/legion/pi-envoy
pi-legion: @sjawhar/pi-legion@<version> /opt/legion/pi-legion
arms: none,both; runs per arm: 3; parse cache: cold; reading at 25000 ms after spawn
arm    run anonMiB rssMiB heapMiB heapCapacityMiB extraMiB functions msAfterSpawn
none     1   ...
both     1   ...
...
median anonMiB none: <n>
median anonMiB both: <n>
difference (both - none medians): <n> MiB
bound 120 MiB: pass|fail
```

- One line per reading, printed as each run ends: its arm and run, `anonKiB` and `rssKiB`, `heapSize`, `heapCapacity` and `extraMemorySize` in MiB, `functions`, and `msAfterSpawn`.

- Then each arm's median anonymous MiB.
  The median of an odd count of runs is the middle one, of an even count the mean of the two middle ones.

- When the arms include `none` and `both`: the `both` median less the `none` median, which is what the two plugins together add to a start, and whether that is within the 120 MiB bound.

A MiB is 1024 KiB, and each MiB figure is rounded to one decimal; the difference is taken from the unrounded medians.

The exit status is 0 when every run gave a reading, whatever the bound line says: `bound 120 MiB: fail` is a measurement, not a failed run.
It is 2 for a refused option and 1 for a failed build or run.
A run fails, and the program stops there, naming the arm, the run and the reason, with the last 20 lines of `omp`'s stderr, when:

- `omp`'s stderr has a line with `Failed to load extension`, which it prints for an extension it could not import or start: a plugin that did not load measures nothing.
  The program prints that line;

- no reading comes within 60 000 ms of the spawn, or `omp` exits first;

- the reading is late: taken more than 1 000 ms after the 25 000 ms mark, because `omp`'s load ran past it.

### The JSON

`--json` writes one object:
`conditions` (the `omp` path and its sha256, the commit or `null`, each plugin's directory, name and version, each arm's plugins, the runs, whether the parse cache was warm, the argument list, the environment's variable names, the reading time and the lateness allowed), `readings` (each run's arm, run and the probe's whole reading), `medians` (each arm's median in KiB and MiB) and `difference` (the `both` less `none` median in MiB, the bound and whether it passed, or `null` when an arm of the two was not run).

## Examples

From the repository root, in a worker pod, measure the plugins it has installed:

```bash
bun scripts/plugin-start-memory/plugin-start-memory.ts --plugins /opt/legion
```

Pack the plugins from a commit, measure every arm once, and keep the packed plugins:

```bash
bun scripts/plugin-start-memory/plugin-start-memory.ts --commit <rev> --runs 1 \
  --arms none,envoy,legion,both --keep-plugins "$TMPDIR/plugins-<rev>"
```

Measure those kept plugins again, with the parse cache warm, and keep the result as JSON:

```bash
bun scripts/plugin-start-memory/plugin-start-memory.ts --plugins "$TMPDIR/plugins-<rev>" \
  --warm-parse-cache --json "$TMPDIR/plugin-start-memory-<rev>-warm.json"
```

Measure with another `omp` binary:

```bash
bun scripts/plugin-start-memory/plugin-start-memory.ts --omp <path to omp> --plugins /opt/legion
```

A run of the default arms with 3 runs starts 6 `omp` processes, one after another, of about 30 s each; `--warm-parse-cache` adds a shorter priming start before each run of an arm that loads a plugin.
