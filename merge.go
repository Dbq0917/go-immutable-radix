// Copyright IBM Corp. 2015, 2025
// SPDX-License-Identifier: MPL-2.0

package iradix

// ConflictResolver decides which value to keep when a key is present in both
// trees being merged. The first argument is the value from the receiver and
// the second is the value from the other tree.
type ConflictResolver[T any] func(left, right T) T

// MergeFunc is a function that resolves conflicting values during a merge.
type MergeFunc[T any] func(left, right T) T

// Merge combines the receiver with other and returns a new tree. Neither input
// tree is modified.
//
// Keys that only exist in one tree are attached as whole subtrees and are not
// copied or walked. When a key exists in both trees, the value from other wins
// by default. A ConflictResolver can be supplied to choose a different value;
// it is called once for each key present in both trees.
func (t *Tree[T]) Merge(other *Tree[T], resolver ...func(left, right T) T) *Tree[T] {
	if len(resolver) > 1 {
		panic("iradix: Merge accepts at most one conflict resolver")
	}

	var resolve ConflictResolver[T]
	if len(resolver) == 1 {
		resolve = resolver[0]
	}

	if other == nil {
		return &Tree[T]{root: t.root, size: t.size}
	}
	if t.root == other.root && resolve == nil {
		return &Tree[T]{root: t.root, size: t.size}
	}
	if t.size == 0 {
		return &Tree[T]{root: other.root, size: other.size}
	}
	if other.size == 0 {
		return &Tree[T]{root: t.root, size: t.size}
	}

	root, duplicates := mergeNode(t.root, other.root, resolve)
	return &Tree[T]{
		root: root,
		size: t.size + other.size - duplicates,
	}
}

// mergeNode merges two nodes that occupy the same position in their respective
// trees. The number of keys found in both subtrees is returned so the result's
// size can be computed without walking subtrees that were attached wholesale.
func mergeNode[T any](left, right *Node[T], resolve ConflictResolver[T]) (*Node[T], int) {
	if left == nil {
		return right, 0
	}
	if right == nil {
		return left, 0
	}

	common := longestPrefix(left.prefix, right.prefix)
	leftLen, rightLen := len(left.prefix), len(right.prefix)

	switch {
	case common == leftLen && common == rightLen:
		return mergeSamePrefix(left, right, resolve)
	case common == leftLen:
		return mergeLongerRight(left, right, common, resolve)
	case common == rightLen:
		return mergeLongerLeft(left, right, common, resolve)
	default:
		return mergeDiverged(left, right, common)
	}
}

// mergeSamePrefix merges two nodes whose prefixes are identical.
func mergeSamePrefix[T any](left, right *Node[T], resolve ConflictResolver[T]) (*Node[T], int) {
	leaf, duplicates := mergeLeaf(left.leaf, right.leaf, resolve)

	mergedEdges, edgeDuplicates := mergeEdges(left.edges, right.edges, resolve)
	duplicates += edgeDuplicates

	return &Node[T]{
		mutateCh: make(chan struct{}),
		leaf:     leaf,
		prefix:   left.prefix,
		edges:    mergedEdges,
	}, duplicates
}

// mergeLongerRight keeps the shorter left node as the parent and inserts the
// remaining part of the longer right prefix as a child subtree.
func mergeLongerRight[T any](left, right *Node[T], common int, resolve ConflictResolver[T]) (*Node[T], int) {
	overlay := &Node[T]{
		mutateCh: make(chan struct{}),
		leaf:     right.leaf,
		prefix:   right.prefix[common:],
		edges:    right.edges,
	}
	mergedEdges, duplicates := mergeEdges(left.edges, edges[T]{{
		label: right.prefix[common],
		node:  overlay,
	}}, resolve)

	return &Node[T]{
		mutateCh: make(chan struct{}),
		leaf:     left.leaf,
		prefix:   left.prefix,
		edges:    mergedEdges,
	}, duplicates
}

// mergeLongerLeft is the mirror image of mergeLongerRight. The value from the
// right tree wins if the shorter right node itself contains a leaf.
func mergeLongerLeft[T any](left, right *Node[T], common int, resolve ConflictResolver[T]) (*Node[T], int) {
	overlay := &Node[T]{
		mutateCh: make(chan struct{}),
		leaf:     left.leaf,
		prefix:   left.prefix[common:],
		edges:    left.edges,
	}
	mergedEdges, duplicates := mergeEdges(edges[T]{{
		label: left.prefix[common],
		node:  overlay,
	}}, right.edges, resolve)

	return &Node[T]{
		mutateCh: make(chan struct{}),
		leaf:     right.leaf,
		prefix:   right.prefix,
		edges:    mergedEdges,
	}, duplicates
}

// mergeDiverged splits at the common prefix and joins the two remaining
// branches below the new split node.
func mergeDiverged[T any](left, right *Node[T], common int) (*Node[T], int) {
	leftChild := &Node[T]{
		mutateCh: make(chan struct{}),
		leaf:     left.leaf,
		prefix:   left.prefix[common:],
		edges:    left.edges,
	}
	rightChild := &Node[T]{
		mutateCh: make(chan struct{}),
		leaf:     right.leaf,
		prefix:   right.prefix[common:],
		edges:    right.edges,
	}

	split := &Node[T]{
		mutateCh: make(chan struct{}),
		prefix:   left.prefix[:common],
		edges: edges[T]{
			{label: left.prefix[common], node: leftChild},
			{label: right.prefix[common], node: rightChild},
		},
	}
	if split.edges[0].label > split.edges[1].label {
		split.edges[0], split.edges[1] = split.edges[1], split.edges[0]
	}
	return split, 0
}

func mergeLeaf[T any](left, right *leafNode[T], resolve ConflictResolver[T]) (*leafNode[T], int) {
	if right == nil {
		return left, 0
	}
	if left == nil {
		return right, 0
	}
	if resolve == nil {
		return right, 1
	}
	return &leafNode[T]{
		mutateCh: make(chan struct{}),
		key:      right.key,
		val:      resolve(left.val, right.val),
	}, 1
}

// mergeEdges performs a sorted union of two edge lists. Edges that only exist
// on one side are reused as-is, so their subtrees are not copied or visited.
func mergeEdges[T any](left, right edges[T], resolve ConflictResolver[T]) (edges[T], int) {
	if len(left) == 0 {
		return right, 0
	}
	if len(right) == 0 {
		return left, 0
	}

	merged := make(edges[T], 0, len(left)+len(right))
	var duplicates int
	for i, j := 0, 0; i < len(left) || j < len(right); {
		switch {
		case j == len(right) || (i < len(left) && left[i].label < right[j].label):
			merged = append(merged, left[i])
			i++
		case i == len(left) || right[j].label < left[i].label:
			merged = append(merged, right[j])
			j++
		default:
			child, childDuplicates := mergeNode(left[i].node, right[j].node, resolve)
			merged = append(merged, edge[T]{
				label: left[i].label,
				node:  child,
			})
			duplicates += childDuplicates
			i++
			j++
		}
	}
	return merged, duplicates
}
