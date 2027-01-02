Status: both scratch findings are fixed on source reading at 4c1ec4f8; one App-ID case remains; tests not observed. See 4c1ec4f8-assessment.json.

With supported client-ID-only configuration, a copied verdict with app_id=0 still has zero after its next successful write, contrary to the task's explicit next-write-fill rule. The window takes e.GitHub.AppID(), which returns configured numeric ID only. AppIdentity sends GET /app and returns its numeric answer without populating that getter.

Recovery can store a known numeric App ID. A later successful patch of that same run then passes publication.appID=0 and overwrites it through storeVerdict's unconditional app_id assignment. Preserve a known same-run ID and use the identity already resolved for the pass.

Source: packages/envoy/internal/dispatch/mergewindow/evaluator.go:448, post_verdicts.go:278–280, publisher.go:33 and evaluator_state.go:443–451,564,641; packages/envoy/internal/dispatch/githubapp/installations.go:299–329,393–399. The current window reader does not filter on its App ID, so this finding asserts the explicit task rule and metadata loss only. The reviewer did not inspect production configuration for this condition.
