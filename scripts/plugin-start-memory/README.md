# Plugin start memory

`plugin-start-memory.ts` measures how much anonymous memory the two Oh My Pi plugins, pi-envoy and pi-legion, add to an `omp` process at start.
It starts `omp` under fixed conditions, without the plugins and with them, reads each process's memory at the same moment after its spawn, and compares the medians of thirteen pairs of such starts.
Five warm-cache sets of thirteen pairs give the acceptance result: the median of the five per-set differences.
Thirteen four-arm rounds compare starts with no plugin, pi-envoy alone, pi-legion alone and both; their diagnostic contrasts do not partition resident memory.
The work is split into seven subcommands, so that each command starts at most four `omp` processes, one after the other.
`prime`, `pair` and `round` are short; `pack` installs and builds the commit's tree, and can take several minutes.

```text
bun scripts/plugin-start-memory/plugin-start-memory.ts <pack|prime|pair|combine|combine-sets|round|attribute> [options]
```

- `pack` packs both plugins from a commit of this repository, as the worker image packs them.

- `prime` starts `omp` once with both plugins to fill Oh My Pi's parse cache, checks the cache and keeps it.

- `pair` measures one pair of starts: the no-plugin arm and the plugin arm, in the order given.

- `combine` takes thirteen pairs and prints the readings, each arm's median and the difference the plugins make.

- `combine-sets` takes five warm `combine` summaries and compares the median of their differences with the bound.

- `round` measures one four-arm round: one start with no plugin, one with pi-envoy, one with pi-legion and one with both, in the order fixed for that round.

- `attribute` takes thirteen rounds and prints the readings, each arm's median, each single-plugin contrast and their signed interaction, labeled `overlap`.

It needs Linux (`/proc/self/smaps`), Bun and an executable `omp`.
`pack` also needs git, tar, bash, jq and access to the dependency registry or a populated Bun cache.
Set `TMPDIR` to the scratch directory to use.

## What a start measures

Each start runs one `omp`, and `probe.ts`, an Oh My Pi extension, is the last extension it loads.
25 000 ms after the spawn the probe runs a full garbage collection (`Bun.gc(true)`), then reads `heapStats()` of `bun:jsc`, then `/proc/self/smaps`, and writes one reading as JSON.
It reads the heap's figures first, so they leave out the smaps text and the lines it splits that text into.
The reading holds:

- `anonKiB`: the sum of every mapping's `Anonymous:` line, the memory the process holds that no file backs.
  This is the number `combine` and `attribute` compare.

- `rssKiB`: the sum of every `Rss:` line, file-backed pages included.

- `anonByMapping`: the anonymous KiB of each mapping name (the pathname of the mapping's header line, `(unnamed)` when it has none), largest first, for the names that hold 1 MiB or more.

- `heapSize`, `heapCapacity`, `extraMemorySize` and `objectCount` from `heapStats()`, in bytes and cells, `functions` (its `objectTypeCounts.Function`), `moduleRecords` (its `objectTypeCounts.ModuleRecord`, the ES modules the process has loaded, Oh My Pi's own among them) and `topTypes`, the 15 most numerous object types.
  Unlike the anonymous memory, the two counts hardly vary between starts of one arm, so they show whether a change stopped building objects or loading modules.

- `takenAtMs`, the moment of the reading (after the collection, before `heapStats()` and smaps are read), and `msAfterSpawn`, its distance from the spawn.

The probe imports only node builtins and `bun:jsc`.
Every arm loads the same probe, which reads in the same order, and no figure has the probe's own allocations subtracted from it.

## The conditions of a start

- **The process.**
  `<omp> --mode rpc --no-session --no-extensions --model anthropic/claude-opus-5-5 [-e <plugin dir>]... -e <abs path of probe.ts>`.
  `--no-extensions` keeps out every extension the arm does not name.
  The harness sends no RPC requests.
  `omp` can still make startup requests, including local model discovery and skill-description compression.
  The dummy API key does not authorize Anthropic calls; observed compression requests returned HTTP 401.

- **The arms.**
  The no-plugin arm, `none`, loads the probe alone.
  The plugin arm is `both` unless `pair --plugin-arm` names another: `both` loads pi-envoy then pi-legion, `envoy` pi-envoy alone and `legion` pi-legion alone.
  `round` runs all four arms, `none`, `envoy`, `legion` and `both`, one start each.
  The probe loads after the plugins in each.

- **The environment**, built from nothing: `PATH` from the caller, `HOME` and `TMPDIR` both set to a new directory, `ANTHROPIC_API_KEY=x`, and the probe's two variables, `PLUGIN_START_MEMORY_SPAWNED_AT` (the spawn's epoch ms) and `PLUGIN_START_MEMORY_OUT` (where it writes).
  Nothing else passes, so no role configuration and no `LEGION_*`, `ENVOY_*` or `DISPATCH_*` variable reaches `omp`, and Envoy is unreachable: both plugins start as they do when they find no Envoy.

- **The directory.**
  The new directory, `<TMPDIR>/psm-XXXXXX` (`psm-prime-XXXXXX` for `prime`), is the start's HOME.
  It holds `omp`'s stdout and stderr, the probe's reading and an empty `work/` that is the working directory, so no repository's files are read.
  It is empty when `omp` starts, except for the parse cache that `pair --parse-cache` or `round` copies in, and it is removed after the start.

- **Stdin** is a pipe the program keeps open and never writes: `omp`'s RPC mode runs while its stdin is open.

- **The end.**
  The program polls every 200 ms for the reading, for up to 60 000 ms after the spawn or until `omp` exits, then sends SIGTERM, SIGKILL 5 s later if `omp` is still alive, and waits for its exit.

- **One `omp` at a time.**
  No subcommand starts a second `omp` before the first has exited, and a measurement runs one command at a time.

## The parse cache

Oh My Pi's extension loader keeps a parse cache under HOME, `.omp/cache/legacy-pi-extension-cache.db`, an SQLite database with its `-wal` and `-shm` files.
It keys each file it has parsed by `<cache version>:<extension>:<Bun.hash of the file's text, in hex>`, so a file whose text changes misses the cache.
A start from an empty HOME parses every extension it loads, and what the parse leaves behind can add to the memory the start holds at the reading.

The warm-cache measurement takes that parse out of every start:

1. `prime` fills a cache from one start with both plugins.
   Each of the five acceptance sets gets its own priming start and cache.

2. `pair --parse-cache` and `round` copy that cache into the HOME of each start they run, the no-plugin arm's included, so no arm parses at start.

The cold variant is `pair` without `--parse-cache`: each start's HOME stays empty and the start parses every extension it loads, the probe included.
`round` has no cold variant.

### Which files the cache must hold

`prime`, `pair --parse-cache` and `round` check the cache against the files that `omp` parses at start:

- `probe.ts`, which every start loads, the no-plugin arm's included;

- each file a plugin's `package.json` names in `omp.extensions`;

- each file such a file imports by a relative literal specifier (`import ... from "./x.js"`, `export ... from "./x.js"`, `import "./x.js"`, `import("./x.js")`), followed to the files those import in turn.
  A bundle imports no such file today; a bundle split into chunks would.

The check reads each file's text, computes `Bun.hash(text).toString(16)`, and looks for a cache key that ends with `:` and that hash.
It reads a copy of the cache's files, since SQLite can refuse to read a database another process holds open.
A packed plugin loads only `.js` files under its `dist/`, so the check covers exactly those of a plugin: a manifest entry or relative import that names any other file, or no file, is refused rather than left unchecked.

## Subcommands

The program refuses an unknown subcommand, an unknown option, an option given twice, a missing required option, an empty value or a bad value with a message naming it, before it builds or starts anything.

`--omp <path>` is an option of `prime`, `pair` and `round`, the subcommands that start `omp`.
It names the `omp` binary, default `/opt/omp/bin/omp.real`, the release binary; `/opt/omp/bin/omp` is a wrapper script and would measure that script's launch too.
It is refused unless it is an executable file.

A plugins directory, the `--plugins <dir>` of `prime`, `pair` and `round`, holds `<dir>/pi-envoy` and `<dir>/pi-legion`: a directory `pack` wrote, or `/opt/legion` in a worker pod.
It is refused when either plugin has no `package.json`, no nonempty `omp.extensions` list, or an extension entry that does not name a file: Oh My Pi can silently skip a missing manifest entry without printing a load error.
It is also refused when it holds a `packed.json` that names no full commit sha.

### pack

```text
pack --commit <rev> --out <dir>
```

Packs both plugins from commit `<rev>` of the repository this script lives in, with the steps of the worker image's plugin stage (`packages/daemon/docker/worker.Dockerfile`):

1. The revision is resolved to its full sha (`git rev-parse --verify <rev>^{commit}`); a revision that names no commit is refused.

2. `git archive <sha> | tar -x` writes its tree into a new `<TMPDIR>/psm-build-XXXXXX/tree`, and `bun install --frozen-lockfile --ignore-scripts` installs it, the image's install, which runs no lifecycle script.

3. For each of `packages/pi-envoy` and `packages/pi-legion`, its `package.json` gets `omp.extensions` set to `["dist/envoy.js"]` or `["dist/legion.js"]`, pi-legion's also `legion.daemonApiVersion` set to the number `bash scripts/daemon-contract.sh` prints from that tree.
   Then `bun pm pack` runs in the package's directory, and the tarball is unpacked with `tar xzf <tgz> -C <stage>/<pi-envoy|pi-legion> --strip-components=1`.

4. The two unpacked plugins are checked as a plugins directory is, and copied into `<dir>/pi-envoy` and `<dir>/pi-legion`.
   The build directory, with the tree and its `node_modules`, is removed.

The release's version labels are not applied: each plugin keeps the version its committed `package.json` names.
`<dir>` must not exist or be empty.

`pack` writes `<dir>/packed.json`, `{ "commit": <full sha>, "plugins": { "pi-envoy": <name@version>, "pi-legion": <name@version> }, "time": <ISO time> }`, and prints:

```text
commit: <full sha>
pi-envoy: @sjawhar/pi-envoy@<version> <dir>/pi-envoy
pi-legion: @sjawhar/pi-legion@<version> <dir>/pi-legion
```

### prime

```text
prime --plugins <dir> --out <cache dir> [--omp <path>]
```

1. One `omp` starts in a fresh, empty HOME with pi-envoy and pi-legion of `<dir>`, in that order, and the probe.
   The probe is told the spawn was 25 000 ms earlier, so it reads as soon as its factory runs, after both plugins have loaded; `prime` keeps no reading.
   The start fails, with exit 1, as a measured start does when an extension does not load or no reading comes; its reading's time is not checked.

2. Once that reading is there, the program ends `omp` and waits for its exit, so the cache's files are whole.

3. It copies `.omp/cache/legacy-pi-extension-cache.db` from that HOME, with its `-wal` and `-shm` files when present, into `<cache dir>`, which must not exist or be empty.
   Everything else the start wrote under its HOME stays behind and is removed with it: the extracted native module under `.omp/natives/`, the databases under `.omp/agent/` and the logs.

4. It checks the copied cache against the probe and both plugins' files (see "Which files the cache must hold").
   When a file has no key, it removes the files it copied, so `<cache dir>` keeps nothing, and fails with exit 1, naming each file and its hash.

5. It writes `<cache dir>/primed.json`: `plugins` (the plugins directory), `commit` (from `<dir>/packed.json`, or `null` without one), `omp` and `ompSha256`, `files` (each checked file's `path` and `hash`) and `time`.

It prints the `omp` binary and its sha256, the commit, each plugin's `name@version` and directory, a `cached: <path> <hash>` line for each checked file, and `primed: <cache dir> (<the cache files copied>)`.

### pair

```text
pair --plugins <dir> --order none-first|both-first --out <file.json>
     [--parse-cache <cache dir>] [--plugin-arm both|envoy|legion] [--omp <path>]
```

Runs two measured starts, one after the other: the no-plugin arm and the plugin arm, the no-plugin arm first with `--order none-first` and the plugin arm first with `--order both-first`.
`--plugin-arm` names the plugins the plugin arm loads, default `both`; `both-first` means the plugin arm first, whichever it is.
`<file.json>` must not exist, and its directory must.
It is never overwritten, even if another process creates it while the starts run.

With `--parse-cache <cache dir>`, each start's fresh HOME first gets a copy of the cache's files at `.omp/cache/`, the no-plugin arm's included.
`<cache dir>` is refused unless it holds `legacy-pi-extension-cache.db` and the `primed.json` that `prime` writes after its check, and unless its cache holds a key for each file the plugin arm parses at start, checked again against `<dir>` as `prime` checks it.
So a cache primed from other plugin files is refused before any start.
Without `--parse-cache` each start's HOME stays empty: the cold variant.

Each start fails, and `pair` stops there with exit 1, naming the arm and the reason with the last 20 lines of `omp`'s stderr, when:

- `omp`'s stderr has a line with `Failed to load extension`, which it prints for an extension it could not import or start: a plugin that did not load measures nothing.
  The program prints that line.

- No reading comes within 60 000 ms of the spawn, or `omp` exits first.

- The reading is late: taken more than 1 000 ms after the 25 000 ms mark, because `omp`'s load ran past it.

`pair` still writes `<file.json>` with every accepted reading before the failure and the failure itself.
SIGINT or SIGTERM during a start is such a failure: `pair` ends `omp`, writes the file with the reason `interrupted by <signal>` and the reading that start had already taken, if any, and exits 130 or 143.
No later arm starts, and `combine` refuses that file.

`pair` does not retry.
The protocol below says when to run a failed pair again.

`pair` prints:

```text
omp: /opt/omp/bin/omp.real sha256 <hex>
commit: <full sha> | none (no packed.json in <dir>)
pi-envoy: @sjawhar/pi-envoy@<version> <dir>/pi-envoy
pi-legion: @sjawhar/pi-legion@<version> <dir>/pi-legion
parse cache: <cache dir> (primed <time>) | cold (each start's HOME is empty)
order: none-first; plugin arm: both (pi-envoy, pi-legion); reading at 25000 ms after spawn
arm        anonMiB rssMiB heapMiB heapCapacityMiB extraMiB functions moduleRecords msAfterSpawn
none           ...    ...     ...             ...      ...       ...           ...          ...
both           ...    ...     ...             ...      ...       ...           ...          ...
difference (both - none): <n> MiB
```

- One line per reading, printed as each start ends: its arm, `anonKiB` and `rssKiB`, `heapSize`, `heapCapacity` and `extraMemorySize` in MiB, `functions`, `moduleRecords`, and `msAfterSpawn`.

- Then the plugin arm's `anonKiB` less the no-plugin arm's, in MiB.

`<file.json>` holds one object:

- `conditions`: `omp` and `ompSha256`, `plugins` (the plugins directory), `versions` (each plugin's `name@version`), `packedCommit` (from `packed.json`, or `null`), `pluginArm`, `parseCache` (`{ dir, primed }` with the content of `primed.json`, or `null` when cold), `order`, `argv` (each arm's `omp` command line), `env` (the names of the variables `omp` got), `readingAtMs`, `lateMs` and `time`.

- `readings`: each accepted start's `arm` and the probe's whole `reading`, in the order the starts ran.

- `differenceMiB`: the plugin arm's `anonKiB` less the no-plugin arm's, in MiB, or `null` when a start failed.

- `failure`: `null` when both starts gave an accepted reading.
  Otherwise the failed start's `arm`, `spawnedAtMs` (`null` when the harness itself failed before the start ended, such as a cache copy that failed, or a signal came before its reading), `reason` (the message `pair` printed, or the signal) and `reading` (what the probe wrote, such as a late reading or one beside a load failure, or `null`).

### combine

```text
combine [--bound-mib <n>] <pair1.json> <pair2.json> … <pair13.json> [--out <summary.json>]
```

Takes the files of thirteen pairs, pair 1 first, and refuses them, before it prints anything, unless:

- there are exactly thirteen, and each holds what `pair` writes;

- no pair failed: a file that holds a failure is refused, even if it holds both readings, naming the arm and the first line of the reason;

- their orders alternate in the order given: `none-first` in the odd pairs (1, 3 … 13), `both-first` in the even pairs (2, 4 … 12);

- they agree in their conditions: the same `omp` sha256, the same `name@version` of each plugin, the same packed commit (or none), the same plugin arm, and the same `primed.json` content, or all cold.

`--bound-mib` is the bound, an integer of at least 1, default 45.
`--out <summary.json>` must not exist.

`combine` prints:

```text
omp sha256: <hex>
commit: <full sha> | none (no packed.json)
pi-envoy: @sjawhar/pi-envoy@<version>
pi-legion: @sjawhar/pi-legion@<version>
plugin arm: both (pi-envoy, pi-legion); parse cache: primed <time> | cold
pair       order      none anonMiB both anonMiB both - none MiB
1          none-first          ...          ...             ...
2          both-first          ...          ...             ...
...
median anonMiB none: <n>
median anonMiB both: <n>
difference (both - none medians): <n> MiB
bound 45 MiB: pass|fail
```

- One row per pair: its number, its order, the no-plugin arm's and the plugin arm's `anonKiB` in MiB, and their difference.
  With `--plugin-arm envoy` or `legion` the plugin arm's name stands where `both` stands here.

- The median of the thirteen no-plugin readings and the median of the thirteen plugin-arm readings: the middle one of each.

- The plugin arm's median less the no-plugin arm's, which is what the plugins add to a start, and whether that is within the bound.

With `--out` it writes the same as one object: `conditions` (`ompSha256`, `versions`, `packedCommit`, `pluginArm`, `primed`, which is `null` when cold), `pairs` (each pair's number, file, order, `noneAnonKiB`, `pluginAnonKiB` and `differenceMiB`), `medians` (`noneAnonKiB`, `noneAnonMiB`, `pluginAnonKiB`, `pluginAnonMiB`), `difference` (`mib`, `boundMiB`, `pass`) and `time`.

The exit status is 0 whatever the bound line says: `bound 45 MiB: fail` is a measurement, not a refusal.
One set's bound verdict does not decide the five-set result, and a set above the bound must still be included.

A MiB is 1024 KiB, and each MiB figure is rounded to one decimal; each difference is taken from the unrounded KiB.

### combine-sets

```text
combine-sets [--bound-mib <n>] <set1.json> <set2.json> <set3.json> <set4.json> <set5.json>
             [--out <summary.json>]
```

Takes exactly five existing `combine --out` summaries and refuses them before printing any result unless:

- Each holds the complete summary that `combine` writes, with finite memory values and a nonnull `conditions.primed` record containing every field that `prime` writes.
  Cold sets and missing priming fields are refused, even when all five omit the same field.

- Each holds exactly thirteen pair rows, with pair numbers 1 to 13 in that order.
  The orders must alternate: `none-first` in odd pairs and `both-first` in even pairs.

- All five have the same `conditions.ompSha256`, both plugin versions, `packedCommit`, `pluginArm` and `primed.files` paths and hashes.
  Five `packedCommit: null` values are valid, including for installed plugins under `/opt/legion`; a null commit and a string commit differ, regardless of directory names.

- All five `primed.time` values differ: each set needs its own `prime` command.

- All 65 pair file paths are disjoint, within sets and across them.
  A pair file cannot contribute twice, including through a path containing `.` or `..`.

`--bound-mib` is an integer of at least 1, default 45.
`--out <summary.json>` is optional and must not exist.
The command starts no `omp` and reads no pair files: the summaries retain their pair paths and readings.

It prints the shared binary sha256, packed commit, plugin versions and plugin arm, then one row per set with its priming time, difference rounded to one decimal for display, and summary file path:

```text
set        primed                   difference MiB summary file
1          <priming time>                      ...  <set1.json>
...
5          <priming time>                      ...  <set5.json>
median of set differences: <n> MiB
bound 45 MiB: pass|fail
```

The result is the middle of the five unrounded `difference.mib` values.
The bound is checked against that unrounded result, not its rounded display.
It is not the average of five differences or medians, and it does not pool the 130 measured readings.
Every set stays in the result, including one whose own difference exceeds the bound.
Equality passes: a median of exactly 45 MiB passes the default bound, and any value above it fails, even if both print as `45.0`.
The command exits 0 for either bound verdict and exits 2 for a usage or input refusal.

With `--out`, it writes `conditions` (`ompSha256`, `versions`, `packedCommit`, `pluginArm`, `primedFiles`), `sets` (each set's number, summary `file`, unrounded `differenceMiB` and complete input `record`), `difference` (`mib`, `boundMiB`, `pass`) and `time`.
The complete records retain all five differences, priming records, pair paths, readings and individual bound verdicts.

### round

```text
round --plugins <dir> --parse-cache <cache dir> --round 1|2|…|13 --out <file.json> [--omp <path>]
```

Runs one round of four measured starts, one after the other: one start of each arm, in the order the program fixes for round `--round`.
`--round` is one of the decimal numbers `1` to `13`, written without a sign or a leading zero.
The program fixes four orders:

1. `none`, `envoy`, `legion`, `both`

2. `envoy`, `legion`, `both`, `none`

3. `legion`, `both`, `none`, `envoy`

4. `both`, `none`, `envoy`, `legion`

The rounds take them in turn: rounds 1, 5, 9 and 13 run the first order, rounds 2, 6 and 10 the second, rounds 3, 7 and 11 the third, and rounds 4, 8 and 12 the fourth.
So any four rounds in a row put each arm once in each place, and round 13 runs round 1's order again.
No option changes an order.
A `round` command runs one round, four starts, and never a whole set.
Each start runs as a `pair` start runs: a fresh HOME, the same command line for its arm, the same environment, the reading 25 000 ms after the spawn, and the same end.
`<file.json>` must not exist, and its directory must.

`--parse-cache <cache dir>` is required: `round` has no cold variant.
`<cache dir>` is refused, before any start, unless it holds `legacy-pi-extension-cache.db` and the `primed.json` that `prime` writes, and unless its cache holds a key for each file the `both` arm parses at start: the probe and both plugins' files, which cover every arm's.
They are checked against `<dir>` as `prime` checks them.
Each start's fresh HOME, the `none` arm's included, first gets a copy of that cache at `.omp/cache/`.

`round` prints:

```text
omp: /opt/omp/bin/omp.real sha256 <hex>
commit: <full sha> | none (no packed.json in <dir>)
pi-envoy: @sjawhar/pi-envoy@<version> <dir>/pi-envoy
pi-legion: @sjawhar/pi-legion@<version> <dir>/pi-legion
parse cache: <cache dir> (primed <time>)
round 3: legion, both, none, envoy; reading at 25000 ms after spawn
arm        anonMiB rssMiB heapMiB heapCapacityMiB extraMiB functions moduleRecords msAfterSpawn
legion         ...    ...     ...             ...      ...       ...           ...          ...
both           ...    ...     ...             ...      ...       ...           ...          ...
none           ...    ...     ...             ...      ...       ...           ...          ...
envoy          ...    ...     ...             ...      ...       ...           ...          ...
```

Each reading's line, with the columns of `pair`'s, is printed as its start ends.

A start fails for the reasons a `pair` start fails: a line with `Failed to load extension` on `omp`'s stderr, no reading within 60 000 ms of the spawn or before `omp` exits, or a reading taken more than 1 000 ms after the 25 000 ms mark.
The round stops at the first failed start, and no later arm starts.
`round` names the round, the arm and the reason with the last 20 lines of `omp`'s stderr, still writes `<file.json>` with the readings taken before the failure and the failure itself, and exits 1.
SIGINT or SIGTERM during a start is recorded the same way as in `pair`, with exit 130 or 143.
It prints no summary, and `attribute` refuses that file.
`round` does not retry; the worked example below says when to run a round again.

`<file.json>` holds one object:

- `conditions`: `omp` and `ompSha256`, `plugins`, `versions`, `packedCommit`, `files` (the probe's and both plugins' start files, each with the hash read before the starts), `parseCache` (`{ dir, primed }` with the content of `primed.json`), `round`, `order` (the four arms in the order they start), `argv` (each arm's `omp` command line), `env`, `readingAtMs`, `lateMs` and `time` (when the file was written).

- `readings`: each accepted start's `arm`, `spawnedAtMs` (the epoch ms of its spawn) and the probe's whole `reading`, in the order the starts ran.

- `failure`: `null` when all four starts gave a reading.
  Otherwise the failed start's `arm`, `spawnedAtMs` (`null` when the harness itself failed before the start ended, such as a cache copy that failed, or a signal came before its reading), `reason` (the message `round` printed, or the signal) and `reading` (what the probe wrote, such as a late reading, or `null`).

### attribute

```text
attribute <round1.json> <round2.json> … <round13.json> --out <summary.json>
```

Takes the files of the thirteen rounds of one set, round 1 first, and refuses them, before it prints anything, unless:

- there are exactly thirteen, each holds what `round` writes, and the file in place N holds round N, so no round is missing, given twice or out of its place;

- no round failed: a file that holds a failure is refused, naming the arm and the first line of the reason;

- each holds every condition `round` writes, in the form `round` writes it: the binary's path and sha256, the plugins directory, both plugins' `name@version`, a full packed commit sha or `null`, the start files with their hashes, the parse cache directory and the whole `primed.json`, a command line for each of the four arms and no other, the variable names, the reading time, the lateness limit and the time it was written.
  A condition missing from every file is refused, not taken as shared;

- each ran its round's fixed order, round 1's in rounds 1, 5, 9 and 13, and holds exactly one reading of each arm, in that order: no arm missing, none twice, no other;

- each reading has its `spawnedAtMs`, and its `anonKiB` is a finite number of at least 0;

- they agree in their conditions: the same `omp` sha256 and command lines, the same `name@version` of each plugin, the same packed commit (or none), the same start files and hashes, the same `primed.json` content, and the same environment variable names, reading time and lateness limit.

`--out <summary.json>` is required and must not exist.

`attribute` prints:

```text
omp sha256: <hex>
commit: <full sha> | none (no packed.json)
pi-envoy: @sjawhar/pi-envoy@<version>
pi-legion: @sjawhar/pi-legion@<version>
parse cache: primed <time>
round      none anonMiB envoy anonMiB legion anonMiB both anonMiB start order
1                   ...           ...            ...          ... none,envoy,legion,both
2                   ...           ...            ...          ... envoy,legion,both,none
...
13                  ...           ...            ...          ... none,envoy,legion,both
median anonMiB none: <n>
median anonMiB envoy: <n>
median anonMiB legion: <n>
median anonMiB both: <n>
envoy (envoy - none medians): <n> MiB
legion (legion - none medians): <n> MiB
overlap (both - envoy - legion + none medians): <n> MiB
sum (both - none medians): <n> MiB
```

- One row per round: each arm's `anonKiB` in MiB, and the order the round's starts ran in.

- Each arm's median: the middle one of its thirteen readings, the seventh from the smallest.
  The four medians can come from four different rounds.

- Each single-plugin contrast, its arm's median less the no-plugin arm's: `envoy = median(envoy) - median(none)` and `legion = median(legion) - median(none)`.

- The signed interaction, labeled `overlap`, is `median(both) - median(envoy) - median(legion) + median(none)`.
  It is below 0 when both plugins together add less than the sum of the single-plugin contrasts, and above 0 when they add more.
  It compares medians from separate processes, not disjoint allocations; it establishes neither an allocator owner nor an exact shared-memory saving.

- The sum, `median(both) - median(none)`, which the two single-plugin contrasts and the interaction add up to algebraically.

Each median and each difference is taken from the unrounded KiB, and only the printed figures are rounded, each on its own, so the three printed contrasts can add up to a figure that differs from the printed sum in the last digit.
Every figure comes from the thirteen rounds of the one set: `attribute` never subtracts a median of one set from a median of another.
It applies no bound and prints no pass or fail, and its exit status is 0 whatever the figures are.
The reporting guidance below keeps these diagnostics separate from the five-set startup bound.

It writes `<summary.json>`, one object: `conditions` (`ompSha256`, `argv`, `versions`, `packedCommit`, `files`, `primed`, `env`, `readingAtMs`, `lateMs`), `rounds` (each round's number, `file`, `order`, `anonKiB` by arm, and `record`, the round file's whole content), `medians` (by arm, `anonKiB` and `anonMiB`), `attribution` (`envoyMiB`, `legionMiB`, `overlapMiB` and `bothLessNoneMiB`, unrounded) and `time`.

## Exit status

- 0: the subcommand did its work.

- 2: it refused its subcommand, an option, a value or an input file, before it built or started anything.
  A `--parse-cache` that lacks a file the plugin arm parses, or for `round` a file the `both` arm parses, is refused this way.

- 1: a build step failed, a start measured nothing, or the cache `prime` filled lacks a file.
  `pair` and `round` exit 1 after writing their files with the failure.

- 130 or 143: SIGINT or SIGTERM ended it.
  `pair` and `round` first write their files with the failure when a start was running.

## Worked example: five warm-cache sets

This measurement bounds what the two plugins add to a start at 45 MiB.
It uses five sets of thirteen alternating pairs: 130 measured starts and five separate priming starts.
Run one command at a time, from the repository root, with no other job running during a set.
Pack the plugins once:

```bash
H=scripts/plugin-start-memory/plugin-start-memory.ts
W="$TMPDIR/start-memory-<head sha>"
bun "$H" pack --commit <head sha> --out "$W/plugins"
```

Run the following block for `SET=1`, then repeat it once each for `SET=2`, `SET=3`, `SET=4` and `SET=5`, changing every cache, pair and summary path through `SET`.
Each set starts with its own `prime` command before its thirteen pairs:

```bash
SET=1
bun "$H" prime --plugins "$W/plugins" --out "$W/cache$SET"
bun "$H" pair --plugins "$W/plugins" --parse-cache "$W/cache$SET" --order none-first --out "$W/set$SET-pair1.json"
bun "$H" pair --plugins "$W/plugins" --parse-cache "$W/cache$SET" --order both-first --out "$W/set$SET-pair2.json"
# … one command for each pair up to pair13.json: none-first in odd pairs, both-first in even ones
bun "$H" pair --plugins "$W/plugins" --parse-cache "$W/cache$SET" --order none-first --out "$W/set$SET-pair13.json"
bun "$H" combine "$W"/set"$SET"-pair{1..13}.json --out "$W/set$SET.json"
```

Keep all five sets, all samples and every failed attempt.
If a pair fails, run that pair's command only once more into a new file, such as `set3-pair7-again.json`, and give that file to `combine` in that pair's place.
Report the failed attempt with the result.
If the retry also fails, record no pass: keep both failed files, do not substitute another set and do not repeat the five-set run.
Never discard an above-bound set or run another set to improve the median.

After all five complete summaries exist, aggregate them once:

```bash
bun "$H" combine-sets "$W"/set{1..5}.json --out "$W/five-sets.json"
```

The measurement passes when `combine-sets` prints `bound 45 MiB: pass`.
Record all five differences and all 130 readings (retained in `five-sets.json`), the full sha of the harness commit, the plugins' packed commit or installed versions, all priming records and any failed attempts.
Installed plugins can be measured with `--plugins /opt/legion` instead of packing; all five summaries then share a null packed commit when there is no `packed.json`.

### One warm-cache set

Use the packing block above, then run the five-set example's pair-and-combine block with `SET=1` only.
This produces one of the five summaries and remains useful for a cold or single-plugin comparison.
Its individual bound line is not the five-set acceptance result.

1. `pack` packs both plugins from the head being measured.
   Its install can take a few minutes; it starts no `omp`.

2. `prime` is the one priming start, in its own command; it fills the cache for those bundles and checks it.

3. The thirteen `pair` commands run thirteen pairs, one pair per command: the no-plugin arm first in the odd pairs (1, 3 … 13), the plugins first in the even pairs (2, 4 … 12).
   Each takes about a minute: two starts of 25 s each, and the ends.

4. `combine` checks the thirteen files and prints the twenty-six readings, the two medians and the bound line.

Keep every sample.
When a start fails, `pair` reports it and writes its file with the failure: run that pair's command once more into a new file, such as `pair3-again.json`, give that file to `combine` in that pair's place, and report the failure with the result.
Never run a set again to get a better median.
If that retry also fails, record no pass rather than substituting a set or repeating the five-set run.

The single set is within the bound when `combine` prints `bound 45 MiB: pass`: the median of the thirteen plugin-arm readings exceeds the median of the thirteen no-plugin readings by at most 45 MiB.
The acceptance result still comes from all five sets through `combine-sets`.
Record the twenty-six readings (the rows `combine` prints, or `pairs` in `set1.json`), the full sha of the harness commit that ran, and the bundles' commit (`combine`'s `commit:` line).

### The cold variant

Run the same thirteen `pair` commands without `--parse-cache`, into other files, and skip `prime`.
Each start's HOME is empty, so each start parses every extension it loads; `pair` prints `parse cache: cold`.
`combine` refuses to mix cold pairs with warm ones.

### One plugin alone

To measure one plugin alone against the no-plugin arm with thirteen pairs, give each of the thirteen `pair` commands the same `--plugin-arm envoy` or `--plugin-arm legion`.
The plugin arm then loads that plugin alone, `--order both-first` still means the plugin arm first, and `combine` prints the plugin arm's name where it prints `both`.
`combine` refuses thirteen files whose plugin arms differ.

## Worked example: a four-arm set

A four-arm set compares pi-envoy alone, pi-legion alone and both against no plugin, with the parse cache warm in every start.
It does not replace the five warm-cache sets: `combine-sets` checks their 45 MiB bound, and `attribute` checks no bound.
Run each command on its own, one after the other, from the repository root, with no other job running while the set runs:

```bash
H=scripts/plugin-start-memory/plugin-start-memory.ts
W="$TMPDIR/start-memory-<head sha>"
bun "$H" pack --commit <head sha> --out "$W/plugins"
bun "$H" prime --plugins "$W/plugins" --out "$W/cache"
bun "$H" round --plugins "$W/plugins" --parse-cache "$W/cache" --round 1 --out "$W/round1.json"
bun "$H" round --plugins "$W/plugins" --parse-cache "$W/cache" --round 2 --out "$W/round2.json"
# … one command for each round up to round13.json, each with its own --round
bun "$H" round --plugins "$W/plugins" --parse-cache "$W/cache" --round 13 --out "$W/round13.json"
bun "$H" attribute "$W"/round{1..13}.json --out "$W/attribution.json"
```

1. `pack` and `prime` are those of one warm-cache set; one primed cache can serve that pair set and its four-arm set, since a start copies the cache and never changes it.
   The other four pair sets still need priming starts of their own.

2. The thirteen `round` commands run the thirteen rounds, one round per command, rounds 1 to 13 in that order.
   Each runs four starts, one after the other, each read 25 000 ms after its spawn and then ended.

3. `attribute` checks the thirteen files and prints the fifty-two readings, the four medians and the attribution.

Keep every sample.
When a start fails, `round` reports it and writes its file with the failure: run that round's command once more into a new file, such as `round3-again.json`, give that file to `attribute` in that round's place, and report the failure with the result.
Never run a round or a set again to get a better median.

Record the fifty-two readings (the rows `attribute` prints, or `rounds` in its summary), the full sha of the harness commit that ran, and the bundles' commit (`attribute`'s `commit:` line).
A set recorded at another harness commit is read with that commit's `attribute`.

### Reporting mechanisms and diagnostic contrasts

Report the four-arm contrasts with their runtime and packed-input identities, every reading, failed attempt and uncertainty.
They do not partition resident memory or impose an additional numerical bound.
Keep unresolved interactions visible, without assigning an invented mechanism, treating one as zero or repeating measurements to obtain a smaller residual.
The independent numerical startup result remains the five-set `combine-sets` result against 45 MiB.

Explain each retained reduction mechanism with its source or build change and controlled before-and-after evidence of the code, work or allocations removed.
A build-output comparison, allocation profile or controlled runtime comparison can support that explanation; an allocation count or heap counter does not establish an exact resident-memory saving.
For deferred work, name the first use and show that it still runs there with the same result.
Work reached at every role start, including Envoy connection and an architect's routine catch-up, is not a startup cut.
Cut avoidable work where it is made, without a memory limit, garbage-collector setting, larger pod or periodic restart.
