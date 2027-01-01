# The sealed Bazel of CI's map proofs

CI checks `bazel_format` with a nested Bazel that reads no network.
This page is for a person who changes those checks or repairs them; [the README](README.md) is for a person who makes a move or carries a branch.

## Native clock proof

The native clock proof is the clock control of `bazel_format`'s replay proof, on the whole tree of the same commit.
It has three parts: one build action that carries the tree and checks it in the tree's own module graph, small tests that read what that action wrote, and a build test that compiles the carried code in main's graph.

The action, `//tools/moves/cmd/legion-carry:native_clock_carried` (`NativeClockCarry`), runs `TestNativeClockCarry` with the tree's own Bazel.
Bazel reserves four CPUs and 2400 MB for the action; these are scheduling reservations, not limits on its processes.
The test's temporary directories, the nested Bazel's output base, install base and checkout among them, are in a directory of the action's own under the `TMPDIR` the action is given, which for a local action is the Bazel client's; `run_in_scratch` of `tools/moves/internal/sealedbazel/go_test_action.bzl` makes it.
The action removes that directory when the test exits, and the next action that uses `run_in_scratch` removes one that a killed action left, which it tells apart by a lock that only a live action's processes hold.
It applies the compatibility patch `native_clock_compatibility.diff`, then the composed root-module map, then the move of `packages/envoy/internal/clock` with `testwait` and `logtest`, each with the built `legion-carry`.
It records Gazelle's diff of the whole tree (`bazel run //:gazelle -- -mode=diff`) before the first map and after each, buildozer's print of the moved packages, the packages they left and untouched `packages/envoy/internal/dispatch/model`, a fresh Gazelle run's names for the moved packages, and what `bazel mod tidy` changes in the module files.
It derives the Go targets the move reaches with that Bazel's own query: every `go_library`, `go_test` and `go_binary` rule of the moved packages with `model`, and of every importer, the packages of the moved packages' one-deep reverse dependencies and of the changed Go files, less the moved packages.
It reads the reverse dependencies from the rule inputs that `bazel query //...` prints, which loads the tree's own packages and not their closure: the closure holds `@bun_deps`, whose install reads the network.
It writes the trees of the clock move's map commit and of its output, with fixed commit metadata, so the same trees give the same bytes.
Its nested Bazel reads no network: `native_clock.bzl` makes its inputs from pins, the commit, held to its tree; a repository cache of each registry file, module archive, patch and overlay that the commit's `MODULE.bazel.lock` names by digest, with the Go SDKs of its facts, the coverage tools archive that Bazel 8.9.0 itself names, and the Bun binary that the commit's `.github/ci-tools.yaml` pins; and the module tree of the commit's sums files and its Gazelle's `go.sum`, which `native_clock.bzl` downloads at fetch time (`go_module_tree`, which runs `bazel/go/module-proxy.sh` in sums mode), so no build action of the proof reads the network.
Bazel 8.9.0, the commit's `.bazelversion`, comes from its release for each machine, held to its SHA-256.
The action gives its nested Bazel these through a `~/.bazelrc` of its own (`tools/moves/internal/sealedbazel`, which the registry test's `bazel_format` maps also use), which also turns its downloads off.
The carry's `go` commands run the commit's own Go SDK with the same module tree.
The action needs `gcc` on the machine: the commit declares no C toolchain, so its Bazel looks for one when it analyses `//:gazelle`.
At its end, the repository cache must hold the files it was given and no other.
Bazel's cache answers the action while none of its inputs changes; a change to `legion-carry`, buildozer, buildifier, the compatibility patch or `native_clock.bzl` runs it again.
A remote worker gives the action only the files it lists, so the analysis test `:native_clock_carry_inputs_test` refuses the action when it leaves out a file of `legion-carry`, Bazel, Git, buildozer or buildifier, such as the libraries that the pinned Git loads; it does not check the Go test binary.

The small test `:native_clock_test` reads what the action wrote.
It requires each Gazelle diff to be empty and `bazel mod tidy` to change neither `MODULE.bazel` nor a module file it includes (the lock it also rewrites is not compared).
It requires each moved package to keep its target names, its libraries to take the root's internal visibility and a fresh Gazelle run to give it the same names, and `model` to keep its rules.
It requires the derived targets, and the `go_test_part` targets among them that the build test leaves out, to be the ones `native_clock_targets.bzl` lists, and the action's two trees to be the pinned carried commits', naming the first path of the output that differs.
It requires no target of the build test's closure to carry `no-sandbox`, `requires-network` or `local`, which Bazel copies into the target's actions (`:native_clock_tagged`, a `genquery` of that closure).
The compatibility patch carries complete old and new files, generated with `git diff --full-index -U1000000`.
The test reconstructs both versions and verifies their Git blob IDs before parsing BUILD, `.bzl` and `MODULE.bazel` files with buildtools, Go module files with modfile, and Go source with `go/parser`.
It accepts edits only to existing `BUILD`, `BUILD.bazel`, `.bzl`, `MODULE.bazel`, `go.mod`, `go.work`, `go.sum`, `go.work.sum` and `.go` files; renames, copies, mode changes, additions, deletions, binary sections and incomplete file contents are refused.
It applies two checks and refuses the first failure with its file and changed line.

- The first check reads each added or removed line.
  It refuses a folded module's path in any file.
  It refuses a carried label (`//x`, `//:x`, `:x`, or their `@`, `@@` and `@legion` forms, but not `"//conditions:default"`) in a BUILD, `.bzl` or `MODULE.bazel` file.
  In Go source it reads each line of a decoded string literal and of each comment, where a bare `:x` is no label; for labels, not folded paths, it ignores `//conditions:default` in a string and `"//conditions:default"` in a comment.
  A comment whose text after its `//` starts with a label path (`//pkg/x` or `//:x`) is read with that `//`; otherwise the leading `//` is dropped, with a `go:`, `nolint`, `lint:` or `line` marker word after it, so a comment that starts with a one-segment package, such as `//ci:reads` or `//tools:go`, is not read as a label.
  It refuses `name =`, `visibility =` or `default_visibility =` in a BUILD or `.bzl` file.

- The second check parses both sides, takes out only the permitted dependency-edit forms, formats the rest, and refuses the first difference.
  The formatting drops the line-break choices the parser records for lists, dictionaries, calls and tuples; in `def` parameter lists and inside `def`, `if` and `for` bodies it still follows the source layout, so a reflow there is a difference.
  The permitted forms are strings in a literal `tags` list; outside-repository labels in literal `deps`, `data`, `srcs` and `embedsrcs` lists, also through `+` and `select`; and outside `load` paths, but not the symbols a load binds.
  Each of those attributes, `+` operands and `select` calls that this leaves empty goes too.
  So does an outside-keyed `select` entry left empty where the `select`'s default is empty, unless a non-empty entry's key in the same package names the first or last `_`-separated part of its name, as `linux` or `amd64` does for `linux_amd64`.
  In `MODULE.bazel` it takes out `bazel_dep`, `use_repo` and `go_deps.*` calls whose `patches` and Gazelle `resolve` directives name only outside labels.
  In `go.mod` and `go.work` it takes out `require`, `exclude`, `retract`, `go` and `toolchain` lines that name no folded module.
  It takes out sums files and Go source whole, since the first check covers them.
  In BUILD, `.bzl` and `MODULE.bazel` files it takes out every comment except `# keep` and a Gazelle directive other than a `resolve` to an outside label.

An outside label, call, `select` entry or emptied attribute with `# keep` stays in; only `tags` removes its `# keep`.
The guard evaluates no Starlark: bindings, aliases, mutations, defaults and moved entries remain differences and are refused.
One exception: an empty `deps`, `data`, `srcs` or `embedsrcs` keyword is taken out of any call that is there on both sides.
The native action checks the fixture's repository identity before and after applying the patch.
Whether a dependency change needs each hunk, and whether a Go hunk changes a declaration named by a carried map, stays with review.

The carried commits are pushed once to a tag of this repository, `fixtures/native-clock-carried-<n>`: the map commit on the fixture's head, and the output on it.
`@native_clock_carried` is the output commit, fetched as GitHub's archive of it, held to its SHA-256 and its tree.
Its packages belong to main's graph, so main's toolchain, its Go dependency versions and its Gazelle repository configuration build them, not the carried tree's own; the carried `MODULE.bazel` is checked by the action's `bazel mod tidy` alone.
The repository rule writes the canonical name of each Go module that the carried `MODULE.bazel` names into the tree's BUILD files, so a module that main's own packages stop importing still resolves while a `go.mod` of this repository requires it.
When none requires it any more, `:native_clock_absent_test` fails, naming it, the pin to move and the command: take its import out of the tree with the compatibility patch, and pin again.
While a module is missing, every `native_clock_build` filegroup is empty, so loading, analysis, `bazel fetch //...` and the build pass, `:native_clock_build_test` compiles nothing and `:native_clock_tagged` reads an empty closure; the proof holds only when `:native_clock_absent_test` passes too.
That test takes `//:go_work` as data and does not read it: bazel-diff does not see a change to `absent.txt`, a file that the repository rule writes, so this edge is how Main cache selects the test for a change to a `go.mod` alone.
The repository rule adds to each package that holds derived targets one public, test-only `native_clock_build` filegroup of their compiled archives (rules_go's `compilation_outputs` output group), after it checks the tree, and changes nothing else of a carried target; the build test `:native_clock_build_test` builds those filegroups, so, while `absent.txt` is empty, it compiles every target `native_clock_targets.bzl` lists but the parts it leaves out, a `go_test`'s internal and external test archives included, as ordinary actions, each cached by its own inputs, and checks each carried dependency edge's visibility.
It links no test binary, which would cost CI's one job most of its time limit and run nothing.
A `go_test_part` compiles its base's sources and dependencies again under its own name, with its base's `gc_goopts` unless it gives its own, so the build test leaves out each derived part whose call sets only attributes that leave its compile as its base's (its name, base, arguments, data, environment, tags, size, timeout, flakiness, sharding, deadline, visibility and `testonly`), whose base is a derived target, which it builds, and whose base sets no compile attribute that its parts do not take, such as `gotags`; the action derives these parts from the carried tree's BUILD files.
Any other part, such as one that sets `gc_goopts` or `gotags` of its own, is built.
The compatibility patch removes `no-sandbox` and `requires-network` from the carried `go_test` and `go_test_part` targets the build test reaches, since nothing runs them.
When main's dependencies move on and the fixture's code stops compiling against them, extend the patch with what that dependency change needs (an outside module's require, sum, `use_repo`, override, dependency or import added, dropped or moved, Go source, or the `go` and `toolchain` lines raised to main's), name that change in the pull request, and pin again.
When a dependency change needs a kind of edit that the second check does not yet permit, the pull request adds the hunk to the patch, adds that permitted kind to the second check, and adds one test case for each direction; its reviewer approves all three together.
That way is for a new form of an edit that the dependency change needs and that hides nothing from the check.
A kind that could also hide a change that the check forbids is not permitted until the requirement of the replay proof has changed.
That requirement stands in the spec in Dispatch that the replay proof was built from, and a person approves each new version of it.
`native_clock.bzl` applies the patch to the sums whose module versions it downloads, so the carry's module source is the patched one.
When the carry's output changes, pin again:

```bash
tools/moves/cmd/legion-carry/native-clock-pin.sh fixtures/native-clock-carried-<next n>
```

It builds the action, pushes the two commits under the tag, and writes their pins into `native_clock_carried.bzl` and the derived targets and the parts the build test leaves out into `native_clock_targets.bzl`.
`native_clock.bzl`, whose rule makes `@native_clock_inputs`, loads neither file, so a new pin fetches `@native_clock_carried` again and not the action's inputs.

## The registry's `bazel_format` maps

A map that sets `bazel_format` runs the head's `//:gazelle` with a nested Bazel of the head's own module graph, which reads no network.
`@registry_head_bazel` (`tools/moves/registry/head_bazel.bzl`) makes that Bazel's inputs from the checkout's pins, as the native clock proof's are made (`tools/moves/internal/sealedbazel/repository_cache.bzl`): a repository cache of each file `MODULE.bazel.lock` names by digest, with the Go SDKs of its facts, the coverage tools archive, the Bun binary that `.github/ci-tools.yaml` pins and the archives the graph's module extensions download by a digest the lock does not hold, among them the zig SDK that hermetic_cc_toolchain's own pins name for the machine; and the Bazel of `.bazelversion` for the machine, held to the digest of its `.github/ci-tools.yaml` row.
`//tools/moves/registry:head_modules` downloads the module versions that the head's sums and the `go.sum` of the lock's Gazelle module name.
The head's sums are `go.work.sum` and the `go.sum` of each module `go.work` uses, or, in a head that has no `go.work`, the root `go.sum`.
The test gives that Bazel a `~/.bazelrc` of its own that names them, with downloads off, and puts it, with this repository's buildozer and buildifier, on `PATH` (`tools/moves/internal/sealedbazel`); it leaves out each other directory of `PATH` that holds one of the three, so a program the target does not declare is a `no-bazel-tool` refusal.
That rc also stands rules_go's default analyzer in for the head's `go_sdk.nogo`, which builds from the head's own packages that the tree lacks, since Gazelle runs no analyzer.
A merged-range entry whose tree pins a module version the head's lock does not fails offline, naming that repository.
`TestDeclaredRegistryRegeneratesABazelFormatMapOnTheHeadsModuleGraph`, the `bazel_format` fixture, runs in `registry_format_test`.
Its tree holds the head's own `MODULE.bazel`, `MODULE.bazel.lock`, `.bazelversion`, `.bazelrc`, `REPO.bazel` and root `BUILD.bazel`, its Go module files, each file that `MODULE.bazel` or a file it includes names by a label, such as an include, a patch or the `.bzl` file of a `use_repo_rule`, the `BUILD.bazel` of each package of this repository that a line added by one of those patches names, each file that a `load` of those files names, and each file that an option or an `import` of `.bazelrc` names by its path, such as the downloader config, which `@registry_head_bazel` finds from them, copies and watches.
Its Go module files are `go.work`, `go.work.sum` and the `go.mod` and `go.sum` of each module `go.work` uses, or, in a head that has no `go.work`, such as one after a root-module fold, the root `go.mod` and `go.sum`.
A file or a target of this repository that they come to need and the tree lacks fails `//tools/moves/registry:gazelle_cache`, with Bazel's error naming it; the repair is in `registry_head_files` of `tools/moves/registry/head_bazel.bzl`.
It also holds an empty `BUILD.bazel` at each other package of the head, as `@legion_workspace_packages` (`bazel/go/workspace_packages_repository.bzl`) lists them, and at no other directory, so a macro of the root package that reads that list loads in the tree as it does in the head, and a glob stops at the head's package boundaries.
The tree's `.bazelrc` is the head's with one more line, which lets a glob match nothing, since the tree lacks most of the files that the root package's globs match.
On that tree a `bazel_format` map moves a package the test adds to the `tools` module, and the declared comparison regenerates the move's head with the tree's `//:gazelle`, with downloads off; the same comparison with git alone on `PATH` refuses the map with `no-bazel-tool`.
`//tools/moves/registry:gazelle_cache`, a build action, builds the tree's `//:gazelle` once with that sealed Bazel and keeps its disk cache, and vendors the two repositories whose fetch compiles a program: hermetic_cc_toolchain's `zig_config`, its Zig launcher, and Gazelle's `bazel_gazelle_go_repository_tools`, the Go programs that its `go_repository` runs.
Its `VENDOR.bazel` pins both, so the nested Bazel uses them as they are, and fails where one is missing.
Like the native clock action, it runs in a `TMPDIR` of its own (`run_in_scratch`).
Each map's nested Bazel uses the two as the head built them, also for a merged-range entry with another tree: they only help to build `//:gazelle`, and the `//:gazelle` that writes the map's files comes from the entry's own tree.
`format_report` and `registry_format_test` each copy that disk cache to private writable regular files, so Bazel can refresh their timestamps without changing the declared producer, and link the vendor directory without copying it.
Their nested builds reuse cached `//:gazelle` actions and compile none of those programs.
The fixture requires disk-cache hits when `LEGION_REGISTRY_GAZELLE_CACHE` supplies the cache; without it, the fixture still checks regeneration, map selection, repository-cache immutability and the missing-tool refusal.
The test gives no repository contents cache: a nested build with `--repo_contents_cache` waits in a repository fetch until the test times out.
The action's inputs are that Bazel, the tree, its repository cache and its module tree alone (`tools/moves/internal/gazellefill`), so a change to a file of the tree, such as the head's module graph or pins, or a package added to or removed from the head, runs it again, and no other change does.
Bazel keys each cached action on its inputs, so a tree whose module graph differs builds what the disk cache lacks, or fails offline.
