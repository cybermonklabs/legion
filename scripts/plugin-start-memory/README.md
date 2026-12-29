# Plugin start memory

`plugin-start-memory.ts` measures how much anonymous memory the two Oh My Pi plugins, pi-envoy and pi-legion, add to an `omp` process at start.
The work is split into seven subcommands, so that each command starts at most four `omp` processes, one after the other.
`prime`, `pair` and `round` are short; `pack` installs and builds the commit's tree, and can take several minutes.

```text
bun scripts/plugin-start-memory/plugin-start-memory.ts <pack|prime|pair|combine|combine-sets|round|attribute> [options]
```

It needs Linux (`/proc/self/smaps`), Bun and an executable `omp`.
`pack` also needs git, tar, bash, jq and access to the dependency registry or a populated Bun cache.
Set `TMPDIR` to the scratch directory to use.

## Subcommands

`--omp <path>` is an option of `prime`, `pair` and `round`, the subcommands that start `omp`.
It names the `omp` binary, default `/opt/omp/bin/omp.real`, the release binary; `/opt/omp/bin/omp` is a wrapper script and would measure that script's launch too.
It is refused unless it is an executable file.

A plugins directory, the `--plugins <dir>` of `prime`, `pair` and `round`, holds `<dir>/pi-envoy` and `<dir>/pi-legion`: a directory `pack` wrote, or `/opt/legion` in a worker pod.
It is refused when either plugin has no `package.json`, no nonempty `omp.extensions` list, or an extension entry that does not name a file: Oh My Pi can silently skip a missing manifest entry without printing a load error.
It is also refused when it holds a `packed.json` that names no full commit sha.

```text
pack --commit <rev> --out <dir>
```

```text
prime --plugins <dir> --out <cache dir> [--omp <path>]
```

```text
pair --plugins <dir> --order none-first|both-first --out <file.json>
     [--parse-cache <cache dir>] [--plugin-arm both|envoy|legion] [--omp <path>]
```

```text
combine [--bound-mib <n>] <pair1.json> <pair2.json> … <pair13.json> [--out <summary.json>]
```

```text
combine-sets [--bound-mib <n>] <set1.json> <set2.json> <set3.json> <set4.json> <set5.json>
             [--out <summary.json>]
```

```text
round --plugins <dir> --parse-cache <cache dir> --round 1|2|…|13 --out <file.json> [--omp <path>]
```

```text
attribute <round1.json> <round2.json> … <round13.json> --out <summary.json>
```

## Exit status

- 0: the subcommand did its work.

- 2: it refused its subcommand, an option, a value or an input file, before it built or started anything.
  A `--parse-cache` that lacks a file the plugin arm parses, or for `round` a file the `both` arm parses, is refused this way.

- 1: a build step failed, a start measured nothing, or the cache `prime` filled lacks a file.
  `pair` and `round` exit 1 after writing their files with the failure.

- 130 or 143: SIGINT or SIGTERM ended it.
  `pair` and `round` first write their files with the failure when a start was running.
