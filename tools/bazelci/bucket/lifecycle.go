package bucket

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// SpecLifecycle is the bucket's lifecycle configuration, byte for byte the spec's lifecycle.json,
// the file `aws s3api put-bucket-lifecycle-configuration --lifecycle-configuration` takes
// (dispatch://INFRA-7803 spec, "The bucket in the owner's AWS account").
//
//go:embed lifecycle.json
var SpecLifecycle []byte

// Rule is a lifecycle rule that deletes objects: each whose name starts with Prefix and that
// carries every tag of Tags, Days after its creation.
type Rule struct {
	ID     string
	Prefix string
	Tags   map[string]string
	Days   int
}

// SpecRules are the rules of SpecLifecycle that delete objects.
func SpecRules() []Rule {
	rules, err := ParseLifecycle(SpecLifecycle)
	if err != nil {
		panic(fmt.Sprintf("bucket: the embedded lifecycle.json: %v", err))
	}
	return rules
}

type lifecycleTag struct {
	Key, Value string
}

// lifecycleConfiguration is the part of S3's lifecycle configuration the spec's rules use. A field
// it does not name (an expiration by date, a transition, a rule of noncurrent versions) fails the
// read, since a reading that dropped it would apply another rule than the bucket does.
type lifecycleConfiguration struct {
	Rules []struct {
		ID     string
		Filter struct {
			Prefix *string
			Tag    *lifecycleTag
			And    *struct {
				Prefix string
				Tags   []lifecycleTag
			}
		}
		Status     string
		Expiration *struct {
			Days int
		}
		AbortIncompleteMultipartUpload *struct {
			DaysAfterInitiation int
		}
	}
}

// ParseLifecycle reads a lifecycle configuration in the JSON of
// put-bucket-lifecycle-configuration and answers its enabled rules that delete objects; a rule
// that only aborts multipart uploads deletes none.
func ParseLifecycle(data []byte) ([]Rule, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var c lifecycleConfiguration
	if err := dec.Decode(&c); err != nil {
		return nil, fmt.Errorf("lifecycle configuration: %w", err)
	}
	var rules []Rule
	for _, r := range c.Rules {
		switch r.Status {
		case "Enabled":
		case "Disabled":
			continue
		default:
			return nil, fmt.Errorf("lifecycle rule %q: status %q is neither Enabled nor Disabled", r.ID, r.Status)
		}
		if r.Expiration == nil {
			continue
		}
		if r.Expiration.Days < 1 {
			return nil, fmt.Errorf("lifecycle rule %q: expiration after %d days", r.ID, r.Expiration.Days)
		}
		rule := Rule{ID: r.ID, Days: r.Expiration.Days}
		f := r.Filter
		switch {
		case f.And != nil && f.Prefix == nil && f.Tag == nil:
			rule.Prefix = f.And.Prefix
			rule.Tags = map[string]string{}
			for _, t := range f.And.Tags {
				rule.Tags[t.Key] = t.Value
			}
		case f.Tag != nil && f.Prefix == nil && f.And == nil:
			rule.Tags = map[string]string{f.Tag.Key: f.Tag.Value}
		case f.And == nil && f.Tag == nil:
			if f.Prefix != nil {
				rule.Prefix = *f.Prefix
			}
		default:
			return nil, fmt.Errorf("lifecycle rule %q: a filter names one of Prefix, Tag and And", r.ID)
		}
		rules = append(rules, rule)
	}
	return rules, nil
}

// Expiry answers when the rules delete an object of that key and those tags, created at created:
// the earliest of the matching rules, each the creation plus its days rounded up to the next
// midnight UTC, as S3 counts them
// (https://docs.aws.amazon.com/AmazonS3/latest/userguide/lifecycle-expire-general-considerations.html).
// An object no rule matches has none.
func Expiry(rules []Rule, key string, tags map[string]string, created time.Time) (time.Time, bool) {
	var at time.Time
	found := false
	for _, r := range rules {
		if !strings.HasPrefix(key, r.Prefix) || !carries(tags, r.Tags) {
			continue
		}
		t := midnightFrom(created.UTC().AddDate(0, 0, r.Days))
		if !found || t.Before(at) {
			at, found = t, true
		}
	}
	return at, found
}

// carries says tags holds each tag of want.
func carries(tags, want map[string]string) bool {
	for k, v := range want {
		if got, ok := tags[k]; !ok || got != v {
			return false
		}
	}
	return true
}

// midnightFrom is t where it is a midnight UTC, else the next one.
func midnightFrom(t time.Time) time.Time {
	day := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
	if day.Equal(t) {
		return day
	}
	return day.AddDate(0, 0, 1)
}
