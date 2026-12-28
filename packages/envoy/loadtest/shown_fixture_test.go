package main

func shown[T any](p *T) any {
	if p == nil {
		return nil
	}
	return *p
}
