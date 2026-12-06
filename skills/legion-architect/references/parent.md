# An issue with children

Part of `skill://legion-architect`, section 1, beside `skill://legion-architect/references/decomposition.md`.
Read it before you file children for an issue or set a parent link.

## An issue with children has no code of its own

Every change of an issue with children, and a fix found in its work, goes into an open child's pull request or a new child.
Where an issue whose branch already carries code needs children, file a child for that code, whose work starts from those commits.
Before a child goes to the backlog, move its criterion to a released, open child or a new child, never to the parent's own pull request.

## A root with no code of its own

When every change lands through children, the root's implementer opens its pull request on an empty commit.
Plan no code for the root, and create no child only to give it a commit.

## Class roots and links

A class root (an issue whose spec states a class of work, each member its child) that must take new members is a Legion root with no code of its own, never an issue that holds only a design.
A mention of a class in prose is no link: only a Dispatch `child_of` link (`--parent`) is one, and a root counts only once a person approved its spec.

- A new member of your root's class, new work in your tree's unfinished work, or such a defect the controller sends becomes a child of the tree or part of an open issue's work.

- Once your spec is approved, link each issue already filed that belongs to your root's class or unfinished work: `dispatch issue-update --issue <KEY> --parent <ROOT>`.
  Release a linked issue that has not run.
  One that runs as a root of its own stays its own tree: `envoy_publish` to its architect's role topic your root's key and that `skill://legion-architect/references/view.md` now applies to it.

- Work outside the tree that another approved root holds is a finding for the controller.

