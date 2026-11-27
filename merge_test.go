// Copyright IBM Corp. 2015, 2025
// SPDX-License-Identifier: MPL-2.0

package iradix

import (
	"math/rand"
	"reflect"
	"testing"
)

func TestMergeRandom(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	alphabet := []byte("abcd")

	for iteration := 0; iteration < 500; iteration++ {
		leftValues := randomValues(rng, alphabet, 40)
		rightValues := randomValues(rng, alphabet, 40)

		left := treeFromValues(leftValues)
		right := treeFromValues(rightValues)
		leftCopy := CopyTree(left)
		rightCopy := CopyTree(right)

		expected := make(map[string]int, len(leftValues)+len(rightValues))
		for key, value := range leftValues {
			expected[key] = value
		}
		for key, value := range rightValues {
			expected[key] = value
		}

		merged := left.Merge(right)
		assertTreeValues(t, merged, expected)
		assertTreeSize(t, merged)

		if !reflect.DeepEqual(left, leftCopy) {
			t.Fatalf("iteration %d: left tree was modified", iteration)
		}
		if !reflect.DeepEqual(right, rightCopy) {
			t.Fatalf("iteration %d: right tree was modified", iteration)
		}

		// The merged tree must be independent of both inputs.
		for key, value := range expected {
			merged, _, _ = merged.Insert([]byte(key), value+1)
		}
		if !reflect.DeepEqual(left, leftCopy) {
			t.Fatalf("iteration %d: merging modified left tree", iteration)
		}
		if !reflect.DeepEqual(right, rightCopy) {
			t.Fatalf("iteration %d: merging modified right tree", iteration)
		}
	}
}

func TestMergeConflictResolver(t *testing.T) {
	left := New[int]()
	left, _, _ = left.Insert([]byte("a"), 1)
	left, _, _ = left.Insert([]byte("b"), 2)

	right := New[int]()
	right, _, _ = right.Insert([]byte("a"), 10)
	right, _, _ = right.Insert([]byte("c"), 3)

	var calls int
	merged := left.Merge(right, func(left, right int) int {
		calls++
		if left != 1 || right != 10 {
			t.Fatalf("resolver arguments = (%d, %d), want (1, 10)", left, right)
		}
		return left + right
	})

	assertTreeValues(t, merged, map[string]int{
		"a": 11,
		"b": 2,
		"c": 3,
	})
	if calls != 1 {
		t.Fatalf("resolver called %d times, want 1", calls)
	}

	merged = left.Merge(right, func(_, _ int) int { return -1 })
	assertTreeValues(t, merged, map[string]int{
		"a": -1,
		"b": 2,
		"c": 3,
	})

	var resolver ConflictResolver[int] = func(left, right int) int { return left }
	merged = left.Merge(right, resolver)
	assertTreeValues(t, merged, map[string]int{
		"a": 1,
		"b": 2,
		"c": 3,
	})

	var mergeFunc MergeFunc[int] = func(_, right int) int { return right }
	merged = left.Merge(right, mergeFunc)
	assertTreeValues(t, merged, map[string]int{
		"a": 10,
		"b": 2,
		"c": 3,
	})
}

func TestMergeSharesDisjointSubtrees(t *testing.T) {
	left := treeFromValues(map[string]int{
		"aaa": 1,
		"aab": 2,
	})
	right := treeFromValues(map[string]int{
		"zzz":  3,
		"zzzz": 4,
	})

	merged := left.Merge(right)
	assertTreeValues(t, merged, map[string]int{
		"aaa":  1,
		"aab":  2,
		"zzz":  3,
		"zzzz": 4,
	})

	_, leftBranch := merged.root.getEdge('a')
	_, rightBranch := merged.root.getEdge('z')
	_, originalLeftBranch := left.root.getEdge('a')
	_, originalRightBranch := right.root.getEdge('z')
	if leftBranch != originalLeftBranch {
		t.Fatal("disjoint left subtree was copied")
	}
	if rightBranch != originalRightBranch {
		t.Fatal("disjoint right subtree was copied")
	}
}

func TestMergeSameTree(t *testing.T) {
	tree := treeFromValues(map[string]int{
		"":    0,
		"a":   1,
		"ab":  2,
		"abc": 3,
	})

	merged := tree.Merge(tree)
	if merged.root != tree.root {
		t.Fatal("merging a tree with itself copied its root")
	}
	assertTreeValues(t, merged, map[string]int{
		"":    0,
		"a":   1,
		"ab":  2,
		"abc": 3,
	})

	var calls int
	resolved := tree.Merge(tree, func(left, right int) int {
		calls++
		return left + right
	})
	assertTreeValues(t, resolved, map[string]int{
		"":    0,
		"a":   2,
		"ab":  4,
		"abc": 6,
	})
	if calls != tree.Len() {
		t.Fatalf("resolver called %d times, want %d", calls, tree.Len())
	}
}

func TestMergeEmpty(t *testing.T) {
	empty := New[int]()
	tree := treeFromValues(map[string]int{
		"a": 1,
		"b": 2,
	})
	want := map[string]int{
		"a": 1,
		"b": 2,
	}

	assertTreeValues(t, empty.Merge(tree), want)
	assertTreeValues(t, tree.Merge(empty), want)
	if got := empty.Merge(empty).Len(); got != 0 {
		t.Fatalf("empty tree merge has length %d, want 0", got)
	}
}

func randomValues(rng *rand.Rand, alphabet []byte, count int) map[string]int {
	values := make(map[string]int, count)
	for i := 0; i < count; i++ {
		key := make([]byte, rng.Intn(8))
		for j := range key {
			key[j] = alphabet[rng.Intn(len(alphabet))]
		}
		values[string(key)] = rng.Int()
	}
	return values
}

func treeFromValues(values map[string]int) *Tree[int] {
	tree := New[int]()
	for key, value := range values {
		tree, _, _ = tree.Insert([]byte(key), value)
	}
	return tree
}

func assertTreeValues(t *testing.T, tree *Tree[int], expected map[string]int) {
	t.Helper()

	actual := make(map[string]int, tree.Len())
	tree.Root().Walk(func(key []byte, value int) bool {
		actual[string(key)] = value
		return false
	})
	if !reflect.DeepEqual(actual, expected) {
		t.Fatalf("tree values = %#v, want %#v", actual, expected)
	}
	for key, value := range expected {
		actualValue, ok := tree.Get([]byte(key))
		if !ok || actualValue != value {
			t.Fatalf("Get(%q) = (%d, %t), want (%d, true)", key, actualValue, ok, value)
		}
	}
}

func assertTreeSize(t *testing.T, tree *Tree[int]) {
	t.Helper()

	var count int
	tree.Root().Walk(func(_ []byte, _ int) bool {
		count++
		return false
	})
	if count != tree.Len() {
		t.Fatalf("Len() = %d, walked %d entries", tree.Len(), count)
	}
}
