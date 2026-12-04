package minio

import (
	"net/http"
	"testing"
)

func TestChecksumSelectionPreservesExplicitChoice(t *testing.T) {
	chosen := ChecksumNone
	chosen.SetDefault(ChecksumFullObjectCRC32C)
	chosen.SetDefault(ChecksumSHA256)
	if chosen != ChecksumFullObjectCRC32C || chosen.KeyCapitalized() != http.CanonicalHeaderKey("x-amz-checksum-crc32c") {
		t.Fatalf("selected checksum = %v, header = %q", chosen, chosen.KeyCapitalized())
	}
	if !ChecksumFullObjectMode.Is(ChecksumFullObjectMode) || ChecksumFullObjectMode.Is(ChecksumCompositeMode) || ChecksumUnknownMode.String() != "" {
		t.Fatal("checksum modes do not distinguish full-object and composite checksums")
	}
}

func TestConflictingChecksumAlgorithmsAreInvalid(t *testing.T) {
	conflicting := ChecksumCRC32 | ChecksumSHA256
	if conflicting.IsSet() || conflicting.RawByteLen() != 0 || conflicting.String() != "<invalid>" {
		t.Fatalf("conflicting checksum type = %v (set: %t, length: %d)", conflicting, conflicting.IsSet(), conflicting.RawByteLen())
	}
	if raw := conflicting.ChecksumBytes([]byte("contents")); raw.IsSet() {
		t.Errorf("conflicting algorithms produced an encoded checksum: %v", raw)
	}
	if encoded := conflicting.EncodeToString([]byte("contents")); encoded != "" {
		t.Errorf("conflicting algorithms produced %q", encoded)
	}
}
