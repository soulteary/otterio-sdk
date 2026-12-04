package s3utils

import (
	"strings"
	"testing"
)

func TestObjectNamesEnforceUTF8ByteLimit(t *testing.T) {
	const runeBytes = "界"
	valid := strings.Repeat(runeBytes, 341) + "a"
	for _, name := range []string{"a", "archive/报告", valid} {
		if err := CheckValidObjectName(name); err != nil {
			t.Errorf("valid %d-byte object name rejected: %v", len(name), err)
		}
	}
	oversized := strings.Repeat(runeBytes, 342)
	for _, name := range []string{"", " ", oversized, string([]byte{0xff})} {
		if err := CheckValidObjectName(name); err == nil {
			t.Errorf("accepted invalid %d-byte object name", len(name))
		}
	}
	if err := CheckValidObjectNamePrefix(""); err != nil {
		t.Errorf("empty listing prefix rejected: %v", err)
	}
}

func TestBucketNamesRejectOutOfRangeLabels(t *testing.T) {
	for _, name := range []string{strings.Repeat("a", 64), "0.1.2.3"} {
		if err := CheckValidBucketNameStrict(name); err == nil {
			t.Errorf("accepted invalid bucket %q", name)
		}
	}
	for _, name := range []string{
		"", "x", strings.Repeat("a", 64) + "--use1-az4--x-s3", "a.-b--use1-az4--x-s3",
		"a..b--use1-az4--x-s3", "10.0.0.1--use1-az4--x-s3",
	} {
		if err := CheckValidBucketNameS3Express(name); err == nil {
			t.Errorf("accepted invalid directory bucket %q", name)
		}
	}
	if err := CheckValidBucketNameS3Express("archive--use1-az4--x-s3"); err != nil {
		t.Errorf("valid directory bucket rejected: %v", err)
	}
}
