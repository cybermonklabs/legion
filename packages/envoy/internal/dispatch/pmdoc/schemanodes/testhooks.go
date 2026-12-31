//go:build testhooks

package schemanodes

var afterAttributeNodesRead func()

func attributeNodesRead() {
	if afterAttributeNodesRead != nil {
		afterAttributeNodesRead()
	}
}
