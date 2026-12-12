# `intake-deployment-grace.sh`

Proves the rendered `terminationGracePeriodSeconds` values of `envoy-intake-receiver` (18 seconds) and `envoy-intake-processor` (35 seconds) from `envoy-infra:gcp:Intake`, together with an independently compiled negative control that lowers the processor's grace period to its 30-second drain limit.

## Why it runs on CI

`packages/envoy/infra/gcp` imports `pulumi-gcp`'s `compute` package, so its compilation belongs on a GitHub-hosted runner rather than an issue pod or a build-farm Job.
The row in `.github/e2e-scripts.json` is `dispatch_only: true`, so pull requests, merge groups and the nightly schedule skip it; an operator or agent dispatches it on the exact branch head with:

```sh
gh workflow run e2e.yaml --ref <branch> -f script=intake-deployment-grace
```

## What it writes

Set `INTAKE_DEPLOYMENT_GRACE_EVIDENCE_DIR` (or read the `evidence:` path printed on standard error and in the final JSON summary).
The directory holds:

- `evidence.json`: the commit SHA, tree SHA, pristine run output and rendered Deployment map (`envoy-intake-receiver` and `envoy-intake-processor`), and the independently compiled 30-second mutant's output and patch digest.

- `pristine-build.log`, `pristine-test.log`: the pristine `go test -c -race` build log and test run output.

- `mutant-build.log`, `mutant-test.log`, `mutant.patch`: the overlay build log, test run output and unified diff for the `intakeProcessorGraceSeconds = 30` control.
