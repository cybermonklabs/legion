## The owner-first read's cost: scratch run S1, cited

cb-degraded asks that S2's plans stand beside the owner-first read's cost from scratch run S1
(dispatch://INFRA-7302/artifact/prefilter-numbers-md@v1, section 3). S1 is not run again here. Its
figures come from dispatch://INFRA-7302/artifact/scratch-costs-s1-s5-results-md@v1, the table
"Measured unit inputs and reductions", column "S1 whole µs/window". The cells come from the
corrected run `20261223T084947Z-0d9bf9f4e1fa-804b` (10x) and the original run
`20261223T065438Z-0d9bf9f4e1fa-a4a0` (1x). Their source is at `4645c8a8` on
`legion/INFRA-7302-cost-source`. The cells file is
`out/legion/scored/infra7302-a27-s-costs-10x-20261223/cells.txt` in the build-output bucket, generation
`1798044382582543`, SHA-256 `93fe3c953b4e8d4c2df08b389ccd70941e1c889776a4886bc8f3da0bb93d55de`. The
reduction is `derived.txt` under the same prefix, generation `1798044382695023`, SHA-256
`d1135c370017c81e167d027432fadd63b00b1d0331e94b557e6c991bdf81776e`.

| Scale / temperature | Kind / scope | S1 whole µs/window |
| --- | --- | ---: |
| 10x / warm | comment / one | 32.494 |
| 10x / warm | comment / every | 32.494 |
| 1x / cold | comment / one | 460.635 |
| 1x / cold | comment / every | 460.635 |
| 1x / warm | comment / one | 21.423 |
| 1x / warm | comment / every | 21.423 |
| 10x / warm | document / one | 12.359 |
| 10x / warm | document / every | 11.625 |
| 1x / cold | document / one | 68.671 |
| 1x / cold | document / every | 68.671 |
| 1x / warm | document / one | 7.680 |
| 1x / warm | document / every | 8.706 |

S1 ran on the synthetic schema of S1 to S5. That schema joined the owner rows in its own way, not
in the keyed `LATERAL ... LIMIT 1` probes of the arms. The results artifact's section "Limits of
the S3 interpretation" describes the difference. So these figures price an owner-first read of the
same shape. They are not the cost of the head's own statements.
