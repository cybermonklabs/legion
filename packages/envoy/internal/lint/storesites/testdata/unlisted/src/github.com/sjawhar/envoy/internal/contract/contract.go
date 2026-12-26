package contract

type Opener interface {
	Open(bucket string) error
}

type LocalOpener interface {
	Open(bucket string) error
}
