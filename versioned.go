// Copyright IBM Corp. 2015, 2025
// SPDX-License-Identifier: MPL-2.0

package iradix

import (
	"errors"
	"sync"
)

// ErrVersionNotFound is returned when a caller asks for a version that has
// already been reaped or that never existed.
var ErrVersionNotFound = errors.New("iradix: version not found")

// ErrAlreadyUnpinned is returned when Unpin is called more times than Pin.
var ErrAlreadyUnpinned = errors.New("iradix: version is already unpinned")

// versionEntry tracks one committed tree and the number of in-flight readers
// that have pinned it. The tree itself stays immutable for its whole lifetime.
type versionEntry[T any] struct {
	id   uint64
	tree *Tree[T]
	pins int
}

// VersionedTree keeps track of the immutable snapshots produced by every
// commit. Each commit is a new version; versions that no longer have any
// reader pinned to them are released on the next commit so that the Go
// garbage collector can reclaim the nodes that are not shared with a live
// version. This keeps the process from retaining the whole chain of old
// versions even though a write only copies a single path.
//
// A reader that needs a snapshot to stay alive while it is being traversed
// must Pin it before reading and Unpin it once the traversal is done. A
// pinned version is never reaped, so an in-flight traversal can never have
// its nodes freed underneath it.
//
// VersionedTree is safe for concurrent use.
type VersionedTree[T any] struct {
	mu       sync.RWMutex
	current  uint64
	versions map[uint64]*versionEntry[T]
}

// NewVersionedTree returns a VersionedTree seeded with an empty version
// (version 1).
func NewVersionedTree[T any]() *VersionedTree[T] {
	vt := &VersionedTree[T]{
		current:  1,
		versions: make(map[uint64]*versionEntry[T]),
	}
	vt.versions[vt.current] = &versionEntry[T]{
		id:   vt.current,
		tree: New[T](),
	}
	return vt
}

// CurrentVersion returns the id of the most recently committed version.
func (vt *VersionedTree[T]) CurrentVersion() uint64 {
	vt.mu.RLock()
	defer vt.mu.RUnlock()
	return vt.current
}

// LiveVersions returns the ids of the versions still retained by the
// manager, in no particular order. The current version and every pinned
// version are always included.
func (vt *VersionedTree[T]) LiveVersions() []uint64 {
	vt.mu.RLock()
	defer vt.mu.RUnlock()
	ids := make([]uint64, 0, len(vt.versions))
	for id := range vt.versions {
		ids = append(ids, id)
	}
	return ids
}

// Tree returns the immutable tree for the given version. The returned tree
// must not be used after the version has been reaped; use Pin when a
// traversal may race with concurrent commits.
func (vt *VersionedTree[T]) Tree(id uint64) (*Tree[T], error) {
	vt.mu.RLock()
	defer vt.mu.RUnlock()
	entry, ok := vt.versions[id]
	if !ok {
		return nil, ErrVersionNotFound
	}
	return entry.tree, nil
}

// CurrentTree returns the tree backing the current version. It is a
// convenience wrapper around Tree(CurrentVersion()).
func (vt *VersionedTree[T]) CurrentTree() *Tree[T] {
	tree, err := vt.Tree(vt.CurrentVersion())
	if err != nil {
		// The current version can never be reaped, so this is unreachable.
		panic(err)
	}
	return tree
}

// Pin marks a version as in use by the caller. A pinned version is retained
// until every pin on it is released with Unpin, even if newer versions get
// committed in the meantime. Pinning the current version is supported and
// only affects when it can be reaped after it has been superseded.
func (vt *VersionedTree[T]) Pin(id uint64) error {
	vt.mu.Lock()
	defer vt.mu.Unlock()
	entry, ok := vt.versions[id]
	if !ok {
		return ErrVersionNotFound
	}
	entry.pins++
	return nil
}

// Unpin releases a pin previously taken with Pin. It returns
// ErrAlreadyUnpinned if the version has no outstanding pins. Unpinning an
// old version does not reap it immediately: the next commit cleans it up.
func (vt *VersionedTree[T]) Unpin(id uint64) error {
	vt.mu.Lock()
	defer vt.mu.Unlock()
	entry, ok := vt.versions[id]
	if !ok {
		return ErrVersionNotFound
	}
	if entry.pins <= 0 {
		return ErrAlreadyUnpinned
	}
	entry.pins--
	return nil
}

// commit stores the already built tree as the new current version and then
// drops every superseded, unpinned version. Caller must hold mu.
func (vt *VersionedTree[T]) commit(tree *Tree[T]) uint64 {
	vt.current++
	newID := vt.current
	vt.versions[newID] = &versionEntry[T]{id: newID, tree: tree}
	for id, entry := range vt.versions {
		if id != newID && entry.pins == 0 {
			delete(vt.versions, id)
		}
	}
	return newID
}

// Txn opens a transaction on the current version. Mutations made on the
// returned transaction are only visible after CommitTxn publishes them as a
// new version. The transaction itself is not safe to share between
// goroutines, exactly like Txn on Tree.
func (vt *VersionedTree[T]) Txn() *VersionedTxn[T] {
	vt.mu.RLock()
	id := vt.current
	entry := vt.versions[id]
	vt.mu.RUnlock()
	return &VersionedTxn[T]{
		base: id,
		txn:  entry.tree.Txn(),
	}
}

// CommitTxn applies the transaction as a new version and reaps the
// superseded versions that nobody has pinned. It returns the new version id.
func (vt *VersionedTree[T]) CommitTxn(txn *VersionedTxn[T]) uint64 {
	vt.mu.Lock()
	defer vt.mu.Unlock()

	if txn.base != vt.current {
		// Another writer committed first. Rebase the buffered mutations
		// onto the newest version and replay them before committing.
		latest := vt.versions[vt.current]
		txn.txn = latest.tree.Txn()
		for _, m := range txn.mutations {
			m.apply(txn.txn)
		}
		txn.base = vt.current
		txn.retries++
	}
	return vt.commit(txn.txn.Commit())
}

// Insert publishes a single insert/update as a new version and returns its
// id along with the standard transaction return values.
func (vt *VersionedTree[T]) Insert(k []byte, v T) (id uint64, old T, updated bool) {
	txn := vt.Txn()
	old, updated = txn.Insert(k, v)
	return vt.CommitTxn(txn), old, updated
}

// Delete publishes a single delete as a new version and returns its id
// along with the standard transaction return values.
func (vt *VersionedTree[T]) Delete(k []byte) (id uint64, old T, deleted bool) {
	txn := vt.Txn()
	old, deleted = txn.Delete(k)
	return vt.CommitTxn(txn), old, deleted
}

// DeletePrefix publishes a single prefix delete as a new version and
// returns its id along with the standard transaction return value.
func (vt *VersionedTree[T]) DeletePrefix(prefix []byte) (id uint64, deleted bool) {
	txn := vt.Txn()
	deleted = txn.DeletePrefix(prefix)
	return vt.CommitTxn(txn), deleted
}

// VersionedTxn is a write transaction on a VersionedTree. It wraps an
// ordinary Txn and buffers mutations until CommitTxn makes them visible.
type VersionedTxn[T any] struct {
	base      uint64
	txn       *Txn[T]
	mutations []mutation[T]
	retries   int
}

// mutation captures a single buffered write so it can be replayed if the
// transaction has to rebase onto a newer base version.
type mutation[T any] struct {
	kind   mutationKind
	key    []byte
	prefix []byte
	val    T
}

type mutationKind uint8

const (
	mutationInsert mutationKind = iota
	mutationDelete
	mutationDeletePrefix
)

func (m mutation[T]) apply(txn *Txn[T]) {
	switch m.kind {
	case mutationInsert:
		txn.Insert(m.key, m.val)
	case mutationDelete:
		txn.Delete(m.key)
	case mutationDeletePrefix:
		txn.DeletePrefix(m.prefix)
	}
}

// Insert buffers an insert/update, mirroring Txn.Insert.
func (x *VersionedTxn[T]) Insert(k []byte, v T) (T, bool) {
	x.mutations = append(x.mutations, mutation[T]{
		kind: mutationInsert,
		key:  append([]byte(nil), k...),
		val:  v,
	})
	return x.txn.Insert(k, v)
}

// Delete buffers a delete, mirroring Txn.Delete.
func (x *VersionedTxn[T]) Delete(k []byte) (T, bool) {
	x.mutations = append(x.mutations, mutation[T]{
		kind: mutationDelete,
		key:  append([]byte(nil), k...),
	})
	return x.txn.Delete(k)
}

// DeletePrefix buffers a prefix delete, mirroring Txn.DeletePrefix.
func (x *VersionedTxn[T]) DeletePrefix(prefix []byte) bool {
	x.mutations = append(x.mutations, mutation[T]{
		kind:   mutationDeletePrefix,
		prefix: append([]byte(nil), prefix...),
	})
	return x.txn.DeletePrefix(prefix)
}

// Get reads through to the transaction's working tree.
func (x *VersionedTxn[T]) Get(k []byte) (T, bool) {
	return x.txn.Get(k)
}

// Len returns the size the committed tree will have.
func (x *VersionedTxn[T]) Len() int {
	return x.txn.size
}

// Retries reports how many times the transaction had to rebase onto a
// newer version because a concurrent writer committed first. It is mainly
// useful for tests and diagnostics.
func (x *VersionedTxn[T]) Retries() int {
	return x.retries
}
