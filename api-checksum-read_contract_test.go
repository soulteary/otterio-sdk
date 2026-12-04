package minio

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestGetObjectChecksFullObjectChecksumsAcrossAlgorithms(t *testing.T) {
	const payload = "object checksum fixture"
	for _, kind := range []ChecksumType{
		ChecksumCRC32, ChecksumSHA1, ChecksumSHA256, ChecksumCRC64NVME,
		ChecksumMD5, ChecksumSHA512, ChecksumXXHash64, ChecksumXXHash3, ChecksumXXHash128,
	} {
		t.Run(kind.String(), func(t *testing.T) {
			expected := kind.EncodeToString([]byte(payload))
			for _, valid := range []bool{true, false} {
				t.Run(fmt.Sprintf("matching=%t", valid), func(t *testing.T) {
					client := newTestStatClient(t, func(w http.ResponseWriter, _ *http.Request) {
						w.Header().Set(kind.Key(), expected)
						w.Header().Set(amzChecksumMode, ChecksumFullObjectMode.String())
						w.Header().Set("ETag", `"checksum-fixture"`)
						w.Header().Set("Last-Modified", "Fri, 18 Jul 2025 08:09:10 GMT")
						if valid {
							io.WriteString(w, payload)
						} else {
							io.WriteString(w, "Object checksum fixture")
						}
					})
					obj, err := client.GetObject(t.Context(), settingsBucket, annotationObject, GetObjectOptions{Checksum: true})
					if err != nil {
						t.Fatal(err)
					}
					defer obj.Close()
					data, err := io.ReadAll(obj)
					if valid {
						if err != nil || string(data) != payload {
							t.Errorf("verified object bytes = %q, error = %v", data, err)
						}
					} else if err == nil || !strings.Contains(err.Error(), "checksum mismatch") {
						t.Errorf("corrupted object returned %v", err)
					}
				})
			}
		})
	}
}

func TestFullObjectCRCMatchesConcatenatedObjectAndHandlesEmptyParts(t *testing.T) {
	const first = "abcdefgh"
	const second = "ijkl"
	for _, kind := range []ChecksumType{ChecksumCRC32, ChecksumFullObjectCRC32C, ChecksumCRC64NVME} {
		t.Run(kind.String(), func(t *testing.T) {
			parts := []ObjectPart{{PartNumber: 3, Size: int64(len(second))}, {PartNumber: 2}, {PartNumber: 1, Size: int64(len(first))}}
			setTestPartCRC(&parts[0], kind.Base(), second)
			setTestPartCRC(&parts[2], kind.Base(), first)
			want := kind.EncodeToString([]byte(first + second))
			computed, err := kind.FullObjectChecksum(parts)
			if err != nil || computed == nil || computed.Type != kind.Base() || computed.Encoded() != want {
				t.Fatalf("full object checksum = %v, error = %v, want %s", computed, err, want)
			}
			if sum, err := kind.FullObjectChecksum(parts[:1]); err != nil || sum == nil || sum.Encoded() != kind.EncodeToString([]byte(first)) {
				t.Errorf("single part checksum = %v, error = %v", sum, err)
			}
			for _, bad := range [][]ObjectPart{nil, {{PartNumber: 1, Size: 1}}, {parts[0], {PartNumber: 2, Size: 1}}} {
				if sum, err := kind.FullObjectChecksum(bad); err == nil || sum != nil {
					t.Errorf("invalid parts returned checksum = %v, error = %v", sum, err)
				}
			}
		})
	}
	if sum, err := ChecksumSHA1.FullObjectChecksum([]ObjectPart{{PartNumber: 1, Size: 1}}); err == nil || sum != nil {
		t.Errorf("non-CRC merge returned checksum = %v, error = %v", sum, err)
	}
}

func setTestPartCRC(part *ObjectPart, kind ChecksumType, contents string) {
	sum := kind.EncodeToString([]byte(contents))
	switch kind {
	case ChecksumCRC32:
		part.ChecksumCRC32 = sum
	case ChecksumCRC32C:
		part.ChecksumCRC32C = sum
	case ChecksumCRC64NVME:
		part.ChecksumCRC64NVME = sum
	}
}

func TestListObjectsDecodesURLEncodedObjectTags(t *testing.T) {
	for _, tc := range []struct {
		name, tags string
	}{
		{"valid", "team=object+storage&amp;&amp;plus=%2B&amp;flag"},
		{"bad key escape", "team%q=storage"},
		{"bad value escape", "team=storage%q"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := newTestStatClient(t, func(w http.ResponseWriter, _ *http.Request) {
				io.WriteString(w, "<ListBucketResult><Contents><Key>object</Key><UserTags>"+tc.tags+"</UserTags></Contents></ListBucketResult>")
			})
			item := <-client.ListObjects(t.Context(), settingsBucket, ListObjectsOptions{WithMetadata: true})
			if tc.name != "valid" {
				if item.Err == nil {
					t.Errorf("invalid tags decoded as %v", item.UserTags)
				}
				return
			}
			flag, hasFlag := item.UserTags["flag"]
			if item.Err != nil || item.Key != "object" || len(item.UserTags) != 3 || item.UserTags["team"] != "object storage" ||
				item.UserTags["plus"] != "+" || !hasFlag || flag != "" {
				t.Errorf("listed object tags = %+v, error = %v", item.UserTags, item.Err)
			}
		})
	}
}

func TestObjectOpsAfterCloseKeepReturningClosedError(t *testing.T) {
	client := newTestStatClient(t, func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("closed object sent %s %s", r.Method, r.URL)
		w.WriteHeader(http.StatusBadRequest)
	})
	object, err := client.GetObject(t.Context(), settingsBucket, annotationObject, GetObjectOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := object.Close(); err != nil {
		t.Fatal(err)
	}
	closed := object.Close()
	_, statErr := object.Stat()
	_, readErr := object.Read(make([]byte, 1))
	_, readAtErr := object.ReadAt(make([]byte, 1), 0)
	_, seekErr := object.Seek(0, io.SeekStart)
	if closed == nil || !errors.Is(statErr, closed) || !errors.Is(readErr, closed) ||
		!errors.Is(readAtErr, closed) || !errors.Is(seekErr, closed) {
		t.Fatalf("closed object errors = %v, %v, %v, %v, %v", closed, statErr, readErr, readAtErr, seekErr)
	}
}
