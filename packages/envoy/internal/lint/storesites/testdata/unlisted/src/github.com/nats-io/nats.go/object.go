package nats

import "io"

type ObjectStoreManager interface {
	ObjectStore(bucket string) (ObjectStore, error)
	CreateObjectStore(cfg *ObjectStoreConfig) (ObjectStore, error)
	DeleteObjectStore(bucket string) error
	ObjectStoreNames(opts ...ObjectOpt) <-chan string
	ObjectStores(opts ...ObjectOpt) <-chan ObjectStoreStatus
}

type ObjectStore interface {
	Put(obj *ObjectMeta, reader io.Reader, opts ...ObjectOpt) (*ObjectInfo, error)
	Get(name string, opts ...GetObjectOpt) (ObjectResult, error)
	PutBytes(name string, data []byte, opts ...ObjectOpt) (*ObjectInfo, error)
	GetBytes(name string, opts ...GetObjectOpt) ([]byte, error)
	PutString(name string, data string, opts ...ObjectOpt) (*ObjectInfo, error)
	GetString(name string, opts ...GetObjectOpt) (string, error)
	PutFile(file string, opts ...ObjectOpt) (*ObjectInfo, error)
	GetFile(name, file string, opts ...GetObjectOpt) error
	GetInfo(name string, opts ...GetObjectInfoOpt) (*ObjectInfo, error)
	UpdateMeta(name string, meta *ObjectMeta) error
	Delete(name string) error
	AddLink(name string, obj *ObjectInfo) (*ObjectInfo, error)
	AddBucketLink(name string, bucket ObjectStore) (*ObjectInfo, error)
	Seal() error
	Watch(opts ...WatchOpt) (ObjectWatcher, error)
	List(opts ...ListObjectsOpt) ([]*ObjectInfo, error)
	Status() (ObjectStoreStatus, error)
}

type ObjectStoreConfig struct{ Bucket string }
type ObjectMeta struct{ Name string }
type ObjectInfo struct{ ObjectMeta }
type ObjectOpt interface{}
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

type ObjectBucketStatus struct{}

func (*ObjectBucketStatus) StreamInfo() *StreamInfo { return nil }
