package api

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"
)

// sweepAccessWrites exercises the same access operations at both versions. A control changes
// an access grant or a fresh target without giving any reader access to TGT.
func sweepAccessWrites(version apiVersion) map[string]sweepRequest {
	prefix := versionPrefix(version)
	accessMethod, people := http.MethodPatch, "people"
	if version == apiV2 {
		accessMethod, people = http.MethodPut, "persons"
	}
	requests := map[string]sweepRequest{}
	add := func(method, path string, status int, hidden, missing func(*testing.T, *sweepWorld) sweepSend) {
		mount := method + " " + prefix + path
		requests[mount] = func(_ *testing.T, w *sweepWorld) sweepCall {
			build := func(send func(*testing.T, *sweepWorld) sweepSend) func(*testing.T) sweepSend {
				return withSweepIdempotency(mount, func(t *testing.T) sweepSend {
					s := send(t, w)
					s.method = method
					s.target = prefix + s.target
					return s
				})
			}
			return sweepCall{hidden: build(hidden), missing: build(missing), control: w.alice, status: status}
		}
	}
	project := func(key, suffix string, body any) sweepSend {
		return sweepSend{target: "/projects/" + key + "/access" + suffix, id: key, body: body}
	}

	// Transfer a fresh project instead of TGT, so later controls still own TGT.
	owner := map[string]string{"owner": sweepNewOwner}
	add(accessMethod, "/projects/{key}/access", http.StatusOK,
		func(t *testing.T, w *sweepWorld) sweepSend { return project(w.newAccessProject(t), "", owner) },
		func(*testing.T, *sweepWorld) sweepSend { return project(rlsMissingProject, "", owner) })

	for _, method := range []string{http.MethodPut, http.MethodDelete} {
		person := "/" + people + "/"
		add(method, "/projects/{key}/access"+person+"{email}", http.StatusOK,
			func(t *testing.T, w *sweepWorld) sweepSend {
				email := sweepGuestEmail()
				if method == http.MethodDelete {
					listOnProject(t, w.database, sweepTarget, "person", email)
				}
				return project(sweepTarget, person+email, nil)
			},
			func(*testing.T, *sweepWorld) sweepSend { return project(rlsMissingProject, person+sweepNoPerson, nil) })

		add(method, "/projects/{key}/access/groups/{name}", http.StatusOK,
			func(t *testing.T, w *sweepWorld) sweepSend {
				group := w.newAccessGroup(t)
				if method == http.MethodDelete {
					listOnProject(t, w.database, sweepTarget, "group", group)
				}
				return project(sweepTarget, "/groups/"+group, nil)
			},
			func(*testing.T, *sweepWorld) sweepSend {
				return project(rlsMissingProject, "/groups/"+sweepNoGroup, nil)
			})

		status := http.StatusNoContent
		var body any
		if method == http.MethodPut {
			status = http.StatusOK
			body = accessGroupInput{Members: []string{sweepGuest}}
		}
		groupSend := func(group string) sweepSend {
			return sweepSend{target: "/access-groups/" + group, id: group, body: body}
		}
		add(method, "/access-groups/{name}", status,
			func(t *testing.T, w *sweepWorld) sweepSend {
				group := w.newAccessGroup(t)
				listOnProject(t, w.database, sweepTarget, "group", group)
				return groupSend(group)
			},
			// The group is visible to full members. Compare against a group with the same owner
			// but no grant on TGT rather than testing whether the reader can tell groups apart.
			func(t *testing.T, w *sweepWorld) sweepSend { return groupSend(w.newAccessGroup(t)) })
	}

	member := func(email string) sweepSend {
		return sweepSend{target: "/members/" + email, id: email, body: memberInput{MemberKind: "limited"}}
	}
	add(http.MethodPut, "/members/{email}", http.StatusOK,
		func(t *testing.T, w *sweepWorld) sweepSend {
			email := sweepGuestEmail()
			listOnProject(t, w.database, sweepTarget, "person", email)
			return member(email)
		},
		func(*testing.T, *sweepWorld) sweepSend { return member(sweepNoPerson) })

	add(http.MethodDelete, "/projects/{key}/access/tokens/{id}", http.StatusNoContent,
		func(t *testing.T, w *sweepWorld) sweepSend {
			minted := w.asOK(t, rlsOwner, http.MethodPost, "/api/v1/me/agent-tokens",
				map[string]any{"name": "Sweep project token", "projects": []string{sweepTarget}}, http.StatusCreated)
			return project(sweepTarget, "/tokens/"+decodeBody[createAgentTokenResponse](t, minted).ID, nil)
		},
		func(*testing.T, *sweepWorld) sweepSend {
			return project(rlsMissingProject, "/tokens/"+missingUUID(), nil)
		})
	return requests
}

func sweepGuestEmail() string { return sweepWord + "-" + uuid.NewString() + "@example.com" }

func (w *sweepWorld) newAccessGroup(t *testing.T) string {
	t.Helper()
	name := uuid.NewString()
	w.asOK(t, rlsOwner, http.MethodPut, "/api/v1/access-groups/"+name, accessGroupInput{Members: []string{}}, http.StatusOK)
	return name
}

func (w *sweepWorld) newAccessProject(t *testing.T) string {
	t.Helper()
	key := fmt.Sprintf("%s%d", strings.ToUpper(sweepWord), w.accessProjects.Add(1))
	w.asOK(t, rlsOwner, http.MethodPost, "/api/v1/projects", map[string]string{"key": key, "name": "A " + sweepWord + " project"}, http.StatusCreated)
	makeRLSPrivate(t, w.database, w.deps.Events, key)
	return key
}
