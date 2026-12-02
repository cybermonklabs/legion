package privatebucket_test

import (
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/privatebucket"
)

// TestTheProjectValueCarriesItsPrivateSince: a project's value round-trips with its
// private_since; a record whose private_since is absent, null, the zero time, not in UTC or finer
// than a microsecond is no record; and NewProject holds a time given in another zone or with
// nanoseconds in the one form Decode encodes again.
func TestTheProjectValueCarriesItsPrivateSince(t *testing.T) {
	t.Parallel()
	const maxPayload = 1 << 20
	since := time.Date(2026, 11, 29, 14, 49, 17, 123456000, time.UTC)
	const record = `{"key":"PRIV","slack_channels":["C0123ABC"],"people":["a@example.com","b@example.com"],"private_since":"2026-11-29T14:49:17.123456Z"}`

	t.Run("the value round-trips with its private_since", func(t *testing.T) {
		t.Parallel()
		data, err := privatebucket.Encode(privatebucket.NewProject("PRIV", []string{"C0123ABC"}, []string{"b@example.com", "a@example.com"}, since), maxPayload)
		if err != nil {
			t.Fatalf("Encode: %v", err)
		}
		if string(data) != record {
			t.Fatalf("Encode wrote %s, want %s", data, record)
		}
		value, err := privatebucket.Decode("PRIV", data)
		if err != nil {
			t.Fatalf("Decode: %v", err)
		}
		project, ok := value.(privatebucket.Project)
		if !ok {
			t.Fatalf("Decode answered %T, want privatebucket.Project", value)
		}
		if got := project.PrivateSince(); !got.Equal(since) || got.Location() != time.UTC {
			t.Fatalf("the decoded private_since is %v, want %v", got, since)
		}
	})

	t.Run("a record with no valid private_since is no record", func(t *testing.T) {
		t.Parallel()
		const head = `{"key":"PRIV","slack_channels":["C0123ABC"],"people":["a@example.com","b@example.com"]`
		for name, data := range map[string]string{
			"absent":                   head + `}`,
			"null":                     head + `,"private_since":null}`,
			"the zero time":            head + `,"private_since":"0001-01-01T00:00:00Z"}`,
			"not in UTC":               head + `,"private_since":"2026-11-29T15:49:17.123456+01:00"}`,
			"an offset of zero":        head + `,"private_since":"2026-11-29T14:49:17.123456+00:00"}`,
			"finer than a microsecond": head + `,"private_since":"2026-11-29T14:49:17.123456789Z"}`,
			"not a time":               head + `,"private_since":"yesterday"}`,
		} {
			if value, err := privatebucket.Decode("PRIV", []byte(data)); !errors.Is(err, privatebucket.ErrNotARecord) {
				t.Errorf("Decode of a private_since %s answered %v, %v; want an error wrapping ErrNotARecord", name, value, err)
			}
		}
		if data, err := privatebucket.Encode(privatebucket.NewProject("PRIV", []string{"C0123ABC"}, []string{"a@example.com"}, time.Time{}), maxPayload); err == nil {
			t.Errorf("Encode of a project private since the zero time wrote %s, want a refusal", data)
		}
	})

	t.Run("NewProject holds any time in the one form", func(t *testing.T) {
		t.Parallel()
		east := time.FixedZone("UTC+1", 60*60)
		for name, given := range map[string]time.Time{
			"in another zone":                   since.In(east),
			"with nanoseconds":                  since.Add(789 * time.Nanosecond),
			"in another zone, with nanoseconds": since.In(east).Add(999 * time.Nanosecond),
		} {
			project := privatebucket.NewProject("PRIV", []string{"C0123ABC"}, []string{"a@example.com", "b@example.com"}, given)
			if got := project.PrivateSince(); got != since {
				t.Errorf("NewProject of a time %s holds %v, want %v", name, got, since)
			}
			data, err := privatebucket.Encode(project, maxPayload)
			if err != nil {
				t.Errorf("Encode of a project private since a time %s: %v", name, err)
				continue
			}
			if string(data) != record {
				t.Errorf("Encode of a project private since a time %s wrote %s, want %s", name, data, record)
			}
		}
		now := privatebucket.NewProject("PRIV", nil, []string{"a@example.com"}, time.Now())
		data, err := privatebucket.Encode(now, maxPayload)
		if err != nil {
			t.Fatalf("Encode of a project private since now: %v", err)
		}
		if _, err := privatebucket.Decode("PRIV", data); err != nil {
			t.Fatalf("Decode of the value of a project private since now: %v", err)
		}
	})
}
