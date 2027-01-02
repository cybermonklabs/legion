package delivery_test

import (
	"context"
	"flag"
	"os"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const deliveryTestParallelism = 4

func TestMain(m *testing.M) {
	if err := flag.Set("test.parallel", strconv.Itoa(deliveryTestParallelism)); err != nil {
		panic("set this package's default -parallel: " + err.Error())
	}
	delivery.RecordMergeBotGroup = func(ctx context.Context, pool *store.Pool, group mergebot.Group) (bool, error) {
		return mergebotstore.New(pool).RecordGroup(ctx, group)
	}
	os.Exit(storetest.Run(func() int { return mergewindowtest.Main(m) }))
}
