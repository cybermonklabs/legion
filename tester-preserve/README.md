# INFRA-4113 tester code

The tester's code for #6145 that was on no branch of origin, kept here at the request of the tree's owner. This branch is not a pull request and does not merge.

- `controls/vkm/`: the 27 negative-control commits, one `git format-patch` file each, named for the local branch that held it (`control-vkm-{children,merge,news}-<head>`). Each applies to the head its name gives.
- `scripts/<scratch directory>/`: the tester's scripts, drivers and control patches, under the name of the scratch directory that held them.

The tester's four source copies (H4, H5, H9, H11) are left out: every file in each equals the same file at a pushed commit. Files that name private infrastructure are left out too. The INFRA-4113 issue lists them.
