package kvcache

import (
	"sync"
	"testing"
)

func TestCacheZeroValueSupportsConcurrentDistinctKeys(t *testing.T) {
	type entry struct{ revision int }
	var cache Cache[int, entry]
	var workers sync.WaitGroup
	for i := range 12 {
		workers.Go(func() {
			if value, ok := cache.Get(i); ok || value.revision != 0 {
				t.Errorf("missing key %d = %+v, %t", i, value, ok)
			}
			cache.Set(i, entry{revision: 1})
			cache.Set(i, entry{revision: 2})
			if value, ok := cache.Get(i); !ok || value.revision != 2 {
				t.Errorf("overwritten key %d = %+v, %t", i, value, ok)
			}
			cache.Delete(i)
			if value, ok := cache.Get(i); ok || value.revision != 0 {
				t.Errorf("deleted key %d = %+v, %t", i, value, ok)
			}
		})
	}
	workers.Wait()
}
