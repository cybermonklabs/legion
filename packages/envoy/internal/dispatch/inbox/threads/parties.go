package threads

import (
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
)

type Parties struct {
	Targets    []string
	People     []string
	Explicit   []string
	BodyPeople []string
	Named      bool
}

func partyTarget(ref text.Ref) string {
	switch ref.Kind {
	case "session":
		return "session:" + ref.ID
	case "role":
		return "role:" + ref.ID
	}
	return ""
}

func ReadParties(parties *Parties, seen map[string]struct{}, body []text.Located) (firstUnroutable string, unroutable bool) {
	for _, located := range body {
		if located.InCode || !located.IsParty() {
			continue
		}
		parties.Named = true
		if located.Kind == "person" {
			if !located.PersonMention {
				continue
			}
			parties.BodyPeople = append(parties.BodyPeople, located.ID)
			key := "person:" + located.ID
			if _, repeated := seen[key]; !repeated {
				seen[key] = struct{}{}
				parties.People = append(parties.People, located.ID)
			}
			continue
		}
		target := partyTarget(located.Ref)
		if _, err := model.ParseRoute(target); err != nil {
			if !unroutable {
				firstUnroutable, unroutable = target, true
			}
			continue
		}
		if _, repeated := seen[target]; repeated {
			continue
		}
		seen[target] = struct{}{}
		parties.Targets = append(parties.Targets, target)
	}
	return firstUnroutable, unroutable
}

func PeopleIn(body string, origins text.Origins) []string {
	if !strings.Contains(body, "dispatch://person/") {
		return nil
	}
	var parties Parties
	ReadParties(&parties, map[string]struct{}{}, pmdoc.ReadBodyPartyReferences(body, origins))
	return parties.People
}
