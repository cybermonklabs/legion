# The steps of a finding ask's work

Read this when `skill://legion-controller/references/finding-asks.md` sends you here; that file states the rule each section here carries out.

## File a clear defect

Every reply under the evidence mentions the finder's role, the token after `Clear defect from ` (leave out `--mention` when it is `controller`):

```bash
dispatch comment --issue '<the evidence's issue>' --reply-to '<comment id>' --mention 'role:<the finder's token>' --body-file -
```

1. Check it is clear: the fix needs no choice a person must make, in a repository both role GitHub Apps are installed on. Otherwise reply `Not filed: <the choice, or the repository the Apps miss>` and open nothing: the finder opens its ask.
2. Search first (`skill://dispatch-first`). When an open issue tracks it, link it to its approved root if needed (`skill://legion-controller/references/filing.md#linking-an-issue-already-filed`). If a live tree owns that issue (its record's `tree`), file nothing and reply `Not filed: dispatch://<KEY>; role:<token> is mentioned here`, adding `--mention 'role:<that tree's architect's token>'`: it reads the evidence here. Otherwise comment the evidence there and reply `Filed dispatch://<KEY>`.
3. When a live tree's approved root holds the fix in its class or unfinished work (`skill://legion-controller/references/filing.md#an-issues-approved-root`), or its open pull request changes the files the fix touches (the live trees: `skill://legion-controller/references/admission.md`; the files: `skill://legion-worker/references/github-reads.md`, never one `gh` call per pull request), file nothing and reply the same way, with its root for `<KEY>`. Build each token as `skill://legion-controller/references/operations.md#a-request-to-another-session` says.
4. Otherwise file it where the fix belongs, in the project that repository maps to, or in your own project when Dispatch maps it to none.
   Choose its parent and label by `skill://legion-controller/references/filing.md#an-issues-approved-root`; without an approved root:
   `dispatch issue --project <KEY> --repo <owner/name> --title '<the defect>' --label legion --spec-file -`
   The spec states the defect, where the fix belongs and the fix, and ends with the `Filed for Legion from` line.
5. Reply `Filed dispatch://<NEW KEY>`.
