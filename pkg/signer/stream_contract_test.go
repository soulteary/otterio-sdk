package signer

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"

	md5simd "github.com/soulteary/otterio-kits/md5-simd"
)

func TestUnsignedStreamingWritesPayloadAndChecksumTrailer(t *testing.T) {
	for _, tc := range []struct {
		name        string
		data        string
		withTrailer bool
	}{
		{"single chunk", "abc", false},
		{"multiple chunks", strings.Repeat("x", payloadChunkSize) + "abc", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := NewRequest(http.MethodPut, "https://storage.example.invalid/bucket/object", strings.NewReader(tc.data))
			if tc.withTrailer {
				req.Trailer = http.Header{"X-Amz-Checksum-Crc32c": {"AQIDBA=="}}
			}
			req = StreamingUnsignedV4(req, "test-session", int64(len(tc.data)), testSigningTime())
			data, err := io.ReadAll(req.Body)
			if err != nil {
				t.Fatal(err)
			}
			if err := req.Body.Close(); err != nil {
				t.Fatal(err)
			}
			want := "3\r\nabc\r\n0\r\n\r\n"
			if tc.withTrailer {
				want = fmt.Sprintf("%x\r\n%s\r\n3\r\nabc\r\n0\r\nx-amz-checksum-crc32c:AQIDBA==\n\r\n\r\n",
					payloadChunkSize, tc.data[:payloadChunkSize])
			}
			if string(data) != want || int64(len(data)) != req.ContentLength {
				t.Errorf("unsigned stream length = %d, advertised = %d, expected = %d, exact framing = %t",
					len(data), req.ContentLength, len(want), string(data) == want)
			}
			if req.Trailer != nil || req.Header.Get("X-Amz-Security-Token") != "test-session" ||
				req.Header.Get("Content-Encoding") != "aws-chunked" {
				t.Errorf("stream trailer or headers = %v, %v", req.Trailer, req.Header)
			}
		})
	}
}

func testSigningTime() time.Time {
	return time.Date(2025, time.July, 18, 8, 9, 10, 0, time.UTC)
}

func TestStreamingReadersPropagateSourceErrors(t *testing.T) {
	sentinel := errors.New("input stream closed")
	for _, tc := range []struct {
		name string
		wrap func(*http.Request, int64) *http.Request
	}{
		{"unsigned", func(req *http.Request, size int64) *http.Request {
			return StreamingUnsignedV4(req, "", size, testSigningTime())
		}},
		{"signed", func(req *http.Request, size int64) *http.Request {
			return StreamingSignV4(req, "test-id", "test-secret", "", "us-west-2", size, testSigningTime(), newSHA256Hasher())
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reader := &streamFailureFixture{err: sentinel}
			req := tc.wrap(NewRequest(http.MethodPut, "https://storage.example.invalid/bucket/key", reader), 10)
			if _, err := io.ReadAll(req.Body); !errors.Is(err, sentinel) {
				t.Errorf("source error = %v, want %v", err, sentinel)
			}
			if err := req.Body.Close(); err != nil || !reader.closed {
				t.Errorf("stream close error = %v, source closed = %t", err, reader.closed)
			}
			short := tc.wrap(NewRequest(http.MethodPut, "https://storage.example.invalid/bucket/key", strings.NewReader("abc")), 10)
			defer short.Body.Close()
			if _, err := io.ReadAll(short.Body); err == nil || !strings.Contains(err.Error(), "ContentLength=10 with Body length 3") {
				t.Errorf("short source error = %v", err)
			}
		})
	}
}

type streamFailureFixture struct {
	err    error
	closed bool
}

func (s *streamFailureFixture) Read([]byte) (int, error) { return 0, s.err }

func (s *streamFailureFixture) Close() error {
	s.closed = true
	return nil
}

func TestStreamingSigningVariantsCarryServiceAndTrailer(t *testing.T) {
	type signStream func(*http.Request, string, string, string, string, int64, time.Time, md5simd.Hasher) *http.Request
	for _, tc := range []struct {
		name string
		sign signStream
	}{
		{ServiceTypeS3, StreamingSignV4},
		{ServiceTypeS3Express, StreamingSignV4Express},
		{ServiceTypeS3Outposts, StreamingSignV4Outposts},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := NewRequest(http.MethodPut, "https://storage.example.invalid/bucket/key", strings.NewReader("abc"))
			req.Trailer = http.Header{"X-Amz-Checksum-Crc32c": {"Nks/tw=="}}
			req = tc.sign(req, "test-id", "test-secret", "test-session", "us-west-2", 3, testSigningTime(), newSHA256Hasher())
			defer req.Body.Close()
			if got := req.Header.Get("Authorization"); !strings.Contains(got, "/"+tc.name+"/aws4_request,") {
				t.Errorf("wrong service scope in authorization = %q", got)
			}
			data, err := io.ReadAll(req.Body)
			if err != nil {
				t.Fatal(err)
			}
			pattern := `^3;chunk-signature=[a-f0-9]{64}\r\nabc\r\n0;chunk-signature=[a-f0-9]{64}\r\n` +
				`x-amz-checksum-crc32c:Nks/tw==\n\r\nx-amz-trailer-signature:[a-f0-9]{64}\r\n\r\n$`
			if !regexp.MustCompile(pattern).Match(data) || int64(len(data)) != req.ContentLength {
				t.Errorf("signed stream = %q, declared = %d", data, req.ContentLength)
			}
		})
	}
}

func TestPresignOutpostsUsesQueryCredentialScope(t *testing.T) {
	req := NewRequest(http.MethodGet, "https://storage.example.invalid/bucket/key?versionId=id%2B1", nil)
	signed := PreSignV4Outposts(*req, "test-id", "test-secret", "test-session", "us-west-2", 60)
	q := signed.URL.Query()
	if q.Get("versionId") != "id+1" || q.Get("X-Amz-Expires") != "60" || q.Get("X-Amz-Security-Token") != "test-session" {
		t.Errorf("Outposts query = %+v", q)
	}
	if credential := q.Get("X-Amz-Credential"); !strings.HasPrefix(credential, "test-id/") ||
		!strings.HasSuffix(credential, "/us-west-2/s3-outposts/aws4_request") {
		t.Errorf("Outposts credential = %q", credential)
	}
	if signature := q.Get("X-Amz-Signature"); len(signature) != 64 || !bytes.Equal([]byte(signature), bytes.ToLower([]byte(signature))) {
		t.Errorf("Outposts signature = %q", signature)
	}
}
