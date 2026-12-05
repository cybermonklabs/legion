package githubapp

import "testing"

func TestRequestEndpointTemplates(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		path, template string
		installation   int64
	}{
		{"/app", "/app", 0},
		{"/repos/acme/widgets", "/repos/{owner}/{repo}", 0},
		{"/repos/another/private-repo", "/repos/{owner}/{repo}", 0},
		{"/repos/acme/widgets/check-runs", "/repos/{owner}/{repo}/check-runs", 0},
		{"/repos/acme/widgets/check-runs/42", "/repos/{owner}/{repo}/check-runs/{id}", 0},
		{"/repos/another/private-repo/check-runs/987", "/repos/{owner}/{repo}/check-runs/{id}", 0},
		{"/repos/acme/widgets/commits/abc123/check-runs", "/repos/{owner}/{repo}/commits/{ref}/check-runs", 0},
		{"/repos/acme/widgets/commits/feature%2Fprivate/check-runs", "/repos/{owner}/{repo}/commits/{ref}/check-runs", 0},
		{"/repos/acme/widgets/installation", "/repos/{owner}/{repo}/installation", 0},
		{"/repos/acme/widgets/pulls/17", "/repos/{owner}/{repo}/pulls/{number}", 0},
		{"/app/installations/73/access_tokens", "/app/installations/{installation}/access_tokens", 73},
		{"/repos/acme/widgets/commits/abc123/unknown", "/{other}", 0},
		{"/repos/acme/widgets/check-runs/42/unknown", "/{other}", 0},
	} {
		t.Run(row.path, func(t *testing.T) {
			template, installation := requestEndpoint(row.path)
			if template != row.template || installation != row.installation {
				t.Fatalf("requestEndpoint(%q) = %q, %d; want %q, %d", row.path, template, installation, row.template, row.installation)
			}
		})
	}
}
