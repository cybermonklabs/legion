# Forward-only scored runs

Run `scored-job.sh` from the repository root in the build pod:

```text
bash packages/pi-legion/scripts/skill-scenarios/scored-job.sh <forward-only|forward-owner> <label> --world <world> --cases <dir>
SKILL_SCENARIOS_MODEL=standin bash packages/pi-legion/scripts/skill-scenarios/scored-job.sh <forward-only|forward-owner> <label> --world <world> --cases <one-bundle-dir> --smoke
SKILL_SCENARIOS_MODEL=standin-report bash packages/pi-legion/scripts/skill-scenarios/scored-job.sh forward-only head --world retro-defect --path-check [--count <n>] [--path-control intercept]
bash packages/pi-legion/scripts/skill-scenarios/scored-job.sh <forward-only|forward-owner> <ctl-label> --tree-only [--world <world>]
```

`--cases` requires the world's `c` staged version-1 `.json` bundles, kept outside the checkout.
It scores each bundle once with `claude-opus-5-5` and once with `gpt-6.2-sol`: `2c` scored runs per cell.
`SKILL_SCENARIOS_CASE_FAMILY_ONLY=claude` or `gpt` selects that family's `c` runs on a `--cases` Job only.
The two halves can share one store key without colliding.
Each half counts its own runs and the other half's restored runs, and stays `UNKNOWN` short of `2c`.

`scored-job.sh` passes the case-file count `c` to `rig.sh forward-cell`, and a direct caller of `rig.sh forward-cell` or `score.ts forward-cell` gives `c` too.
[Score a rebuilt forward case set](../../../packages/pi-legion/scripts/skill-scenarios/README.md#score-a-rebuilt-forward-case-set) gives the head threshold and the control rows for `c` cases.

`--smoke` runs one held bundle on the plain stand-in through the same setup and label rig, and records no scored run and no cell.
[One-case unscored smoke](../../../packages/pi-legion/scripts/skill-scenarios/README.md#one-case-unscored-smoke) gives its refusals, the stages its `smoke.json` records, and how normal scoring leaves it out.

The path check uses the scripted model instead of scored case bundles and defaults to one run.
`--path-control intercept` gives its pane the intercepting proxy.
`--cases` takes neither `--count` nor a path check.

`--tree-only` builds a forward control label's tree from its committed manifest and prints its tree path and label-tree record.
It needs no model route, installs or profiles nothing, and launches no run.
It requires the checkout's packages to be installed because `rig.sh label-tree` imports `scored-runs-contracts.ts`.
The work directory must not already hold `label-trees/<label>`: use a fresh `SKILL_SCENARIOS_WORK` or remove the earlier worktree before running it again.
See [Compare the control labels' cuts](../../../packages/pi-legion/scripts/skill-scenarios/tooling/README.md#compare-the-control-labels-cuts) for the comparison with another commit's manifest recipe.

See [Score a rebuilt forward case set](../../../packages/pi-legion/scripts/skill-scenarios/README.md#score-a-rebuilt-forward-case-set) for the canonical setup and evidence procedure.
Control labels apply manifests in fresh worktrees, as the [controls README](../../../packages/pi-legion/scripts/skill-scenarios/controls/patches/README.md#canonical-forward-controls) describes.
`scored-job.sh`'s `label_worlds` lists the supported worlds for each label.
