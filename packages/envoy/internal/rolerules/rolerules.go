// Package rolerules holds the number that says what an Envoy image's listener promises about role sends.
package rolerules

// RoleRules is the value of the Envoy image's label org.cybermonklabs.envoy.role-rules: what the
// listener in that image promises about role sends. A deployment reads the label before it starts
// the image, and refuses one that promises less than the deployment needs. An image with no label
// promises nothing. Each value keeps the promises of the values below it:
//
//   - 1: the listener serves no role that the role service serves. It passes a send and a lookup of a
//     role on to the service.
//
// The release whose listener first keeps a further promise raises the value, here and in
// docker/Dockerfile, and adds its line.
const RoleRules = 1
