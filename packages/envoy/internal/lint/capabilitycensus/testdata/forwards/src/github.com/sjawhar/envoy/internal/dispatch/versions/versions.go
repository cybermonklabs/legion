package versions

// DeleteKeptOf is the statement that deletes the kept row of key $1, which the stop of
// TestADeleterNamedByItsPathHoldsOnlyInItsPackage names a deleter of kept_rows by this package's
// path.
const DeleteKeptOf = "delete from kept_rows where key = $1"
