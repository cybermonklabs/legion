# Design for findings 1-3 and (a)-(h) at 2e8c04a1 (ruling a293b471)

## 1. A probe whose read ends without keeping the pod (R2)

As the architect's correction rules (dispatch://INFRA-8862/comment/cae0d20e-3956-4d4b-ade4-e89f76aa6e38): an unconditional walk would read the workspace back to back while the cache stays cold, since each walk's operation probes and reads again at once.

So when the read ends without keeping the pod, the probe runs step 1's check once more (the informer, then the bounded live check if the informer says ready).
- Ready: the probe drops the read, logs `cancelled`, and asks for a walk once its registration ends, as a probe whose watch saw the cache ready does. That walk's operation decides on a read of its own.
- Still held: `cache-wait` and no walk; the next periodic walk probes again.
So a clear before the recheck gets a walk at once, and a clear after it waits at most for the next periodic walk: 60 + 30 + 10 = 100 s, the breaking round's own bound.
The probe still never decides.

Rows:
- A clear just before the read ends (the cache turns ready inside the read): one decision within two minutes, at the clear's moment on the fake clock, on a fresh read. Control: today's stale result (no recheck), no decision in that walk.
- A read that ends with the cache still cold: outcome `cache-wait`, no walk asked, and no second read before the next periodic walk. Control: an unconditional walk request.

## 2. The walk's hold paths for an open round (R1)

`reconcileIssuePodUpdate` runs `askLivePodRound` (post the joins, then stored-state asks, under its own `roundOver` and bound checks) before each return that holds an open round:
- unread or pending drift (`drift.reading != podRead` with `open != ""`);
- two pods (`walkOwnsSplitPods`, where the group records an open round);
- every `decided` answer of `completePodUpdate` (turn, background, pod in flight, a replacement the walk starts, a cache hold's included).
The walk opens no round and passes no end check there; the held-walk path keeps its own call.
`askLivePodRound` posts the joins before its asks.

Rows (in `TestPodUpdateARoleStartedInTheRoundsPodIsAskedWithinTwoMinutes`): every role has answered and a turn runs; drift unread; a cold cache on a round that breaks its pod.
Each starts the passes in the reviewer's slowest order (the role ready just after an ask pass, then a walk, then an ask pass, alternating 30 s apart) and asserts the ask enqueued by the role's last ready plus two minutes less a 20 s allowance for pass time.
Control: today's walk, whose ask comes at 120 s.

## 3. The probe's read gets its own worker

`reading, cancel := context.WithCancel(pg.Worker(ctx, pg.ClassSupervise))`, as at `be6e937f`.
Row: a runtime stand-in whose workspace read holds a real tracked connection of the store's pool under the read's context while the test fires the probe's watch; the watch's repository read (`recordedRepository`) must succeed, so the probe sees the cache ready and the next walk decides.
Control: today's shared context, where the watch's read is refused as a nested acquire and reads as an unread repository.

## Smaller

- (a) The timing row waits for the fake's first workspace call before clearing the hold; the cancel row waits for `WorkspaceWorkCancelled` before releasing the old read.
- (b) `keepPodForRound` returns its error; the outcome is `kept` only when the keep was recorded, else `unrecorded` with the error, and the round stays open.
- (c) Every probe exit writes its line; a context that ends writes `error` with the context's error.
- (d) One decision time: the decision line's `decidedAt` and the operation's `startedAt` are the plan clock's one reading at the decision; `completedAt` reads the same clock.
- (e) On each watch tick that finds the cache still held, and when the read ends under a hold, the probe reads the pause clock again and tells the controller once the bound has passed (`tellLateRound`, whose told mark sends one notice).
- (f) The disk-dies page says an unread repository holds the round with no notice; the kind page's two lines on the cache-gate forwarders come back.
- (g) The slowest-order rows assert the decision by the clear plus two minutes less a 20 s allowance (the sums' own margin: 120 - 100), so `livebound30` fails them on behaviour.
- (h) The keep rule is one method on a `*workspaceRead` (also returning (b)'s result); one cache-answer shape (`cacheHold`, built by the cache check and the after-read check, `holds()` spelled once); `endPodUpdates` iterates `machinesGroup(issue)`; `walkAndStart`'s `landed` is `askForWalk`; the join and end-fence tests and their helpers move beside `TestPodUpdateAskSettleDoesNotOpenOrReopenRounds`; `ARCHITECTURE.md` says why the decision reads after every wait and why a cold cache must not hold a keep-capable round; the bare `bool` results are named `rewalk`.
