package minio

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/soulteary/otterio-sdk/v7/pkg/encrypt"
)

func TestCopyObjectSendsSourceConditionsAndDestinationOptions(t *testing.T) {
	date := time.Date(2025, time.July, 18, 8, 9, 10, 0, time.UTC)
	source, err := encrypt.NewSSEC(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	progress := strings.NewReader("copied bytes")
	client := newTestStatClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut || r.URL.Path != "/"+settingsBucket+"/"+annotationObject {
			t.Errorf("copy request = %s %s", r.Method, r.URL)
		}
		for name, want := range map[string]string{
			"X-Amz-Copy-Source":                     "source-bucket/dir/source%20file?versionId=source-v1",
			"X-Amz-Copy-Source-If-Match":            "source-etag",
			"X-Amz-Copy-Source-If-None-Match":       "older-etag",
			"X-Amz-Copy-Source-If-Modified-Since":   date.Format(http.TimeFormat),
			"X-Amz-Copy-Source-If-Unmodified-Since": date.Add(time.Hour).Format(http.TimeFormat),
			encrypt.SseCopyCustomerKey:              base64.StdEncoding.EncodeToString(make([]byte, 32)),
			encrypt.SseGenericHeader:                "AES256",
			"X-Amz-Metadata-Directive":              "REPLACE", "X-Amz-Meta-Team": "storage",
			amzTaggingHeaderDirective: "REPLACE", amzTaggingHeader: "folder=archive",
			amzLockMode: "GOVERNANCE", amzLockRetainUntil: date.Format(time.RFC3339), amzLegalHoldHeader: "ON",
			"X-Amz-Annotation-Directive": "EXCLUDE", amzChecksumAlgo: "SHA256",
			"Content-Type": "image/png", "Content-Encoding": "gzip", "Content-Language": "en",
			"Content-Disposition": "attachment", "Cache-Control": "max-age=60", "Expires": date.Format(http.TimeFormat),
		} {
			if got := r.Header.Get(name); got != want {
				t.Errorf("%s = %q, want %q", name, got, want)
			}
		}
		w.Header().Set(amzVersionID, "new-version")
		io.WriteString(w, "<CopyObjectResult><ETag>\"new-etag\"</ETag><ChecksumSHA256>returned-sha256</ChecksumSHA256></CopyObjectResult>")
	})
	dst := CopyDestOptions{
		Bucket: settingsBucket, Object: annotationObject, Size: 6, Progress: progress,
		Encryption: encrypt.NewSSE(), ChecksumType: ChecksumSHA256, ReplaceMetadata: true,
		UserMetadata: map[string]string{"x-amz-meta-team": "storage"},
		ReplaceTags:  true, UserTags: map[string]string{"folder": "archive"},
		Mode: Governance, RetainUntilDate: date, LegalHold: LegalHoldEnabled, AnnotationDirective: ExcludeAnnotationsDirective,
		ContentType: "image/png", ContentEncoding: "gzip", ContentLanguage: "en", ContentDisposition: "attachment",
		CacheControl: "max-age=60", Expires: date,
	}
	src := CopySrcOptions{
		Bucket: "source-bucket", Object: "dir/source file", VersionID: "source-v1", Encryption: source,
		MatchETag: "source-etag", NoMatchETag: "older-etag", MatchModifiedSince: date, MatchUnmodifiedSince: date.Add(time.Hour),
	}
	info, err := client.CopyObject(t.Context(), dst, src)
	if err != nil || info.ETag != "new-etag" || info.VersionID != "new-version" || info.ChecksumSHA256 != "returned-sha256" ||
		progress.Len() != len("copied bytes")-6 {
		t.Fatalf("copy info = %+v, error = %v, progress remaining = %d", info, err, progress.Len())
	}
}

func TestComposeObjectUsesRequestedRangesAndChecksum(t *testing.T) {
	var parts atomic.Int32
	client := newTestStatClient(t, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		switch {
		case r.Method == http.MethodHead:
			w.Header().Set("Content-Length", "10")
			w.Header().Set("Last-Modified", "Fri, 18 Jul 2025 08:09:10 GMT")
			w.Header().Set("ETag", "source-etag")
		case r.Method == http.MethodPost && q.Has("uploads"):
			if r.Header.Get(amzChecksumAlgo) != "CRC32C" || r.Header.Get(amzChecksumMode) != "FULL_OBJECT" {
				t.Errorf("compose initiation checksum headers = %v", r.Header)
			}
			io.WriteString(w, "<InitiateMultipartUploadResult><UploadId>compose-run</UploadId></InitiateMultipartUploadResult>")
		case r.Method == http.MethodPut && q.Get("uploadId") == "compose-run":
			part := parts.Add(1)
			assertComposePart(t, r, part)
			fmt.Fprintf(w, "<CopyPartResult><ETag>part-%d</ETag></CopyPartResult>", part)
		case r.Method == http.MethodPost && q.Get("uploadId") == "compose-run":
			assertComposeCompletion(t, r)
			fmt.Fprintf(w, "<CompleteMultipartUploadResult><Bucket>%s</Bucket><Key>%s</Key><ETag>final</ETag></CompleteMultipartUploadResult>",
				settingsBucket, annotationObject)
		default:
			t.Errorf("unexpected compose request = %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusBadRequest)
		}
	})
	client.limits = UploadLimits{MinPartSize: 1, MaxPartSize: 10, MaxPartsCount: 10}
	progress := strings.NewReader("abcdefabcdef")
	info, err := client.ComposeObject(t.Context(), CopyDestOptions{
		Bucket: settingsBucket, Object: annotationObject, PartSize: 4, ChecksumType: ChecksumFullObjectCRC32C, Progress: progress,
	}, CopySrcOptions{Bucket: "source-bucket", Object: "first", MatchRange: true, Start: 1, End: 3},
		CopySrcOptions{Bucket: "source-bucket", Object: "second", MatchRange: true, Start: 2, End: 4})
	if err != nil || info.Size != 6 || info.ETag != "final" || parts.Load() != 2 || progress.Len() != 6 {
		t.Fatalf("compose result = %+v, error = %v, parts = %d, progress remaining = %d", info, err, parts.Load(), progress.Len())
	}
}

func assertComposePart(t *testing.T, r *http.Request, part int32) {
	t.Helper()
	if got := r.Header.Get("X-Amz-Copy-Source-Range"); got != fmt.Sprintf("bytes=%d-%d", part, part+2) ||
		r.URL.Query().Get("partNumber") != fmt.Sprint(part) {
		t.Errorf("compose part %d = %s %q", part, r.URL, got)
	}
}

func assertComposeCompletion(t *testing.T, r *http.Request) {
	t.Helper()
	var body completeMultipartUpload
	if err := xml.NewDecoder(r.Body).Decode(&body); err != nil || len(body.Parts) != 2 {
		t.Errorf("completion parts = %+v, error = %v", body.Parts, err)
		return
	}
	for i, part := range body.Parts {
		if part.PartNumber != i+1 || part.ETag != fmt.Sprintf("part-%d", i+1) {
			t.Errorf("completion part %d = %+v", i+1, part)
		}
	}
}

func TestAppendObjectPreservesFullObjectChecksumOnWire(t *testing.T) {
	const contents = "append me"
	const fixtureChecksum = "dGVzdA=="
	client := newTestStatClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodHead:
			writeAppendHeadFixture(w, "FULL_OBJECT")
			w.Header().Set(ChecksumCRC32C.Key(), fixtureChecksum)
		case http.MethodPut:
			assertAppendChecksum(t, r, contents)
			w.Header().Set("X-Amz-Object-Size", "18")
			w.Header().Set(ChecksumCRC32C.Key(), fixtureChecksum)
			w.Header().Set(amzChecksumMode, "FULL_OBJECT")
		default:
			w.WriteHeader(http.StatusBadRequest)
			t.Errorf("unexpected append request %s", r.Method)
		}
	})
	client.trailingHeaderSupport = true
	result, err := client.AppendObject(t.Context(), settingsBucket, annotationObject, strings.NewReader(contents), int64(len(contents)),
		AppendObjectOptions{DisableContentSha256: true})
	if err != nil || result.Size != 18 || result.ChecksumCRC32C != fixtureChecksum ||
		result.ChecksumMode != "FULL_OBJECT" {
		t.Errorf("append result = %+v, error = %v", result, err)
	}
}

func assertAppendChecksum(t *testing.T, r *http.Request, data string) {
	t.Helper()
	wantSum := testCRC32CBase64([]byte(data))
	if r.Header.Get(amzChecksumAlgo) != "CRC32C" || r.Header.Get(amzChecksumMode) != "FULL_OBJECT" ||
		r.Header.Get("X-Amz-Write-Offset-Bytes") != "9" {
		t.Errorf("append checksum options or offset = %v", r.Header)
	}
	body, err := io.ReadAll(r.Body)
	if err != nil || !strings.Contains(string(body), data) || !strings.Contains(string(body), "x-amz-checksum-crc32c:"+wantSum) {
		t.Errorf("append request body = %q, error = %v", body, err)
	}
}

func TestSinglePutObjectSendsSHA256ChecksumTrailer(t *testing.T) {
	const contents = "put me"
	sum := sha256.Sum256([]byte(contents))
	expected := base64.StdEncoding.EncodeToString(sum[:])
	client := newTestStatClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(amzChecksumAlgo) != "SHA256" || r.Header.Get("X-Amz-Trailer") != "x-amz-checksum-sha256" {
			t.Errorf("checksum upload headers = %v", r.Header)
		}
		payload, err := io.ReadAll(r.Body)
		if err != nil || !strings.Contains(string(payload), "x-amz-checksum-sha256:"+expected) {
			t.Errorf("payload = %q, error = %v", payload, err)
		}
		w.Header().Set(ChecksumSHA256.Key(), expected)
	})
	client.trailingHeaderSupport = true
	got, err := client.PutObject(t.Context(), settingsBucket, annotationObject, strings.NewReader(contents), int64(len(contents)),
		PutObjectOptions{DisableContentSha256: true, Checksum: ChecksumSHA256})
	if err != nil || got.ChecksumSHA256 != expected || got.Size != int64(len(contents)) {
		t.Errorf("upload = %+v, error = %v", got, err)
	}
}
