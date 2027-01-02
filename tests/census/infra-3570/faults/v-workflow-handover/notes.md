# v-workflow-handover notes

- Fault 2 uses the same standalone workflow test for its treatment and control. The source issue's daemon submits a delayed plan write with its former plan attempt after another project's team takes custody. The full composed result is preserved in `evidence/2.txt`.
- Fault 1 names handover/original-team. Under its patch, management-fence passes and original-team fails at the missing predecessor assertion. The clean original-team case passes on its own and writes `handover-complete.json`. See `evidence/original-team-baseline.txt` and `evidence/1-selector.txt`.
