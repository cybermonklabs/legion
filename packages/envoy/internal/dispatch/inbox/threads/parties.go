package threads

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/text"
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

// Place gives a person a place in a thread of an issue, read up to now, unless they have one.
func Place(ctx context.Context, tx pgx.Tx, login, thread, issue string) error {
	_, err := tx.Exec(ctx, `insert into user_threads (login, thread_id, kind, project_key, issue_key, read_through)
		values (user_threads_login($1), $2, 'comment', (select project_key from issues where key = $3), $3, clock_timestamp())
		on conflict (login, thread_id) do nothing`, login, thread, issue)
	return err
}

// ForgetDocument takes the threads of a removed document out of every Inbox.
func ForgetDocument(ctx context.Context, tx pgx.Tx, artifact string) error {
	if _, err := tx.Exec(ctx, `delete from user_threads where artifact_id = $1`, artifact); err != nil {
		return fmt.Errorf("clear the inbox threads of the removed document: %w", err)
	}
	return nil
}
