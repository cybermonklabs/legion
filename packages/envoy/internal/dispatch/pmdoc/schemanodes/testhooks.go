//go:build testhooks

package schemanodes

var afterAttributeNodesRead func()

func afterAttributeNodesReadForTest() {
	if afterAttributeNodesRead != nil {
		afterAttributeNodesRead()
	}
}
