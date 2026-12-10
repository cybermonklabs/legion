# Plugin start memory

`plugin-start-memory.ts` measures how much anonymous memory the two Oh My Pi plugins, pi-envoy and pi-legion, add to an `omp` process at start.
It starts `omp` under fixed conditions, without the plugins and with them, reads each process's memory at the same moment after its spawn, and compares the medians of thirteen pairs of such starts.
The work is split into four subcommands, so that each command starts at most two `omp` processes, one after the other.
`prime` and `pair` are short; `pack` installs and builds the commit's tree, and can take several minutes.

```text
bun scripts/plugin-start-memory/plugin-start-memory.ts <pack|prime|pair|combine> [options]
```

- `pack` packs both plugins from a commit of this repository, as the worker image packs them.

- `prime` starts `omp` once with both plugins to fill Oh My Pi's parse cache, checks the cache and keeps it.

- `pair` measures one pair of starts: the no-plugin arm and the plugin arm, in the order given.

- `combine` takes thirteen pairs and prints the readings, each arm's median and the difference the plugins make.

It needs Linux (`/proc/self/smaps`), Bun and an executable `omp`.
`pack` also needs git, tar, bash, jq and access to the dependency registry or a populated Bun cache.
Set `TMPDIR` to the scratch directory to use.

## What a start measures

Each start runs one `omp`, and `probe.ts`, an Oh My Pi extension, is the last extension it loads.
25 000 ms after the spawn the probe runs a full garbage collection (`Bun.gc(true)`), then reads `/proc/self/smaps` and `heapStats()` of `bun:jsc`, and writes one reading as JSON:

- `anonKiB`: the sum of every mapping's `Anonymous:` line, the memory the process holds that no file backs.
  This is the number `combine` compares.

- `rssKiB`: the sum of every `Rss:` line, file-backed pages included.

- `anonByMapping`: the anonymous KiB of each mapping name (the pathname of the mapping's header line, `(unnamed)` when it has none), largest first, for the names that hold 1 MiB or more.

- `heapSize`, `heapCapacity`, `extraMemorySize` and `objectCount` from `heapStats()`, in bytes and cells, `functions` (its `objectTypeCounts.Function`), `moduleRecords` (its `objectTypeCounts.ModuleRecord`, the ES modules the process has loaded, Oh My Pi's own among them) and `topTypes`, the 15 most numerous object types.
  Unlike the anonymous memory, the two counts hardly vary between starts of one arm, so they show whether a change stopped building objects or loading modules.

- `takenAtMs`, the moment of the reading (after the collection, before smaps is read), and `msAfterSpawn`, its distance from the spawn.

The probe imports only node builtins and `bun:jsc`, so its own cost is the same in every arm.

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
  The probe loads after the plugins in each.

- **The environment**, built from nothing: `PATH` from the caller, `HOME` and `TMPDIR` both set to a new directory, `ANTHROPIC_API_KEY=x`, and the probe's two variables, `PLUGIN_START_MEMORY_SPAWNED_AT` (the spawn's epoch ms) and `PLUGIN_START_MEMORY_OUT` (where it writes).
  Nothing else passes, so no role configuration and no `LEGION_*`, `ENVOY_*` or `DISPATCH_*` variable reaches `omp`, and Envoy is unreachable: both plugins start as they do when they find no Envoy.

- **The directory.**
  The new directory, `<TMPDIR>/psm-XXXXXX` (`psm-prime-XXXXXX` for `prime`), is the start's HOME.
  It holds `omp`'s stdout and stderr, the probe's reading and an empty `work/` that is the working directory, so no repository's files are read.
  It is empty when `omp` starts, except for the parse cache that `pair --parse-cache` copies in, and it is removed after the start.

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

1. `prime` fills a cache once, from one start with both plugins.

2. `pair --parse-cache` copies that cache into the HOME of each start it runs, the no-plugin arm's included, so no arm parses at start.

The cold variant is `pair` without `--parse-cache`: each start's HOME stays empty and the start parses every extension it loads, the probe included.

### Which files the cache must hold

`prime` and `pair --parse-cache` check the cache against the files that `omp` parses at start:

- `probe.ts`, which every start loads, the no-plugin arm's included;

- each file a plugin's `package.json` names in `omp.extensions`;

- each file such a file imports by a relative literal specifier (`import ... from "./x.js"`, `export ... from "./x.js"`, `import "./x.js"`, `import("./x.js")`), followed to the files those import in turn.
  A bundle imports no such file today; a bundle split into chunks would.

The check reads each file's text, computes `Bun.hash(text).toString(16)`, and looks for a cache key that ends with `:` and that hash.
It reads a copy of the cache's files, since SQLite can refuse to read a database another process holds open.
A packed plugin loads only `.js` files under its `dist/`, so the check covers exactly those of a plugin: a manifest entry or relative import that names any other file, or no file, is refused rather than left unchecked.

## Subcommands

The program refuses an unknown subcommand, an unknown option, an option given twice, a missing required option, an empty value or a bad value with a message naming it, before it builds or starts anything.

`--omp <path>` is an option of `prime` and `pair`, the subcommands that start `omp`.
It names the `omp` binary, default `/opt/omp/bin/omp.real`, the release binary; `/opt/omp/bin/omp` is a wrapper script and would measure that script's launch too.
It is refused unless it is an executable file.

A plugins directory, the `--plugins <dir>` of `prime` and `pair`, holds `<dir>/pi-envoy` and `<dir>/pi-legion`: a directory `pack` wrote, or `/opt/legion` in a worker pod.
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

With `--parse-cache <cache dir>`, each start's fresh HOME first gets a copy of the cache's files at `.omp/cache/`, the no-plugin arm's included.
`<cache dir>` is refused unless it holds `legacy-pi-extension-cache.db` and the `primed.json` that `prime` writes after its check, and unless its cache holds a key for each file the plugin arm parses at start, checked again against `<dir>` as `prime` checks it.
So a cache primed from other plugin files is refused before any start.
Without `--parse-cache` each start's HOME stays empty: the cold variant.

Each start fails, and `pair` stops there with exit 1 and writes no file, naming the arm and the reason with the last 20 lines of `omp`'s stderr, when:

- `omp`'s stderr has a line with `Failed to load extension`, which it prints for an extension it could not import or start: a plugin that did not load measures nothing.
  The program prints that line.

- No reading comes within 60 000 ms of the spawn, or `omp` exits first.

- The reading is late: taken more than 1 000 ms after the 25 000 ms mark, because `omp`'s load ran past it.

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

- `readings`: each start's `arm` and the probe's whole `reading`, in the order the starts ran.

- `differenceMiB`: the plugin arm's `anonKiB` less the no-plugin arm's, in MiB.

### combine

```text
combine [--bound-mib <n>] <pair1.json> <pair2.json> … <pair13.json> [--out <summary.json>]
```

Takes the files of thirteen pairs, pair 1 first, and refuses them, before it prints anything, unless:

- there are exactly thirteen, and each holds what `pair` writes;

- their orders alternate in the order given: `none-first` in the odd pairs (1, 3 … 13), `both-first` in the even pairs (2, 4 … 12);

- they agree in their conditions: the same `omp` sha256, the same `name@version` of each plugin, the same packed commit (or none), the same plugin arm, and the same `primed.json` content, or all cold.

`--bound-mib` is the bound, an integer of at least 1, default 40.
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
bound 40 MiB: pass|fail
```

- One row per pair: its number, its order, the no-plugin arm's and the plugin arm's `anonKiB` in MiB, and their difference.
  With `--plugin-arm envoy` or `legion` the plugin arm's name stands where `both` stands here.

- The median of the thirteen no-plugin readings and the median of the thirteen plugin-arm readings: the middle one of each.
  Thirteen pairs, rather than five, keep the run-to-run spread of the no-plugin arm (a standard deviation of 13.4 MiB over 25 starts) to about 6 MiB in a median, against about 10 MiB for five.

- The plugin arm's median less the no-plugin arm's, which is what the plugins add to a start, and whether that is within the bound.

With `--out` it writes the same as one object: `conditions` (`ompSha256`, `versions`, `packedCommit`, `pluginArm`, `primed`, which is `null` when cold), `pairs` (each pair's number, file, order, `noneAnonKiB`, `pluginAnonKiB` and `differenceMiB`), `medians` (`noneAnonKiB`, `noneAnonMiB`, `pluginAnonKiB`, `pluginAnonMiB`), `difference` (`mib`, `boundMiB`, `pass`) and `time`.

The exit status is 0 whatever the bound line says: `bound 40 MiB: fail` is a measurement, not a refusal.

A MiB is 1024 KiB, and each MiB figure is rounded to one decimal; each difference is taken from the unrounded KiB.

## Exit status

- 0: the subcommand did its work.

- 2: it refused its subcommand, an option, a value or an input file, before it built or started anything.
  A `--parse-cache` that lacks a file the plugin arm parses is refused this way.

- 1: a build step failed, a start measured nothing, or the cache `prime` filled lacks a file.

## Worked example: the warm-cache measurement

This is the measurement that bounds what the two plugins add to a start, at most 40 MiB, with the parse cache warm in every start.
Run each command on its own, one after the other, from the repository root:

```bash
H=scripts/plugin-start-memory/plugin-start-memory.ts
W="$TMPDIR/start-memory-<head sha>"
bun "$H" pack --commit <head sha> --out "$W/plugins"
bun "$H" prime --plugins "$W/plugins" --out "$W/cache"
bun "$H" pair --plugins "$W/plugins" --parse-cache "$W/cache" --order none-first --out "$W/pair1.json"
bun "$H" pair --plugins "$W/plugins" --parse-cache "$W/cache" --order both-first --out "$W/pair2.json"
# … one command for each pair up to pair13.json: none-first in the odd pairs, both-first in the even ones
bun "$H" pair --plugins "$W/plugins" --parse-cache "$W/cache" --order none-first --out "$W/pair13.json"
bun "$H" combine "$W"/pair{1..13}.json --out "$W/summary.json"
```

1. `pack` packs both plugins from the head being measured.
   Its install can take a few minutes; it starts no `omp`.

2. `prime` is the one priming start, in its own command; it fills the cache for those bundles and checks it.

3. The thirteen `pair` commands run thirteen pairs, one pair per command: the no-plugin arm first in the odd pairs (1, 3 … 13), the plugins first in the even pairs (2, 4 … 12).
   Each takes about a minute: two starts of 25 s each, and the ends.

4. `combine` checks the thirteen files and prints the twenty-six readings, the two medians and the bound line.

Keep every sample.
When a start fails, `pair` reports it and writes no file: run that pair's command once more, and report the failure with the result.
Never run a set again to get a better median.

The measurement passes when `combine` prints `bound 40 MiB: pass`: the median of the thirteen plugin-arm readings exceeds the median of the thirteen no-plugin readings by at most 40 MiB.
Record the twenty-six readings (the rows `combine` prints, or `pairs` in `summary.json`), the full sha of the harness commit that ran, and the bundles' commit (`combine`'s `commit:` line).

### The cold variant

Run the same thirteen `pair` commands without `--parse-cache`, into other files, and skip `prime`.
Each start's HOME is empty, so each start parses every extension it loads; `pair` prints `parse cache: cold`.
`combine` refuses to mix cold pairs with warm ones.

### One plugin alone

To attribute the difference to one plugin, give each of the thirteen `pair` commands the same `--plugin-arm envoy` or `--plugin-arm legion`.
The plugin arm then loads that plugin alone, `--order both-first` still means the plugin arm first, and `combine` prints the plugin arm's name where it prints `both`.
`combine` refuses thirteen files whose plugin arms differ.
