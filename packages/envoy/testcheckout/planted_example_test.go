package testcheckout

import "fmt"

// ExamplePlantedShardControl is the planted fault of #10241's control, not for merge: rules_go's
// test main deals tests to shards and examples to none, so every shard runs this example, and
// testcheckout_test_shards_test must fail naming it.
func ExamplePlantedShardControl() {
	fmt.Println("planted")
	// Output: planted
}
