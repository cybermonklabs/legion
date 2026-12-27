package main

import (
	"context"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
)

func main() {}

func legacy(js nats.JetStreamContext) {
	store, _ := js.ObjectStore("legacy")                             // want `legacy calls \(github.com/nats-io/nats.go.ObjectStoreManager\).ObjectStore on OBJ_legacy \[INFO\]`
	js.CreateObjectStore(&nats.ObjectStoreConfig{Bucket: "created"}) // want `legacy calls \(github.com/nats-io/nats.go.ObjectStoreManager\).CreateObjectStore on OBJ_created \[CREATE\]`
	js.DeleteObjectStore("deleted")                                  // want `legacy calls \(github.com/nats-io/nats.go.ObjectStoreManager\).DeleteObjectStore on OBJ_deleted \[DELETE\]`
	js.ObjectStoreNames()                                            // want `legacy calls \(github.com/nats-io/nats.go.ObjectStoreManager\).ObjectStoreNames on  \[LIST\]`
	js.ObjectStores()                                                // want `legacy calls \(github.com/nats-io/nats.go.ObjectStoreManager\).ObjectStores on  \[LIST\]`
	store.Put(&nats.ObjectMeta{Name: "object"}, nil)                 // want `legacy calls \(github.com/nats-io/nats.go.ObjectStore\).Put on OBJ_legacy \[MSG.GET PURGE\]`
	store.PutBytes("object", nil)                                    // want `legacy calls \(github.com/nats-io/nats.go.ObjectStore\).PutBytes on OBJ_legacy \[MSG.GET PURGE\]`
	store.PutString("object", "data")                                // want `legacy calls \(github.com/nats-io/nats.go.ObjectStore\).PutString on OBJ_legacy \[MSG.GET PURGE\]`
	store.PutFile("file")                                            // want `legacy calls \(github.com/nats-io/nats.go.ObjectStore\).PutFile on OBJ_legacy \[MSG.GET PURGE\]`
	store.Get("object")                                              // want `legacy calls \(github.com/nats-io/nats.go.ObjectStore\).Get on OBJ_legacy \[MSG.GET\]` `legacy calls \(github.com/nats-io/nats.go.ObjectStore\).Get on a store that folds to no constant \[INFO MSG.GET\]`
	store.GetBytes("object")                                         // want `legacy calls \(github.com/nats-io/nats.go.ObjectStore\).GetBytes on OBJ_legacy \[MSG.GET\]` `legacy calls \(github.com/nats-io/nats.go.ObjectStore\).GetBytes on a store that folds to no constant \[INFO MSG.GET\]`
	store.GetString("object")                                        // want `legacy calls \(github.com/nats-io/nats.go.ObjectStore\).GetString on OBJ_legacy \[MSG.GET\]` `legacy calls \(github.com/nats-io/nats.go.ObjectStore\).GetString on a store that folds to no constant \[INFO MSG.GET\]`
	store.GetFile("object", "file")                                  // want `legacy calls \(github.com/nats-io/nats.go.ObjectStore\).GetFile on OBJ_legacy \[MSG.GET\]` `legacy calls \(github.com/nats-io/nats.go.ObjectStore\).GetFile on a store that folds to no constant \[INFO MSG.GET\]`
	store.GetInfo("object")                                          // want `legacy calls \(github.com/nats-io/nats.go.ObjectStore\).GetInfo on OBJ_legacy \[MSG.GET\]`
	store.UpdateMeta("object", &nats.ObjectMeta{Name: "renamed"})    // want `legacy calls \(github.com/nats-io/nats.go.ObjectStore\).UpdateMeta on OBJ_legacy \[MSG.GET PURGE\]`
	store.Delete("object")                                           // want `legacy calls \(github.com/nats-io/nats.go.ObjectStore\).Delete on OBJ_legacy \[MSG.GET PURGE\]`
	store.AddLink("link", nil)                                       // want `legacy calls \(github.com/nats-io/nats.go.ObjectStore\).AddLink on OBJ_legacy \[MSG.GET\]`
	store.AddBucketLink("link", store)                               // want `legacy calls \(github.com/nats-io/nats.go.ObjectStore\).AddBucketLink on OBJ_legacy \[MSG.GET\]`
	store.Seal()                                                     // want `legacy calls \(github.com/nats-io/nats.go.ObjectStore\).Seal on OBJ_legacy \[INFO UPDATE\]`
	store.Watch()                                                    // want `legacy calls \(github.com/nats-io/nats.go.ObjectStore\).Watch on OBJ_legacy \[MSG.GET\]`
	store.List()                                                     // want `legacy calls \(github.com/nats-io/nats.go.ObjectStore\).List on OBJ_legacy \[MSG.GET\]`
	store.Status()                                                   // want `legacy calls \(github.com/nats-io/nats.go.ObjectStore\).Status on OBJ_legacy \[INFO\]`
}

func modern(ctx context.Context, js jetstream.JetStream) {
	store, _ := js.ObjectStore(ctx, "modern")                                          // want `modern calls \(github.com/nats-io/nats.go/jetstream.ObjectStoreManager\).ObjectStore on OBJ_modern \[INFO\]`
	js.CreateObjectStore(ctx, jetstream.ObjectStoreConfig{Bucket: "created"})          // want `modern calls \(github.com/nats-io/nats.go/jetstream.ObjectStoreManager\).CreateObjectStore on OBJ_created \[CREATE\]`
	js.UpdateObjectStore(ctx, jetstream.ObjectStoreConfig{Bucket: "updated"})          // want `modern calls \(github.com/nats-io/nats.go/jetstream.ObjectStoreManager\).UpdateObjectStore on OBJ_updated \[UPDATE\]`
	js.CreateOrUpdateObjectStore(ctx, jetstream.ObjectStoreConfig{Bucket: "upserted"}) // want `modern calls \(github.com/nats-io/nats.go/jetstream.ObjectStoreManager\).CreateOrUpdateObjectStore on OBJ_upserted \[CREATE UPDATE\]`
	js.DeleteObjectStore(ctx, "deleted")                                               // want `modern calls \(github.com/nats-io/nats.go/jetstream.ObjectStoreManager\).DeleteObjectStore on OBJ_deleted \[DELETE\]`
	js.ObjectStoreNames(ctx)                                                           // want `modern calls \(github.com/nats-io/nats.go/jetstream.ObjectStoreManager\).ObjectStoreNames on  \[NAMES\]`
	js.ObjectStores(ctx)                                                               // want `modern calls \(github.com/nats-io/nats.go/jetstream.ObjectStoreManager\).ObjectStores on  \[LIST\]`
	store.Put(ctx, jetstream.ObjectMeta{Name: "object"}, nil)                          // want `modern calls \(github.com/nats-io/nats.go/jetstream.ObjectStore\).Put on OBJ_modern \[MSG.GET PURGE\]`
	store.PutBytes(ctx, "object", nil)                                                 // want `modern calls \(github.com/nats-io/nats.go/jetstream.ObjectStore\).PutBytes on OBJ_modern \[MSG.GET PURGE\]`
	store.PutString(ctx, "object", "data")                                             // want `modern calls \(github.com/nats-io/nats.go/jetstream.ObjectStore\).PutString on OBJ_modern \[MSG.GET PURGE\]`
	store.PutFile(ctx, "file")                                                         // want `modern calls \(github.com/nats-io/nats.go/jetstream.ObjectStore\).PutFile on OBJ_modern \[MSG.GET PURGE\]`
	store.Get(ctx, "object")                                                           // want `modern calls \(github.com/nats-io/nats.go/jetstream.ObjectStore\).Get on OBJ_modern \[MSG.GET\]` `modern calls \(github.com/nats-io/nats.go/jetstream.ObjectStore\).Get on a store that folds to no constant \[INFO MSG.GET\]`
	store.GetBytes(ctx, "object")                                                      // want `modern calls \(github.com/nats-io/nats.go/jetstream.ObjectStore\).GetBytes on OBJ_modern \[MSG.GET\]` `modern calls \(github.com/nats-io/nats.go/jetstream.ObjectStore\).GetBytes on a store that folds to no constant \[INFO MSG.GET\]`
	store.GetString(ctx, "object")                                                     // want `modern calls \(github.com/nats-io/nats.go/jetstream.ObjectStore\).GetString on OBJ_modern \[MSG.GET\]` `modern calls \(github.com/nats-io/nats.go/jetstream.ObjectStore\).GetString on a store that folds to no constant \[INFO MSG.GET\]`
	store.GetFile(ctx, "object", "file")                                               // want `modern calls \(github.com/nats-io/nats.go/jetstream.ObjectStore\).GetFile on OBJ_modern \[MSG.GET\]` `modern calls \(github.com/nats-io/nats.go/jetstream.ObjectStore\).GetFile on a store that folds to no constant \[INFO MSG.GET\]`
	store.GetInfo(ctx, "object")                                                       // want `modern calls \(github.com/nats-io/nats.go/jetstream.ObjectStore\).GetInfo on OBJ_modern \[MSG.GET\]`
	store.UpdateMeta(ctx, "object", jetstream.ObjectMeta{Name: "renamed"})             // want `modern calls \(github.com/nats-io/nats.go/jetstream.ObjectStore\).UpdateMeta on OBJ_modern \[MSG.GET PURGE\]`
	store.Delete(ctx, "object")                                                        // want `modern calls \(github.com/nats-io/nats.go/jetstream.ObjectStore\).Delete on OBJ_modern \[MSG.GET PURGE\]`
	store.AddLink(ctx, "link", nil)                                                    // want `modern calls \(github.com/nats-io/nats.go/jetstream.ObjectStore\).AddLink on OBJ_modern \[MSG.GET\]`
	store.AddBucketLink(ctx, "link", store)                                            // want `modern calls \(github.com/nats-io/nats.go/jetstream.ObjectStore\).AddBucketLink on OBJ_modern \[MSG.GET\]`
	store.Seal(ctx)                                                                    // want `modern calls \(github.com/nats-io/nats.go/jetstream.ObjectStore\).Seal on OBJ_modern \[INFO UPDATE\]`
	store.Watch(ctx)                                                                   // want `modern calls \(github.com/nats-io/nats.go/jetstream.ObjectStore\).Watch on OBJ_modern \[MSG.GET\]`
	store.List(ctx)                                                                    // want `modern calls \(github.com/nats-io/nats.go/jetstream.ObjectStore\).List on OBJ_modern \[MSG.GET\]`
	store.Status(ctx)                                                                  // want `modern calls \(github.com/nats-io/nats.go/jetstream.ObjectStore\).Status on OBJ_modern \[INFO\]`
}

func helpers(ctx context.Context, old nats.ObjectStoreManager, current jetstream.ObjectStoreManager) {
	bus.OpenLegacyObject(old, "helper_old")                                                         // want `helpers calls github.com/sjawhar/envoy/internal/bus.OpenLegacyObject on OBJ_helper_old \[INFO\]`
	bus.CreateLegacyObject(old, &nats.ObjectStoreConfig{Bucket: "helper_created_old"})              // want `helpers calls github.com/sjawhar/envoy/internal/bus.CreateLegacyObject on OBJ_helper_created_old \[CREATE\]`
	bus.OpenModernObject(ctx, current, "helper_new")                                                // want `helpers calls github.com/sjawhar/envoy/internal/bus.OpenModernObject on OBJ_helper_new \[INFO\]`
	bus.CreateModernObject(ctx, current, jetstream.ObjectStoreConfig{Bucket: "helper_created_new"}) // want `helpers calls github.com/sjawhar/envoy/internal/bus.CreateModernObject on OBJ_helper_created_new \[CREATE\]`
	oldStore, _ := old.ObjectStore("handle_old")                                                    // want `helpers calls \(github.com/nats-io/nats.go.ObjectStoreManager\).ObjectStore on OBJ_handle_old \[INFO\]`
	bus.ReadLegacyObject(oldStore)                                                                  // want `helpers calls github.com/sjawhar/envoy/internal/bus.ReadLegacyObject on OBJ_handle_old \[INFO\]`
	newStore, _ := current.ObjectStore(ctx, "handle_new")                                           // want `helpers calls \(github.com/nats-io/nats.go/jetstream.ObjectStoreManager\).ObjectStore on OBJ_handle_new \[INFO\]`
	bus.ReadModernObject(ctx, newStore)                                                             // want `helpers calls github.com/sjawhar/envoy/internal/bus.ReadModernObject on OBJ_handle_new \[MSG.GET\]`
}

func values(ctx context.Context, old nats.ObjectStoreManager, current jetstream.ObjectStoreManager) {
	oldStore, _ := old.ObjectStore("value_old") // want `values calls \(github.com/nats-io/nats.go.ObjectStoreManager\).ObjectStore on OBJ_value_old \[INFO\]`
	oldStatus := oldStore.Status                // want `values calls \(github.com/nats-io/nats.go.ObjectStore\).Status on OBJ_value_old \[INFO\]`
	oldStatus()
	oldGet := oldStore.Get // want `values calls \(github.com/nats-io/nats.go.ObjectStore\).Get on OBJ_value_old \[MSG.GET\]` `values calls \(github.com/nats-io/nats.go.ObjectStore\).Get on a store that folds to no constant \[INFO MSG.GET\]`
	oldGet("object")
	oldOpen := old.ObjectStore // want `values calls \(github.com/nats-io/nats.go.ObjectStoreManager\).ObjectStore on a store that folds to no constant \[INFO\]`
	oldOpen("value_old")
	oldNames := old.ObjectStoreNames // want `values calls \(github.com/nats-io/nats.go.ObjectStoreManager\).ObjectStoreNames on  \[LIST\]`
	oldNames()
	newStore, _ := current.ObjectStore(ctx, "value_new") // want `values calls \(github.com/nats-io/nats.go/jetstream.ObjectStoreManager\).ObjectStore on OBJ_value_new \[INFO\]`
	newSeal := newStore.Seal                             // want `values calls \(github.com/nats-io/nats.go/jetstream.ObjectStore\).Seal on OBJ_value_new \[INFO UPDATE\]`
	newSeal(ctx)
	newGet := newStore.GetBytes // want `values calls \(github.com/nats-io/nats.go/jetstream.ObjectStore\).GetBytes on OBJ_value_new \[MSG.GET\]` `values calls \(github.com/nats-io/nats.go/jetstream.ObjectStore\).GetBytes on a store that folds to no constant \[INFO MSG.GET\]`
	newGet(ctx, "object")
	newCreate := current.CreateObjectStore // want `values calls \(github.com/nats-io/nats.go/jetstream.ObjectStoreManager\).CreateObjectStore on a store that folds to no constant \[CREATE\]`
	newCreate(ctx, jetstream.ObjectStoreConfig{Bucket: "value_new"})
	newNames := current.ObjectStoreNames // want `values calls \(github.com/nats-io/nats.go/jetstream.ObjectStoreManager\).ObjectStoreNames on  \[NAMES\]`
	newNames(ctx)
	openHelper := bus.OpenLegacyObject // want `values calls github.com/sjawhar/envoy/internal/bus.OpenLegacyObject on a store that folds to no constant \[INFO\]`
	openHelper(old, "value_old")
}
