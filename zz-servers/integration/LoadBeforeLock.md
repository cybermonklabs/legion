The parent integrates this hook against P0's final source. The bounded workspace does not implement LoadBeforeLock.

Interface:

```go
LoadBeforeLock(ctx context.Context, artifactID string, conditional bool) (context.Context, func(), error)
```

After P0 successfully acquires the turn and installs its existing failure cleanup, insert the call in LoadBeforeLock.go.fragment. A non-nil error from that call must take P0's existing failure return, which releases the turn before returning. Use the local variable names of the final method. Do not return an unreleased turn on error.

The required order is:

1. AcquireEditTurn for an unguarded edit, or AcquireConditionalEdit for a conditional edit.
2. askBeforeLock on the rooms pool.
3. The resident-room check and its early return.
4. P0's load and preparation.
5. The caller's transaction and owner lock.

Every successful return, including the resident-room return and P0's load-fallback return, must return the context from askBeforeLock. The caller must use that context for Docs.Join. It must keep P0's release function deferred through the entire edit, and call it at the release point P0 already defines.

askBeforeLock marks only after the room question succeeds. On an error it returns the original context. The helper owns no turn, admission, load, history generation, cleanup or release.

The final checkpoint named by the parent, 2355e2b047ce08d372375e384eba3b1cce4c7788, was not readable as source in this clone: git show reported that packages/envoy/internal/dispatch/docs/livewrite.go was absent from that object. No fetch, merge or rebase was performed.

The cancellation test intentionally does not invoke a returned release function on error. It checks that this failure path releases the turn itself, for both conditional values. The document-scoping test first makes the marked document resident, so an ask placed after the resident-room early return cannot satisfy the test.
