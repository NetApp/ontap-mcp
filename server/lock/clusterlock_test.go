package lock

import "testing"

func TestTryRLock(t *testing.T) {
	m := New()
	if !m.TryRLock("") {
		t.Fatal("TryRLock on an empty cluster name should succeed")
	}
	if !m.TryRLock("c1") || !m.TryRLock("C1") {
		t.Fatal("read locks should be shared, case-insensitively")
	}
	if m.TryLock("c1") {
		t.Fatal("TryLock should fail while read locks are held")
	}
	m.RUnlock("c1")
	m.RUnlock("c1")

	if !m.TryLock("c1") {
		t.Fatal("TryLock should succeed once read locks are released")
	}
	if m.TryRLock("c1") {
		t.Fatal("TryRLock should fail while a write lock is held")
	}
	if !m.TryRLock("c2") {
		t.Fatal("locks on other clusters are independent")
	}
	m.Unlock("c1")
	m.RUnlock("c2")
}
