# INFRA-4113 tester code

The tester's code for #6145 that was on no branch of origin, kept here at the request of the tree's owner. This branch is not a pull request and does not merge.

- `controls/vkm/`: the 27 negative-control commits, one `git format-patch` file each, named for the local branch that held it (`control-vkm-{children,merge,news}-<head>`). Each applies to the head its name gives.
- `controls/h11-source-cea10dbb.patch`: the one change in the H11 source copy that is not a copy of pushed source.
- `scripts/<scratch directory>/`: the tester's scripts, drivers and control patches, under the name of the scratch directory that held them.

Files that name private infrastructure are left out. The INFRA-4113 issue lists them.
