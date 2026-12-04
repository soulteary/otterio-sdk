package minio

import (
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestBulkDeleteMaintainsOrderAcrossRequestLimits(t *testing.T) {
	input := make([]ObjectInfo, 1002)
	for i := range input {
		input[i] = ObjectInfo{Key: fmt.Sprintf("archive/item-%04d", i), VersionID: fmt.Sprintf("v-%04d", i)}
	}
	for _, useIterator := range []bool{false, true} {
		t.Run(fmt.Sprintf("iterator=%t", useIterator), func(t *testing.T) {
			var calls atomic.Int32
			client := newTestStatClient(t, func(w http.ResponseWriter, r *http.Request) {
				assertBulkDeleteBatch(t, w, r, calls.Add(1))
			})
			results := collectBulkDeleteResults(t, client, input, useIterator)
			if len(results) != len(input) || calls.Load() != 2 {
				t.Fatalf("returned results = %d, request count = %d", len(results), calls.Load())
			}
			for i, result := range results {
				if result.Err != nil || result.ObjectName != input[i].Key || result.ObjectVersionID != input[i].VersionID {
					t.Fatalf("delete result %d = %+v, want %v", i, result, input[i])
				}
			}
		})
	}
}

func assertBulkDeleteBatch(t *testing.T, w http.ResponseWriter, r *http.Request, i int32) {
	t.Helper()

	if r.Method != http.MethodPost || !r.URL.Query().Has("delete") {
		t.Errorf("delete request = %s %s", r.Method, r.URL)
	}
	var batch deleteMultiObjects
	if err := xml.NewDecoder(r.Body).Decode(&batch); err != nil {
		t.Errorf("delete batch XML: %v", err)
	}
	want := 1000
	if i == 2 {
		want = 2
	}
	if len(batch.Objects) != want || i > 2 {
		t.Errorf("batch %d contains %d requests, want %d", i, len(batch.Objects), want)
	}
	io.WriteString(w, "<DeleteResult>")
	for _, pair := range batch.Objects {
		fmt.Fprintf(w, "<Deleted><Key>%s</Key><VersionId>%s</VersionId></Deleted>", pair.Key, pair.VersionID)
	}
	io.WriteString(w, "</DeleteResult>")
}

func collectBulkDeleteResults(t *testing.T, client *Client, input []ObjectInfo, iterator bool) []RemoveObjectResult {
	t.Helper()
	if iterator {
		sequence, err := client.RemoveObjectsWithIter(t.Context(), settingsBucket, slices.Values(input), RemoveObjectsOptions{})
		if err != nil {
			t.Fatal(err)
		}
		return slices.Collect(sequence)
	}
	var results []RemoveObjectResult
	for item := range client.RemoveObjectsWithResult(t.Context(), settingsBucket, objectRemoveStream(input), RemoveObjectsOptions{}) {
		results = append(results, item)
	}
	return results
}

func TestRemoveVersionSendsReplicationMetadataAndReturnsServiceError(t *testing.T) {
	stamp := time.Date(2025, time.July, 18, 8, 9, 10, 0, time.UTC)
	for _, status := range []int{http.StatusNoContent, http.StatusForbidden} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			client := newTestStatClient(t, func(w http.ResponseWriter, r *http.Request) {
				assertRemoveVersionHeaders(t, r, stamp)
				w.WriteHeader(status)
				if status == http.StatusForbidden {
					io.WriteString(w, "<Error><Code>AccessDenied</Code><Message>retained object version</Message></Error>")
				}
			})
			err := client.RemoveObject(t.Context(), settingsBucket, annotationObject, RemoveObjectOptions{
				VersionID: "test+version", GovernanceBypass: true, ForceDelete: true,
				Internal: AdvancedRemoveOptions{
					ReplicationDeleteMarker: true, ReplicationMTime: stamp, ReplicationStatus: "REPLICA",
					ReplicationRequest: true, ReplicationValidityCheck: true,
				},
			})
			if status == http.StatusNoContent && err != nil ||
				status == http.StatusForbidden && ToErrorResponse(err).Code != "AccessDenied" {
				t.Errorf("delete error = %v, server status = %d", err, status)
			}
		})
	}
}

func assertRemoveVersionHeaders(t *testing.T, r *http.Request, stamp time.Time) {
	t.Helper()
	if r.Method != http.MethodDelete || r.URL.Path != "/"+settingsBucket+"/"+annotationObject ||
		r.URL.Query().Get("versionId") != "test+version" {
		t.Errorf("version delete request = %s %s", r.Method, r.URL)
	}
	for name, want := range map[string]string{
		minIOBucketReplicationDeleteMarker: "true", minIOBucketSourceMTime: stamp.Format(time.RFC3339Nano),
		amzBucketReplicationStatus: "REPLICA", minIOBucketReplicationRequest: "true",
		minIOBucketReplicationCheck: "true", minIOForceDelete: "true", amzBypassGovernance: "true",
	} {
		if got := r.Header.Get(name); got != want {
			t.Errorf("delete %s = %q, want %q", name, got, want)
		}
	}
}

func TestBulkRemoveRejectsMissingInputAcrossItsPublicMethods(t *testing.T) {
	client := newTestStatClient(t, func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("invalid deletion sent %s %s", r.Method, r.URL)
		w.WriteHeader(http.StatusBadRequest)
	})
	for _, bucket := range []string{"invalid bucket", settingsBucket} {
		var failures int
		for result := range client.RemoveObjects(t.Context(), bucket, nil, RemoveObjectsOptions{}) {
			if result.Err == nil || result.Error() == "" {
				t.Errorf("invalid remove error result = %+v", result)
			}
			failures++
		}
		if failures != 1 {
			t.Errorf("invalid deletion failures = %d, want one", failures)
		}
		var results int
		for result := range client.RemoveObjectsWithResult(t.Context(), bucket, nil, RemoveObjectsOptions{}) {
			if result.Err == nil {
				t.Errorf("invalid remove result = %+v", result)
			}
			results++
		}
		if results != 1 {
			t.Errorf("invalid deletion results = %d, want one", results)
		}
		if _, err := client.RemoveObjectsWithIter(t.Context(), bucket, nil, RemoveObjectsOptions{}); err == nil {
			t.Error("iterator accepted invalid removal")
		}
	}
}

func TestCorePutObjectPartReportsChecksumAndETag(t *testing.T) {
	const upload = "one+two"
	const contents = "part-body"
	client := newTestStatClient(t, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.Method != http.MethodPut || q.Get("partNumber") != "8" || q.Get("uploadId") != upload {
			t.Errorf("part request = %s %s", r.Method, r.URL)
		}
		if r.Header.Get("Content-MD5") != sumMD5Base64([]byte(contents)) || r.Header.Get("X-Part-Label") != "batch" {
			t.Error("part request omitted checksum or custom metadata")
		}
		body, err := io.ReadAll(r.Body)
		if err != nil || string(body) != contents {
			t.Errorf("part body = %q, error = %v", body, err)
		}
		w.Header().Set("ETag", `"part-etag"`)
		w.Header().Set(ChecksumMD5.Key(), sumMD5Base64([]byte(contents)))
	})
	core := Core{Client: client}
	result, err := core.PutObjectPart(t.Context(), settingsBucket, annotationObject, upload, 8,
		strings.NewReader(contents), int64(len(contents)), PutObjectPartOptions{
			Md5Base64: sumMD5Base64([]byte(contents)), DisableContentSha256: true, CustomHeader: http.Header{"X-Part-Label": {"batch"}},
		})
	if err != nil || result.PartNumber != 8 || result.ETag != "part-etag" || result.ChecksumMD5 != sumMD5Base64([]byte(contents)) {
		t.Errorf("uploaded part = %+v, error = %v", result, err)
	}
}
