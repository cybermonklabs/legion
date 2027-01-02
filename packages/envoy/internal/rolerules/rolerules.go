// Package rolerules holds the number that says what an Envoy image's listener promises about role sends.
package rolerules

// RoleRules is the value of the Envoy image's label org.cybermonklabs.envoy.role-rules: what the
// listener in that image promises about role sends. A deployment reads the label before it starts
// the image, and refuses one that promises less than the deployment needs. An image with no label
// promises nothing. Each value keeps the promises of the values below it:
//
//   - 0: the listener takes hand-overs from the role service.
//   - 1: the listener reads who serves a role, itself or the role service. It passes a send, a claim, a
//     release and a lookup of a role of the service on, and does nothing for a role that is moving.
//   - 2: the listener takes part when roles move between the two. A role message that it stores and a claim
//     that it writes are refused once the move has stopped its side. It holds a call of the stop and does it
//     on the side that serves, and a session that claims its role here gets the mail that the service keeps.
//
// The release whose listener first keeps a further promise raises the value, here and in
// docker/Dockerfile, and adds its line.
const RoleRules = 2
