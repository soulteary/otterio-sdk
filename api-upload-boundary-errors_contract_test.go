package minio

import (
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestBufferedMultipartUploadCarriesFullObjectChecksum(t *testing.T) {
	fixture := multipartUploadFixture{
		parts: []string{"abcd", "ef"}, wantPartChecksum: ChecksumFullObjectCRC32C, wantFullObjectMode: true,
	}
	c := multipartUploadClient(t, false, UploadLimits{MinPartSize: 1}, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut {
			if got := r.Header.Get(amzChecksumMode); got != ChecksumFullObjectMode.String() {
				t.Errorf("checksum mode = %q, want FULL_OBJECT", got)
			}
		}
		fixture.handle(t, w, r)
	})
	opts := PutObjectOptions{PartSize: 4, DisableContentSha256: true, AutoChecksum: ChecksumFullObjectCRC32C}
	opts.SetMatchETagExcept("*")
	info, err := c.putObjectMultipartNoStream(t.Context(), settingsBucket, annotationObject, strings.NewReader("abcdef"), opts)
	if err != nil || info.Size != 6 || info.ETag != "final-etag" || fixture.calls.Load() != 4 {
		t.Fatalf("buffered upload = %+v, %v, %d requests", info, err, fixture.calls.Load())
	}
}

func TestReaderAtUploadAbortsWhenPartIsRejected(t *testing.T) {
	var aborted atomic.Bool
	c := multipartUploadClient(t, false, UploadLimits{MinPartSize: 1}, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Query().Has("uploads"):
			writeContractUploadID(w)
		case r.Method == http.MethodPut && r.URL.Query().Get("uploadId") == contractUploadID:
			w.WriteHeader(http.StatusAccepted)
			_, _ = io.WriteString(w, "<Error><Code>InvalidPart</Code><Message>part was not stored</Message></Error>")
		case r.Method == http.MethodDelete && r.URL.Query().Get("uploadId") == contractUploadID:
			aborted.Store(true)
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected upload request: %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusBadRequest)
		}
	})
	opts := PutObjectOptions{PartSize: 4, NumThreads: 1, DisableContentSha256: true}
	_, err := c.PutObject(t.Context(), settingsBucket, annotationObject, strings.NewReader("abcdef"), 6, opts)
	if errorResponse := ToErrorResponse(err); errorResponse.Code != "InvalidPart" || errorResponse.StatusCode != http.StatusAccepted {
		t.Fatalf("ReaderAt upload error = %+v (%v)", errorResponse, err)
	}
	if !aborted.Load() {
		t.Fatal("ReaderAt upload did not abort after the rejected part")
	}
}

func TestUploadPreservesRequestedSourceVersionAndChecksum(t *testing.T) {
	const version = "a89c19e5-fa47-4d73-a4d2-53e3b71bdd6c"
	const body = "abcdef"
	c := newTestStatClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut || r.URL.Query().Get("versionId") != version {
			t.Errorf("source version request = %s %s", r.Method, r.URL)
		}
		if got, want := r.Header.Get(ChecksumCRC32C.Key()), ChecksumCRC32C.EncodeToString([]byte(body)); got != want {
			t.Errorf("explicit checksum = %q, want %q", got, want)
		}
		if r.Header.Get("Trailer") != "" || len(r.Trailer) != 0 {
			t.Errorf("user checksum must not be replaced with a computed trailer: %v", r.Trailer)
		}
		w.Header().Set(amzVersionID, version)
	})
	c.trailingHeaderSupport = true
	opts := PutObjectOptions{
		DisableContentSha256: true,
		Internal:             AdvancedPutOptions{SourceVersionID: version},
		UserMetadata:         map[string]string{ChecksumCRC32C.Key(): ChecksumCRC32C.EncodeToString([]byte(body))},
	}
	info, err := c.PutObject(t.Context(), settingsBucket, annotationObject, strings.NewReader(body), int64(len(body)), opts)
	if err != nil || info.VersionID != version {
		t.Fatalf("versioned upload = %+v, %v", info, err)
	}
	opts.Internal.SourceVersionID = "invalid-uuid"
	if _, err := c.PutObject(t.Context(), settingsBucket, annotationObject, strings.NewReader(body), int64(len(body)), opts); ToErrorResponse(err).Code != InvalidArgument {
		t.Fatalf("invalid source version = %v, want InvalidArgument", err)
	}
}

func TestSnowballReportsTemporaryArchiveCreationFailure(t *testing.T) {
	unusable := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(unusable, []byte{}, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", unusable)
	t.Setenv("TMP", unusable)
	t.Setenv("TEMP", unusable)
	c, err := New("localhost:9000", &Options{Region: "us-east-1"})
	if err != nil {
		t.Fatal(err)
	}
	var pathError *os.PathError
	objects := make(chan SnowballObject)
	close(objects)
	if err := c.PutObjectsSnowball(t.Context(), settingsBucket, SnowballOptions{}, objects); !errors.As(err, &pathError) {
		t.Fatalf("temporary archive creation failure = %v, want path error", err)
	}
}
