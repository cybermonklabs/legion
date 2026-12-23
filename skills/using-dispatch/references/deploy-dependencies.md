# Deploy dependencies

1. **Route the wait.**
   If the same workflows deploy both changes and only the deploy depends on the other change, order the deploys by their resource dependency.
   Add no blocker and no start, merge or acceptance hold for this dependency.
   For other deploy waits, use the existing route for the issue, person or service you wait on (`skill://using-dispatch`, “Keep waits visible”).

2. **Choose how to read the resource.**
   If one update orders both changes, use a resource input or `dependsOn` instead of a separate read.
   When you read across programs, use the same reviewed read of the actual resource property in preview and update.
   Keep the credential scope, missing-value handling, secret marking and existing preview exceptions for credentials.
   A separately reviewed stack reference within that scope is optional.

3. **Use the actual output.**
   With any stack reference, require the actual resource output.
   If it is absent, leave it unknown in preview and refuse the update.
   Do not use an output change as proof the producer applied successfully.
   If a property is stale, keep the preview read and refuse the update until the producer applies.

4. **Initialize a new stack reference.**
   Have the deployment workflow initialize the producer's empty stack before every allowed dependent preview, including stacked changes.
   In that step, use the producer's authorized identity and declared secrets provider.
   Declare every resource in the dependent preview without writing stack state.

5. **Report the actual defect.**
   If preview fails because the resource is absent, retain the failed read.
   Investigate and report the actual program or workflow defect.
   Report missing stack initialization as a workflow defect.
   Do the same when an earlier change to the same program must succeed in a separate update.
   Use the actual read and its result, within the existing access scope and without waiving checks.
   Close an absent-resource defect only when an authorized repair passes preview while the resource is still absent.
   Use the dependent change's existing merge checks; the defect's repair does not hold acceptance.
