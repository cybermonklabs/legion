package alphastore

func betaWrites() {
	_ = "delete from entry_log"
	_ = "delete from entries" // want `sqlowner owner: .*alphastore/beta.go: func betaWrites: module "beta" writes table "entries" \(owner "alpha"\)`
}
