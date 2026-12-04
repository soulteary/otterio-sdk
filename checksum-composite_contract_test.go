package minio

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"strings"
	"testing"
	"testing/iotest"
)

func TestCompositeChecksumHashesOrderedPartDigests(t *testing.T) {
	first := sha256.Sum256([]byte("first part"))
	second := sha256.Sum256([]byte("second part"))
	want := sha256.Sum256(append(first[:], second[:]...))
	parts := []ObjectPart{
		{PartNumber: 2, ChecksumSHA256: base64.StdEncoding.EncodeToString(second[:])},
		{PartNumber: 1, ChecksumSHA256: base64.StdEncoding.EncodeToString(first[:])},
	}
	got, err := ChecksumSHA256.CompositeChecksum(parts)
	if err != nil || got.Type != ChecksumSHA256 || !bytes.Equal(got.Raw(), want[:]) {
		t.Fatalf("composite = %+v, %v; want SHA256 %x", got, err, want)
	}
	if len(parts) != 2 || parts[0].PartNumber != 1 || parts[1].PartNumber != 2 {
		t.Fatalf("part order after composite = %+v", parts)
	}
}

func TestCompositeChecksumRejectsUnavailableDigests(t *testing.T) {
	for _, tc := range []struct {
		name string
		kind ChecksumType
		part ObjectPart
	}{
		{"full object CRC64", ChecksumCRC64NVME, ObjectPart{PartNumber: 1}},
		{"missing SHA-256", ChecksumSHA256, ObjectPart{PartNumber: 1}},
		{"invalid base64", ChecksumSHA256, ObjectPart{PartNumber: 1, ChecksumSHA256: "!"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got, err := tc.kind.CompositeChecksum([]ObjectPart{tc.part}); got != nil || err == nil {
				t.Fatalf("invalid composite = %+v, %v", got, err)
			}
		})
	}
}

func TestStreamingChecksumEncodesAndDecodesTheSameBytes(t *testing.T) {
	const input = "same stream data"
	for _, kind := range []ChecksumType{ChecksumSHA1, ChecksumSHA256, ChecksumSHA512, ChecksumCRC32, ChecksumCRC32C, ChecksumCRC64NVME, ChecksumMD5, ChecksumXXHash64, ChecksumXXHash3, ChecksumXXHash128} {
		t.Run(kind.String(), func(t *testing.T) {
			got, err := kind.ChecksumReader(strings.NewReader(input))
			want := kind.ChecksumBytes([]byte(input))
			if err != nil || !got.IsSet() || !bytes.Equal(got.Raw(), want.Raw()) || len(got.Raw()) != kind.RawByteLen() {
				t.Fatalf("stream digest = %x, %v; want %x", got.Raw(), err, want.Raw())
			}
			if roundTrip := NewChecksumString(kind, got.Encoded()); roundTrip.Type != kind || !bytes.Equal(roundTrip.Raw(), got.Raw()) {
				t.Fatalf("formatted digest = %q; decoded = %x", got.Encoded(), roundTrip.Raw())
			}
		})
	}
}

func TestStreamingChecksumReturnsEmptyForInvalidInput(t *testing.T) {
	injected := errors.New("input interrupted")
	if got, err := ChecksumSHA256.ChecksumReader(iotest.ErrReader(injected)); !errors.Is(err, injected) || got.Raw() != nil {
		t.Fatalf("interrupted checksum = %+v, %v", got, err)
	}
	if got, err := ChecksumNone.ChecksumReader(iotest.ErrReader(injected)); err != nil || got.IsSet() {
		t.Fatalf("disabled checksum = %+v, %v", got, err)
	}
	for _, data := range []string{"!", base64.StdEncoding.EncodeToString([]byte("too short"))} {
		if got := NewChecksumString(ChecksumSHA256, data); got.IsSet() {
			t.Errorf("invalid SHA-256 encoding %q decoded as %x", data, got.Raw())
		}
	}
}
