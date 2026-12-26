package constrainedconsumer

type opener interface {
	Open(bucket string) error
}

func RunAs[T opener](o T) {
	o.Open("envoy_typed")
}
