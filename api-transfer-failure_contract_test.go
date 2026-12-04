package minio

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
)

func TestCorePutPartRejectsInvalidPartBeforeRequest(t *testing.T) {
	core := Core{Client: newTestStatClient(t, func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("invalid part sent %s %s", r.Method, r.URL)
		w.WriteHeader(http.StatusBadRequest)
	})}
	core.limits = UploadLimits{MinPartSize: 1, MaxPartSize: 5, MaxPartsCount: 2}
	for _, tc := range []struct {
		name, bucket, object, id string
		part                     int
		size                     int64
	}{
		{"invalid bucket", "bad bucket", annotationObject, "id", 1, 5},
		{"empty object", settingsBucket, "", "id", 1, 5},
		{"missing upload ID", settingsBucket, annotationObject, "", 1, 5},
		{"missing part number", settingsBucket, annotationObject, "id", 0, 5},
		{"negative size", settingsBucket, annotationObject, "id", 1, -1},
		{"size above limit", settingsBucket, annotationObject, "id", 1, 6},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := core.PutObjectPart(t.Context(), tc.bucket, tc.object, tc.id, tc.part,
				strings.NewReader("bytes"), tc.size, PutObjectPartOptions{})
			if err == nil {
				t.Error("invalid part accepted")
			}
		})
	}
}

func TestPutObjectDoesNotCompleteAfterSourceOrPartFailure(t *testing.T) {
	sentinel := errors.New("source stopped")
	for _, tc := range []struct {
		name    string
		size    int64
		reader  io.Reader
		options PutObjectOptions
		code    string
		abort   bool
	}{
		{
			name: "known length loses source", size: 8, reader: failedUploadReader{sentinel},
			options: PutObjectOptions{PartSize: 4}, abort: true,
		},
		{
			name: "unknown length loses source", size: -1, reader: failedUploadReader{sentinel},
			options: PutObjectOptions{PartSize: 4}, abort: true,
		},
		{
			name: "parallel upload loses source", size: -1, reader: failedUploadReader{sentinel},
			options: PutObjectOptions{PartSize: 4, NumThreads: 2, ConcurrentStreamParts: true}, abort: true,
		},
		{
			name: "first upload part is denied", size: -1, reader: io.LimitReader(strings.NewReader("full-part"), 4),
			options: PutObjectOptions{PartSize: 4, NumThreads: 2, ConcurrentStreamParts: true, DisableContentSha256: true},
			code:    "AccessDenied", abort: true,
		},
		{
			name: "single PUT exceeds assigned limit", size: 10, reader: failedUploadReader{sentinel},
			options: PutObjectOptions{DisableMultipart: true}, code: "EntityTooLarge",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var aborts atomic.Int32
			client := newTestStatClient(t, func(w http.ResponseWriter, r *http.Request) {
				callFailedTransferStub(t, w, r, &aborts)
			})
			client.limits = UploadLimits{MinPartSize: 1, MaxPartSize: 8, MaxPartsCount: 3, MaxSinglePutObjectSize: 9}
			_, err := client.PutObject(t.Context(), settingsBucket, annotationObject, tc.reader, tc.size, tc.options)
			if tc.code == "" {
				if !errors.Is(err, sentinel) {
					t.Errorf("input source error = %v, want %v", err, sentinel)
				}
			} else if ToErrorResponse(err).Code != tc.code {
				t.Errorf("upload error = %v, want %s", err, tc.code)
			}
			if calls := aborts.Load(); calls > 1 || (calls != 0) != tc.abort {
				t.Errorf("abort count = %d, want abort %t", calls, tc.abort)
			}
		})
	}
}

func callFailedTransferStub(t *testing.T, w http.ResponseWriter, r *http.Request, aborts *atomic.Int32) {
	t.Helper()
	switch {
	case r.Method == http.MethodPost && r.URL.Query().Has("uploads"):
		writeContractUploadID(w)
	case r.Method == http.MethodPut && r.URL.Query().Get("uploadId") == contractUploadID:
		w.WriteHeader(http.StatusForbidden)
		io.WriteString(w, "<Error><Code>AccessDenied</Code><Message>part writes denied</Message></Error>")
	case r.Method == http.MethodDelete && r.URL.Query().Get("uploadId") == contractUploadID:
		aborts.Add(1)
		w.WriteHeader(http.StatusNoContent)
	default:
		t.Errorf("unexpected request after failed transfer: %s %s", r.Method, r.URL)
		w.WriteHeader(http.StatusBadRequest)
	}
}

type unrewindableUpload struct{ err error }

func (r unrewindableUpload) Read([]byte) (int, error)       { return 0, r.err }
func (r unrewindableUpload) Seek(int64, int) (int64, error) { return 0, r.err }

func TestPutObjectCannotRetryOrSendUnrewindableRequestBody(t *testing.T) {
	client := newTestStatClient(t, func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected request after failed seek: %s %s", r.Method, r.URL)
		w.WriteHeader(http.StatusBadRequest)
	})
	sentinel := errors.New("cannot seek upload body")
	_, err := client.PutObject(t.Context(), settingsBucket, annotationObject, unrewindableUpload{err: sentinel},
		6, PutObjectOptions{DisableContentSha256: true})
	if !errors.Is(err, sentinel) {
		t.Errorf("seek error = %v", err)
	}
}

func TestAppendStopsAfterLaterChunkIsRejected(t *testing.T) {
	var calls atomic.Int32
	client := newTestStatClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead {
			writeAppendHeadFixture(w, "")
			return
		}
		const offsetHeader = "X-Amz-Write-Offset-Bytes"
		switch calls.Add(1) {
		case 1:
			if r.Method != http.MethodPut || r.Header.Get(offsetHeader) != "9" {
				t.Errorf("first append request = %s at %s", r.Method, r.Header.Get(offsetHeader))
			}
			if body, err := io.ReadAll(r.Body); err != nil || string(body) != "abcd" {
				t.Errorf("first chunk = %q, error = %v", body, err)
			}
			w.Header().Set("X-Amz-Object-Size", "13")
		case 2:
			if r.Method != http.MethodPut || r.Header.Get(offsetHeader) != "13" {
				t.Errorf("second append request = %s at %s", r.Method, r.Header.Get(offsetHeader))
			}
			w.WriteHeader(http.StatusForbidden)
			io.WriteString(w, "<Error><Code>AccessDenied</Code><Message>second part rejected</Message></Error>")
		default:
			t.Error("request sent after server denied append")
			w.WriteHeader(http.StatusBadRequest)
		}
	})
	client.trailingHeaderSupport = true
	client.limits = UploadLimits{MinPartSize: 1, MaxPartSize: 8, MaxPartsCount: 3}
	_, err := client.AppendObject(t.Context(), settingsBucket, annotationObject, strings.NewReader("abcdefgh"), 8,
		AppendObjectOptions{ChunkSize: 4, DisableContentSha256: true})
	if ToErrorResponse(err).Code != "AccessDenied" || calls.Load() != 2 {
		t.Errorf("append error = %v; PUT requests = %d", err, calls.Load())
	}
}
