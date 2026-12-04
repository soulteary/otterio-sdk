package minio

import (
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
)

func TestListDirectoryBucketsFollowsOpaqueContinuationToken(t *testing.T) {
	var requests atomic.Int32
	client := newTestStatClient(t, func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		q := r.URL.Query()
		if r.Method != http.MethodGet || r.URL.Path != "/" || q.Get("max-directory-buckets") != "1000" {
			t.Errorf("directory request = %s %s", r.Method, r.URL)
		}
		switch q.Get("continuation-token") {
		case "":
			_, _ = io.WriteString(w, `<ListDirectoryBucketsResult><Buckets><Bucket><Name>first--zone--x-s3</Name></Bucket></Buckets><ContinuationToken>a+b/=</ContinuationToken></ListDirectoryBucketsResult>`)
		case "a+b/=":
			_, _ = io.WriteString(w, `<ListDirectoryBucketsResult><Buckets><Bucket><Name>second--zone--x-s3</Name></Bucket></Buckets></ListDirectoryBucketsResult>`)
		default:
			t.Errorf("unrecognized continuation token %q", q.Get("continuation-token"))
			w.WriteHeader(http.StatusBadRequest)
		}
	})
	sequence, err := client.ListDirectoryBuckets(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for entry, err := range sequence {
		if err != nil || entry.Name != "first--zone--x-s3" {
			t.Fatalf("first directory = %+v, %v", entry, err)
		}
		break
	}
	if got := requests.Load(); got != 1 {
		t.Fatalf("consumer stopped after %d requests, want 1", got)
	}
	var names []string
	for entry, err := range sequence {
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, entry.Name)
	}
	if want := []string{"first--zone--x-s3", "second--zone--x-s3"}; !slices.Equal(names, want) || requests.Load() != 3 {
		t.Fatalf("directory names = %v, requests = %d; want %v across two pages", names, requests.Load(), want)
	}
}

func TestListObjectsV1DecodesKeysAndUsesNextMarker(t *testing.T) {
	client := newTestStatClient(t, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Has("list-type") || q.Get("encoding-type") != "url" || q.Get("prefix") != "media/" || q.Get("delimiter") != "/" || q.Get("max-keys") != "2" {
			t.Errorf("legacy query = %s", r.URL)
		}
		switch q.Get("marker") {
		case "media/0":
			_, _ = io.WriteString(w, `<ListBucketResult><EncodingType>url</EncodingType><IsTruncated>true</IsTruncated><NextMarker>media%2Fnext%2Bitem</NextMarker><Contents><Key>media%2Ffirst%20file</Key><ETag>"etag1"</ETag><LastModified>2025-01-02T03:04:05.123456Z</LastModified></Contents><CommonPrefixes><Prefix>media%2Fdir%2F</Prefix></CommonPrefixes></ListBucketResult>`)
		case "media/next+item":
			_, _ = io.WriteString(w, `<ListBucketResult><EncodingType>url</EncodingType><Contents><Key>media%2Fsecond%2Bfile</Key><ETag>"etag2"</ETag></Contents></ListBucketResult>`)
		default:
			t.Errorf("unexpected marker %q", q.Get("marker"))
			w.WriteHeader(http.StatusBadRequest)
		}
	})
	opts := ListObjectsOptions{UseV1: true, Prefix: "media/", StartAfter: "media/0", MaxKeys: 2}
	got := collectListVariants(t, client, opts)
	if len(got) != 3 || got[0].Key != "media/first file" || got[1].Key != "media/dir/" || got[2].Key != "media/second+file" {
		t.Fatalf("legacy listing = %+v", got)
	}
	if got[0].ETag != "etag1" || got[0].LastModified.Nanosecond() != 123000000 || got[2].ETag != "etag2" {
		t.Fatalf("legacy entry metadata = %+v", got)
	}
}

func collectListVariants(t *testing.T, client *Client, opts ListObjectsOptions) []ObjectInfo {
	t.Helper()
	var items []ObjectInfo
	for item := range client.ListObjectsIter(t.Context(), settingsBucket, opts) {
		if item.Err != nil {
			t.Fatal(item.Err)
		}
		items = append(items, item)
	}
	return items
}

func TestListObjectVersionsReversesVersionsAcrossPages(t *testing.T) {
	client := newTestStatClient(t, respondWithVersionPages(t))
	opts := ListObjectsOptions{
		WithVersions: true, ReverseVersions: true, WithMetadata: true, StartAfter: "a/0", MaxKeys: 3,
	}
	got := collectListVariants(t, client, opts)
	if len(got) != 5 {
		t.Fatalf("expected 5 entries, got %+v", got)
	}
	if got[0].Key != "a/dir/" || got[1].VersionID != "old" || got[2].VersionID != "delete" || got[3].VersionID != "new" || got[4].Key != "a/second+" {
		t.Fatalf("reversed versions = %+v", got)
	}
	if got[1].NumVersions != 3 || !got[2].IsDeleteMarker || !got[3].IsLatest || got[3].ETag != "etag-new" || got[4].NumVersions != 1 {
		t.Fatalf("version metadata was lost: %+v", got)
	}
}

func respondWithVersionPages(t *testing.T) http.HandlerFunc {
	t.Helper()
	return func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if !q.Has("versions") || q.Get("metadata") != "true" || q.Get("encoding-type") != "url" || q.Get("max-keys") != "3" {
			t.Errorf("version query = %s", r.URL)
		}
		switch q.Get("key-marker") {
		case "a/0":
			_, _ = fmt.Fprintf(w, `<ListVersionsResult><Name>%s</Name><EncodingType>url</EncodingType><IsTruncated>true</IsTruncated><NextKeyMarker>a%%2Ffirst</NextKeyMarker><NextVersionIdMarker>v+2</NextVersionIdMarker><Version><Key>a%%2Ffirst</Key><VersionId>new</VersionId><IsLatest>true</IsLatest><ETag>"etag-new"</ETag></Version><DeleteMarker><Key>a%%2Ffirst</Key><VersionId>delete</VersionId></DeleteMarker><CommonPrefixes><Prefix>a%%2Fdir%%2F</Prefix></CommonPrefixes></ListVersionsResult>`, settingsBucket)
		case "a/first":
			if q.Get("version-id-marker") != "v+2" {
				t.Errorf("pagination version marker = %q", q.Get("version-id-marker"))
			}
			_, _ = fmt.Fprintf(w, `<ListVersionsResult><Name>%s</Name><EncodingType>url</EncodingType><Version><Key>a%%2Ffirst</Key><VersionId>old</VersionId></Version><Version><Key>a%%2Fsecond%%2B</Key><VersionId>second</VersionId></Version></ListVersionsResult>`, settingsBucket)
		default:
			t.Errorf("unexpected key marker %q", q.Get("key-marker"))
			w.WriteHeader(http.StatusBadRequest)
		}
	}
}

func TestListVariantsPropagateMalformedOrDeniedResponses(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		status     int
		opts       ListObjectsOptions
	}{
		{"v1 malformed key", `<ListBucketResult><EncodingType>url</EncodingType><Contents><Key>bad%%</Key></Contents></ListBucketResult>`, http.StatusOK, ListObjectsOptions{UseV1: true}},
		{"v1 access denied", `<Error><Code>AccessDenied</Code></Error>`, http.StatusForbidden, ListObjectsOptions{UseV1: true}},
		{"versions malformed key", `<ListVersionsResult><EncodingType>url</EncodingType><Version><Key>bad%%</Key></Version></ListVersionsResult>`, http.StatusOK, ListObjectsOptions{WithVersions: true}},
		{"versions access denied", `<Error><Code>AccessDenied</Code></Error>`, http.StatusForbidden, ListObjectsOptions{WithVersions: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newTestStatClient(t, func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			})
			var got []ObjectInfo
			for result := range c.ListObjectsIter(t.Context(), settingsBucket, tc.opts) {
				got = append(got, result)
			}
			if len(got) != 1 || got[0].Err == nil || got[0].Key != "" {
				t.Fatalf("bad list result = %+v", got)
			}
			if tc.status == http.StatusForbidden && ToErrorResponse(got[0].Err).Code != "AccessDenied" {
				t.Fatalf("service error = %v", got[0].Err)
			}
			if tc.status == http.StatusOK && !strings.Contains(got[0].Err.Error(), "escape") {
				t.Fatalf("bad encoded object key error = %v", got[0].Err)
			}
		})
	}
}
