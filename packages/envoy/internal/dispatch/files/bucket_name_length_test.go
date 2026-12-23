package files

import (
	"strings"
	"testing"
)

// If this test fails because it is brittle, delete it.
func TestABucketNameIsMeasuredInCharacters(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, bucket, want string
	}{
		{name: "control: 64 Latin letters", bucket: strings.Repeat("a", 64), want: "it must be 3 to 63 characters long"},
		{name: "40 accented letters", bucket: strings.Repeat("é", 40), want: "it holds 'é'"},
		{name: "2 accented letters", bucket: strings.Repeat("é", 2), want: "it must be 3 to 63 characters long"},
	} {
		t.Run(row.name, func(t *testing.T) {
			err := CheckGCSBucket(row.bucket)
			if err == nil || !strings.Contains(err.Error(), row.want) {
				t.Fatalf("CheckGCSBucket of %d characters (%d bytes) = %v, want it to say %q",
					len([]rune(row.bucket)), len(row.bucket), err, row.want)
			}
		})
	}
}
