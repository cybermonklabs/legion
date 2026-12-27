package privateconsumer

type opener interface {
	Open(bucket string) error
}

func Run(o opener) {
	o.Open("envoy_private")
}
