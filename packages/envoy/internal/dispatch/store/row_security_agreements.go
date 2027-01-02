//go:build testhooks

package store

import "strings"

func beforeAgreements(source RowSecurityList) RowSecurityList {
	classes := cloneRowSecurityClasses(source)
	answers, decisions := classes["answer_agreements"], classes["decision_keeps"]
	answers.Class, answers.View, answers.Parents = RowSecurityProject, false, from{askOf("ask_id")}
	answers.Surface, answers.Activated = "content", true
	answers.onePlan, answers.primaryKeyRead = classes["agreements"].onePlan, classes["agreements"].primaryKeyRead
	decisions.LockOrder = 0
	classes["answer_agreements"], classes["decision_keeps"] = answers, decisions
	classes["agreements"] = RowSecurityTable{Class: RowSecurityOpen}
	return beforeFoldedWords(classes)
}

func contentBeforeAgreements() RowSecurityList {
	return beforeAgreements(beforeEventTypes(contentBeforeCommentActs(), milestoneRecordType))
}

// RowSecurityAgreementsSQL renders the keys of agreements: its stamp and the two functions that pass keys on to it.
func RowSecurityAgreementsSQL() (stamp, asks, artifacts string, err error) {
	classes := contentLeftThrough(RowSecurityClasses, "")
	if stamp, err = classes.stampSQL("agreements"); err != nil {
		return
	}
	if asks, err = classes.propagateSQL("asks", activePropagationTables(classes)); err != nil {
		return
	}
	asks, _, _ = strings.Cut(asks, "create or replace trigger ")
	artifacts, err = artifactsPropagationSQL(classes)
	return
}
