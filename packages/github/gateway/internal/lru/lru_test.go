package lru

import "testing"

func TestTheLeastRecentlyUsedGoesFirst(t *testing.T) {
	t.Parallel()
	c := New[string, int](30)
	c.Put("a", 1, 10)
	c.Put("b", 2, 10)
	c.Put("c", 3, 10)
	if _, ok := c.Get("a"); !ok {
		t.Fatal("a is not held")
	}
	c.Put("d", 4, 10)
	if _, ok := c.Get("b"); ok {
		t.Fatal("b, the least recently used, is still held")
	}
	for _, key := range []string{"a", "c", "d"} {
		if _, ok := c.Get(key); !ok {
			t.Errorf("%s is not held", key)
		}
	}
	if used := c.Used(); used != 30 {
		t.Fatalf("Used = %d, want 30", used)
	}
}

func TestAValueOverTheBoundIsNotHeld(t *testing.T) {
	t.Parallel()
	c := New[string, int](30)
	c.Put("a", 1, 10)
	c.Put("big", 2, 31)
	if _, ok := c.Get("big"); ok {
		t.Fatal("a value over the whole bound is held")
	}
	if _, ok := c.Get("a"); !ok || c.Used() != 10 {
		t.Fatalf("a value over the bound pushed out what was held: Used = %d", c.Used())
	}
}

func TestAPutReplacesAndARemoveFrees(t *testing.T) {
	t.Parallel()
	c := New[string, int](30)
	c.Put("a", 1, 10)
	c.Put("a", 2, 20)
	if v, ok := c.Get("a"); !ok || v != 2 || c.Used() != 20 {
		t.Fatalf("after a second Put, Get = %d, %v and Used = %d, want 2, true and 20", v, ok, c.Used())
	}
	c.Remove("a")
	if _, ok := c.Get("a"); ok || c.Used() != 0 {
		t.Fatalf("after Remove, a is held or Used = %d", c.Used())
	}
}

func TestABoundOfZeroHoldsNothing(t *testing.T) {
	t.Parallel()
	c := New[string, int](0)
	c.Put("a", 1, 1)
	if _, ok := c.Get("a"); ok {
		t.Fatal("a cache of no bytes holds a value")
	}
}
