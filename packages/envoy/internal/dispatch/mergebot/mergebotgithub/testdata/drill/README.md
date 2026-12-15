# The recorded merge-bot drill

A real run of ci.yaml on the group route, started as the merge bot starts a staging's run: a push
of a throwaway commit to the bot's staging branch. The commit adds one test,
`//tools/bazelci/cmd/failed-targets/testdata/drill:drill_test`, which exits 1, and was never merged.

The run: cybermonklabs/legion run 49673117369, the `push` run of `.github/workflows/ci.yaml` on
`refs/heads/automation/merge-bot/01a27c03-bc20-709f-8b78-82ba7734cca9/1` at commit
`afa1037fc97019d32dd62f41d1ae389680c15d05`, whose parent is #9728's head `8abeae1b`. Its verdict job
is `ci-ok`.

The drill's leg, `test-arm64 (8)`, failed in "Judge this leg" alone and kept
`bazel-failed-153009970085`. Five other test legs failed on tests of the branch it was cut from,
each with its own failed-target file (`mergebot_test`, `gazelle_test`, `workflow_expressions_test`,
`api_alone_test`, `e2e_full_shard_3`), and the native legs `envoy-go / envoy-go (leg 3)` and
`(leg 5)` failed in their test step, legs that keep no failed-target file.

The files, read with the commands beside them:

- `jobs.json`: GitHub's jobs of the run's attempt 1, all on one page,
  `gh api 'repos/cybermonklabs/legion/actions/runs/49673117369/attempts/1/jobs?per_page=100'`.
- `artifacts.json`: the run's artifacts,
  `gh api 'repos/cybermonklabs/legion/actions/runs/49673117369/artifacts?per_page=100'`.
- `failed.zip`: the drill leg's `bazel-failed-153009970085` artifact (id 16946880920), as GitHub
  serves it, `gh api repos/cybermonklabs/legion/actions/artifacts/16946880920/zip`.
- `artifact-<id>.zip`: each other failed leg's `bazel-failed-<check run id>` artifact, read the
  same way by its id.

No CI step writes `executed-targets.json` yet, so the run uploaded no `bazel-executed-*` artifact
and the drill holds no `executed.zip`.
