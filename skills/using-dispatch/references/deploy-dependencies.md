# Deploy dependencies

Use the actual resource read and its result where a read is required.
Do not skip it, substitute a value, broaden access or waive checks.

1. **Route the wait.**
   If the same deployment workflows apply both changes and only deployment needs the other change, order the deploys by their resource dependency.
   Do not record that one issue needs the other, and add no start, merge or acceptance hold for this dependency.
   For other deploy waits, use the existing route for the issue, person or service you wait on (`skill://using-dispatch`, “Keep waits visible”).

2. **Choose how to read the resource.**
   When one update deploys both changes, order them with a resource input or `dependsOn` instead of a separate read.
   When you read across programs, use the same reviewed read of the actual resource property in preview and update.
   Keep the credential scope, missing-value handling, secret marking and existing preview exceptions for credentials.
   You may use a stack reference for this read if it has its own review. The same safeguards apply.

3. **Use the actual output.**
   With any stack reference, require the actual resource output.
   If the read returns no output, leave the value unknown in preview and refuse the update.
   Do not use an output change as proof the producer applied successfully.
   If a property is stale, leave the read in the preview. Refuse the update until the producer applies.

4. **Initialize a new stack reference.**
   Before each dependent preview it allows, have the workflow ensure the producer's stack is initialized, even with no resources.
   Include previews of stacked changes. Use the producer's authorized identity and declared secrets provider to initialize the stack.
   In the dependent preview, declare all its program's resources. Do not write stack state in the preview.

5. **Report the actual defect.**
   If the read fails in preview because the resource is absent, keep the read and let preview fail.
   Investigate and report the program or workflow defect that caused the failure.
   Report missing stack initialization as a workflow defect.
   Also report a workflow defect if an earlier change to the same program must succeed in a separate update.
   Close an absent-resource defect only when an authorized repair makes the dependent preview pass with the resource still absent.
   Use the dependent change's existing merge checks to decide whether it can merge.
   Do not make the defect's repair a condition of accepting the dependent change.
