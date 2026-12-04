package minio

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestObjectInfoReportsInvalidMetadataWithRequestContext(t *testing.T) {
	for _, tc := range []struct {
		header, value, message string
	}{
		{"Content-Length", "not-a-number", "Content-Length is not an integer"},
		{"Last-Modified", "not-a-date", "Last-Modified time format is invalid"},
		{"X-Minio-Source-Mtime", "not-a-date", "X-Minio-Source-Mtime is not in supported format"},
		{"Expires", "not-a-date", "Expiry"},
		{amzTaggingCount, "not-a-number", "x-amz-tagging-count is not an integer"},
	} {
		t.Run(tc.header, func(t *testing.T) {
			h := http.Header{}
			h.Set("Last-Modified", "Fri, 18 Jul 2025 08:09:10 GMT")
			h.Set("X-Amz-Request-Id", "request-id")
			h.Set("X-Amz-Id-2", "host-id")
			h.Set("X-Amz-Bucket-Region", "eu-west-2")
			h.Set(tc.header, tc.value)
			_, err := ToObjectInfo(settingsBucket, annotationObject, h)
			info := ToErrorResponse(err)
			if info.Code != InternalError || !strings.Contains(info.Message, tc.message) {
				t.Errorf("invalid %s error = %v", tc.header, err)
			}
			if info.BucketName != settingsBucket || info.Key != annotationObject ||
				info.RequestID != "request-id" || info.HostID != "host-id" || info.Region != "eu-west-2" {
				t.Errorf("metadata error omitted request context: %+v", info)
			}
		})
	}
}

func TestObjectInfoReadsSourceTimeTagsAndLifecycleExpiration(t *testing.T) {
	headers := http.Header{}
	for name, value := range map[string]string{
		"Last-Modified":        "Fri, 18 Jul 2025 08:09:10 GMT",
		"X-Minio-Source-Mtime": "2025-07-17T08:09:10.123456789+01:00",
		"Expires":              "Sun, 20 Jul 2025 08:09:10 GMT",
		amzExpiration:          `expiry-date="Mon, 21 Jul 2025 08:09:10 GMT", rule-id="archive-retention"`,
		amzTaggingHeader:       "team=object+storage&phase=archived",
		amzTaggingCount:        "2",
		"ETag":                 `"observed"`,
		"Content-Encoding":     " gzip ",
		amzDeleteMarker:        "true",
	} {
		headers.Set(name, value)
	}
	obj, err := ToObjectInfo(settingsBucket, annotationObject, headers)
	if err != nil {
		t.Fatal(err)
	}
	if obj.Size != -1 || obj.ContentType != "application/octet-stream" || obj.ContentEncoding != "gzip" ||
		obj.ETag != "observed" || !obj.IsDeleteMarker {
		t.Errorf("object metadata = %+v", obj)
	}
	if timeStamp := obj.LastModified.UTC().Format(time.RFC3339Nano); timeStamp != "2025-07-17T07:09:10.123456789Z" {
		t.Errorf("source timestamp = %s", timeStamp)
	}
	if obj.Expires.Day() != 20 || obj.Expiration.Day() != 21 || obj.ExpirationRuleID != "archive-retention" {
		t.Errorf("expiration metadata = %s, %s (%s)", obj.Expires, obj.Expiration, obj.ExpirationRuleID)
	}
	if obj.UserTagCount != 2 || obj.UserTags["team"] != "object storage" || obj.UserTags["phase"] != "archived" {
		t.Errorf("object tags = %+v, count = %d", obj.UserTags, obj.UserTagCount)
	}
}

func TestNetworkDownClassificationSeparatesContextAndTransportErrors(t *testing.T) {
	for _, tc := range []struct {
		name                string
		err                 error
		expectTimeout, down bool
	}{
		{"nil", nil, false, false},
		{"canceled", fmt.Errorf("operation: %w", context.Canceled), false, false},
		{"expected deadline", fmt.Errorf("operation: %w", context.DeadlineExceeded), true, false},
		{"unexpected deadline", context.DeadlineExceeded, false, true},
		{"DNS error", &url.Error{Op: "Get", Err: &net.DNSError{Err: "invalid test host"}}, false, true},
		{"read timeout", &net.DNSError{IsTimeout: true}, false, true},
		{"closed connection", errors.New("Connection closed by foreign host"), false, true},
		{"TLS timeout", errors.New("TLS handshake timeout"), false, true},
		{"i/o timeout", errors.New("i/o timeout"), false, true},
		{"dial timeout", errors.New("connection timed out"), false, true},
		{"refused", errors.New("connection refused"), false, true},
		{"plain response", errors.New("server gave HTTP response to HTTPS client"), false, true},
		{"plain request", errors.New("Client sent an HTTP request to an HTTPS server"), false, true},
		{"unavailable", errors.New("HTTP 503 Service Unavailable"), false, true},
		{"unrelated", errors.New("invalid signed request"), false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := IsNetworkOrHostDown(tc.err, tc.expectTimeout); got != tc.down {
				t.Errorf("network-down result = %t, want %t", got, tc.down)
			}
		})
	}
}

func TestGetBucketLocationUsesResponseHintAndCachesTheResult(t *testing.T) {
	const location = "eu-west-2"
	calls := make(chan string, 2)
	client := newTestStatClient(t, func(w http.ResponseWriter, r *http.Request) {
		calls <- r.URL.RawQuery
		if !r.URL.Query().Has("location") || r.Method != http.MethodGet {
			t.Errorf("location request = %s %s", r.Method, r.URL)
		}
		w.Header().Set("X-Amz-Bucket-Region", location)
		w.WriteHeader(http.StatusForbidden)
		io.WriteString(w, "<Error><Code>AccessDenied</Code></Error>")
	})
	client.region = ""
	for i := 0; i < 2; i++ {
		got, err := client.GetBucketLocation(t.Context(), settingsBucket)
		if err != nil || got != location {
			t.Fatalf("location call %d = %q, error = %v", i, got, err)
		}
	}
	if got := len(calls); got != 1 {
		t.Errorf("location requests = %d, want 1", got)
	}
}
