package api

type pathValues interface {
	PathValue(name string) string
}
