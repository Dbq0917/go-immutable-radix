package iradix

import (
	"bytes"
	"math"
	"sort"
)

const lookupIndexMinDepth = 32

type lookupCheckpoint[T any] struct {
	key  []byte
	node *Node[T]
}

// lookupIndex samples a deep tree at path lengths that are a multiple of
// stride. Checkpoint keys are sub-slices of existing leaf keys, so building the
// index does not copy or rewrite any key.
type lookupIndex[T any] struct {
	checkpoints []lookupCheckpoint[T]
	byLength    map[int][]lookupCheckpoint[T]
	stride      int
}

func (t *Tree[T]) getLookupIndex() *lookupIndex[T] {
	index := t.lookupIndex.Load()
	if index == nil {
		return nil
	}
	return index.(*lookupIndex[T])
}

func (t *Tree[T]) buildLookupIndex() *lookupIndex[T] {
	if index := t.getLookupIndex(); index != nil {
		return index
	}

	maxDepth, maxPathLen := lookupTreeStats(t.root)
	if maxDepth < lookupIndexMinDepth {
		return nil
	}

	stride := int(math.Sqrt(float64(maxPathLen)))
	if stride < 8 {
		stride = 8
	}

	index := &lookupIndex[T]{
		byLength: make(map[int][]lookupCheckpoint[T]),
		stride:   stride,
	}
	type buildFrame struct {
		node    *Node[T]
		depth   int
		pathLen int
		next    int
		rep     []byte
	}
	stack := []buildFrame{{
		node:    t.root,
		pathLen: len(t.root.prefix),
	}}
	if t.root.leaf != nil {
		stack[0].rep = t.root.leaf.key
	}
	for len(stack) > 0 {
		last := len(stack) - 1
		frame := &stack[last]
		if frame.next < len(frame.node.edges) {
			child := frame.node.edges[frame.next].node
			frame.next++
			childFrame := buildFrame{
				node:    child,
				depth:   frame.depth + 1,
				pathLen: frame.pathLen + len(child.prefix),
			}
			if child.leaf != nil {
				childFrame.rep = child.leaf.key
			}
			stack = append(stack, childFrame)
			continue
		}

		rep := frame.rep
		if frame.pathLen%stride == 0 && rep != nil {
			checkpoint := lookupCheckpoint[T]{
				key:  rep[:frame.pathLen],
				node: frame.node,
			}
			index.checkpoints = append(index.checkpoints, checkpoint)
		}
		stack = stack[:last]
		if len(stack) > 0 {
			parent := &stack[len(stack)-1]
			if parent.rep == nil {
				parent.rep = rep
			}
		}
	}
	sort.Slice(index.checkpoints, func(i, j int) bool {
		return bytes.Compare(index.checkpoints[i].key, index.checkpoints[j].key) < 0
	})
	for _, checkpoint := range index.checkpoints {
		length := len(checkpoint.key)
		index.byLength[length] = append(index.byLength[length], checkpoint)
	}

	if actual := t.lookupIndex.Load(); actual != nil {
		return actual.(*lookupIndex[T])
	}
	t.lookupIndex.Store(index)
	return index
}

func lookupTreeStats[T any](root *Node[T]) (maxDepth, maxPathLen int) {
	type stackEntry struct {
		node    *Node[T]
		depth   int
		pathLen int
	}
	stack := []stackEntry{{node: root, pathLen: len(root.prefix)}}
	for len(stack) > 0 {
		last := len(stack) - 1
		entry := stack[last]
		stack = stack[:last]
		if entry.depth > maxDepth {
			maxDepth = entry.depth
		}
		if entry.pathLen > maxPathLen {
			maxPathLen = entry.pathLen
		}
		for _, edge := range entry.node.edges {
			stack = append(stack, stackEntry{
				node:    edge.node,
				depth:   entry.depth + 1,
				pathLen: entry.pathLen + len(edge.node.prefix),
			})
		}
	}
	return maxDepth, maxPathLen
}

func (i *lookupIndex[T]) lookup(key []byte) (*leafNode[T], bool) {
	leaf, used, _ := i.lookupWithSteps(key)
	return leaf, used
}

func (i *lookupIndex[T]) lookupWithSteps(key []byte) (*leafNode[T], bool, int) {
	idx := sort.Search(len(i.checkpoints), func(idx int) bool {
		return bytes.Compare(i.checkpoints[idx].key, key) > 0
	}) - 1
	if idx < 0 {
		return nil, false, 0
	}

	checkpoint := i.checkpoints[idx]
	if len(checkpoint.key) <= len(key) && bytes.Equal(checkpoint.key, key[:len(checkpoint.key)]) {
		leaf, steps := lookupFromCheckpoint(checkpoint.node, key[len(checkpoint.key):])
		return leaf, true, steps
	}

	common := longestPrefix(key, checkpoint.key)
	for length := common / i.stride * i.stride; length >= 0; length -= i.stride {
		candidates := i.byLength[length]
		at := sort.Search(len(candidates), func(idx int) bool {
			return bytes.Compare(candidates[idx].key, key[:length]) >= 0
		})
		if at < len(candidates) && bytes.Equal(candidates[at].key, key[:length]) {
			leaf, steps := lookupFromCheckpoint(candidates[at].node, key[length:])
			return leaf, true, steps
		}
		if length == 0 {
			break
		}
	}
	return nil, false, 0
}

func lookupFromCheckpoint[T any](node *Node[T], search []byte) (*leafNode[T], int) {
	steps := 1
	for {
		if len(search) == 0 {
			return node.leaf, steps
		}

		_, node = node.getEdge(search[0])
		if node == nil {
			return nil, steps
		}
		steps++

		if len(search) < len(node.prefix) || !bytes.Equal(search[:len(node.prefix)], node.prefix) {
			return nil, steps
		}
		search = search[len(node.prefix):]
	}
}
