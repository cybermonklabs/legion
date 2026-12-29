package verify

import (
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
)

// RuleHubLink refuses the link between the two hubs of the move in a declaration. CloseHub alone writes it,
// into a file that lets no client in, and a step that declared it would open it on a hub in use.
const RuleHubLink Rule = "hub-link"

func hubLink(j *judge) {
	refuse := func(account, subject string) {
		j.refuse(RuleHubLink, account, subject, "the link between the two hubs of the move stands in a closed hub's file alone, and no step declares it")
	}
	check := func(account string, subjects ...string) {
		for _, subject := range subjects {
			if natsgrant.SubjectsOverlap(subject, natslayout.OldHubAPI+".>") || natsgrant.SubjectsOverlap(subject, natslayout.MirrorDelivery("*")+".>") {
				refuse(account, subject)
				return
			}
		}
	}
	for _, a := range j.l.Accounts {
		if a.Name == natslayout.HubLinkAccount {
			refuse(a.Name, "")
		}
		for _, i := range a.ServiceImports {
			check(a.Name, i.Subject, i.Alias)
		}
		for _, i := range a.StreamImports {
			check(a.Name, i.Subject, i.LocalSubject())
		}
	}
}
