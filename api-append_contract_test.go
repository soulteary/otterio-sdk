package minio

import (
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/soulteary/otterio-sdk/v7/pkg/credentials"
)

func TestAppendObjectUsesExistingSizeAsOffset(t *testing.T) {
	const data = "appended"
	count := new(atomic.Int32)
	c := newTestStatClient(t, func(w http.ResponseWriter, r *http.Request) {
		count.Add(1)
		if r.URL.Path != "/"+settingsBucket+"/report 1" {
			t.Errorf("append path = %s", r.URL.Path)
		}
		switch r.Method {
		case http.MethodHead:
			writeAppendHeadFixture(w, "")
		case http.MethodPut:
			expectAppendRequest(t, r, data)
			w.Header().Set("x-amz-object-size", "17")
			w.Header().Set("ETag", `"after"`)
			w.Header().Set(ChecksumCRC64NVME.Key(), "checksum-value")
		default:
			t.Errorf("unexpected append method %s", r.Method)
		}
	})
	c.trailingHeaderSupport = true
	got, err := c.AppendObject(t.Context(), settingsBucket, "report 1", strings.NewReader(data), int64(len(data)), AppendObjectOptions{DisableContentSha256: true})
	if err != nil || got.Bucket != settingsBucket || got.Key != "report 1" || got.Size != 17 || got.ETag != "after" || got.ChecksumCRC64NVME != "checksum-value" {
		t.Fatalf("append = %+v, %v", got, err)
	}
	if calls := count.Load(); calls != 2 {
		t.Fatalf("appending required %d requests, want HEAD followed by PUT", calls)
	}
}

func writeAppendHeadFixture(w http.ResponseWriter, checksumMode string) {
	w.Header().Set("Last-Modified", "Thu, 02 Jan 2025 03:04:05 GMT")
	w.Header().Set("Content-Length", "9")
	w.Header().Set("ETag", `"before"`)
	if checksumMode != "" {
		w.Header().Set(amzChecksumMode, checksumMode)
	}
}

func expectAppendRequest(t *testing.T, r *http.Request, data string) {
	t.Helper()
	if got := r.Header.Get("x-amz-write-offset-bytes"); got != "9" {
		t.Errorf("append offset = %s, want 9", got)
	}
	if body, err := io.ReadAll(r.Body); err != nil || string(body) != data {
		t.Errorf("appended body = %q, %v, want %q", body, err, data)
	}
}

func TestAppendObjectRejectsIncompatibleChecksumAndInvalidSize(t *testing.T) {
	for _, tc := range []struct {
		name, mode, size, message string
		put                       bool
	}{
		{"composite checksum", "COMPOSITE", "", "not of FULL_OBJECT checksum type", false},
		{"missing size", "", "", "server does not support appends", true},
		{"incorrect size", "", "9", "incorrect object size", true},
		{"malformed size", "", "unknown", "invalid syntax", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newTestStatClient(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodHead {
					writeAppendHeadFixture(w, tc.mode)
					return
				}
				if !tc.put || r.Method != http.MethodPut {
					t.Errorf("unexpected request: %s %s", r.Method, r.URL)
				}
				if tc.size != "" {
					w.Header().Set("x-amz-object-size", tc.size)
				}
			})
			c.trailingHeaderSupport = true
			if info, err := c.AppendObject(t.Context(), settingsBucket, "report", strings.NewReader("x"), 1, AppendObjectOptions{DisableContentSha256: true}); err == nil || !strings.Contains(err.Error(), tc.message) || info.Size != 0 {
				t.Fatalf("invalid append = %+v, %v; want %q", info, err, tc.message)
			}
		})
	}
}

func TestAppendObjectValidatesClientAndUnknownLength(t *testing.T) {
	c := newTestStatClient(t, func(_ http.ResponseWriter, r *http.Request) {
		t.Errorf("invalid options reached the endpoint: %s %s", r.Method, r.URL)
	})
	for _, tc := range []struct {
		name string
		size int64
	}{
		{"object size must be provided", -1},
		{"TrailingHeaders enabled", 0},
		{"v2 signatures", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c.trailingHeaderSupport = tc.name != "TrailingHeaders enabled"
			c.overrideSignerType = credentials.SignatureV4
			if tc.name == "v2 signatures" {
				c.overrideSignerType = credentials.SignatureV2
			}
			if _, err := c.AppendObject(t.Context(), settingsBucket, "report", strings.NewReader(""), tc.size, AppendObjectOptions{}); err == nil || !strings.Contains(err.Error(), tc.name) {
				t.Fatalf("invalid append = %v, want %q", err, tc.name)
			}
		})
	}
}

func TestAppendObjectValidationRejectsGCSEndpoints(t *testing.T) {
	c := newTestStatClient(t, func(_ http.ResponseWriter, r *http.Request) {
		t.Errorf("invalid client sent a request: %s %s", r.Method, r.URL)
	})
	c.trailingHeaderSupport = true
	c.endpointURL.Host = "storage.googleapis.com"
	if err := (AppendObjectOptions{}).validate(c); err == nil || !strings.Contains(err.Error(), "GCS endpoints") {
		t.Fatalf("client validation = %v, want unsupported endpoint", err)
	}
}

func TestAppendObjectPreservesFullObjectChecksumSelection(t *testing.T) {
	for _, tc := range []struct {
		info ObjectInfo
		want ChecksumType
	}{
		{ObjectInfo{ChecksumCRC32: "crc", ChecksumMode: "FULL_OBJECT"}, ChecksumFullObjectCRC32},
		{ObjectInfo{ChecksumCRC32C: "crc", ChecksumMode: "FULL_OBJECT"}, ChecksumFullObjectCRC32C},
		{ObjectInfo{ChecksumCRC64NVME: "crc"}, ChecksumCRC64NVME},
		{ObjectInfo{ChecksumCRC32: "crc", ChecksumMode: "COMPOSITE"}, ChecksumNone},
	} {
		opts := &AppendObjectOptions{}
		opts.setChecksumParams(tc.info)
		if opts.checksumType != tc.want {
			t.Errorf("append checksum type = %v, want %v", opts.checksumType, tc.want)
		}
	}
}
