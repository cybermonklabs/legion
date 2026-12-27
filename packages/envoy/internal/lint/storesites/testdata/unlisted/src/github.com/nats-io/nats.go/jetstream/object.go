package jetstream

import (
	"context"
	"io"
)

type ObjectStoreManager interface {
	ObjectStore(ctx context.Context, bucket string) (ObjectStore, error)
	CreateObjectStore(ctx context.Context, cfg ObjectStoreConfig) (ObjectStore, error)
	UpdateObjectStore(ctx context.Context, cfg ObjectStoreConfig) (ObjectStore, error)
	CreateOrUpdateObjectStore(ctx context.Context, cfg ObjectStoreConfig) (ObjectStore, error)
	DeleteObjectStore(ctx context.Context, bucket string) error
	ObjectStoreNames(ctx context.Context) ObjectStoreNamesLister
	ObjectStores(ctx context.Context) ObjectStoresLister
}

type ObjectStore interface {
	Put(ctx context.Context, obj ObjectMeta, reader io.Reader) (*ObjectInfo, error)
	PutBytes(ctx context.Context, name string, data []byte) (*ObjectInfo, error)
	PutString(ctx context.Context, name string, data string) (*ObjectInfo, error)
	PutFile(ctx context.Context, file string) (*ObjectInfo, error)
	Get(ctx context.Context, name string, opts ...GetObjectOpt) (ObjectResult, error)
	GetBytes(ctx context.Context, name string, opts ...GetObjectOpt) ([]byte, error)
	GetString(ctx context.Context, name string, opts ...GetObjectOpt) (string, error)
	GetFile(ctx context.Context, name, file string, opts ...GetObjectOpt) error
	GetInfo(ctx context.Context, name string, opts ...GetObjectInfoOpt) (*ObjectInfo, error)
	UpdateMeta(ctx context.Context, name string, meta ObjectMeta) error
	Delete(ctx context.Context, name string) error
	AddLink(ctx context.Context, name string, obj *ObjectInfo) (*ObjectInfo, error)
	AddBucketLink(ctx context.Context, name string, bucket ObjectStore) (*ObjectInfo, error)
	Seal(ctx context.Context) error
	Watch(ctx context.Context, opts ...WatchOpt) (ObjectWatcher, error)
	List(ctx context.Context, opts ...ListObjectsOpt) ([]*ObjectInfo, error)
	Status(ctx context.Context) (ObjectStoreStatus, error)
}

type ObjectStoreConfig struct{ Bucket string }
type ObjectMeta struct{ Name string }
type ObjectInfo struct{ ObjectMeta }
type GetObjectOpt interface{}
type GetObjectInfoOpt interface{}
type WatchOpt interface{}
type ListObjectsOpt interface{}

type ObjectResult interface {
	io.ReadCloser
	Info() (*ObjectInfo, error)
	Error() error
}

type ObjectWatcher interface {
	Updates() <-chan *ObjectInfo
	Stop() error
}

type ObjectStoreStatus interface {
	Bucket() string
	Size() uint64
}

type ObjectStoreNamesLister interface {
	Name() <-chan string
	Error() error
}

type ObjectStoresLister interface {
	Status() <-chan ObjectStoreStatus
	Error() error
}

type StreamInfo struct{}
type ObjectBucketStatus struct{}

func (*ObjectBucketStatus) StreamInfo() *StreamInfo { return nil }
