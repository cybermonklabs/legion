# Skills

Each directory here is one skill.
A skill's front matter can name the plugins that ship it in `metadata.plugins`: one string of plugin names separated by single spaces, each an npm name without its scope, from `pi-envoy`, `pi-cipher`, `pi-dispatch`, `pi-legion`, `claude-envoy`, `claude-code-dispatch`, `claude-code-cipher`, `codex-envoy`, `codex-dispatch` and `codex-cipher`.
`scripts/plugin-skills.ts` reads the field for each plugin's pack and build, and refuses a value it cannot read.
A skill that no front matter places ships where it is listed: in a plugin's list in `scripts/pi-plugin-prepack.sh`, as a link in `packages/claude-envoy/skills/` (Claude Code and Codex), or, for a Legion skill, in a row of `packages/pi-shared/src/role-skills.json`.
A new skill also joins both `patch_paths` and `paths` of the entry in `.github/release-version-args.json` of each plugin that ships it.
The root `ARCHITECTURE.md`, in the item "Skills, in `skills/`" under "Components", says how one skill links to another.

## What a skill holds

- `SKILL.md` opens with frontmatter: `name`, the directory's name, and `description`, each on one line.

- Write a skill as [`writing-agent-skills`](https://github.com/sjawhar/dotfiles/blob/main/plugins/sjawhar/skills/writing-agent-skills/SKILL.md) says: its `description`, and how long a `SKILL.md` and each reference may be.

- The `SKILL.md` body holds the routing, and the rules the model would not follow by default.

- A procedure is numbered steps, with no narrative.

- Detail goes in `references/`, one level deep.
  `SKILL.md` names each reference where it is needed, with the condition for reading it ("Read `skill://<name>/references/x.md` when ...").
  Merge a small reference into `SKILL.md`, and delete one that nothing names.

- No history: no dates, incidents, issue keys or pull request numbers.
  No emphasis words used as force: a rule that needs force is a check.

- A fact lives in one skill, and the others link to it.

- Keep each skill file path that code, a prompt or another skill names, or change the namer in the same change.
  The skills guards resolve `skill://` links only in skills and daemon prompts, not in Go or TypeScript source.

## Links and names

- A Legion prompt (a skill, a role prompt in `packages/daemon/internal/prompts/roles/`, or an agent in `packages/pi-legion/agents/`) names a task agent only as `task(agent="<name>")` and a skill only as `skill://<name>`:
  the daemon's boot gate checks only those forms.

- A task agent runs as a background job, so a prompt that dispatches one also names `wait`, the tool that reads its result.

- `packages/pi-shared/test/skills-guard.ts` holds the checks each plugin's tests run over its staged skills.
