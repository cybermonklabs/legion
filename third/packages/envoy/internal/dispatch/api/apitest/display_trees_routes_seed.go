//go:build testhooks

package apitest

import (
	"sync/atomic"
)

var StoredTextReadings atomic.Int64

const AgentFooter = ` <!-- legion: {"session":"s","phase":"p"} -->`

const (
	NotesWithAnAskBlock = "# Notes\n\nThe second version.\n\n" +
		":::ask{#notes-ask urgency=\"med\" multiple=\"false\"}\n" +
		"Which **note** does the page draw first?\n\n" +
		"- The first: The note its writer wrote *first*.\n" +
		"- The newest: The note written **last**.\n" +
		":::\n"
	GuideWithAnAskBlock = "# Guide\n\nHow the drive project works.\n\n" +
		":::ask{#guide-ask urgency=\"med\" multiple=\"false\"}\n" +
		"Which **guide** does a newcomer read first?\n\n" +
		"- This one: The *guide* of this project.\n" +
		"- The index: The **index** of every guide.\n" +
		":::\n"
	SpecAskBlock = ":::ask{#spec-question urgency=\"med\" multiple=\"false\"}\n" +
		"Which **store** does the drive read its rows from?\n\n" +
		"- The stored one: The tree the *write* stored.\n" +
		"- A fresh one: A tree read at the `moment` of the read.\n" +
		":::"
)
