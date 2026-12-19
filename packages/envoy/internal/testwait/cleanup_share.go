package testwait

// CleanupShare is how long a cleanup that runs after a wait gave up may wait for what it has just
// ended (a call it released, a helper it interrupted) before it kills or reports it: a third of
// Margin, so two such steps and the test's report still fit before go test's alarm. It bounds no
// verdict of a row that has not failed already.
const CleanupShare = Margin / 3
