package outbox

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/session"
)

// controllerCopies reads daemon settings only if a candidate copy is addressed to a
// controller. Each batch or write-recipient read shares the settings and holder results.
type controllerCopies struct {
	ctx      context.Context
	deps     Deps
	resolved map[string]roleResolution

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
				if !strings.HasPrefix(route.ID, "legion-") || !strings.HasSuffix(route.ID, "-controller") {
					continue
				}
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
	if c.deps.ReadControllerRoles == nil || (!roleTarget && (c.deps.RoleClaims == nil || c.deps.Sessions == nil)) {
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
		var missing []string
		for role := range c.roles {
			if _, ok := c.resolved[role]; !ok {
				missing = append(missing, role)
			}
		}
		if len(missing) > 0 {
			if c.resolved == nil {
				c.resolved = make(map[string]roleResolution, len(missing))
			}
			maps.Copy(c.resolved, resolveRoles(c.ctx, c.deps, missing))
		}
		for role := range c.roles {
			result := c.resolved[role]
			if result.err != nil {
				if c.holdersErr == nil {
					c.holdersErr = fmt.Errorf("resolve controller role %q for a session copy: %w", role, result.err)
				}
				continue
			}
			if (result.resolution.State == roles.Live || result.resolution.HolderState == session.Unresponsive) && !result.resolution.HolderHandedBack {
				if c.holders == nil {
					c.holders = make(map[string]struct{})
				}
				c.holders[result.resolution.Holder] = struct{}{}
			}
		}
	}
	sessionID, _ := strings.CutPrefix(subject, contracts.AgentTopicPrefix)
	if _, holdsControllerRole := c.holders[sessionID]; holdsControllerRole {
		return true, nil
	}
	return false, c.holdersErr
}
