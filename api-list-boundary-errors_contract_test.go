package minio

import (
	"context"
	"encoding/xml"
	"errors"
	"io"
	"iter"
	"net/http"
	"strings"
	"testing"
)

func TestListVariantsRejectInvalidInputsBeforeRequesting(t *testing.T) {
	client := newTestStatClient(t, func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("list validation unexpectedly sent %s %s", r.Method, r.URL)
		w.WriteHeader(http.StatusBadRequest)
	})
	for _, tc := range []struct {
		name string
		opts ListObjectsOptions
	}{
		{"v1", ListObjectsOptions{UseV1: true}},
		{"v2", ListObjectsOptions{}},
		{"versions", ListObjectsOptions{WithVersions: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assertListInputError(t, client, "!", tc.opts, "bucket")
			tc.opts.Prefix = strings.Repeat("a", 1025)
			assertListInputError(t, client, settingsBucket, tc.opts, "1024")
		})
	}
}

func assertListInputError(t *testing.T, c *Client, bucket string, opts ListObjectsOptions, field string) {
	t.Helper()
	count := 0
	for item := range c.ListObjectsIter(t.Context(), bucket, opts) {
		count++
		if item.Err == nil || !strings.Contains(strings.ToLower(item.Err.Error()), field) {
			t.Errorf("invalid %s yielded %+v", field, item)
		}
	}
	if count != 1 {
		t.Errorf("invalid %s yielded %d results, want one error", field, count)
	}
}

func TestListVariantsRejectUnexpectedSuccessfulHTTPStatus(t *testing.T) {
	for _, opts := range []ListObjectsOptions{{UseV1: true}, {}, {WithVersions: true}} {
		c := newTestStatClient(t, func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusAccepted)
			_, _ = io.WriteString(w, "<Error><Code>InvalidRequest</Code><Message>missing list results</Message></Error>")
		})
		count := 0
		for result := range c.ListObjectsIter(t.Context(), settingsBucket, opts) {
			count++
			got := ToErrorResponse(result.Err)
			if got.StatusCode != http.StatusAccepted || got.Code != "InvalidRequest" {
				t.Errorf("unexpected status yielded %+v (%v)", got, result.Err)
			}
		}
		if count != 1 {
			t.Errorf("unexpected status yielded %d results, want one error", count)
		}
	}
}

func TestListV1RejectsMalformedResponseFields(t *testing.T) {
	for _, tc := range []struct {
		name, body string
	}{
		{"XML syntax", "<ListBucketResult"},
		{"encoded marker", "<ListBucketResult><EncodingType>url</EncodingType><NextMarker>bad%</NextMarker></ListBucketResult>"},
		{"encoded prefix", "<ListBucketResult><EncodingType>url</EncodingType><CommonPrefixes><Prefix>folder%xx</Prefix></CommonPrefixes></ListBucketResult>"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := newTestStatClient(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, tc.body) })
			next, stop := iter.Pull(client.ListObjectsIter(t.Context(), settingsBucket, ListObjectsOptions{UseV1: true}))
			defer stop()
			item, ok := next()
			if !ok || item.Err == nil {
				t.Fatalf("malformed listing yielded %+v (open: %t)", item, ok)
			}
			var syntaxErr *xml.SyntaxError
			if tc.name == "XML syntax" && !errors.As(item.Err, &syntaxErr) {
				t.Fatalf("malformed XML returned %v", item.Err)
			}
			if _, ok := next(); ok {
				t.Error("listing should stop after a malformed result")
			}
		})
	}
}

func TestTruncatedListRequiresContinuationToken(t *testing.T) {
	client := newTestStatClient(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "<ListBucketResult><IsTruncated>true</IsTruncated></ListBucketResult>")
	})
	next, stop := iter.Pull(client.ListObjectsIter(t.Context(), settingsBucket, ListObjectsOptions{}))
	defer stop()
	item, ok := next()
	if !ok || ToErrorResponse(item.Err).Code != NotImplemented {
		t.Fatalf("truncated result without continuation token = %+v (open: %t)", item, ok)
	}
}

func TestLegacyListCancellationIsDeliveredOnce(t *testing.T) {
	client := newTestStatClient(t, func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("canceled listing attempted %s %s", r.Method, r.URL)
		w.WriteHeader(http.StatusBadRequest)
	})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	channel := client.ListObjects(ctx, settingsBucket, ListObjectsOptions{UseV1: true})
	item, ok := <-channel
	if !ok || !errors.Is(item.Err, context.Canceled) {
		t.Fatalf("canceled listing yielded %+v (open: %t)", item, ok)
	}
	if _, ok := <-channel; ok {
		t.Error("canceled listing did not close its channel")
	}
}
