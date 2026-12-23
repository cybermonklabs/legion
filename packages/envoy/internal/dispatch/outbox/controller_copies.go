package outbox

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// controllerCopies reads daemon settings only if a candidate copy is addressed to a
// controller. Each batch or write-recipient read shares the settings and holder results.
type controllerCopies struct {
	ctx  context.Context
	deps Deps

	rolesRead bool
	roles     map[string][]string
	rolesErr  error

	holdersRead bool
	holders     map[string]struct{}
	holdersErr  error
}

// controllerAddresses names the only subjects eligible for the exception. Owning a route,
// following an ask, or replying to it does not itself make a session an addressee.
func controllerAddresses(event model.Event, found *lookups) map[string]struct{} {
	switch event.Type {
	case "ask.answered":
		var addressed map[string]struct{}
		for _, target := range payloadStrings(event.Payload, "named_targets") {
			route, err := model.ParseRoute(target)
			if err != nil {
				continue
			}
			subject := contracts.LegacyAgentSubject(route.ID)
			if route.Kind == "role" {
				subject = contracts.RoleTopicPrefix + route.ID
			}
			if addressed == nil {
				addressed = make(map[string]struct{})
			}
			addressed[subject] = struct{}{}
		}
		return addressed
	case "comment.created":
		author := found.asks[canonicalID(payloadString(event.Payload, "ask_id"))].authorSession
		if subject := addressedAskAuthorSubject(event, author); subject != "" {
			return map[string]struct{}{subject: {}}
		}
	}
	return nil
}

func controllerThreadRoot(event model.Event) string {
	if event.Type != "comment.created" || payloadString(event.Payload, "ask_id") != "" {
		return ""
	}
	return payloadString(event.Payload, "reply_to")
}

func addressedThreadAuthorSubject(event model.Event, look lookup) (string, error) {
	root := controllerThreadRoot(event)
	if root == "" {
		return "", nil
	}
	author, found, err := look.rootCommentAuthor(root)
	if err != nil || !found || author.Kind != "session" {
		return "", err
	}
	return addressedAskAuthorSubject(event, author.ID), nil
}

func addressedAskAuthorSubject(event model.Event, author string) string {
	if author == "" || event.Actor.SameAs(model.Actor{Kind: "session", ID: author}) {
		return ""
	}
	if route, err := model.ParseRoute("session:" + author); err == nil {
		return contracts.LegacyAgentSubject(route.ID)
	}
	return ""
}

func (c *controllerCopies) allows(reach *copyReach, subject, way string, addressed bool) (bool, error) {
	var controllerErr error
	if c != nil && addressed {
		controller, err := c.isController(subject)
		if controller {
			return true, nil
		}
		controllerErr = err
	}
	allowed, err := reach.allows(subject, way)
	if allowed {
		return true, nil
	}
	return false, errors.Join(err, controllerErr)
}

func (c *controllerCopies) isController(subject string) (bool, error) {
	role, roleTarget := strings.CutPrefix(subject, contracts.RoleTopicPrefix)
	if c.deps.ReadControllerRoles == nil || (!roleTarget && c.deps.ReadControllerHolder == nil) {
		return false, nil
	}
	if !c.rolesRead {
		c.rolesRead = true
		c.rolesErr = c.deps.lanes.statement(func() error {
			var err error
			c.roles, err = c.deps.ReadControllerRoles(c.ctx)
			return err
		})
	}
	if c.rolesErr != nil {
		return false, c.rolesErr
	}
	if roleTarget {
		_, configured := c.roles[role]
		return configured, nil
	}
	if !c.holdersRead {
		c.holdersRead = true
		roles := slices.Sorted(maps.Keys(c.roles))
		results := make([]struct {
			holder string
			err    error
		}, len(roles))
		var reads errgroup.Group
		reads.SetLimit(8)
		for i, role := range roles {
			reads.Go(func() error {
				results[i].holder, results[i].err = c.deps.ReadControllerHolder(c.ctx, role)
				return nil
			})
		}
		_ = reads.Wait()
		for i, result := range results {
			if result.err != nil && c.holdersErr == nil {
				c.holdersErr = fmt.Errorf("resolve controller role %q for a session copy: %w", roles[i], result.err)
			}
			if result.holder != "" {
				if c.holders == nil {
					c.holders = make(map[string]struct{})
				}
				c.holders[result.holder] = struct{}{}
			}
		}
	}
	sessionID, _ := strings.CutPrefix(subject, contracts.AgentTopicPrefix)
	if _, holdsControllerRole := c.holders[sessionID]; holdsControllerRole {
		return true, nil
	}
	return false, c.holdersErr
}
