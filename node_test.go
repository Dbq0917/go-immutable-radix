// Copyright IBM Corp. 2015, 2025
// SPDX-License-Identifier: MPL-2.0

package iradix

import (
	"testing"

	"golang.org/x/exp/slices"
)

func TestNodeWalk(t *testing.T) {
	r := New[any]()
	keys := []string{"001", "002", "005", "010", "100"}
	for _, k := range keys {
		r, _, _ = r.Insert([]byte(k), nil)
	}

	i := 0

	r.Root().Walk(func(k []byte, _ any) bool {
		got := string(k)
		want := keys[i]
		if got != want {
			t.Errorf("got %s, want: %s", got, want)
		}

		i++
		return i >= len(keys)
	})
}

func TestNodeWalkBackwards(t *testing.T) {
	r := New[any]()
	keys := []string{"001", "002", "005", "010", "100"}
	for _, k := range keys {
		r, _, _ = r.Insert([]byte(k), nil)
	}

	i := len(keys) - 1

	r.Root().WalkBackwards(func(k []byte, _ any) bool {
		got := string(k)
		want := keys[i]
		if got != want {
			t.Errorf("got %s, want: %s", got, want)
		}

		i--
		return i < 0
	})
}

func TestNodeWalkBackwardsPrefixes(t *testing.T) {
	r := New[any]()
	keys := []string{
		"aaa",
		"aaa/bbb",
		"aaa/bbb/ccc",
		"aaa/ddd",
		"bbb",
	}
	for _, k := range keys {
		r, _, _ = r.Insert([]byte(k), nil)
	}

	var forward []string
	r.Root().Walk(func(k []byte, _ any) bool {
		forward = append(forward, string(k))
		return false
	})

	var backward []string
	r.Root().WalkBackwards(func(k []byte, _ any) bool {
		backward = append(backward, string(k))
		return false
	})

	want := make([]string, len(forward))
	for i, key := range forward {
		want[len(forward)-1-i] = key
	}
	if !slices.Equal(want, backward) {
		t.Fatalf("WalkBackwards is not the reverse of Walk: got %v, want %v",
			backward, want)
	}

	var iterated []string
	iter := r.Root().ReverseIterator()
	for {
		key, _, ok := iter.Previous()
		if !ok {
			break
		}
		iterated = append(iterated, string(key))
	}
	if !slices.Equal(backward, iterated) {
		t.Fatalf("WalkBackwards and ReverseIterator disagree: got %v and %v",
			backward, iterated)
	}
}

func TestNodeWalkBackwardsStopsAtFirstKey(t *testing.T) {
	r := New[any]()
	for _, k := range []string{"aaa", "aaa/bbb", "aaa/bbb/ccc", "aaa/ddd", "bbb"} {
		r, _, _ = r.Insert([]byte(k), nil)
	}

	visited := 0
	var got string
	r.Root().WalkBackwards(func(k []byte, _ any) bool {
		visited++
		got = string(k)
		return true
	})

	if got != "bbb" {
		t.Fatalf("first key = %q, want %q", got, "bbb")
	}
	if visited != 1 {
		t.Fatalf("visited %d keys after stopping, want 1", visited)
	}
}
