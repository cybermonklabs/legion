# The Bun plug-in

`bun-test-plugin.ts` runs `bun test` and keeps the result of each test file.
A test file runs again only when something that its last run used has changed since.
An edit of a function that a test file never called, for example, does not run that file, even if it loads the module.

The engine (`tools/incremental/engine`) notes what each test file used and keeps the results in a store.
All test files that have to run at the same time go to one `bun test --parallel`.

## Run

You need Linux, Bun 1.4, and `incremental-engine`, which `cargo build --release` makes in `tools/incremental/engine`.
Run `bun install` once in this directory.

```sh
incremental-engine run --watch --accept plug-in --store "$STORE" --root "$PROJECT" --give HOME -- \
  bun /path/to/bun-test-plugin.ts --in packages/app --memory "$MEMORY" -- --timeout 60000 --preload ./setup.ts src
```

- `STORE` holds the results and `MEMORY` what makes the next run faster. Both are outside the project. An empty one costs time and changes no result. What Bun made of large modules takes up to 512 MiB of `MEMORY`; beyond that, those that were not used for the longest time are removed.
- `--in` is the directory in which `bun test` runs, below `PROJECT`. Behind the last `--` stand the arguments of `bun test`: flags, files and directories.
- Of your environment variables, a test file sees only `PATH` and those that `--give NAME` names. This tool adds `PWD`, `BUN_RUNTIME_TRANSPILER_CACHE_PATH` and some that begin with `INCREMENTAL_`, and Bun adds its own.
- It prints one line for each test file: `ran` with the reason, `kept`, or `failed`. A failed file runs again next time.
- It ends with 0 if every test file passed.
- With a flag of `bun test` that is not on the list `FLAGS` in `test-set.ts`, nothing is kept. `--coverage`, `--define` and `--update-snapshots` are such flags. The same holds for a setting below `[test]` in `bunfig.toml` that is not on the list `SETTINGS_OF_TESTS`, for every other section but `[install]`, and where `BUN_OPTIONS` is set.
- `--bail`, `--changed`, `--shard` and `--path-ignore-patterns` are refused, since they leave out test files. Name the files instead.
- A program that a test started and left behind does not hold up the run. Where several test files run, Bun ends such a program itself. Where one runs alone, the program goes on, and what it prints later than one second after the end of `bun test` is lost.

### Several sets in one run

Where a project runs `bun test` in several ways, such as in several packages or with other preloads, name each way in a JSON file and give it with `--sets`, in place of `--in` and the arguments behind `--`:

```json
[
  { "name": "web", "in": "packages/web", "args": ["--preload", "./setup.ts", "src"] },
  { "name": "server", "in": "packages/server", "args": ["--timeout", "60000"] }
]
```

```sh
incremental-engine run --watch --accept plug-in --store "$STORE" --root "$PROJECT" --give HOME -- \
  bun /path/to/bun-test-plugin.ts --sets sets.json --memory "$MEMORY"
```

- Each set with something to run gets a `bun test` of its own. As many of them run side by side as their workers fit on the processors, so their tests must not get in each other's way.
- The result of a test file stands under `<set>:<path>`, such as `web:packages/web/src/page.test.ts`. A test file in two sets has two results.
- What a set prints comes in one piece when it is through, below `== web: bun test in <directory>`.
- A name is made of letters, digits and `_ . @ + / -`. With a new name, the whole set runs again.

## What decides

After an edit, the result of a test file is kept if all of this is as it was:

- each function of the project that ran
- each statement that acts, in each module that the file loaded, and the order in which these modules load
- each definition that one of these names, directly or through others, and where each of those names leads
- the content of every other file that it used: data, settings, packages, and what a program that it started read
- the names in each directory that was listed. Bun itself lists many directories when it looks for a module, so a new file can run test files that do not need it
- the variables that it read, the flags of `bun test` and the directory in which it runs, and the versions of Bun and of this plug-in

Comments, layout and types of a module do not count, with the exceptions below.

### A definition, or a statement that acts

A statement at the top of a module is a definition only if it is one of these:

- a `function`
- a `class` that extends nothing, with no decorator, static block or computed name. A static field must have a value that a constant may have
- a `const` whose value is made only of:
  - strings, numbers and other literals, and templates with nothing put in
  - functions, and names that lead to a `function`
  - lists and objects of these
  - `new Map()`, `new Set()`, `new WeakMap()` or `new WeakSet()` with nothing in the brackets
- an import, an export or a type

A definition counts only for a test file that uses it.
Every other statement acts, such as a call, a `let` or a class that extends another one.
It counts for each test file that loads the module.

### A module that counts whole

If a module has anything that this plug-in does not know, every byte of it counts for each test file that loads it, comments too.
That is so for:

- syntax that is not on the list `FORMS` in `module-facts.ts`, such as an `enum`, a `namespace` or a decorator
- a comment with a word behind `@` that is not on the list `WORDS`, or with `@__` or `#__`, since Bun obeys some such comments (`// @bun`, `/* @__PURE__ */`, `@jsx`)
- an import with more than names, such as `with { type: "json" }`
- a module with no import and no export
- a name that is declared twice, that begins with two underscores, or that is no plain name
- a `function` whose name gets another value
- a variable or an import with the name `Map`, `Set`, `WeakMap` or `WeakSet`

### Where code reads its own text

- If code reads the `stack` of an error, every byte of the modules on that stack counts for the test file.
- If code shows an error with `inspect`, takes the text of a function, or holds the text `"stack"`, every byte of each loaded module counts.

## Test files that run each time

- **One that asks for a module by a name that is made in the run**, as in ``import(`./pages/${name}`)``. Nothing can say what such a name would find today. Write each name out instead: `import("./pages/start")`. A constant that the module declares outside all functions does as well: `const PAGE = "./pages/start"` and then `import(PAGE)`, as long as nothing else in the module has the name `PAGE`.
  These count as such a name, whatever they are used for: `createRequire`, `Bun.resolve`, `Bun.resolveSync`, `eval`, `Function`, `require` other than as `require("./name")`, and `import.meta` other than for the place of the module itself (`import.meta.dir`, `import.meta.url` and the like) or as `import.meta.resolve("./name")`.
- **One that asks for a module by a name with a question mark**, as in `import("./clock.ts?again")` or ``import(`./clock.ts?${count}`)``. Bun then loads the module once more, as another one. To be kept, such a test imports the module by its plain name. If it needs a fresh state for each case, let the module give a function that makes one, such as `makeClock()`, and call that in each case.
- One that loaded a module of the project which no import shows, for example because a package loaded it.
- One that loaded a module below a `tsconfig.json` or `jsconfig.json` with an option that is not on the list `OPTIONS` in `project.ts`. Of `jsx`, only `react-jsx` is known. `jsxImportSource`, `emitDecoratorMetadata` and `extends` with the name of a package are not known.

The reason stands in the line of that test file.

## Limits

In these cases a result can be kept though a run today would end otherwise:

- A test that depends on the clock, on random numbers, on what a server answers, or on another process that runs at the same time.
- A test that replaces the global `Map`, `Set`, `WeakMap` or `WeakSet` and puts it back before the file ends. One that is not put back is noticed.
- A test that depends on when a file was written, or on its inode or its number of links. What counts is what a file holds, its kind and its permission.
- A test that depends on `error.line`, on `error.column`, on the column in a stack, or on a stack that it reads by a name that is put together in the run, such as `error["st" + "ack"]`.
- A test that depends on the piece of source text that Bun quotes in some of its error messages. In a run with this plug-in, that piece also holds the marks by which it sees which functions ran.
