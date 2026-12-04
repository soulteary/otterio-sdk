package minio

import (
	"encoding/xml"
	"fmt"
	"strings"
	"testing"
)

func TestPartChecksumRoundTripsAcrossListAndCompletionXML(t *testing.T) {
	const content = "fixture part"
	var document strings.Builder
	document.WriteString("<Part><PartNumber>7</PartNumber>")
	algorithms := map[ChecksumType]string{
		ChecksumCRC32: "ChecksumCRC32", ChecksumCRC32C: "ChecksumCRC32C", ChecksumSHA1: "ChecksumSHA1",
		ChecksumSHA256: "ChecksumSHA256", ChecksumCRC64NVME: "ChecksumCRC64NVME", ChecksumMD5: "ChecksumMD5",
		ChecksumSHA512: "ChecksumSHA512", ChecksumXXHash64: "ChecksumXXHASH64", ChecksumXXHash3: "ChecksumXXHASH3",
		ChecksumXXHash128: "ChecksumXXHASH128",
	}
	for kind, name := range algorithms {
		fmt.Fprintf(&document, "<%[1]s>%[2]s</%[1]s>", name, kind.EncodeToString([]byte(content)))
	}
	document.WriteString("</Part>")
	var part ObjectPart
	if err := xml.Unmarshal([]byte(document.String()), &part); err != nil {
		t.Fatal(err)
	}
	var completed CompletePart
	if err := xml.Unmarshal([]byte(document.String()), &completed); err != nil {
		t.Fatal(err)
	}
	for kind := range algorithms {
		want := kind.EncodeToString([]byte(content))
		if got := part.Checksum(kind); got != want {
			t.Errorf("list part's %s checksum = %q, want %q", kind, got, want)
		}
		if got := completed.Checksum(kind); got != want {
			t.Errorf("completed part's %s checksum = %q, want %q", kind, got, want)
		}
		raw, err := part.ChecksumRaw(kind)
		if err != nil || len(raw) != kind.RawByteLen() {
			t.Errorf("part %s raw checksum length = %d, error = %v", kind, len(raw), err)
		}
	}
	if part.PartNumber != 7 || completed.PartNumber != 7 {
		t.Errorf("part numbers = %d and %d", part.PartNumber, completed.PartNumber)
	}
	if got := part.Checksum(ChecksumNone); got != "" {
		t.Errorf("unset checksum type returned %q", got)
	}
}

func TestPartChecksumRawRejectsInvalidEncodingAndLength(t *testing.T) {
	for _, tc := range []struct{ value, message string }{
		{"", "no checksum set"},
		{"not-base64!", "illegal base64"},
		{"AA==", "checksum length mismatch"},
	} {
		part := ObjectPart{ChecksumSHA512: tc.value}
		value, err := part.ChecksumRaw(ChecksumSHA512)
		if value != nil || err == nil || !strings.Contains(err.Error(), tc.message) {
			t.Errorf("invalid raw checksum = %x, error = %v, want %q", value, err, tc.message)
		}
	}
}
