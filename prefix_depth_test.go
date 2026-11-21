package iradix

import (
	"fmt"
	"math/rand"
	"testing"
)

func treeDepth[T any](node *Node[T]) int {
	maxDepth := 0
	for _, edge := range node.edges {
		if depth := treeDepth(edge.node); depth > maxDepth {
			maxDepth = depth
		}
	}
	return maxDepth + 1
}

func treeNodes[T any](node *Node[T]) int {
	nodes := 1
	for _, edge := range node.edges {
		nodes += treeNodes(edge.node)
	}
	return nodes
}

func sharedPrefixUserIDs(count, prefixLen int) [][]byte {
	rng := rand.New(rand.NewSource(1))
	prefix := make([]byte, prefixLen)
	for i := range prefix {
		prefix[i] = byte('a' + rng.Intn(26))
	}
	keys := make([][]byte, count)
	for i := range keys {
		key := make([]byte, 0, prefixLen+20)
		key = append(key, prefix...)
		key = append(key, fmt.Sprintf("%020d", i)...)
		keys[i] = key
	}
	return keys
}

func nestedPrefixKeys(count int) [][]byte {
	keys := make([][]byte, count)
	key := make([]byte, count)
	for i := range key {
		key[i] = 'a' + byte(i%26)
		keys[i] = append([]byte(nil), key[:i+1]...)
	}
	return keys
}

func scatteredBranchKeys(count int) [][]byte {
	base := make([]byte, count)
	for i := range base {
		base[i] = 'a'
	}
	keys := make([][]byte, count)
	for i := range keys {
		key := append([]byte(nil), base...)
		key[i] = byte('b' + i%24)
		keys[i] = key
	}
	return keys
}

func TestSharedPrefixUserIDs(t *testing.T) {
	keys := sharedPrefixUserIDs(20000, 64)
	tree := New[int]()
	for i, key := range keys {
		tree, _, _ = tree.Insert(key, i)
	}

	depth := treeDepth(tree.root)
	if depth > 16 {
		t.Fatalf("shared-prefix tree is deeper than expected: %d", depth)
	}
	if tree.getLookupIndex() != nil {
		t.Fatal("shallow tree should not allocate a lookup index")
	}
	for i, key := range keys {
		if value, ok := tree.Get(key); !ok || value != i {
			t.Fatalf("lookup %d failed: value=%d ok=%v", i, value, ok)
		}
	}
	t.Logf("keys=%d nodes=%d depth=%d", len(keys), treeNodes(tree.root), depth)
}

func TestDeepPrefixLookupIndex(t *testing.T) {
	for _, tc := range []struct {
		name string
		keys [][]byte
	}{
		{name: "nested", keys: nestedPrefixKeys(2000)},
		{name: "scattered", keys: scatteredBranchKeys(2000)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tree := New[int]()
			for i, key := range tc.keys {
				tree, _, _ = tree.Insert(key, i)
			}

			depth := treeDepth(tree.root)
			if depth < 100 {
				t.Fatalf("test tree is not deep enough: %d", depth)
			}
			if value, ok := tree.Get(tc.keys[len(tc.keys)-1]); !ok || value != len(tc.keys)-1 {
				t.Fatalf("deep lookup failed: value=%d ok=%v", value, ok)
			}

			index := tree.getLookupIndex()
			if index == nil {
				t.Fatal("lookup index was not created")
			}
			if len(index.checkpoints) >= len(tc.keys) {
				t.Fatalf("lookup index is not sparse: checkpoints=%d keys=%d",
					len(index.checkpoints), len(tc.keys))
			}

			maxSteps := 0
			for i, key := range tc.keys {
				leaf, used, steps := index.lookupWithSteps(key)
				if !used || leaf == nil || leaf.val != i {
					t.Fatalf("indexed lookup %d failed: used=%v steps=%d", i, used, steps)
				}
				if steps > maxSteps {
					maxSteps = steps
				}
			}
			if maxSteps > index.stride+2 {
				t.Fatalf("indexed lookup did not skip enough nodes: max-steps=%d stride=%d",
					maxSteps, index.stride)
			}

			missing := append([]byte(nil), tc.keys[len(tc.keys)-1]...)
			missing[len(missing)-1] = 'z'
			if _, ok := tree.Get(missing); ok {
				t.Fatal("missing key was found")
			}

			t.Logf("keys=%d nodes=%d depth=%d max-steps=%d checkpoints=%d stride=%d",
				len(tc.keys), treeNodes(tree.root), depth, maxSteps,
				len(index.checkpoints), index.stride)
		})
	}
}

func BenchmarkSharedPrefixUserIDs(b *testing.B) {
	keys := sharedPrefixUserIDs(50000, 64)
	tree := New[int]()
	for i, key := range keys {
		tree, _, _ = tree.Insert(key, i)
	}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		tree.Get(keys[i%len(keys)])
	}
}

func BenchmarkDeepPrefixLookup(b *testing.B) {
	keys := nestedPrefixKeys(5000)
	tree := New[int]()
	for i, key := range keys {
		tree, _, _ = tree.Insert(key, i)
	}
	tree.Get(keys[len(keys)-1])
	index := tree.getLookupIndex()
	maxSteps := 0
	for _, key := range keys {
		_, _, steps := index.lookupWithSteps(key)
		if steps > maxSteps {
			maxSteps = steps
		}
	}
	b.Logf("depth=%d max-steps=%d checkpoints=%d stride=%d",
		treeDepth(tree.root), maxSteps, len(index.checkpoints), index.stride)

	b.Run("radix", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			tree.root.Get(keys[i%len(keys)])
		}
	})
	b.Run("indexed", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			tree.Get(keys[i%len(keys)])
		}
	})
}
