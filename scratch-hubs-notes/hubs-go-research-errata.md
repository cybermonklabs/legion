# Errata for local://hubs-go-research.md (verified by grep after writing)

- §5 "Assignments deps.X": the post-NewDeps assignments in server_test.go are at 702-713 (deps.LiveSocketAge 702 ... deps.MergeBot = nil 712), not 690-701.
- §7 buildTestServer: docs.New literal ends 606; DepsInput literal is 635-698 (not 635-687); deps.X assignments 702-713; register at 715; served.X assignments 716-735 (served.withRelatedBound 735); registerQuietServerUntil 738; function ends before waitBackgroundOf at 753.
