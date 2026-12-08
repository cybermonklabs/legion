package cijobs

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Scrub projects an answer onto the fields its readers use. Identity replacements depend on
// their source values, not the file's order, so related captures retain their joins.
// The github kind also scrubs public API answers whose actors are outside the public allow-list.
func Scrub(kind string, input []byte) ([]byte, error) {
	s := scrubber{pods: map[string]string{}}
	switch kind {
	case "daemon-log":
		var out bytes.Buffer
		d := json.NewDecoder(bytes.NewReader(input))
		d.UseNumber()
		for {
			var value map[string]any
			e := d.Decode(&value)
			if e == io.EOF {
				break
			}
			if e != nil {
				return nil, fmt.Errorf("decode daemon log: %w", e)
			}
			if e := json.NewEncoder(&out).Encode(s.daemon(value)); e != nil {
				return nil, e
			}
		}
		return out.Bytes(), nil
	case "logging-json", "prometheus", "monitoring":
		value, e := decodeScrubJSON(input)
		if e != nil {
			return nil, e
		}
		var out any
		switch kind {
		case "logging-json":
			out = s.logging(value)
		case "prometheus":
			out = s.prometheus(value)
		case "monitoring":
			out = s.monitoring(value)
		}
		return scrubJSON(out)
	case "environments", "deployments", "deployment-statuses", "approvals", "installation-repositories", "github":
		a, e := ParseHTTP(input)
		if e != nil {
			return nil, e
		}
		value, e := decodeScrubJSON(a.Body)
		if e != nil {
			return nil, e
		}
		var out any
		switch kind {
		case "github":
			out = s.github(value, "")
		default:
			out = s.githubKind(kind, value)
		}
		body, e := scrubJSON(out)
		if e != nil {
			return nil, e
		}
		var result bytes.Buffer
		fmt.Fprintf(&result, "HTTP/1.1 %d %s\r\n", a.Status, http.StatusText(a.Status))
		keys := []string{"Content-Type", "Date", "Link", "Retry-After", "X-Accepted-Github-Permissions", "X-Ratelimit-Limit", "X-Ratelimit-Remaining", "X-Ratelimit-Reset", "X-Ratelimit-Resource", "X-Ratelimit-Used"}
		for _, key := range keys {
			for _, v := range a.Header.Values(key) {
				if key == "Link" {
					v = s.linkHeader(v)
				}
				fmt.Fprintf(&result, "%s: %s\r\n", key, v)
			}
		}
		result.WriteString("\r\n")
		result.Write(body)
		return result.Bytes(), nil
	default:
		return nil, fmt.Errorf("unknown scrub kind %q", kind)
	}
}
func decodeScrubJSON(b []byte) (any, error) {
	var v any
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	if e := d.Decode(&v); e != nil {
		return nil, fmt.Errorf("decode fixture JSON: %w", e)
	}
	var extra any
	if e := d.Decode(&extra); e != io.EOF {
		return nil, fmt.Errorf("fixture must hold one JSON value")
	}
	return v, nil
}
func scrubJSON(v any) ([]byte, error) {
	var b bytes.Buffer
	e := json.NewEncoder(&b).Encode(v)
	return b.Bytes(), e
}

type scrubber struct{ pods map[string]string }

func scrubID(v any) string {
	sum := sha256.Sum256([]byte(fmt.Sprint(v)))
	return fmt.Sprintf("%010d", binary.BigEndian.Uint64(sum[:8])%9999999999+1)
}
func identity(prefix string, v any) string {
	sum := sha256.Sum256([]byte(fmt.Sprint(v)))
	return prefix + "-" + hex.EncodeToString(sum[:4])
}
func scrubNumber(v any) json.Number {
	n, _ := strconv.ParseUint(scrubID(v), 10, 64)
	return json.Number(strconv.FormatUint(n, 10))
}
func object(v any) map[string]any { m, _ := v.(map[string]any); return m }
func picked(m map[string]any, keys ...string) map[string]any {
	out := make(map[string]any, len(keys))
	for _, k := range keys {
		if v, ok := m[k]; ok {
			out[k] = v
		}
	}
	return out
}
func values(v any, fn func(any) any) any {
	if a, ok := v.([]any); ok {
		out := make([]any, len(a))
		for i, v := range a {
			out[i] = fn(v)
		}
		return out
	}
	return fn(v)
}
func publicOwner(s string) bool { return s == "cybermonklabs" || s == "octokit" }
func ownerName(v any) string {
	if text, ok := v.(string); ok && publicOwner(text) {
		return text
	}
	return identity("owner", v)
}
func repoName(v any) string {
	if v == "legion" {
		return "legion"
	}
	return identity("repo", v)
}
func (s *scrubber) user(v any) any {
	m := object(v)
	out := picked(m, "type")
	if id, ok := m["id"]; ok {
		out["id"] = scrubNumber(id)
	}
	if login, ok := m["login"]; ok {
		out["login"] = identity("user", login)
	}
	return out
}
func (s *scrubber) environment(v any) any {
	m := object(v)
	out := map[string]any{}
	if name, ok := m["name"]; ok {
		out["name"] = identity("environment", name)
	}
	if rules, ok := m["protection_rules"]; ok {
		out["protection_rules"] = values(rules, func(v any) any {
			r := object(v)
			out := picked(r, "type")
			if reviewers, ok := r["reviewers"]; ok {
				out["reviewers"] = values(reviewers, func(v any) any {
					m := object(v)
					r := picked(m, "type")
					if reviewer, ok := m["reviewer"]; ok {
						r["reviewer"] = s.user(reviewer)
					}
					return r
				})
			}
			return out
		})
	}
	return out
}
func (s *scrubber) githubKind(kind string, v any) any {
	m := object(v)
	if m != nil && m["message"] != nil {
		return map[string]any{"message": scrubMessage(fmt.Sprint(m["message"])), "status": m["status"]}
	}
	switch kind {
	case "environments":
		out := picked(m, "total_count")
		out["environments"] = values(m["environments"], s.environment)
		return out
	case "installation-repositories":
		out := picked(m, "total_count")
		out["repositories"] = values(m["repositories"], func(v any) any {
			r := object(v)
			o := object(r["owner"])
			out := picked(r, "private", "archived")
			out["id"] = scrubNumber(r["id"])
			out["name"] = identity("repo", r["name"])
			out["owner"] = map[string]any{"login": identity("owner", o["login"])}
			out["full_name"] = identity("owner", o["login"]) + "/" + identity("repo", r["name"])
			return out
		})
		return out
	case "deployments":
		return values(v, func(v any) any {
			m := object(v)
			out := picked(m, "created_at")
			if id, ok := m["id"]; ok {
				out["id"] = scrubNumber(id)
			}
			if env, ok := m["environment"]; ok {
				out["environment"] = identity("environment", env)
			}
			return out
		})
	case "deployment-statuses":
		return values(v, func(v any) any {
			m := object(v)
			out := picked(m, "state", "created_at")
			if id, ok := m["id"]; ok {
				out["id"] = scrubNumber(id)
			}
			for _, key := range []string{"target_url", "log_url"} {
				if text, ok := m[key].(string); ok {
					out[key] = s.url(text)
				}
			}
			return out
		})
	case "approvals":
		return values(v, func(v any) any {
			m := object(v)
			out := picked(m, "state", "created_at")
			if envs, ok := m["environments"]; ok {
				out["environments"] = values(envs, s.environment)
			}
			if user, ok := m["user"]; ok {
				out["user"] = s.user(user)
			}
			return out
		})
	}
	return nil
}

var githubFields = map[string]bool{}

func init() {
	for _, key := range strings.Fields("action total_count workflow_runs jobs check_runs workflow_job workflow_run check_run repository repositories repo head_repository head base sha ref commit author committer date timestamp owner full_name name private archived id login slug app environments protection_rules type reviewers reviewer run_id run_attempt run_number workflow_id head_sha head_branch event status conclusion created_at updated_at run_started_at started_at completed_at check_run_url url html_url target_url log_url steps number runner_id runner_name runner_group_id runner_group_name labels deployment environment deployments state user installation message documentation_url path pull_requests head_commit") {
		githubFields[key] = true
	}
	for _, key := range []string{"check_suites", "check_suite", "parents"} {
		githubFields[key] = true
	}
}
func (s *scrubber) github(v any, key string) any {
	switch x := v.(type) {
	case []any:
		return values(x, func(v any) any { return s.github(v, key) })
	case map[string]any:
		out := map[string]any{}
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		for _, k := range keys {
			v := x[k]
			if !githubFields[k] {
				continue
			}
			switch k {
			case "owner":
				if object(v) != nil {
					o := object(v)
					out[k] = map[string]any{"login": ownerName(o["login"])}
				} else {
					out[k] = ownerName(v)
				}
			case "full_name":
				parts := strings.SplitN(fmt.Sprint(v), "/", 2)
				if len(parts) == 2 {
					out[k] = ownerName(parts[0]) + "/" + repoName(parts[1])
				}
			case "id", "run_id", "workflow_id", "runner_id", "runner_group_id":
				if v == nil {
					out[k] = nil
				} else if text, ok := v.(string); ok && len(text) == 40 {
					sum := sha256.Sum256([]byte(scrubID(text)))
					out[k] = hex.EncodeToString(sum[:20])
				} else {
					out[k] = scrubNumber(v)
				}
			case "login":
				if publicOwner(fmt.Sprint(v)) {
					out[k] = v
				} else {
					out[k] = identity("user", v)
				}
			case "slug":
				if v == "github-actions" {
					out[k] = v
				} else {
					out[k] = identity("app", v)
				}
			case "head_sha", "sha":
				if v == nil {
					out[k] = nil
				} else {
					sum := sha256.Sum256([]byte(scrubID(v)))
					out[k] = hex.EncodeToString(sum[:20])
				}
			case "head_branch", "ref":
				out[k] = identity("branch", v)
			case "name":
				if key == "repository" || key == "head_repository" || key == "repositories" || key == "repo" {
					out[k] = repoName(v)
				} else {
					out[k] = identity("name", v)
				}
			case "runner_name", "runner_group_name":
				out[k] = identity("host", v)
			case "environment":
				if _, ok := v.(string); ok {
					out[k] = identity("environment", v)
				} else {
					out[k] = s.github(v, k)
				}
			case "path":
				out[k] = ".github/workflows/example.yml"
			case "labels":
				out[k] = []any{}
			case "message":
				out[k] = scrubMessage(fmt.Sprint(v))
			default:
				if text, ok := v.(string); ok && strings.HasSuffix(k, "url") {
					out[k] = s.url(text)
				} else {
					out[k] = s.github(v, k)
				}
			}
		}
		return out
	default:
		return v
	}
}
func (s *scrubber) url(text string) string {
	if text == "" {
		return ""
	}
	u, e := url.Parse(text)
	if e != nil {
		return "https://example.invalid"
	}
	if u.Host != "github.com" && u.Host != "api.github.com" && u.Host != "docs.github.com" {
		return "https://example.invalid"
	}
	if u.Host == "docs.github.com" {
		return "https://docs.github.com/rest"
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	start := 0
	if len(parts) > 0 && parts[0] == "repos" {
		start = 1
	}
	if len(parts) > start+1 && parts[0] != "apps" && parts[0] != "repositories" {
		parts[start] = ownerName(parts[start])
		parts[start+1] = repoName(parts[start+1])
	} else if len(parts) > 1 && parts[0] == "apps" {
		if parts[1] != "github-actions" {
			parts[1] = identity("app", parts[1])
		}
	} else if u.Host == "github.com" && len(parts) == 1 && parts[0] != "" {
		parts[0] = ownerName(parts[0])
	}
	for i, part := range parts {
		if _, e := strconv.ParseUint(part, 10, 64); e == nil {
			parts[i] = strings.TrimLeft(scrubID(part), "0")
		}
		if len(part) == 40 {
			sum := sha256.Sum256([]byte(scrubID(part)))
			parts[i] = hex.EncodeToString(sum[:20])
		}
	}
	u.Path = "/" + strings.Join(parts, "/")
	q := u.Query()
	for k, vs := range q {
		switch k {
		case "page", "per_page", "filter", "created":
		default:
			for i, v := range vs {
				vs[i] = identity("name", v)
			}
			q[k] = vs
		}
	}
	u.RawQuery = q.Encode()
	u.Fragment = ""
	u.User = nil
	return u.String()
}

var linkURL = regexp.MustCompile(`<([^>]+)>`)

func (s *scrubber) linkHeader(text string) string {
	return linkURL.ReplaceAllStringFunc(text, func(v string) string { return "<" + s.url(v[1:len(v)-1]) + ">" })
}
func scrubMessage(text string) string {
	lower := strings.ToLower(text)
	switch {
	case strings.Contains(lower, "secondary rate limit"):
		return "You have exceeded a secondary rate limit. Please wait a few minutes before you try again."
	case strings.Contains(lower, "saml"):
		return "Resource protected by organization SAML enforcement."
	case strings.Contains(lower, "resource not accessible by integration"):
		return "Resource not accessible by integration"
	case strings.Contains(lower, "no commit found"):
		return "No commit found for SHA: " + strings.Repeat("0", 40)
	case text == "Not Found":
		return text
	case strings.HasPrefix(text, "list the implement App's installations:"):
		return "list the implement App's installations: request refused"
	case text == "GET /app/installations listed no installation of the App":
		return text
	default:
		return "request refused"
	}
}
func (s *scrubber) daemon(m map[string]any) map[string]any {
	out := picked(m, "time", "level", "msg", "installations", "before_reset")
	for _, key := range []string{"app_id", "installation_id"} {
		if v, ok := m[key]; ok {
			if v == "" {
				out[key] = ""
			} else {
				out[key] = scrubID(v)
			}
		}
	}
	if v, ok := m["app_slug"]; ok {
		out["app_slug"] = identity("app", v)
	}
	if v, ok := m["owner"]; ok {
		if v == "" {
			out["owner"] = ""
		} else {
			out["owner"] = ownerName(v)
		}
	}
	if v, ok := m["error"]; ok {
		out["error"] = scrubMessage(fmt.Sprint(v))
	}
	if entries, ok := m["installation_list"]; ok {
		out["installation_list"] = values(entries, func(v any) any {
			entry := object(v)
			return map[string]any{"id": scrubID(entry["id"]), "owner": ownerName(entry["owner"])}
		})
	}
	return out
}

var logPair = regexp.MustCompile(`([a-z_]+)=("(?:[^"\\]|\\.)*"|[^\s]+)`)
var sweepFields = map[string]bool{}

func init() {
	for _, key := range strings.Fields("time level msg since cursor failed_attempts deliveries index_entries redelivered would_redeliver request_refused rate_limited waiting delivered expired closed claimed_elsewhere complete rate_limited_until") {
		sweepFields[key] = true
	}
}
func scrubSweep(text string) string {
	out := []string{}
	for _, match := range logPair.FindAllStringSubmatch(text, -1) {
		key, value := match[1], match[2]
		if !sweepFields[key] {
			continue
		}
		if key == "msg" {
			msg, e := strconv.Unquote(value)
			if e != nil {
				msg = value
			}
			switch msg {
			case "webhook redelivery sweep", "webhook redelivery sweep failed", "webhook redelivery sweep resuming after a gap":
			default:
				msg = "webhook redelivery sweep failed"
			}
			value = strconv.Quote(msg)
		}
		out = append(out, key+"="+value)
	}
	return strings.Join(out, " ")
}
func (s *scrubber) logging(v any) any {
	return values(v, func(v any) any {
		m := object(v)
		out := picked(m, "timestamp")
		if payload, ok := m["jsonPayload"]; ok {
			out["jsonPayload"] = s.daemon(object(payload))
		}
		if text, ok := m["textPayload"].(string); ok {
			out["textPayload"] = scrubSweep(text)
		}
		return out
	})
}
func (s *scrubber) prometheus(v any) any {
	m := object(v)
	out := picked(m, "status")
	data := object(m["data"])
	d := picked(data, "resultType")
	d["result"] = values(data["result"], func(v any) any {
		m := object(v)
		out := picked(m, "value", "values")
		metric := object(m["metric"])
		labels := picked(metric, "stream_name")
		if pod, ok := metric["pod"].(string); ok {
			opaque, found := s.pods[pod]
			if !found {
				last := pod[strings.LastIndex(pod, "-")+1:]
				if _, e := strconv.Atoi(last); e == nil {
					opaque = "server-" + last
				} else {
					opaque = "server-" + strconv.Itoa(len(s.pods))
				}
				s.pods[pod] = opaque
			}
			labels["pod"] = opaque
		}
		out["metric"] = labels
		return out
	})
	out["data"] = d
	return out
}
func (s *scrubber) monitoring(v any) any {
	m := object(v)
	out := map[string]any{}
	if series, ok := m["timeSeries"]; ok {
		out["timeSeries"] = values(series, func(v any) any {
			m := object(v)
			out := map[string]any{"points": values(m["points"], func(v any) any {
				point := object(v)
				return map[string]any{"interval": picked(object(point["interval"]), "startTime", "endTime"), "value": picked(object(point["value"]), "int64Value", "doubleValue")}
			})}
			out["metric"] = picked(object(m["metric"]), "type")
			return out
		})
	}
	if _, ok := m["nextPageToken"]; ok {
		out["nextPageToken"] = "page-2"
	}
	return out
}
