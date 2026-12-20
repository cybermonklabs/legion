// Package pmdoc declares the plant and a method of a deleted writer's name.
package pmdoc

// Node is a block of a document.
type Node struct{ Attributes map[string]any }

// IsAnswerAttribute is the plant.
func IsAnswerAttribute(name string) bool { return false } // want `^deletedwriters: pmdoc declares IsAnswerAttribute, a writer of a second copy of an ask's answer that dispatch://INFRA-5570 deleted: an answer is held once, on the ask node$`

// setAskServerAttributes is a method of a deleted writer's name.
func (n *Node) setAskServerAttributes() {} // want `^deletedwriters: pmdoc declares setAskServerAttributes, a writer`

// IsAnswer is another name.
func IsAnswer(name string) bool { return name == "answer" } // allowed: no writer of a second copy of the answer
