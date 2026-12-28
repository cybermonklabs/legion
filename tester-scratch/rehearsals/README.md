Rehearsals of #12926's next merge of main, recorded nowhere in Dispatch. Both passed.
- c9d0cb42: 550e12db, main 83fb6b35, #14688 (df51dfcd), one new test. c-burst on disk failed 1 of 25 rounds there and 1 of 25 at 550e12db.
- f76c3f00: 550e12db, main cd3280df, #11527, INFRA-7344's tests. c-burst in memory: 0 of 25 failed on each side. outbox_natslive_test failed once (its database not built in 27 s, a slow machine), then passed 3 of 3.
- No run has #14688 and #11527 together.
- 550e12db-speed.log: c5c0ddfe and 550e12db, with the race detector and without. No difference between the heads; the detector doubles the time.
Next head: python3 stage.py <head> 550e12db... [<main commit> <other merged commit>...], then bash launch-round.sh <8 digits> mem outbox main cmd roll label (and bus infra two if internal/bus or natsgrant changes). Do not edit launch-round.sh while it runs.
