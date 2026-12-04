package set

import (
	"bytes"
	"slices"
	"testing"
)

func TestStringSetToByteSlicesSortsAndKeepsElementsIndependent(t *testing.T) {
	items := CreateStringSet("βeta", "", "apple", "z", "apple")
	got := items.ToByteSlices()
	want := [][]byte{[]byte(""), []byte("apple"), []byte("z"), []byte("βeta")}
	if !slices.EqualFunc(got, want, bytes.Equal) {
		t.Fatalf("byte slices = %q, want %q", got, want)
	}
	got[1][0] = 'A'
	if !items.Contains("apple") || !bytes.Equal(got[2], []byte("z")) {
		t.Errorf("changing one byte slice affected the source or another element")
	}
	if got := NewStringSet().ToByteSlices(); len(got) != 0 {
		t.Errorf("empty set = %q", got)
	}
}
