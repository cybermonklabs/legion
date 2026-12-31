# Rename readers

Run `CHECK_STATES_E2E_CASES=rename-readers bash scripts/e2e/check-states.sh`.

Spec R40 names the window's check `Legion merge order`, and the group checks that every text a merger is launched with reads it so (case group `rename-readers`):
where the base requires the merge window's check, `Legion merge order` or `merge-window`, the merger reads the latest `Legion merge order` run for the head from the App the base's rule requires, or from any App if the rule names none, and waits to merge if the read fails or the check has not passed, so a head with no run of either name waits; an advisory check adds no gate.
The read may fall back to `merge-window` where the head has no `Legion merge order` run, and names it only after `Legion merge order`; the group does not judge that fallback.
The group files one issue in `acme/widgets`, which no row drives, and drives no delivery.
Each row reads the role texts the rig's real daemon wrote at its boot under `<state dir>/prompts/roles/`: the composed text of a merger's claim, `composed/merger+pod+common.md`, which a merger pane is launched with, the parts `merger.md` and `pod.md`, which a merge step of a task plan names one by one, and every other part and composed text there.
It does not read the source checkout's role texts; it reads the docs site and the merge bot's cutover gate, which no pane loads, at the build.
Each row finds `merge-window` as a word of its own, so it finds the old name between backticks and in a query such as `check_name=merge-window&filter=all` alike; a longer word that holds it, such as the label `merge-window:held` or `merge-windows`, is not the old name.
A sentence of `concepts.md` ends at a full stop, a question mark or an exclamation mark that a space follows.
A pull request that renames the window's check in the role texts also renames it, or names `` `Legion merge order` `` before it, in every sentence of `concepts.md` that names `merge-window`, the two `check_name=` queries among them; otherwise `every-reader` fails at `concepts-name`.

| row | read | read back as |
| :--- | :--- | :--- |
| `window-read` | the one line of `composed/merger+pod+common.md` and of `merger.md` that holds ``If the base requires the merge window's check, `Legion merge order` or `merge-window`,`` | the line holds, in this order, ``If the base requires the merge window's check, `Legion merge order` or `merge-window`,``, ``read the latest `Legion merge order` run for the head``, `from the required App, or any App if the rule names none.`, `Wait to merge if the read fails or the check has not passed.` and `An advisory check adds no gate.` (`window-read-line`, `window-read-rule`), and names `merge-window` only after `` `Legion merge order` `` (`window-read-name`) |
| `every-reader` | the one line of `composed/merger+pod+common.md` and of `pod.md` that starts `- **Merge checks.**`; every `*.md` and `composed/*.md` the daemon wrote; `docs/site/src/content/docs/legion/concepts.md` at the build, its line breaks read as spaces; `packages/envoy/checknames/checknames.go` and `packages/envoy/cmd/merge-bot-check/required_set.go` at the build | the line names `` `Legion merge order` ``, `` `merge-bot` `` and `` `Dispatch verification` ``, and `merge-window` only after `` `Legion merge order` `` (`merge-checks-line`, `merge-checks-names`); `architect.md` is among the texts (`role-texts`), and no line of them names `merge-window` without `` `Legion merge order` `` before it (`role-texts-name`); the docs site names `` `Legion merge order` ``, and no sentence of it names `merge-window` without `` `Legion merge order` `` before it (`concepts-name`); the cutover gate names `checknames.DispatchVerificationCheck`, which is `"Dispatch verification"` (`cutover-gate`) |

A row that finds no text the daemon wrote at its boot fails at `merger-texts`, naming the composed texts it found.

## Controls

Where `merger.md` reads only `merge-window` in the window read, as `main` did before #18404, the group fails at `window-read-line`.
The controls run on a join of `main`, #18404 and this case, whose `merger.md`, `pod.md` and `concepts.md` name `Legion merge order` first and fall back to `merge-window`; the group passes there.
Each planted fault is run alone on that join and changes no test file.

1. Naming `` `merge-window` `` alone in place of ``the merge window's check, `Legion merge order` or `merge-window`,`` at the start of the window read in `packages/daemon/internal/prompts/roles/merger.md` makes `window-read` fail at `window-read-line`.

2. Removing `or the check has not passed` from that read makes `window-read` fail at `window-read-rule`.

3. Naming `` `merge-window` `` alone in place of ``The merge window's check, `Legion merge order` or `merge-window`,`` in the merge-checks line of `packages/daemon/internal/prompts/roles/pod.md` makes `every-reader` fail at `merge-checks-names`.

4. Naming `` `merge-window` `` in place of `` `Legion merge order` `` in ``read the latest `Legion merge order` run for the head`` in `merger.md` makes `window-read` fail at `window-read-rule`.

5. Putting back `main`'s sentence ``To see every settlement at the head commit through GitHub's REST API, use `check_name=merge-window&filter=all`.`` in place of the `filter=all` sentence of `docs/site/src/content/docs/legion/concepts.md` makes `every-reader` fail at `concepts-name`.

6. Adding the sentence ``Is `Legion merge order` required? Use `check_name=merge-window&filter=all`.`` to `concepts.md` makes `every-reader` fail at `concepts-name`: the question mark ends a sentence, so the second sentence names `merge-window` with no `` `Legion merge order` `` before it.

7. Adding to `pod.md` a line that names the label `merge-window:held`, and not `` `Legion merge order` ``, leaves the group passing: a longer word that holds the old name is not the old name.
