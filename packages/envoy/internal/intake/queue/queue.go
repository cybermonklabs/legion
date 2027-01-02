// Package queue stores webhook deliveries in Pub/Sub or Amazon SQS.
package queue

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/cybermonklabs/legion/packages/envoy/internal/intake/delivery"
	"google.golang.org/api/option"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
)

// Queue publishes whole messages and leases up to most messages on each take.
// ErrUnanswered distinguishes a poll deadline from an empty answer.
type Queue interface {
	Put(ctx context.Context, m delivery.Message) error
	Take(ctx context.Context, most int) ([]Taken, error)
}

// Taken is a delivery held until its lease expires or the caller settles it.
type Taken interface {
	Message() delivery.Message
	Keep(ctx context.Context) error
	Confirm(ctx context.Context) error
	GiveBack(ctx context.Context, after time.Duration) error
}

// ErrTooLarge means the message exceeded a queue limit and was never sent.
var ErrTooLarge = errors.New("intake queue message is too large")

// ErrLeaseLost reports that the provider rejected the delivery's acknowledgment ID.
var ErrLeaseLost = errors.New("intake queue delivery lease lost")

// ErrUnanswered reports a poll that returned no answer before its deadline.
var ErrUnanswered = fmt.Errorf("intake queue poll unanswered: %w", context.DeadlineExceeded)

var errNotStored = errors.New("intake queue did not store the message")

// DefinitelyNotStored reports whether a Put error proves the message was never stored.
// A missing or inconclusive provider answer leaves the outcome unknown.
func DefinitelyNotStored(err error) bool {
	return errors.Is(err, errNotStored) || errors.Is(err, ErrTooLarge)
}

// LeaseDuration is the hold granted at Take and renewed by Keep.
const LeaseDuration = 60 * time.Second

const (
	maxTake      = 10
	maxTakeWait  = 20 * time.Second
	maxGiveBack  = 10 * time.Minute
	leaseSeconds = int32(LeaseDuration / time.Second)
)

var (
	pubSubProject  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9.-]*$`)
	pubSubRegion   = regexp.MustCompile(`^[a-z][a-z0-9]*(?:-[a-z][a-z0-9]*)+[0-9]$`)
	pubSubResource = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_~+.%-]{0,254}$`)
	sqsPath        = regexp.MustCompile(`^/[0-9]{12}/[A-Za-z0-9_-]{1,80}$`)
	sqsRegion      = regexp.MustCompile(`^sqs(?:-fips)?\.([a-z0-9-]+)\.(?:amazonaws\.com(?:\.cn)?|api\.aws)$`)
)

// ValidateAddress checks a queue address without contacting the provider.
func ValidateAddress(address string) error {
	_, err := parseAddress(address)
	return err
}

func parseAddress(address string) (*url.URL, error) {
	u, err := url.Parse(address)
	if err != nil || u.Hostname() == "" || u.User != nil || u.ForceQuery || u.RawQuery != "" || strings.Contains(address, "#") || u.RawPath != "" {
		return nil, errors.New("invalid queue address")
	}
	switch u.Scheme {
	case "pubsub":
		if pubSubProject.MatchString(u.Host) && pubSubResource.MatchString(strings.TrimPrefix(u.Path, "/")) {
			return u, nil
		}
		return nil, errors.New("expected a Pub/Sub address of the form pubsub://project/resource")
	case "https":
		if sqsPath.MatchString(u.Path) {
			return u, nil
		}
		return nil, errors.New("expected an SQS queue URL with an account number and queue name")
	default:
		return nil, errors.New("expected a pubsub:// or https:// queue address")
	}
}

// Open constructs a queue client with the cloud's default credentials. For
// Pub/Sub the address identifies a topic for Put or a subscription for Take.
func Open(ctx context.Context, address string) (Queue, error) {
	return OpenInRegion(ctx, address, "")
}

// OpenInRegion selects a locational endpoint for Pub/Sub when region is set.
// Amazon SQS uses the region in its URL or AWS configuration.
func OpenInRegion(ctx context.Context, address, region string) (Queue, error) {
	u, err := parseAddress(address)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if u.Scheme == "pubsub" {
		var opts []option.ClientOption
		if endpoint := os.Getenv("PUBSUB_EMULATOR_HOST"); endpoint != "" {
			opts = append(opts, option.WithEndpoint(endpoint), option.WithoutAuthentication(),
				option.WithGRPCDialOption(grpc.WithTransportCredentials(insecure.NewCredentials())))
		} else if region != "" {
			if len(region) > 56 || !pubSubRegion.MatchString(region) {
				return nil, errors.New("expected a Pub/Sub region such as us-west1")
			}
			opts = append(opts, option.WithEndpoint(region+"-pubsub.googleapis.com:443"))
		}
		return OpenPubSub(ctx, u.Host, strings.TrimPrefix(u.Path, "/"), opts...)
	}
	var opts []func(*config.LoadOptions) error
	if match := sqsRegion.FindStringSubmatch(u.Hostname()); match != nil {
		opts = append(opts, config.WithRegion(match[1]))
	}
	cfg, err := config.LoadDefaultConfig(ctx, opts...)
	if err != nil {
		return nil, fmt.Errorf("load SQS configuration: %w", err)
	}
	if cfg.Region == "" {
		return nil, errors.New("SQS needs an AWS region in the queue URL or the AWS configuration")
	}
	return NewSQS(address, cfg), nil
}

func backoffSeconds(after time.Duration) int32 {
	after = min(max(after, 0), maxGiveBack)
	return int32((after + time.Second - 1) / time.Second)
}
