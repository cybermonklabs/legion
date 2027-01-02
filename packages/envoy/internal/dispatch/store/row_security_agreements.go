//go:build testhooks

package store

import "strings"

func beforeAgreements(source RowSecurityList) RowSecurityList {
	classes := beforeEventTypes(beforeCommentActs(leftThrough(source, "")), milestoneRecordType)
	agreements, decisions := classes["agreements"], classes["decision_keeps"]
	decisions.LockOrder = 0
	classes["decision_keeps"] = decisions
	classes["answer_agreements"] = RowSecurityTable{
		Class: RowSecurityProject, Parents: from{askOf("ask_id")}, Surface: "content", Activated: true,
		onePlan: agreements.onePlan, primaryKeyRead: agreements.primaryKeyRead,
	}
	classes["agreements"] = RowSecurityTable{Class: RowSecurityOpen}
	return classes
}

func contentBeforeAgreements() RowSecurityList {
	return contentOnlyRegistry(withDeclaredSurfaces(beforeJoinedStage(beforeAgreements(RowSecurityClasses))))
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
	if artifacts, err = classes.propagateSQL("artifacts", activePropagationTables(classes)); err != nil {
		return
	}
	const trigger = "create or replace trigger "
	asks, _, _ = strings.Cut(asks, trigger)
	artifacts, _, _ = strings.Cut(artifacts, trigger)
	return
}
