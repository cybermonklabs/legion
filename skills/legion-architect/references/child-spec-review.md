# Reviewing a child's spec

Read this before you review a child's spec or Verification version.

1. Read the child's spec and its Verification document, at the versions you review, against your own spec.
   As a root, use your approved spec.
   As a child reviewing a grandchild, use your current spec.
   While your current spec awaits required parent review, use your newest parent-approved spec instead.

   Refuse gaps that break the rule in `skill://legion-worker/references/results.md#what-a-result-is`.
   Report first if the text omits why data cannot be recovered.
   Ask whether the version serves each requirement of your spec that it names, whether it narrows or contradicts any of them, whether it adds scope your spec does not ask for, and whether each fact it states holds in the code, the docs or a read-only command.
   Use a reader (`plan-reviewer`, `plan-gap-analyst`) where the reading needs one.

2. Approve or request changes, with a reason either way.

3. Post one `dispatch comment` on the child whose first line is exactly one of these, and whose second line is `Verification document v<m>`;
   then tell the child's architect with `envoy_publish`:

   ```text
   Spec review of <child key> v<n> by <parent key>: approved
   Spec review of <child key> v<n> by <parent key>: changes requested
   ```
