package minio

import (
	"fmt"
	"io"
	"net/http"
	"testing"
)

func TestCoreListObjectsUsesServerPaginationParameters(t *testing.T) {
	const contents = "<Contents><Key>media%2Fa%20file</Key></Contents>"
	for _, modern := range []bool{false, true} {
		t.Run(fmt.Sprintf("v2=%t", modern), func(t *testing.T) {
			c := Core{newTestStatClient(t, func(w http.ResponseWriter, r *http.Request) {
				assertCoreListQuery(t, r, modern)
				_, _ = io.WriteString(w, "<ListBucketResult><EncodingType>url</EncodingType>"+contents+"</ListBucketResult>")
			})}
			var got []ObjectInfo
			if modern {
				result, err := c.ListObjectsV2(settingsBucket, "media/", "media/first", "opaque+token/=", "/", 2)
				if err != nil {
					t.Fatal(err)
				}
				got = result.Contents
			} else {
				result, err := c.ListObjects(settingsBucket, "media/", "media/first", "/", 2)
				if err != nil {
					t.Fatal(err)
				}
				got = result.Contents
			}
			if len(got) != 1 || got[0].Key != "media/a file" {
				t.Fatalf("core listing = %+v", got)
			}
		})
	}
}

func assertCoreListQuery(t *testing.T, r *http.Request, modern bool) {
	t.Helper()
	q := r.URL.Query()
	if r.Method != http.MethodGet || q.Get("max-keys") != "2" || q.Get("prefix") != "media/" || q.Get("delimiter") != "/" {
		t.Errorf("object listing request = %s %s", r.Method, r.URL)
	}
	if modern {
		if q.Get("list-type") != "2" || q.Get("start-after") != "media/first" || q.Get("continuation-token") != "opaque+token/=" || q.Get("fetch-owner") != "true" {
			t.Errorf("V2 listing options = %s", r.URL)
		}
	} else if q.Get("marker") != "media/first" || q.Has("list-type") {
		t.Errorf("V1 listing options = %s", r.URL)
	}
}

func TestCoreMultipartListQueriesReturnAnIndividualPage(t *testing.T) {
	c := Core{newTestStatClient(t, func(w http.ResponseWriter, r *http.Request) {
		respondToCoreMultipartListing(t, w, r)
	})}
	uploads, err := c.ListMultipartUploads(t.Context(), settingsBucket, "media/", "media/last", "opaque+id", "/", 2)
	if err != nil || len(uploads.Uploads) != 1 || uploads.Uploads[0].UploadID != "u1" || !uploads.IsTruncated || uploads.NextUploadIDMarker != "next" {
		t.Fatalf("first multipart upload page = %+v, %v", uploads, err)
	}
	parts, err := c.ListObjectParts(t.Context(), settingsBucket, "media/current", "u1", 3, 1)
	if err != nil || len(parts.ObjectParts) != 1 || parts.ObjectParts[0].PartNumber != 4 || !parts.IsTruncated || parts.NextPartNumberMarker != 4 {
		t.Fatalf("first multipart parts page = %+v, %v", parts, err)
	}
}

func respondToCoreMultipartListing(t *testing.T, w http.ResponseWriter, r *http.Request) {
	t.Helper()
	q := r.URL.Query()
	switch {
	case q.Has("uploads"):
		if q.Get("key-marker") != "media/last" || q.Get("upload-id-marker") != "opaque+id" || q.Get("max-uploads") != "2" {
			t.Errorf("multipart upload options = %s", r.URL)
		}
		_, _ = io.WriteString(w, "<ListMultipartUploadsResult><Upload><Key>media/current</Key><UploadId>u1</UploadId></Upload><IsTruncated>true</IsTruncated><NextUploadIdMarker>next</NextUploadIdMarker></ListMultipartUploadsResult>")
	case q.Get("uploadId") == "u1":
		if q.Get("part-number-marker") != "3" || q.Get("max-parts") != "1" {
			t.Errorf("part listing options = %s", r.URL)
		}
		_, _ = io.WriteString(w, "<ListPartsResult><Part><PartNumber>4</PartNumber><ETag>part4</ETag></Part><IsTruncated>true</IsTruncated><NextPartNumberMarker>4</NextPartNumberMarker></ListPartsResult>")
	default:
		t.Errorf("unexpected pagination request: %s", r.URL)
		w.WriteHeader(http.StatusBadRequest)
	}
}
