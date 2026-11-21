go-immutable-radix [![Run CI Tests](https://github.com/hashicorp/go-immutable-radix/actions/workflows/ci.yaml/badge.svg)](https://github.com/hashicorp/go-immutable-radix/actions/workflows/ci.yaml)
=========

Provides the `iradix` package that implements an immutable [radix tree](http://en.wikipedia.org/wiki/Radix_tree).
The package only provides a single `Tree` implementation, optimized for sparse nodes.

As a radix tree, it provides the following:
 * O(k) operations. In many cases, this can be faster than a hash table since
   the hash function is an O(k) operation, and hash tables have very poor cache locality.
 * Minimum / Maximum value lookups
 * Ordered iteration

A tree supports using a transaction to batch multiple updates (insert, delete)
in a more efficient manner than performing each operation one at a time.

For a mutable variant, see [go-radix](https://github.com/armon/go-radix).

Version Lifecycle
=================

Every commit returns a new immutable tree that shares its untouched nodes with
the previous one. Holding on to every old tree (for example by storing each
commit in a slice or cache) keeps the whole version chain reachable, so the Go
garbage collector can never reclaim the path copies even though each write only
copied a single path. On a read-heavy, write-rarely service the live memory can
therefore grow to several times the actual data size.

`VersionedTree` manages that lifecycle explicitly. It retains the current
version and any version a reader has pinned, and releases every other
superseded version on the next commit so its exclusive nodes can be garbage
collected. Pin a snapshot before traversing it and unpin it afterwards; a
pinned version is never reaped, so an in-flight traversal cannot have its nodes
freed underneath it.

```go
vt := iradix.NewVersionedTree[int]()

// Writes publish a new version and automatically reap unreferenced old ones.
oldID := vt.CurrentVersion()
for i := 0; i < 1000; i++ {
    vt.Insert([]byte(fmt.Sprintf("key-%d", i)), i)
}

// Readers pin a snapshot for the duration of a traversal.
if err := vt.Pin(oldID); err != nil {
    log.Fatal(err)
}
defer vt.Unpin(oldID)
snapshot, _ := vt.Tree(oldID)
snapshot.Root().Walk(func(k []byte, v int) bool {
    // The old version stays valid even while commits continue.
    return false
})
```

V2
==

The v2 of go-immutable-radix introduces generics to improve compile-time type
safety for users of the package. The module name for v2 is
`github.com/hashicorp/go-immutable-radix/v2`.

Documentation
=============

The full documentation is available on [Godoc](http://godoc.org/github.com/hashicorp/go-immutable-radix).

Example
=======

Below is a simple example of usage

```go
// Create a tree
r := iradix.New[int]()
r, _, _ = r.Insert([]byte("foo"), 1)
r, _, _ = r.Insert([]byte("bar"), 2)
r, _, _ = r.Insert([]byte("foobar"), 2)

// Find the longest prefix match
m, _, _ := r.Root().LongestPrefix([]byte("foozip"))
if string(m) != "foo" {
    panic("should be foo")
}
```

Here is an example of performing a range scan of the keys.

```go
// Create a tree
r := iradix.New[int]()
r, _, _ = r.Insert([]byte("001"), 1)
r, _, _ = r.Insert([]byte("002"), 2)
r, _, _ = r.Insert([]byte("005"), 5)
r, _, _ = r.Insert([]byte("010"), 10)
r, _, _ = r.Insert([]byte("100"), 10)

// Range scan over the keys that sort lexicographically between [003, 050)
it := r.Root().Iterator()
it.SeekLowerBound([]byte("003"))
for key, _, ok := it.Next(); ok; key, _, ok = it.Next() {
  if string(key) >= "050" {
      break
  }
  fmt.Println(string(key))
}
// Output:
//  005
//  010
```

