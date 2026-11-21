// Copyright IBM Corp. 2015, 2025
// SPDX-License-Identifier: MPL-2.0

package iradix

import (
	"fmt"
	"runtime"
	"sync"
	"testing"
	"time"
)

// memSink* keep measured objects reachable across the runtime.ReadMemStats
// call so the compiler cannot optimize the trees away before the heap is
// sampled.
var (
	memSinkManaged *VersionedTree[int]
	memSinkLeaky   []*Tree[int]
)

// treeSize returns the number of nodes reachable from a tree's root. It is
// used to reason about how much of an old version can actually be reclaimed.
func treeSize[T any](t *Tree[T]) int {
	seen := make(map[*Node[T]]struct{})
	var walk func(n *Node[T])
	walk = func(n *Node[T]) {
		if n == nil {
			return
		}
		if _, ok := seen[n]; ok {
			return
		}
		seen[n] = struct{}{}
		for _, e := range n.edges {
			walk(e.node)
		}
	}
	walk(t.root)
	return len(seen)
}

// collectRoots forces several GC rounds and waits for a fresh finalizer to
// run. Multiple rounds matter because a single GC only enqueues finalizers;
// the dedicated finalizer goroutine still has to run them, and in-flight
// goroutines can briefly keep stack slots alive during the first round.
func collectRoots(t *testing.T) {
	t.Helper()
	done := make(chan struct{})
	runtime.SetFinalizer(new(int), func(any) { close(done) })
	for i := 0; i < 3; i++ {
		runtime.GC()
	}
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("finalizer never ran; GC did not collect unreachable objects")
	}
}

func TestVersionedTree_ReleasesUnreferencedVersions(t *testing.T) {
	vt := NewVersionedTree[int]()

	// One insert per commit produces a chain of 1001 versions. The same key
	// is overwritten each time so every write only copies the affected path.
	for i := 1; i <= 1000; i++ {
		vt.Insert([]byte("key"), i)
	}

	if got, want := vt.CurrentVersion(), uint64(1001); got != want {
		t.Fatalf("current version = %d, want %d", got, want)
	}

	// No reader pinned anything: the manager must only keep the current
	// version instead of the whole version chain.
	if got, want := len(vt.LiveVersions()), 1; got != want {
		t.Fatalf("live versions = %d, want %d", got, want)
	}

	tree, err := vt.Tree(vt.CurrentVersion())
	if err != nil {
		t.Fatalf("current version missing: %v", err)
	}
	if v, ok := tree.Get([]byte("key")); !ok || v != 1000 {
		t.Fatalf("current value = (%d, %v), want (1000, true)", v, ok)
	}

	// The very first versions have to be gone.
	if _, err := vt.Tree(1); err != ErrVersionNotFound {
		t.Fatalf("version 1 error = %v, want ErrVersionNotFound", err)
	}
	if err := vt.Pin(1); err != ErrVersionNotFound {
		t.Fatalf("pin on reaped version error = %v, want ErrVersionNotFound", err)
	}
}

func TestVersionedTree_PinKeepsTraversalAlive(t *testing.T) {
	vt := NewVersionedTree[int]()

	// Build a multi-key version that will later be traversed.
	txn := vt.Txn()
	txn.Insert([]byte("alpha"), 1)
	txn.Insert([]byte("beta"), 2)
	txn.Insert([]byte("gamma"), 3)
	oldID := vt.CommitTxn(txn)

	// A long-running reader pins the version before the writers take over.
	if err := vt.Pin(oldID); err != nil {
		t.Fatalf("pin failed: %v", err)
	}

	// A thousand further writes would normally reap version oldID.
	for i := 0; i < 1000; i++ {
		vt.Insert([]byte(fmt.Sprintf("key-%04d", i)), i)
	}

	live := vt.LiveVersions()
	found := false
	for _, id := range live {
		if id == oldID {
			found = true
		}
	}
	if !found {
		t.Fatalf("pinned version %d was reaped while a traversal was in flight", oldID)
	}

	// The pinned snapshot must still return the values it had when pinned.
	old, err := vt.Tree(oldID)
	if err != nil {
		t.Fatalf("pinned tree missing: %v", err)
	}
	for k, want := range map[string]int{"alpha": 1, "beta": 2, "gamma": 3} {
		if v, ok := old.Get([]byte(k)); !ok || v != want {
			t.Fatalf("pinned snapshot %s = (%d, %v), want %d", k, v, ok, want)
		}
	}

	// Full traversal of the old version works and sees exactly its keys.
	seen := make(map[string]int)
	old.Root().Walk(func(k []byte, v int) bool {
		seen[string(k)] = v
		return false
	})
	if len(seen) != 3 || seen["alpha"] != 1 || seen["beta"] != 2 || seen["gamma"] != 3 {
		t.Fatalf("pinned walk saw %v, want the original three keys", seen)
	}

	// Once the traversal ends, the pin is released and the next commit
	// reclaims the old version.
	if err := vt.Unpin(oldID); err != nil {
		t.Fatalf("unpin failed: %v", err)
	}
	vt.Insert([]byte("one-more"), 1)
	if _, err := vt.Tree(oldID); err != ErrVersionNotFound {
		t.Fatalf("pinned version retained after unpin, got err %v", err)
	}

	// Double unpin is reported rather than silently corrupting the count.
	if err := vt.Unpin(vt.CurrentVersion()); err != ErrAlreadyUnpinned {
		t.Fatalf("unbalanced unpin error = %v, want ErrAlreadyUnpinned", err)
	}
}

func TestVersionedTree_OldNodesAreGarbageCollected(t *testing.T) {
	vt := NewVersionedTree[int]()

	// Version 2 holds a distinct tree whose nodes we watch for collection.
	vt.Insert([]byte("alpha"), 1)
	vt.Insert([]byte("beta"), 2)
	oldID := vt.CurrentVersion()
	finalized := make(chan struct{}, 1)
	func() {
		oldTree, err := vt.Tree(oldID)
		if err != nil {
			t.Fatal(err)
		}
		runtime.SetFinalizer(oldTree.root, func(any) { finalized <- struct{}{} })
		// Drop the local root reference so the manager is the only holder.
		oldTree = nil
	}()

	// Drop the only manager reference without pinning it.
	vt.Insert([]byte("gamma"), 3)
	if ids := vt.LiveVersions(); len(ids) != 1 {
		t.Fatalf("live versions after new commit = %v, want only current", ids)
	}

	// The root's only references were inside the manager; with the version
	// reaped it is unreachable and must be collected.
	collectRoots(t)
	select {
	case <-finalized:
	case <-time.After(10 * time.Second):
		t.Fatal("reaped version's root was never garbage collected")
	}

	// A pinned version must survive the same GC pressure.
	pinnedID := vt.CurrentVersion()
	if err := vt.Pin(pinnedID); err != nil {
		t.Fatal(err)
	}
	pinnedFinalized := make(chan struct{}, 1)
	func() {
		pinned, err := vt.Tree(pinnedID)
		if err != nil {
			t.Fatal(err)
		}
		runtime.SetFinalizer(pinned.root, func(any) { pinnedFinalized <- struct{}{} })
		if v, ok := pinned.Get([]byte("alpha")); !ok || v != 1 {
			t.Fatalf("pinned read = (%d, %v), want (1, true)", v, ok)
		}
		pinned = nil
	}()
	vt.Insert([]byte("delta"), 4)
	collectRoots(t)
	select {
	case <-pinnedFinalized:
		t.Fatal("pinned version root was garbage collected during traversal")
	default:
	}
	if err := vt.Unpin(pinnedID); err != nil {
		t.Fatal(err)
	}
}

func TestVersionedTree_MemoryStaysBoundedAfterThousandInserts(t *testing.T) {
	const writes = 10000
	keyAt := func(i int) []byte {
		return []byte(fmt.Sprintf("key-%06d-abcdefghijklmnopqrstuvwxyz0123456789", i))
	}

	// Managed run: every insert is its own committed version, with no
	// reader pinning any old version.
	vt := NewVersionedTree[int]()
	for i := 0; i < writes; i++ {
		vt.Insert(keyAt(i), i)
	}
	if ids := vt.LiveVersions(); len(ids) != 1 {
		t.Fatalf("live versions = %v, want only the current one", ids)
	}
	current, err := vt.Tree(vt.CurrentVersion())
	if err != nil {
		t.Fatal(err)
	}

	// Baseline: a single tree carrying the same final key set, built in one
	// transaction so it represents the actual live data size.
	baseline := New[int]()
	{
		txn := baseline.Txn()
		for i := 0; i < writes; i++ {
			txn.Insert(keyAt(i), i)
		}
		baseline = txn.Commit()
	}

	if got, want := current.Len(), writes; got != want {
		t.Fatalf("managed tree size = %d, want %d", got, want)
	}

	// The manager only retains the current version, so its reachable node
	// count must match the single-tree baseline rather than accumulate the
	// path copies from every commit.
	if got, want := treeSize(current), treeSize(baseline); got != want {
		t.Fatalf("managed nodes = %d, want baseline %d (old versions leaked)", got, want)
	}

	// Every value in the retained version is still correct.
	for i := 0; i < writes; i++ {
		if v, ok := current.Get(keyAt(i)); !ok || v != i {
			t.Fatalf("key %s = (%d, %v), want %d", keyAt(i), v, ok, i)
		}
	}

	// Measure the live heap of the managed run in isolation. Its transient
	// path copies must be gone after GC because no reader pinned anything.
	// The package-level sink keeps the result reachable through the
	// measurement; without it the compiler can dead-code the tree away.
	msManaged := func() uint64 {
		managed := NewVersionedTree[int]()
		for i := 0; i < writes; i++ {
			managed.Insert(keyAt(i), i)
		}
		if len(managed.LiveVersions()) != 1 {
			t.Fatal("managed run retained old versions")
		}
		memSinkManaged = managed
		runtime.GC()
		var ms runtime.MemStats
		runtime.ReadMemStats(&ms)
		runtime.KeepAlive(managed)
		return ms.HeapAlloc
	}()
	memSinkManaged = nil
	runtime.GC()

	// Measure the broken pattern in the same way: every old tree kept in a
	// slice, which is what an unreclaimed version chain forces on the
	// service.
	var leakyLen int
	msLeaky := func() uint64 {
		leaky := make([]*Tree[int], 0, writes+1)
		leaky = append(leaky, New[int]())
		for i := 0; i < writes; i++ {
			next, _, _ := leaky[len(leaky)-1].Insert(keyAt(i), i)
			leaky = append(leaky, next)
		}
		leakyLen = len(leaky)
		memSinkLeaky = leaky
		runtime.GC()
		var ms runtime.MemStats
		runtime.ReadMemStats(&ms)
		runtime.KeepAlive(leaky)
		return ms.HeapAlloc
	}()
	memSinkLeaky = nil

	// The managed live heap must be clearly below half of the leaky chain;
	// observed ratios are around 3-4x on this workload. Guard only against
	// the doubling behavior reported in the bug to stay robust across Go
	// versions.
	if msManaged >= msLeaky/2 {
		t.Fatalf("managed heap %d bytes is not well below leaky heap %d bytes",
			msManaged, msLeaky)
	}
	if leakyLen != writes+1 {
		t.Fatal("leaky version chain lost entries")
	}
}

func TestVersionedTree_ThousandInsertsThenTraverseOldVersion(t *testing.T) {
	vt := NewVersionedTree[int]()

	// Establish an old version with a known key set.
	txn := vt.Txn()
	for i := 0; i < 10; i++ {
		txn.Insert([]byte(fmt.Sprintf("old-%02d", i)), i)
	}
	oldID := vt.CommitTxn(txn)

	// A reader starts traversing that version and keeps it pinned for the
	// whole duration of the write burst.
	if err := vt.Pin(oldID); err != nil {
		t.Fatalf("pin old version: %v", err)
	}

	// One thousand successive inserts, each a new version.
	for i := 0; i < 1000; i++ {
		vt.Insert([]byte(fmt.Sprintf("new-%04d", i)), 1000+i)
	}

	if got, want := vt.CurrentVersion(), oldID+1000; got != want {
		t.Fatalf("current version = %d, want %d", got, want)
	}

	// Traversing the old version must still see exactly its ten keys with
	// the original values, none of the thousand new keys.
	old, err := vt.Tree(oldID)
	if err != nil {
		t.Fatalf("old version missing: %v", err)
	}
	seen := make(map[string]int)
	old.Root().Walk(func(k []byte, v int) bool {
		seen[string(k)] = v
		return false
	})
	if len(seen) != 10 {
		t.Fatalf("old version walk saw %d keys, want 10: %v", len(seen), seen)
	}
	for i := 0; i < 10; i++ {
		if v, ok := seen[fmt.Sprintf("old-%02d", i)]; !ok || v != i {
			t.Fatalf("old-%02d = (%d, %v), want %d", i, v, ok, i)
		}
	}
	if _, ok := seen["new-0000"]; ok {
		t.Fatal("old version traversal leaked a key from a newer version")
	}

	// The current version independently sees all 1010 keys.
	current := vt.CurrentTree()
	if got, want := current.Len(), 1010; got != want {
		t.Fatalf("current size = %d, want %d", got, want)
	}

	// Exactly two versions are retained while the reader is active: the
	// pinned old one and the current one. The other 999 were reaped.
	if got := len(vt.LiveVersions()); got != 2 {
		t.Fatalf("live versions during traversal = %d, want 2", got)
	}

	// Releasing the reader lets the next commit reclaim the old version.
	if err := vt.Unpin(oldID); err != nil {
		t.Fatalf("unpin: %v", err)
	}
	vt.Insert([]byte("final"), 0)
	if _, err := vt.Tree(oldID); err != ErrVersionNotFound {
		t.Fatalf("old version still reachable after unpin: %v", err)
	}
	if got := len(vt.LiveVersions()); got != 1 {
		t.Fatalf("live versions after unpin = %d, want 1", got)
	}
}

func TestVersionedTxn_RebasePreservesAllWrites(t *testing.T) {
	vt := NewVersionedTree[int]()

	// Two transactions open on the same base version, mimicking two
	// goroutines that prepared writes before either committed.
	first := vt.Txn()
	second := vt.Txn()

	first.Insert([]byte("a"), 1)
	second.Insert([]byte("b"), 2)

	firstID := vt.CommitTxn(first)
	if first.Retries() != 0 {
		t.Fatalf("first commit retries = %d, want 0", first.Retries())
	}

	// The second transaction must rebase onto firstID rather than silently
	// overwrite it and lose key "a".
	secondID := vt.CommitTxn(second)
	if secondID != firstID+1 {
		t.Fatalf("second version = %d, want %d", secondID, firstID+1)
	}
	if second.Retries() != 1 {
		t.Fatalf("second commit retries = %d, want 1", second.Retries())
	}

	finalTree, err := vt.Tree(secondID)
	if err != nil {
		t.Fatal(err)
	}
	if v, ok := finalTree.Get([]byte("a")); !ok || v != 1 {
		t.Fatalf("key a = (%d, %v), want (1, true)", v, ok)
	}
	if v, ok := finalTree.Get([]byte("b")); !ok || v != 2 {
		t.Fatalf("key b = (%d, %v), want (2, true)", v, ok)
	}
	if got, want := finalTree.Len(), 2; got != want {
		t.Fatalf("final size = %d, want %d", got, want)
	}

	// A delete replayed on top of a rebased tree works as well.
	del := vt.Txn()
	interloper := vt.Txn()
	interloper.Insert([]byte("c"), 3)
	vt.CommitTxn(interloper)
	del.Delete([]byte("a"))
	delID := vt.CommitTxn(del)
	if del.Retries() != 1 {
		t.Fatalf("delete retries = %d, want 1", del.Retries())
	}
	rebased, err := vt.Tree(delID)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := rebased.Get([]byte("a")); ok {
		t.Fatal("key a survived a replayed delete")
	}
	if v, ok := rebased.Get([]byte("c")); !ok || v != 3 {
		t.Fatalf("interloper key c = (%d, %v), want (3, true)", v, ok)
	}
}

func TestVersionedTree_ConcurrentReadersAndWriters(t *testing.T) {
	vt := NewVersionedTree[int]()
	vt.Insert([]byte("seed"), 0)

	const writers = 4
	const readers = 8
	const commitsPerWriter = 250

	var readerWg, writerWg sync.WaitGroup
	stop := make(chan struct{})

	for w := 0; w < writers; w++ {
		writerWg.Add(1)
		go func(w int) {
			defer writerWg.Done()
			for i := 0; i < commitsPerWriter; i++ {
				key := []byte(fmt.Sprintf("w%d-k%04d", w, i))
				vt.Insert(key, w*commitsPerWriter+i)
			}
		}(w)
	}

	for r := 0; r < readers; r++ {
		readerWg.Add(1)
		go func() {
			defer readerWg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				id := vt.CurrentVersion()
				if err := vt.Pin(id); err != nil {
					// The version was superseded and reaped between the
					// two calls; retry against the newer current version.
					continue
				}
				tree, err := vt.Tree(id)
				if err != nil {
					_ = vt.Unpin(id)
					continue
				}
				count := 0
				tree.Root().Walk(func([]byte, int) bool {
					count++
					return count > tree.Len()
				})
				if count > tree.Len() {
					t.Errorf("walk of version %d saw more than Len() keys", id)
				}
				if err := vt.Unpin(id); err != nil {
					t.Errorf("unpin failed: %v", err)
				}
			}
		}()
	}

	// Writers run to completion; readers keep pinning snapshots meanwhile.
	writerWg.Wait()
	close(stop)
	readerWg.Wait()

	finalTree, err := vt.Tree(vt.CurrentVersion())
	if err != nil {
		t.Fatal(err)
	}
	if got, want := finalTree.Len(), 1+writers*commitsPerWriter; got != want {
		t.Fatalf("final size = %d, want %d", got, want)
	}
}
