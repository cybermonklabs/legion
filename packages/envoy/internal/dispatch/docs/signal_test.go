package docs

func signal(c chan struct{}) {
	select {
	case c <- struct{}{}:
	default:
	}
}
