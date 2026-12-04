package minio

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/soulteary/otterio-sdk/v7/pkg/encrypt"
)

func TestGetObjectAttributesRequestAndParts(t *testing.T) {
	key := bytes.Repeat([]byte{0x41}, 32)
	sse, err := encrypt.NewSSEC(key)
	if err != nil {
		t.Fatal(err)
	}
	modified := time.Date(2025, 1, 2, 3, 4, 5, 0, time.UTC)
	client := newTestStatClient(t, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.Method != http.MethodGet || r.URL.Path != "/"+settingsBucket+"/nested/report.csv" || !q.Has("attributes") || q.Get("versionId") != "rev+3/4" {
			t.Errorf("request = %s %s", r.Method, r.URL)
		}
		want := http.Header{}
		sse.Marshal(want)
		want.Set(amzObjectAttributes, GetObjectAttributesTags)
		want.Set(amzPartNumberMarker, "2")
		want.Set(amzMaxParts, "3")
		for name := range want {
			if r.Header.Get(name) != want.Get(name) {
				t.Errorf("invalid %s request header", name)
			}
		}
		w.Header().Set("Last-Modified", modified.Format(http.TimeFormat))
		w.Header().Set(amzVersionID, "rev+3/4")
		_, _ = io.WriteString(w, `<GetObjectAttributesOutput>
			<ETag>etag-4</ETag><ObjectSize>256</ObjectSize><StorageClass>STANDARD</StorageClass>
			<Checksum><ChecksumCRC64NVME>YmFy</ChecksumCRC64NVME><ChecksumType>FULL_OBJECT</ChecksumType></Checksum>
			<ObjectParts><PartsCount>4</PartsCount><PartNumberMarker>2</PartNumberMarker><NextPartNumberMarker>3</NextPartNumberMarker><MaxParts>3</MaxParts><IsTruncated>true</IsTruncated><Part><PartNumber>3</PartNumber><Size>64</Size></Part></ObjectParts>
		</GetObjectAttributesOutput>`)
	})
	got, err := client.GetObjectAttributes(t.Context(), settingsBucket, "nested/report.csv", ObjectAttributesOptions{VersionID: "rev+3/4", PartNumberMarker: 2, MaxParts: 3, ServerSideEncryption: sse})
	if err != nil {
		t.Fatal(err)
	}
	verifyObjectAttributesResponse(t, got, modified)
}

func verifyObjectAttributesResponse(t *testing.T, got *ObjectAttributes, modified time.Time) {
	t.Helper()
	if !got.LastModified.Equal(modified) || got.VersionID != "rev+3/4" || got.ObjectSize != 256 || got.ETag != "etag-4" || got.StorageClass != "STANDARD" {
		t.Fatalf("attributes = %+v", got)
	}
	p := got.ObjectParts
	verifyObjectAttributeParts(t, p.PartsCount, p.PartNumberMarker, p.NextPartNumberMarker, p.MaxParts, p.IsTruncated, p.Parts)
	if got.ChecksumType() != ChecksumCRC64NVME|ChecksumFullObject || got.ChecksumMode() != ChecksumFullObjectMode ||
		!reflect.DeepEqual(got.ChecksumMap(), map[string]string{ChecksumCRC64NVME.Key(): "YmFy"}) {
		t.Fatalf("checksum = %v / %v / %v", got.ChecksumType(), got.ChecksumMode(), got.ChecksumMap())
	}
}

func verifyObjectAttributeParts(t *testing.T, count, marker, next, maxParts int, truncated bool, parts []*ObjectAttributePart) {
	t.Helper()
	if count != 4 || marker != 2 || next != 3 || maxParts != 3 || !truncated {
		t.Fatalf("part summary = count %d, marker %d, next marker %d, max %d, truncated %t", count, marker, next, maxParts, truncated)
	}
	if len(parts) != 1 || parts[0].PartNumber != 3 || parts[0].Size != 64 {
		t.Fatalf("parts = %+v", parts)
	}
}

func TestGetObjectAttributesErrorResponses(t *testing.T) {
	for _, tc := range []struct {
		name       string
		status     int
		etag, mod  string
		body, code string
	}{
		{"endpoint only supports HeadObject", http.StatusOK, "plain", "", "", ""},
		{"version missing", http.StatusNotFound, "", "", `<Error><Code>NoSuchVersion</Code></Error>`, "NoSuchVersion"},
		{"malformed error body", http.StatusForbidden, "", "", "permission denied", ""},
		{"invalid last-modified", http.StatusOK, "", "yesterday", `<GetObjectAttributesOutput/>`, ""},
		{"invalid payload", http.StatusOK, "", "Thu, 02 Jan 2025 03:04:05 GMT", `<Broken`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newTestStatClient(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get(amzMaxParts) != strconv.Itoa(GetObjectAttributesMaxParts) || r.Header.Get(amzPartNumberMarker) != "" {
					t.Errorf("unexpected default part headers: %s, %s", r.Header.Get(amzMaxParts), r.Header.Get(amzPartNumberMarker))
				}
				if tc.etag != "" {
					w.Header().Set(ETag, tc.etag)
				}
				w.Header().Set("Last-Modified", tc.mod)
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			})
			got, err := c.GetObjectAttributes(t.Context(), settingsBucket, "object", ObjectAttributesOptions{})
			if err == nil || got != nil {
				t.Fatalf("GetObjectAttributes = %v, %v; want failure", got, err)
			}
			if tc.code != "" {
				var response ErrorResponse
				if !errors.As(err, &response) || response.Code != tc.code {
					t.Fatalf("error = %v; want S3 code %s", err, tc.code)
				}
			}
			if tc.etag != "" && !strings.Contains(err.Error(), "not supported") {
				t.Fatalf("unsupported endpoint error = %v", err)
			}
		})
	}
}

func TestObjectAttributeChecksumModeInference(t *testing.T) {
	for _, tc := range []struct {
		name, etag, crc, sha, explicit string
		mode                           ChecksumMode
	}{
		{name: "absent", mode: ChecksumUnknownMode},
		{name: "single part", etag: "plain", crc: "crc", mode: ChecksumFullObjectMode},
		{name: "multipart CRC without explicit type", etag: "plain-2", crc: "crc", mode: ChecksumUnknownMode},
		{name: "multipart SHA", etag: "plain-2", sha: "sha", mode: ChecksumCompositeMode},
		{name: "explicit composite", etag: "plain", crc: "crc", explicit: "COMPOSITE", mode: ChecksumCompositeMode},
	} {
		t.Run(tc.name, func(t *testing.T) {
			value := ObjectAttributesResponse{ETag: tc.etag}
			value.Checksum.ChecksumCRC32, value.Checksum.ChecksumSHA256, value.Checksum.ChecksumType = tc.crc, tc.sha, tc.explicit
			if got := value.ChecksumMode(); got != tc.mode {
				t.Fatalf("checksum mode = %v, want %v", got, tc.mode)
			}
		})
	}
}
