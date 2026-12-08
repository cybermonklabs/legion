# Creating children

Read this before you create a child issue.

1. Write each child's spec as `skill://dispatch-writing-specs` says, scaled to the child, each requirement a `requirement` block, with its `verification.md`: its workers read only these.
   Cite no item number of another document and copy no text that does not apply to the child.
   Weigh each separate pull request against combining its work: each round tests a large pull request whole again, and each small one costs a workspace, an admission wait, review, CI, a queue wait and a deploy.
   A repeated change is one child, and deleting what this tree replaced is this tree's work.

2. File each child:

   ```bash
   dispatch issue --project <project> --parent "$LEGION_ISSUE" --title '<child outcome>' --spec-file - <<'EOF'
   <the child's spec>
   EOF
   ```

3. Review the version you filed ("Reviewing a child's spec" in `skill://legion-architect/references/decomposition.md#reviewing-a-childs-spec`) before `release_children`.

- `--project` is the key's prefix (`ACME-3` → `ACME`).
  `--parent` is `$LEGION_ISSUE`, never a child of yours: that child's own architect files its children.

- Pass no `--assignee` unless a person names one: the default keeps the tree's questions in one Inbox.

- As a child's own architect, in the turn you file its children, send one `envoy_publish` to the agent that holds its plan: its planner where its task names one, else its implementer, at `notifications.role.<token>`.
  The message names each child you filed, with its key and repository, and says the plan now covers only this issue's own part and the join with those children's work.
  Send it even when you also stop the task or give a later plan: that agent keeps its session and what it read of the whole issue.

- Every child names the running system its criteria are proven on (the command, service or page its implementer proves them on and a tester step drives) and the repository skill that drives it;
  building a missing path is this tree's work.

- Where the project has architecture components, give each child a `check` for the update of `.dispatch/architecture/<id>.md` of each component its pull request changes.

- Your `Production check` line says whether this project checks production after a merge.
  When it names a role, write one `after_merge` check for the production check in each child's Verification document, with its spec and while the child is open, because a closed issue refuses every new document.
  Under `Production check: off`, write none.

- A role token is `legion-<project>-<key>-<role>` with the daemon's project and the key lower-cased: `legion-acme-legion-41-architect`.
