package doctext

// OtherWriter says whether another copy than codec wrote a stored text. stamp is the number that the
// version keeps of its writer, or nil.
func OtherWriter(codec Codec, stamp *int) bool { return stamp == nil || *stamp != codec.Writer() }
