package files

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"strings"
	"unicode/utf8"
)

const GCSScheme = "gs://"

func Open(ctx context.Context, setting string) (Store, error) {
	if setting == "" {
		return nil, errors.New("the file store setting names no bucket")
	}
	if bucket, ok := strings.CutPrefix(setting, GCSScheme); ok {
		store, err := NewGCS(ctx, bucket)
		if err != nil {
			return nil, err
		}
		return store, nil
	}
	store, err := NewS3(ctx, setting)
	if err != nil {
		return nil, err
	}
	return store, nil
}

func CheckGCSBucket(bucket string) error {
	refuse := func(why string) error {
		return fmt.Errorf("file store %q: %q is not a Cloud Storage bucket name: %s", GCSScheme+bucket, bucket, why)
	}
	if bucket == "" {
		return refuse("it is empty")
	}
	limit := 63
	if strings.Contains(bucket, ".") {
		limit = 222
	}
	if n := utf8.RuneCountInString(bucket); n < 3 || n > limit {
		return refuse(fmt.Sprintf("it must be 3 to %d characters long", limit))
	}
	for _, r := range bucket {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-' || r == '_' || r == '.') {
			return refuse(fmt.Sprintf("it holds %q; a bucket name holds only lowercase letters, digits, '-', '_' and '.'", r))
		}
	}
	alnum := func(b byte) bool { return b >= 'a' && b <= 'z' || b >= '0' && b <= '9' }
	if !alnum(bucket[0]) || !alnum(bucket[len(bucket)-1]) {
		return refuse("it must start and end with a letter or digit")
	}
	for part := range strings.SplitSeq(bucket, ".") {
		if part == "" || len(part) > 63 {
			return refuse("each part between dots must be 1 to 63 characters long")
		}
	}
	if addr, err := netip.ParseAddr(bucket); err == nil && addr.Is4() {
		return refuse("it is an IP address")
	}
	if strings.HasPrefix(bucket, "goog") || strings.Contains(bucket, "google") {
		return refuse(`it starts with "goog" or holds "google"`)
	}
	return nil
}
