# Skill scenarios

`rig.sh` lists the commands for building profiles, running scenarios, and scoring their records.

## Score a rebuilt forward case set

Download the staged version-1 `.json` bundles in the Job's trusted setup step. Keep them outside the checkout. Put only the bundles for the selected world in the directory, and use a work directory and remote store key reserved for that set. A restarted Job must use the same bundle filenames and contents.

```sh
bash packages/pi-legion/scripts/skill-scenarios/scored-job.sh \
  forward-only head --world retro-defect --cases /path/to/downloaded-bundles
```

The Job runs each bundle once with `claude-opus-5-5` and once with `gpt-6.2-sol`. It fetches the two recorded commits from public GitHub without credentials and seeds a scratch Dispatch from the captured reads. The selected label's daemon writes the task; the captured task only checks the declared phase and role. A bundle the builder refuses produces a `rig-error` row for its slot and does not stop the rest of the set. Keep the run records under the same access restrictions as the bundles.

The bundle needs the issue read and the captured Markdown for its spec and Verification document.
Include the plan text if the case had a plan. A document read can use the issue's artifact slug
or the artifact ID, with `/text` or `/versions/<number>`. For moments involving a parent or a
child, also capture that issue and its documents. The rebuild tool applies any Dispatch overrides
before this Job reads the bundle.
If the bundle includes `/api/v1/issues/<key>/handoffs`, include each listed `/api/v1/handoffs/<id>`
body. The seeder writes them in the captured list's order before the daemon starts.
