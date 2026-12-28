Trial of #12926's merge of main after #13272: 99443bc7 with main 0b2586128a34e8979c17650ab3d70ef910e3d167, merged by git merge-tree without a conflict, tree 01ef1cb6badbff8d79206b23989b619d9d6f5633.
- inputs-trial.txt and inputs-rest.txt: per check group, the files main changed since fd17fb18 that its test binary is built from (99443bc7/scripts/inputs.py).
- stripcmp.py <repo> <a> <b>: non-test Go files under packages/envoy that differ in code, comments set aside.
At the real head: prove both tree ids, run the three again against fd17fb18 and the merged main, then have a fresh reader challenge the carry.
