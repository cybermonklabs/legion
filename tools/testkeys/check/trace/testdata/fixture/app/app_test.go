package app

import (
	"testing"

	"example.com/fixture/lib"
)

func TestSum(t *testing.T) {
	if Sum(1, 2) != 3 {
		t.Fatal("sum")
	}
}

func TestHello(t *testing.T) {
	t.Run("english", func(t *testing.T) {
		if Hello() != lib.Greeting {
			t.Fatal("hello")
		}
	})
}
