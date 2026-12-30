//go:build testhooks

package api

import "testing"

func init() { routeTourTestHooks = true }

func (tour *routeTour) walking(table []apiRoute) *routeTour {
	tour.routes = v2BoundRoutes(table)
	return tour
}

func (tour *routeTour) stepIssue(t *testing.T, step string) tourIssue {
	t.Helper()
	if !tour.inStepScope() {
		return tour.issue(t)
	}
	tour.stepFixturesMu.Lock()
	defer tour.stepFixturesMu.Unlock()
	if fixture, made := tour.stepFixtures[step]; made {
		return fixture.issue
	}
	issue := tour.issue(t)
	tour.stepFixtures[step] = tourFixture{project: legionProjectOf(issue.Key), issue: issue}
	return issue
}

func (tour *routeTour) stepDocument(t *testing.T, step string) string {
	t.Helper()
	if !tour.inStepScope() {
		return tour.document(t)
	}
	tour.stepFixturesMu.Lock()
	defer tour.stepFixturesMu.Unlock()
	if fixture, made := tour.stepFixtures[step]; made {
		return fixture.document
	}
	project := tour.project(t)
	document := tour.documentIn(t, project)
	tour.stepFixtures[step] = tourFixture{project: project, document: document}
	return document
}

func (tour *routeTour) inStepScope() bool {
	tour.stepFixturesMu.Lock()
	defer tour.stepFixturesMu.Unlock()
	return tour.stepFixtures != nil
}

func (tour *routeTour) withStepFixtures(fixtures map[string]tourFixture, setup func() tourRequest) tourRequest {
	tour.stepFixturesMu.Lock()
	outer := tour.stepFixtures
	tour.stepFixtures = fixtures
	tour.stepFixturesMu.Unlock()
	defer func() {
		tour.stepFixturesMu.Lock()
		tour.stepFixtures = outer
		tour.stepFixturesMu.Unlock()
	}()
	return setup()
}
