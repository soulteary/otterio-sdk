package minio

import (
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/soulteary/otterio-sdk/v7/pkg/credentials"
)

const contractUploadID = "attempt+one/two"

func multipartUploadClient(t *testing.T, v2 bool, limits UploadLimits, handler http.HandlerFunc) *Client {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	creds := credentials.NewStaticV4("test-access", "test-secret", "")
	if v2 {
		creds = credentials.NewStaticV2("test-access", "test-secret", "")
	}
	client, err := New(server.Listener.Addr().String(), &Options{Creds: creds, Region: "us-east-1", UploadLimits: &limits})
	if err != nil {
		t.Fatal(err)
	}
	if v2 {
		client.overrideSignerType = credentials.SignatureV2
	}
	return client
}

func writeContractUploadID(w io.Writer) {
	fmt.Fprintf(w, "<InitiateMultipartUploadResult><UploadId>%s</UploadId></InitiateMultipartUploadResult>", contractUploadID)
}

type multipartUploadFixture struct {
	parts              []string
	sendMD5            bool
	calls              atomic.Int32
	partCalls          [2]atomic.Int32
	wantPartChecksum   ChecksumType
	wantFullObjectMode bool
}

func (fixture *multipartUploadFixture) handle(t *testing.T, w http.ResponseWriter, r *http.Request) {
	t.Helper()
	fixture.calls.Add(1)
	query := r.URL.Query()
	if r.URL.Path != "/"+settingsBucket+"/"+annotationObject {
		t.Errorf("upload path = %s", r.URL.Path)
	}
	switch {
	case r.Method == http.MethodPost && query.Has("uploads"):
		if r.Header.Get("If-None-Match") != "" {
			t.Errorf("destination condition sent at initiation: %v", r.Header)
		}
		writeContractUploadID(w)
	case r.Method == http.MethodPut && query.Get("uploadId") == contractUploadID:
		fixture.receivePart(t, w, r)
	case r.Method == http.MethodPost && query.Get("uploadId") == contractUploadID:
		fixture.complete(t, w, r)
	default:
		t.Errorf("unexpected upload request = %s %s", r.Method, r.URL)
		w.WriteHeader(http.StatusBadRequest)
	}
}

func (fixture *multipartUploadFixture) receivePart(t *testing.T, w http.ResponseWriter, r *http.Request) {
	t.Helper()
	part, err := strconv.Atoi(r.URL.Query().Get("partNumber"))
	if err != nil || part < 1 || part > len(fixture.parts) {
		t.Errorf("part number = %d, error = %v", part, err)
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	fixture.partCalls[part-1].Add(1)
	expected := fixture.parts[part-1]
	body, err := io.ReadAll(r.Body)
	if err != nil || string(body) != expected || r.ContentLength != int64(len(expected)) {
		t.Errorf("part %d = %q (size %d), %v; want %q", part, body, r.ContentLength, err, expected)
	}
	if fixture.sendMD5 && r.Header.Get("Content-MD5") != sumMD5Base64([]byte(expected)) {
		t.Errorf("part %d Content-MD5 = %q", part, r.Header.Get("Content-MD5"))
	}
	if fixture.wantPartChecksum.IsSet() {
		checksum := fixture.wantPartChecksum.EncodeToString([]byte(expected))
		if got := r.Header.Get(fixture.wantPartChecksum.Key()); got != checksum {
			t.Errorf("part %d checksum = %q, want %q", part, got, checksum)
		}
		w.Header().Set(fixture.wantPartChecksum.Key(), checksum)
	}
	w.Header().Set("ETag", fmt.Sprintf("%q", fmt.Sprintf("part-%d", part)))
}

func (fixture *multipartUploadFixture) complete(t *testing.T, w http.ResponseWriter, r *http.Request) {
	t.Helper()
	var completed completeMultipartUpload
	if err := xml.NewDecoder(r.Body).Decode(&completed); err != nil {
		t.Errorf("completion XML: %v", err)
	}
	if len(completed.Parts) != len(fixture.parts) {
		t.Errorf("completed parts = %+v, want %d parts", completed.Parts, len(fixture.parts))
	}
	for i, part := range completed.Parts {
		if part.PartNumber != i+1 || part.ETag != fmt.Sprintf("part-%d", i+1) {
			t.Errorf("completion part %d: %+v", i+1, part)
		}
	}
	if r.Header.Get("If-None-Match") != "*" {
		t.Errorf("complete condition = %q, want *", r.Header.Get("If-None-Match"))
	}
	if fixture.wantFullObjectMode && r.Header.Get(amzChecksumMode) != ChecksumFullObjectMode.String() {
		t.Errorf("complete checksum mode = %q", r.Header.Get(amzChecksumMode))
	}
	w.Header().Set(amzVersionID, "stored-version")
	fmt.Fprintf(w, "<CompleteMultipartUploadResult><Bucket>%s</Bucket><Key>%s</Key><ETag>\"final-etag\"</ETag></CompleteMultipartUploadResult>",
		settingsBucket, annotationObject)
}

func TestPutObjectMultipartReaderModes(t *testing.T) {
	const contents = "abcdefghi"
	for _, tc := range []struct {
		name       string
		legacy     bool
		unknown    bool
		readerAt   bool
		concurrent bool
		sendMD5    bool
		checksum   ChecksumType
		fullObject bool
	}{
		{name: "version 2 buffered", legacy: true, sendMD5: true},
		{name: "known length reader", sendMD5: true, checksum: ChecksumCRC32C},
		{name: "known length reader at", readerAt: true},
		{name: "unknown length reader", unknown: true, checksum: ChecksumCRC32C},
		{name: "concurrent reader", concurrent: true, sendMD5: true, checksum: ChecksumFullObjectCRC32C, fullObject: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := multipartUploadFixture{
				parts: []string{contents[:5], contents[5:]}, sendMD5: tc.sendMD5,
				wantPartChecksum: tc.checksum, wantFullObjectMode: tc.fullObject,
			}
			limits := UploadLimits{MinPartSize: 1, MaxPartSize: 10, MaxPartsCount: 3}
			client := multipartUploadClient(t, tc.legacy, limits, func(w http.ResponseWriter, r *http.Request) {
				fixture.handle(t, w, r)
			})
			var reader io.Reader = strings.NewReader(contents)
			if !tc.readerAt {
				reader = io.LimitReader(reader, int64(len(contents)))
			}
			size := int64(len(contents))
			if tc.unknown {
				size = -1
			}
			opts := PutObjectOptions{
				PartSize: 5, DisableContentSha256: true, SendContentMd5: tc.sendMD5,
				AutoChecksum: tc.checksum, ConcurrentStreamParts: tc.concurrent, NumThreads: 2,
			}
			opts.SetMatchETagExcept("*")
			result, err := client.PutObject(t.Context(), settingsBucket, annotationObject, reader, size, opts)
			if err != nil {
				t.Fatal(err)
			}
			if result.Size != int64(len(contents)) || result.ETag != "final-etag" || result.VersionID != "stored-version" ||
				result.Bucket != settingsBucket || result.Key != annotationObject {
				t.Errorf("upload result = %+v", result)
			}
			for i := range fixture.partCalls {
				count := &fixture.partCalls[i]
				if count.Load() != 1 {
					t.Errorf("part %d uploaded %d times", i+1, count.Load())
				}
			}
			if got := fixture.calls.Load(); got != 4 {
				t.Errorf("request count = %d, want 4", got)
			}
		})
	}
}

type failedUploadReader struct{ err error }

func (r failedUploadReader) Read([]byte) (int, error) {
	return 0, r.err
}

func TestMultipartUploadAbortsAfterSourceOrCompletionError(t *testing.T) {
	sourceErr := errors.New("upload input stopped")
	for _, tc := range []struct {
		name      string
		reader    io.Reader
		wantError error
		wantCode  string
	}{
		{"source error", failedUploadReader{sourceErr}, sourceErr, ""},
		{"completion error in successful HTTP response", strings.NewReader("abcdef"), nil, "InvalidPart"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var aborts atomic.Int32
			client := multipartUploadClient(t, true, UploadLimits{MinPartSize: 1}, func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodPost && r.URL.Query().Has("uploads"):
					writeContractUploadID(w)
				case r.Method == http.MethodPut && r.URL.Query().Get("uploadId") == contractUploadID:
					w.Header().Set("ETag", "uploaded")
				case r.Method == http.MethodPost && r.URL.Query().Get("uploadId") == contractUploadID:
					io.WriteString(w, "<Error><Code>InvalidPart</Code><Message>part rejected</Message></Error>")
				case r.Method == http.MethodDelete && r.URL.Query().Get("uploadId") == contractUploadID:
					aborts.Add(1)
					w.WriteHeader(http.StatusNoContent)
				default:
					t.Errorf("unexpected upload request = %s %s", r.Method, r.URL)
					w.WriteHeader(http.StatusBadRequest)
				}
			})
			_, err := client.PutObject(t.Context(), settingsBucket, annotationObject, tc.reader, 6, PutObjectOptions{PartSize: 4})
			if tc.wantError != nil && !errors.Is(err, tc.wantError) || tc.wantCode != "" && ToErrorResponse(err).Code != tc.wantCode {
				t.Errorf("upload error = %v, want %v %s", err, tc.wantError, tc.wantCode)
			}
			if got := aborts.Load(); got != 1 {
				t.Errorf("abort count = %d, want 1", got)
			}
		})
	}
}

func TestVersion2MultipartFallsBackWithinSinglePutLimit(t *testing.T) {
	const contents = "abcdef"
	for _, tc := range []struct {
		name  string
		limit int64
	}{
		{"allowed", 6},
		{"too large", 5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var puts atomic.Int32
			client := multipartUploadClient(t, true, UploadLimits{MinPartSize: 1, MaxSinglePutObjectSize: tc.limit}, func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodPost && r.URL.Query().Has("uploads"):
					w.WriteHeader(http.StatusForbidden)
					io.WriteString(w, "<Error><Code>AccessDenied</Code><Message>Access Denied</Message></Error>")
				case r.Method == http.MethodPut && r.URL.RawQuery == "":
					puts.Add(1)
					body, err := io.ReadAll(r.Body)
					if err != nil || string(body) != contents {
						t.Errorf("fallback body = %q, %v", body, err)
					}
					w.Header().Set("ETag", "fallback-etag")
				default:
					t.Errorf("unexpected fallback request = %s %s", r.Method, r.URL)
					w.WriteHeader(http.StatusBadRequest)
				}
			})
			result, err := client.PutObject(t.Context(), settingsBucket, annotationObject, strings.NewReader(contents),
				int64(len(contents)), PutObjectOptions{PartSize: 4})
			if tc.limit < int64(len(contents)) {
				if ToErrorResponse(err).Code != "EntityTooLarge" || puts.Load() != 0 {
					t.Fatalf("size limit error = %v, single PUTs = %d", err, puts.Load())
				}
				return
			}
			if err != nil || puts.Load() != 1 || result.ETag != "fallback-etag" || result.Size != int64(len(contents)) {
				t.Fatalf("fallback result = %+v, %v; single PUTs = %d", result, err, puts.Load())
			}
		})
	}
}
