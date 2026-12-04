package minio

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestMultipartListCancellationStopsFurtherPages(t *testing.T) {
	started := make(chan struct{})
	client := newTestStatClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("key-marker") == "" {
			io.WriteString(w, "<ListMultipartUploadsResult><IsTruncated>true</IsTruncated>"+
				"<Upload><Key>archive/report</Key><UploadId>one</UploadId></Upload>"+
				"<NextKeyMarker>archive/report</NextKeyMarker></ListMultipartUploadsResult>")
			return
		}
		close(started)
		<-r.Context().Done()
	})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	items := client.ListIncompleteUploads(ctx, settingsBucket, "archive/", true)
	item := <-items
	if item.Err != nil || item.Key != "archive/report" {
		t.Errorf("first upload = %+v", item)
	}
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("second page request did not start")
	}
	cancel()
	for got := range items {
		if got.Key != "" || !errors.Is(got.Err, context.Canceled) {
			t.Errorf("result after cancellation = %+v", got)
		}
	}
}

func TestMultipartListRejectsInvalidInputAndPreservesRemoteErrors(t *testing.T) {
	client := newTestStatClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("prefix") != "archive/" {
			t.Errorf("invalid listing reached transport: %s", r.URL)
		}
		w.WriteHeader(http.StatusForbidden)
		io.WriteString(w, "<Error><Code>AccessDenied</Code><Message>list denied</Message></Error>")
	})
	for _, tc := range []struct{ bucket, prefix, code string }{
		{"bad bucket", "archive/", ""},
		{settingsBucket, strings.Repeat("x", 1025), ""},
		{settingsBucket, "archive/", "AccessDenied"},
	} {
		var count int
		for item := range client.ListIncompleteUploads(t.Context(), tc.bucket, tc.prefix, true) {
			count++
			if item.Err == nil || tc.code != "" && ToErrorResponse(item.Err).Code != tc.code {
				t.Errorf("list error = %v, want %q", item.Err, tc.code)
			}
		}
		if count != 1 {
			t.Errorf("listing yielded %d values, want one error", count)
		}
	}
}

func TestCoreMultipartStartAndAbortPreserveUploadAndSourceVersion(t *testing.T) {
	const versionID = "e1f8b66c-79cd-45f7-9b6a-bd950ef19810"
	client := newTestStatClient(t, func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query()
		switch {
		case r.Method == http.MethodPost && query.Has("uploads"):
			if query.Get("versionId") != versionID {
				t.Errorf("source version = %q", query.Get("versionId"))
			}
			writeContractUploadID(w)
		case r.Method == http.MethodDelete && query.Get("uploadId") == contractUploadID:
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected multipart request = %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusBadRequest)
		}
	})
	core := Core{Client: client}
	opts := PutObjectOptions{Internal: AdvancedPutOptions{SourceVersionID: versionID}}
	id, err := core.NewMultipartUpload(t.Context(), settingsBucket, annotationObject, opts)
	if err != nil || id != contractUploadID {
		t.Fatalf("new multipart upload = %q, error = %v", id, err)
	}
	if err := core.AbortMultipartUpload(t.Context(), settingsBucket, annotationObject, id); err != nil {
		t.Fatal(err)
	}
	opts.Internal.SourceVersionID = "invalid"
	if upload, err := core.NewMultipartUpload(t.Context(), settingsBucket, annotationObject, opts); upload != "" || err == nil {
		t.Errorf("invalid source version = %q, error = %v", upload, err)
	}
}

func TestParallelReaderAtUploadSendsChecksumForEachPart(t *testing.T) {
	data := "abcdefghi"
	client := newTestStatClient(t, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		switch {
		case r.Method == http.MethodPost && q.Has("uploads"):
			writeContractUploadID(w)
		case r.Method == http.MethodPut && q.Get("uploadId") == contractUploadID:
			checkReaderAtUploadPart(t, w, r, data)
		case r.Method == http.MethodPost && q.Get("uploadId") == contractUploadID:
			if r.Header.Get(amzChecksumMode) != ChecksumCompositeMode.String() {
				t.Errorf("completion checksum mode = %q", r.Header.Get(amzChecksumMode))
			}
			fmt.Fprintf(w, "<CompleteMultipartUploadResult><Bucket>%s</Bucket><Key>%s</Key><ETag>final</ETag></CompleteMultipartUploadResult>",
				settingsBucket, annotationObject)
		default:
			t.Errorf("unexpected upload request = %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusBadRequest)
		}
	})
	client.trailingHeaderSupport = true
	client.limits = UploadLimits{MinPartSize: 1, MaxPartSize: 8, MaxPartsCount: 8}
	result, err := client.PutObject(t.Context(), settingsBucket, annotationObject, strings.NewReader(data), int64(len(data)),
		PutObjectOptions{PartSize: 5, NumThreads: 2, Checksum: ChecksumCRC32C, DisableContentSha256: true})
	if err != nil || result.ETag != "final" || result.Size != int64(len(data)) {
		t.Errorf("reader-at multipart upload = %+v, error = %v", result, err)
	}
}

func checkReaderAtUploadPart(t *testing.T, w http.ResponseWriter, r *http.Request, data string) {
	t.Helper()
	part := r.URL.Query().Get("partNumber")
	chunk := ""
	switch part {
	case "1":
		chunk = data[:5]
	case "2":
		chunk = data[5:]
	default:
		t.Errorf("unexpected part number = %q", part)
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	checksum := testCRC32CBase64([]byte(chunk))
	body, err := io.ReadAll(r.Body)
	if err != nil || !strings.Contains(string(body), chunk) || !strings.Contains(string(body), "x-amz-checksum-crc32c:"+checksum) {
		t.Errorf("part %s payload = %q, error = %v", part, body, err)
	}
	w.Header().Set(ChecksumCRC32C.Key(), checksum)
	w.Header().Set("ETag", "part-"+part)
}
