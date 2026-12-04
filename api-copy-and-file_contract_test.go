package minio

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const (
	copySourceBucket  = "source-bucket"
	copySourceKey     = "archive/source file.txt"
	copySourceVersion = "original-source"
	copyDestVersion   = "91bde349-9b80-4f04-8140-5621ae28b9a6"
)

func TestCoreCopySendsReplicationMetadataAndSourceVersion(t *testing.T) {
	modified := time.Date(2025, time.July, 18, 8, 9, 10, 11, time.UTC)
	core := Core{Client: newTestStatClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut || r.URL.Path != "/"+settingsBucket+"/"+annotationObject ||
			r.URL.Query().Get("versionId") != copyDestVersion {
			t.Errorf("copy request = %s %s", r.Method, r.URL)
		}
		for key, want := range map[string]string{
			"X-Amz-Copy-Source":                            copySourceBucket + "/archive/source%20file.txt?versionId=" + copySourceVersion,
			"X-Amz-Meta-Team":                              "storage",
			amzBucketReplicationStatus:                     "REPLICA",
			amzTaggingHeader:                               "team=storage",
			minIOBucketSourceMTime:                         modified.Format(time.RFC3339Nano),
			minIOBucketSourceETag:                          "source-etag",
			minIOBucketReplicationRequest:                  "true",
			minIOBucketReplicationCheck:                    "true",
			minIOBucketReplicationObjectLegalHoldTimestamp: modified.Format(time.RFC3339Nano),
			minIOBucketReplicationObjectRetentionTimestamp: modified.Format(time.RFC3339Nano),
			minIOBucketReplicationTaggingTimestamp:         modified.Format(time.RFC3339Nano),
		} {
			if got := r.Header.Get(key); got != want {
				t.Errorf("%s = %q, want %q", key, got, want)
			}
		}
		fmt.Fprintf(w, "<CopyObjectResult><LastModified>%s</LastModified><ETag>\"copied-etag\"</ETag></CopyObjectResult>", modified.Format(time.RFC3339Nano))
	})}
	opts := PutObjectOptions{
		UserTags: map[string]string{"team": "storage"},
		Internal: AdvancedPutOptions{
			SourceVersionID: copyDestVersion, SourceETag: "source-etag", SourceMTime: modified,
			ReplicationStatus: "REPLICA", ReplicationRequest: true, ReplicationValidityCheck: true,
			LegalholdTimestamp: modified, RetentionTimestamp: modified, TaggingTimestamp: modified,
		},
	}
	info, err := core.CopyObject(t.Context(), copySourceBucket, copySourceKey, settingsBucket, annotationObject,
		map[string]string{"x-amz-meta-team": "storage"}, CopySrcOptions{VersionID: copySourceVersion}, opts)
	if err != nil || info.Key != annotationObject || info.ETag != "copied-etag" || !info.LastModified.Equal(modified) {
		t.Fatalf("copied object = %+v, error = %v", info, err)
	}
}

func TestCoreCopyPreservesFailureDetails(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		status     int
		code       string
	}{
		{"source missing", "<Error><Code>NoSuchKey</Code></Error>", http.StatusNotFound, "NoSuchKey"},
		{"malformed result", "<CopyObjectResult>", http.StatusOK, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			core := Core{Client: newTestStatClient(t, func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
				io.WriteString(w, tc.body)
			})}
			_, err := core.CopyObject(t.Context(), copySourceBucket, copySourceKey, settingsBucket,
				annotationObject, nil, CopySrcOptions{}, PutObjectOptions{})
			if err == nil || tc.code != "" && ToErrorResponse(err).Code != tc.code {
				t.Fatalf("copy error = %v, want %q", err, tc.code)
			}
		})
	}
}

func TestCoreCopyPartUsesRangeAndReturnsServerChecksums(t *testing.T) {
	const id = "copy/one+two"
	core := Core{Client: newTestStatClient(t, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.Method != http.MethodPut || q.Get("uploadId") != id || q.Get("partNumber") != "3" ||
			r.URL.Path != "/"+settingsBucket+"/"+annotationObject {
			t.Errorf("copy-part request = %s %s", r.Method, r.URL)
		}
		if got := r.Header.Get("X-Amz-Copy-Source-Range"); got != "bytes=2-6" {
			t.Errorf("copy range = %q", got)
		}
		if got := r.Header.Get("X-Amz-Copy-Source"); got != copySourceBucket+"/archive/source%20file.txt" {
			t.Errorf("copy source = %q", got)
		}
		io.WriteString(w, "<CopyPartResult><ETag>copied-part</ETag><ChecksumCRC32>crc32</ChecksumCRC32>"+
			"<ChecksumCRC32C>crc32c</ChecksumCRC32C><ChecksumSHA1>sha1</ChecksumSHA1>"+
			"<ChecksumSHA256>sha256</ChecksumSHA256><ChecksumCRC64NVME>crc64</ChecksumCRC64NVME></CopyPartResult>")
	})}
	part, err := core.CopyObjectPart(t.Context(), copySourceBucket, copySourceKey, settingsBucket,
		annotationObject, id, 3, 2, 5, nil)
	if err != nil || part.ETag != "copied-part" || part.PartNumber != 3 {
		t.Fatalf("copy part = %+v, error = %v", part, err)
	}
	for algorithm, want := range map[ChecksumType]string{
		ChecksumCRC32: "crc32", ChecksumCRC32C: "crc32c", ChecksumSHA1: "sha1", ChecksumSHA256: "sha256",
		ChecksumCRC64NVME: "crc64", ChecksumNone: "",
	} {
		if got := part.Checksum(algorithm); got != want {
			t.Errorf("%s = %q, want %q", algorithm, got, want)
		}
	}
	if _, err := core.CopyObjectPart(t.Context(), copySourceBucket, copySourceKey, settingsBucket,
		annotationObject, id, 3, -1, 5, nil); ToErrorResponse(err).Code != "InvalidArgument" {
		t.Errorf("negative copy offset returned %v", err)
	}
}

func TestFPutObjectUsesFileContentsAndContentType(t *testing.T) {
	const contents = "file contents"
	for _, tc := range []struct {
		name, extension, supplied, mediaType string
	}{
		{"file extension", ".html", "", "text/html"},
		{"unknown extension", ".unknown-test-extension", "", "application/octet-stream"},
		{"explicit type", ".html", "application/json", "application/json"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			filename := filepath.Join(t.TempDir(), "archive"+tc.extension)
			if err := os.WriteFile(filename, []byte(contents), 0o600); err != nil {
				t.Fatal(err)
			}
			client := newTestStatClient(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPut || r.URL.Path != "/"+settingsBucket+"/"+annotationObject {
					t.Errorf("file request = %s %s", r.Method, r.URL)
				}
				mediaType, _, _ := strings.Cut(r.Header.Get("Content-Type"), ";")
				if mediaType != tc.mediaType {
					t.Errorf("Content-Type = %q, want %q", mediaType, tc.mediaType)
				}
				body, err := io.ReadAll(r.Body)
				if err != nil || string(body) != contents {
					t.Errorf("file payload = %q, error = %v", body, err)
				}
				w.Header().Set("ETag", "file-etag")
			})
			result, err := client.FPutObject(t.Context(), settingsBucket, annotationObject, filename,
				PutObjectOptions{ContentType: tc.supplied, DisableContentSha256: true})
			if err != nil || result.Size != int64(len(contents)) || result.ETag != "file-etag" {
				t.Fatalf("file upload = %+v, error = %v", result, err)
			}
		})
	}
}

func TestFGetObjectCleansUpFailedDownloadAndPreservesExistingFile(t *testing.T) {
	directory := t.TempDir()
	target := filepath.Join(directory, "object")
	if err := os.WriteFile(target, []byte("existing"), 0o600); err != nil {
		t.Fatal(err)
	}
	client := newTestStatClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "6")
		w.Header().Set("ETag", "failed-download")
		w.Header().Set("Last-Modified", "Fri, 18 Jul 2025 08:09:10 GMT")
		if r.Method == http.MethodGet {
			io.WriteString(w, "abc")
		}
	})
	if err := client.FGetObject(t.Context(), settingsBucket, annotationObject, target, GetObjectOptions{}); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("short download error = %v", err)
	}
	got, err := os.ReadFile(target)
	if err != nil || string(got) != "existing" {
		t.Errorf("destination after failed download = %q, error = %v", got, err)
	}
	files, err := os.ReadDir(directory)
	if err != nil || len(files) != 1 {
		t.Errorf("directory after failed download = %v, error = %v", files, err)
	}
}

func TestFileAPIsRejectInvalidLocalTargets(t *testing.T) {
	client := newTestStatClient(t, func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("invalid target sent %s %s", r.Method, r.URL)
		w.WriteHeader(http.StatusBadRequest)
	})
	dir := t.TempDir()
	if err := client.FGetObject(t.Context(), settingsBucket, annotationObject, dir, GetObjectOptions{}); err == nil {
		t.Error("download accepted a directory destination")
	}
	_, err := client.FPutObject(t.Context(), settingsBucket, annotationObject, filepath.Join(dir, "absent"), PutObjectOptions{})
	if !errors.Is(err, os.ErrNotExist) {
		t.Errorf("missing upload file returned %v", err)
	}
}
