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
//
// The release whose listener first keeps a further promise raises the value, here and in
// docker/Dockerfile, and adds its line.
const RoleRules = 1
