//go:build unix

package wirerecord

import "strings"

func compareBindings(snapshot StoreSnapshot, start Capture) []Difference {
	if len(start.Programs) == 0 {
		return nil
	}
	var differences []Difference
	for _, stream := range snapshot.Streams {
		for _, durable := range stream.Consumers {
			config := consumerInfo(durable).Config
			inbox := config.DeliverSubject
			if !strings.HasPrefix(inbox, "_INBOX.") {
				continue
			}
			subscribed := false
			for _, operations := range start.Programs {
				for _, operation := range operations {
					if operation.Direction == "client" && operation.Verb == "SUB" && operation.Subject == inbox {
						subscribed = true
					}
				}
			}
			if !subscribed {
				differences = append(differences, Difference{Where: "consumer " + stream.Name + "/" + durable.Name, What: "deliver_subject " + inbox + " has no matching SUB in the head-start transcript"})
			}
		}
	}
	return differences
}

// Only the actual delivery field of a consumer bound in the transcript is eligible. The paired
// snapshots use that consumer identity to rename its delivery field, never matching metadata.
func recordedDeliverInboxes(snapshot StoreSnapshot, start Capture) map[string]bool {
	subscriptions := map[string]bool{}
	for _, operations := range start.Programs {
		for _, operation := range operations {
			if operation.Direction == "client" && operation.Verb == "SUB" {
				subscriptions[operation.Subject] = true
			}
		}
	}
	bound := map[string]bool{}
	for _, stream := range snapshot.Streams {
		for _, consumer := range stream.Consumers {
			inbox := consumerInfo(consumer).Config.DeliverSubject
			if strings.HasPrefix(inbox, "_INBOX.") && subscriptions[inbox] {
				bound["consumer "+stream.Name+"/"+consumer.Name] = true
			}
		}
	}
	return bound
}
