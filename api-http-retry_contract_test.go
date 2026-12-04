package minio

import (
	"bytes"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/soulteary/otterio-sdk/v7/pkg/credentials"
)

func TestPutObjectRetriesOnlyReplayableBodies(t *testing.T) {
	const payload = "test body for retry"
	for _, tc := range []struct {
		name string
		body io.Reader
	}{
		{"seekable", strings.NewReader(payload)},
		{"unseekable", io.LimitReader(strings.NewReader(payload), int64(len(payload)))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var requests atomic.Int32
			client := newTestStatClient(t, func(w http.ResponseWriter, r *http.Request) {
				body, err := io.ReadAll(r.Body)
				if err != nil || string(body) != payload {
					t.Errorf("attempt body = %q, error = %v", body, err)
				}
				if requests.Add(1) == 1 {
					w.WriteHeader(http.StatusServiceUnavailable)
					io.WriteString(w, "<Error><Code>SlowDown</Code><Message>retry request</Message></Error>")
					return
				}
				w.Header().Set("ETag", "retried")
			})
			client.maxRetries = 2
			uploaded, err := client.PutObject(t.Context(), settingsBucket, annotationObject, tc.body, int64(len(payload)),
				PutObjectOptions{DisableContentSha256: true})
			if tc.name == "seekable" {
				if err != nil || uploaded.ETag != "retried" || requests.Load() != 2 {
					t.Errorf("upload = %+v, error = %v, attempts = %d", uploaded, err, requests.Load())
				}
				return
			}
			if ToErrorResponse(err).Code != "SlowDown" || requests.Load() != 1 {
				t.Errorf("upload error = %v, attempts = %d", err, requests.Load())
			}
		})
	}
}

func TestListBucketsRetriesWithRegionFromErrorResponse(t *testing.T) {
	var attempts atomic.Int32
	client := newTestStatClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch attempts.Add(1) {
		case 1:
			if auth := r.Header.Get("Authorization"); !strings.Contains(auth, "/us-east-1/") {
				t.Errorf("first request authorization region = %q", auth)
			}
			w.WriteHeader(http.StatusBadRequest)
			io.WriteString(w, "<Error><Code>AuthorizationHeaderMalformed</Code><Region>eu-west-2</Region></Error>")
		case 2:
			if auth := r.Header.Get("Authorization"); !strings.Contains(auth, "/eu-west-2/") {
				t.Errorf("retry authorization region = %q", auth)
			}
			io.WriteString(w, "<ListAllMyBucketsResult><Buckets><Bucket><Name>archive-bucket</Name></Bucket></Buckets></ListAllMyBucketsResult>")
		default:
			w.WriteHeader(http.StatusConflict)
			t.Error("unexpected list retry")
		}
	})
	client.region = ""
	client.maxRetries = 2
	buckets, err := client.ListBuckets(t.Context())
	if err != nil || len(buckets) != 1 || buckets[0].Name != "archive-bucket" || attempts.Load() != 2 {
		t.Fatalf("list response = %+v, error = %v, attempts = %d", buckets, err, attempts.Load())
	}
}

func TestHTTPTraceRedactsAuthorizationForBothSigners(t *testing.T) {
	for _, version := range []credentials.SignatureType{credentials.SignatureV2, credentials.SignatureV4} {
		t.Run(version.String(), func(t *testing.T) {
			const id = "TRACETESTACCESS"
			observedAuth := make(chan string, 1)
			client := newTestStatClient(t, func(w http.ResponseWriter, r *http.Request) {
				select {
				case observedAuth <- r.Header.Get("Authorization"):
				default:
					t.Error("unexpected second trace request")
				}
				w.WriteHeader(http.StatusForbidden)
				io.WriteString(w, "<Error><Code>AccessDenied</Code><Message>test access denied</Message></Error>")
			})
			client.credsProvider = credentials.NewStatic(id, "trace-test-secret", "", version)
			var trace bytes.Buffer
			client.TraceErrorsOnlyOn(&trace)
			_, err := client.ListBuckets(t.Context())
			client.TraceOff()
			if ToErrorResponse(err).Code != "AccessDenied" {
				t.Fatalf("request failure = %v", err)
			}
			select {
			case auth := <-observedAuth:
				if !strings.Contains(auth, id) {
					t.Error("wire authorization lacked the test access ID")
				}
			default:
				t.Fatal("server did not receive the expected signed request")
			}
			out := trace.String()
			for _, want := range []string{"**REDACTED**", "403 Forbidden", "test access denied"} {
				if !strings.Contains(out, want) {
					t.Errorf("trace did not include %q", want)
				}
			}
			if strings.Contains(out, id) || strings.Contains(out, "trace-test-secret") {
				t.Error("trace included fixture credentials")
			}
		})
	}
}
