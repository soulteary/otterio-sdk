package minio

import (
	"context"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
)

func TestListObjectVersionsKeepsDeleteMarkersAndDirectoryPrefixes(t *testing.T) {
	const body = "<ListVersionsResult><Name>contract-bucket</Name><Prefix>archive%2F</Prefix>" +
		"<KeyMarker>archive%2Fprevious</KeyMarker><VersionIdMarker>old</VersionIdMarker><MaxKeys>3</MaxKeys>" +
		"<EncodingType>url</EncodingType><IsTruncated>false</IsTruncated>" +
		"<DeleteMarker><Key>archive%2Freport</Key><VersionId>delete</VersionId><IsLatest>true</IsLatest></DeleteMarker>" +
		"<Version><Key>archive%2Freport</Key><VersionId>version-1</VersionId><ETag>\"etag-v1\"</ETag><Size>3</Size></Version>" +
		"<CommonPrefixes><Prefix>archive%2Fimages%2F</Prefix></CommonPrefixes></ListVersionsResult>"
	client := newTestStatClient(t, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.Method != http.MethodGet || !q.Has("versions") || q.Get("key-marker") != "archive/previous" ||
			q.Get("max-keys") != "3" || q.Get("metadata") != "true" || q.Get("delimiter") != "/" {
			t.Errorf("list versions request = %s %s", r.Method, r.URL)
		}
		io.WriteString(w, body)
	})
	items := slices.Collect(client.ListObjectsIter(t.Context(), settingsBucket, ListObjectsOptions{
		WithVersions: true, WithMetadata: true, Prefix: "archive/", StartAfter: "archive/previous", MaxKeys: 3,
	}))
	if len(items) != 3 {
		t.Fatalf("listing = %+v", items)
	}
	assertVersionListEntries(t, items)
}

func assertVersionListEntries(t *testing.T, items []ObjectInfo) {
	t.Helper()
	marker, version, prefix := items[0], items[1], items[2]
	if marker.Err != nil || marker.Key != "archive/report" || marker.VersionID != "delete" || !marker.IsDeleteMarker || !marker.IsLatest {
		t.Errorf("delete marker = %+v", marker)
	}
	if version.Err != nil || version.Key != marker.Key || version.VersionID != "version-1" || version.ETag != "etag-v1" || version.Size != 3 {
		t.Errorf("object version = %+v", version)
	}
	if prefix.Err != nil || prefix.Key != "archive/images/" {
		t.Errorf("listed prefix = %+v", prefix)
	}
}

func TestVersionListReturnsInvalidFieldsAndEscapes(t *testing.T) {
	for _, tc := range []struct {
		name, fragment string
	}{
		{"boolean", "<IsTruncated>unknown</IsTruncated>"},
		{"page size", "<MaxKeys>unknown</MaxKeys>"},
		{"version key", "<Version><Key>invalid%escape</Key></Version>"},
		{"directory prefix", "<CommonPrefixes><Prefix>invalid%escape</Prefix></CommonPrefixes>"},
		{"next key", "<NextKeyMarker>invalid%escape</NextKeyMarker>"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := newTestStatClient(t, func(w http.ResponseWriter, _ *http.Request) {
				io.WriteString(w, "<ListVersionsResult><EncodingType>url</EncodingType>"+tc.fragment+"</ListVersionsResult>")
			})
			items := slices.Collect(client.ListObjectsIter(t.Context(), settingsBucket, ListObjectsOptions{WithVersions: true}))
			if len(items) != 1 || items[0].Err == nil || items[0].Key != "" {
				t.Errorf("invalid result = %+v", items)
			}
		})
	}
}

func TestListUnsortedRejectsUnsupportedModeBeforeSendingRequests(t *testing.T) {
	for _, tc := range []struct {
		name, region, reason string
		opts                 ListObjectsOptions
	}{
		{"legacy listing", "us-east-1", "only supported by ListObjects V2", ListObjectsOptions{UseV1: true}},
		{"versions", "us-east-1", "only supported by ListObjects V2", ListObjectsOptions{WithVersions: true}},
		{"snowball", "snowball", "only supported by ListObjects V2", ListObjectsOptions{}},
		{"start after", "us-east-1", "does not support StartAfter", ListObjectsOptions{StartAfter: "previous"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := newTestStatClient(t, func(w http.ResponseWriter, r *http.Request) {
				t.Errorf("unsupported mode sent a request: %s", r.URL)
				w.WriteHeader(http.StatusBadRequest)
			})
			client.bucketLocCache.Set(settingsBucket, tc.region)
			items := slices.Collect(client.ListUnsorted(t.Context(), settingsBucket, tc.opts))
			if len(items) != 1 || items[0].Err == nil || !strings.Contains(items[0].Err.Error(), tc.reason) {
				t.Errorf("unsorted result = %+v, want %q", items, tc.reason)
			}
		})
	}
}

func TestListObjectsReportsCanceledContextWithoutRequest(t *testing.T) {
	client := newTestStatClient(t, func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("canceled collection sent %s", r.URL)
		w.WriteHeader(http.StatusBadRequest)
	})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for _, options := range []ListObjectsOptions{{}, {WithVersions: true}, {UseV1: true}} {
		var items []ObjectInfo
		for item := range client.ListObjects(ctx, settingsBucket, options) {
			items = append(items, item)
		}
		if len(items) != 1 || !errors.Is(items[0].Err, context.Canceled) {
			t.Errorf("canceled channel results = %+v", items)
		}
		if got := slices.Collect(client.ListObjectsIter(ctx, settingsBucket, options)); len(got) != 0 {
			t.Errorf("canceled iterator results = %+v", got)
		}
	}
}

func TestListObjectsUsesLegacyListingOnSnowballAndStopsEarly(t *testing.T) {
	var calls atomic.Int32
	client := newTestStatClient(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Query().Has("list-type") || r.URL.Query().Has("versions") {
			t.Errorf("Snowball listing selected unsupported API: %s", r.URL)
		}
		io.WriteString(w, "<ListBucketResult><IsTruncated>true</IsTruncated><CommonPrefixes><Prefix>archive/</Prefix></CommonPrefixes>"+
			"<NextMarker>archive/</NextMarker></ListBucketResult>")
	})
	client.bucketLocCache.Set(settingsBucket, "snowball")
	for item := range client.ListObjectsIter(t.Context(), settingsBucket, ListObjectsOptions{}) {
		if item.Err != nil || item.Key != "archive/" {
			t.Errorf("Snowball entry = %+v", item)
		}
		break
	}
	if calls.Load() != 1 {
		t.Errorf("listing made %d requests after early stop", calls.Load())
	}
}
