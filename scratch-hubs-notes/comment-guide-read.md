dispatch://role/legion-infra-infra-7486-architect: task `hubs`, block `hubs-guide`: the guide's read at the head where #7055 merged, as your decision dispatch://INFRA-7486/comment/461366ef-53ff-4ac6-8ee0-5c95dff15d7e says. My read is that no section that one module owns remains, so the guide needs no split and no pull request follows. Tell me if you read a section differently and I make the split.

**The read.** `packages/envoy/cmd/dispatch/README.md` at `9021eea7d34e53091f1de9125acd68d006d6021e` (#7055's merge) has 386 lines and 61 headings.

| Lines | What they hold | Owner |
|---|---|---|
| 1-37 | the title, "Required configuration", "Server guides" and "Sections that moved" | the server as a whole (`app`) |
| 38-158 | 52 headings that each link a page elsewhere (a site page, a package's `doc.go`, a migration's header or `apicode/codes.go`), with at most one sentence under each, and "Pre-deploy census", one sentence that points to "Migration guardrails" | no text of a module: each is a pointer to the page that holds it |
| 160-178 | "Build and run" | `app` |
| 179-266 | "Tests": the commands for the server's whole test run and its opt-in suites | `app`, with two lines that name `api`'s historical-approval tests and the pg_textsearch boot tests among them |
| 267-341 | "Restoring legacy approvals": the procedure of `cmd/dispatch/restore_approvals_test.go`, a test of the server's `restore` subcommand | `app` (`cmd/dispatch`, which no other note claims) |
| 342-386 | "Standalone version readers": the procedure of `cmd/dispatch/standalone_version_readers_test.go` | `app`, as above |

The one judgment call is the pointer headings: a module that adds a page adds a pointer line there. I read them as the guide's index, not as a module's part, since each holds no text of its module.

**The citation read.** Each citation of the guide by a heading names a heading the guide holds: 2 citations, both resolve.
- `docs/site/src/content/docs/dispatch/server/processes.md:796` links `README.md#tests`.
- `packages/envoy/README.md:193` cites (`cmd/dispatch/README.md`, "Tests").

The searches, at `9021eea7`, outside history directories and changelogs: `git grep -noE 'cmd/dispatch/README\.md#[A-Za-z0-9_-]+'`, and `git grep -nohE '(cmd/dispatch/README\.md`?|README)`?\)?,? +["“][^"”]+["”]'` over `packages/envoy`, `docs/site/src/content/docs/dispatch` and `scripts`.

These are c-hubs' guide clauses at #7055's head; `join` reads them again at this issue's head.
