package minio

import (
	"archive/tar"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/klauspost/compress/s2"
	"github.com/soulteary/otterio-sdk/v7/pkg/encrypt"
)

func TestSnowballArchiveUpload(t *testing.T) {
	for _, tc := range []struct {
		name               string
		memory, compressed bool
	}{
		{"buffer", true, false},
		{"file", false, false},
		{"compressed file", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := newTestStatClient(t, func(w http.ResponseWriter, r *http.Request) {
				checkSnowballArchive(t, r, tc.compressed)
				w.Header().Set("ETag", `"archive"`)
			})
			closed := false
			objects := make(chan SnowballObject, 1)
			objects <- SnowballObject{
				Key: "/prefix/object.txt", Size: 5, Content: strings.NewReader("hello"),
				VersionID: "original-version", Close: func() { closed = true },
				ModTime: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
				Headers: http.Header{"X-Amz-Meta-Color": {"green", "blue"}},
			}
			close(objects)
			err := client.PutObjectsSnowball(t.Context(), settingsBucket, SnowballOptions{
				InMemory: tc.memory, Compress: tc.compressed, Opts: PutObjectOptions{DisableContentSha256: true},
			}, objects)
			if err != nil || !closed {
				t.Fatalf("Snowball upload = %v, close callback called = %t", err, closed)
			}
		})
	}
}

func checkSnowballArchive(t *testing.T, req *http.Request, compressed bool) {
	t.Helper()
	if req.Method != http.MethodPut || !strings.HasPrefix(req.URL.Path, "/"+settingsBucket+"/snowball-upload-") ||
		!strings.HasSuffix(req.URL.Path, ".tar") || req.Header.Get("X-Amz-Meta-Snowball-Auto-Extract") != "true" {
		t.Errorf("Snowball request = %s %s, headers = %v", req.Method, req.URL, req.Header)
	}
	var body io.Reader = req.Body
	if compressed {
		body = s2.NewReader(body)
	}
	archive := tar.NewReader(body)
	h, err := archive.Next()
	if err != nil {
		t.Errorf("read archive header: %v", err)
		return
	}
	if h.Name != "prefix/object.txt" || h.Size != 5 || !h.ModTime.Equal(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)) {
		t.Errorf("archive header = %+v", h)
	}
	if h.PAXRecords["minio.versionId"] != "original-version" ||
		h.PAXRecords["minio.metadata.X-Amz-Meta-Color"] != "green,blue" {
		t.Errorf("archive metadata = %v", h.PAXRecords)
	}
	if payload, err := io.ReadAll(archive); err != nil || string(payload) != "hello" {
		t.Errorf("archive payload = %q, %v", payload, err)
	}
	if _, err := archive.Next(); !errors.Is(err, io.EOF) {
		t.Errorf("archive end = %v, want EOF", err)
	}
}

type uploadSourceError struct{ err error }

func (r uploadSourceError) Read([]byte) (int, error) { return 0, r.err }

func TestSnowballSourceFailuresDoNotUploadPartialArchive(t *testing.T) {
	client := newTestStatClient(t, func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("incomplete archive reached server: %s %s", r.Method, r.URL)
		w.WriteHeader(http.StatusBadRequest)
	})
	sourceFailure := errors.New("source read failed")
	for _, tc := range []struct {
		name   string
		size   int64
		source io.Reader
		match  error
	}{
		{"unreadable source", 10, uploadSourceError{sourceFailure}, sourceFailure},
		{"short object", 10, strings.NewReader("short"), io.ErrUnexpectedEOF},
		{"excess object data", 1, strings.NewReader("long"), tar.ErrWriteTooLong},
		{"negative size", -1, strings.NewReader(""), nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			closed := false
			objects := make(chan SnowballObject, 1)
			objects <- SnowballObject{Key: "object", Size: tc.size, Content: tc.source, Close: func() { closed = true }}
			close(objects)
			err := client.PutObjectsSnowball(t.Context(), settingsBucket, SnowballOptions{InMemory: true}, objects)
			if err == nil || (tc.match != nil && !errors.Is(err, tc.match)) || !closed {
				t.Fatalf("upload = %v, closed = %t", err, closed)
			}
		})
	}
}

func TestSnowballUsesContextAndValidatesContentOptions(t *testing.T) {
	client := newTestStatClient(t, func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected upload: %s %s", r.Method, r.URL)
		w.WriteHeader(http.StatusBadRequest)
	})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := client.PutObjectsSnowball(ctx, settingsBucket, SnowballOptions{InMemory: true}, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled source = %v", err)
	}
	opts := SnowballOptions{Opts: PutObjectOptions{UserMetadata: map[string]string{"invalid key": "value"}}}
	if err := client.PutObjectsSnowball(t.Context(), settingsBucket, opts, nil); err == nil {
		t.Fatal("invalid metadata did not fail before waiting for objects")
	}
}

func TestFanOutUploadsOnePayloadAndReportsEachObject(t *testing.T) {
	client := newTestStatClient(t, func(w http.ResponseWriter, r *http.Request) {
		checkFanOutForm(t, r)
		io.WriteString(w, `{"key":"records/one","etag":"etag1","versionId":"v1"}`+"\n"+
			`{"key":"records/two","error":"bucket partition is unavailable"}`)
	})
	opts := PutObjectFanOutRequest{
		Entries: []PutObjectFanOutEntry{
			{Key: "records/one", UserTags: map[string]string{"project": "archive"}},
			{Key: "records/two", ContentType: "text/plain"},
		},
		Checksum: NewChecksum(ChecksumCRC32C, []byte("hello")), SSE: encrypt.NewSSE(),
	}
	got, err := client.PutObjectFanOut(t.Context(), settingsBucket, strings.NewReader("hello"), opts)
	if err != nil || len(got) != 2 {
		t.Fatalf("fan-out responses = %+v, %v", got, err)
	}
	if got[0].Key != "records/one" || got[0].ETag != "etag1" || got[0].VersionID != "v1" ||
		got[1].Key != "records/two" || got[1].Error != "bucket partition is unavailable" {
		t.Errorf("fan-out responses = %+v", got)
	}
}

func checkFanOutForm(t *testing.T, r *http.Request) {
	t.Helper()
	if r.Method != http.MethodPost || strings.TrimSuffix(r.URL.Path, "/") != "/"+settingsBucket {
		t.Errorf("fan-out request = %s %s", r.Method, r.URL)
	}
	if err := r.ParseMultipartForm(1 << 20); err != nil {
		t.Errorf("parse fan-out form: %v", err)
		return
	}
	defer r.MultipartForm.RemoveAll()
	var first, second PutObjectFanOutEntry
	dec := json.NewDecoder(strings.NewReader(r.FormValue("x-minio-fanout-list")))
	if err := dec.Decode(&first); err != nil {
		t.Errorf("first entry: %v", err)
	}
	if err := dec.Decode(&second); err != nil {
		t.Errorf("second entry: %v", err)
	}
	if first.Key != "records/one" || first.UserTags["project"] != "archive" ||
		second.Key != "records/two" || second.ContentType != "text/plain" {
		t.Errorf("fan-out entries = %+v, %+v", first, second)
	}
	checkFanOutPolicy(t, r)
	reader, header, err := r.FormFile("file")
	if err != nil {
		t.Errorf("read fan-out file: %v", err)
		return
	}
	defer reader.Close()
	if actual, err := io.ReadAll(reader); err != nil || string(actual) != "hello" || header.Filename != "fanout-content" {
		t.Errorf("uploaded file = %q, %v, filename %q", actual, err, header.Filename)
	}
}

func checkFanOutPolicy(t *testing.T, r *http.Request) {
	t.Helper()
	if r.FormValue(http.CanonicalHeaderKey("x-amz-server-side-encryption")) != "AES256" ||
		r.FormValue(ChecksumCRC32C.Key()) != NewChecksum(ChecksumCRC32C, []byte("hello")).Encoded() {
		t.Errorf("encryption or checksum is missing from the upload")
	}
	policy, err := base64.StdEncoding.DecodeString(r.FormValue("policy"))
	if err != nil || !json.Valid(policy) {
		t.Errorf("presigned policy = %q, %v", policy, err)
	}
	if r.FormValue("x-amz-signature") == "" {
		t.Error("signed policy has no signature")
	}
}

func TestFanOutValidatesEntriesAndDecodesServerErrors(t *testing.T) {
	for _, tc := range []struct {
		name      string
		entries   []PutObjectFanOutEntry
		status    int
		response  string
		wantError string
	}{
		{"empty list", nil, 0, "", "requests cannot be empty"},
		{"missing key", []PutObjectFanOutEntry{{ContentType: "text/plain"}}, 0, "", "Key is mandatory"},
		{"malformed result", []PutObjectFanOutEntry{{Key: "object"}}, 200, "not JSON", "invalid character"},
		{"request rejected", []PutObjectFanOutEntry{{Key: "object"}}, 403, "<Error><Code>AccessDenied</Code><Message>forbidden</Message></Error>", "forbidden"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := newTestStatClient(t, func(w http.ResponseWriter, r *http.Request) {
				if tc.status == 0 {
					t.Errorf("invalid entries reached the server: %s", r.URL)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				_, _ = io.Copy(io.Discard, r.Body)
				w.WriteHeader(tc.status)
				io.WriteString(w, tc.response)
			})
			got, err := client.PutObjectFanOut(t.Context(), settingsBucket, strings.NewReader("hello"),
				PutObjectFanOutRequest{Entries: tc.entries})
			if err == nil || !strings.Contains(err.Error(), tc.wantError) || got != nil {
				t.Errorf("fan-out responses = %+v, %v; want %q", got, err, tc.wantError)
			}
		})
	}
}
