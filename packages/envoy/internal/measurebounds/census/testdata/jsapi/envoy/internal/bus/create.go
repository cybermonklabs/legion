package bus

// CreateWithin is a request helper whose body, as the bus's own does, reads the bucket beside its
// key-value write, so each call of CreateWithin is a site.
func (kv KeyValue) CreateWithin(key string) error {
	_, err := kv.JS.StreamInfo("KV_bucket")
	return err
}
