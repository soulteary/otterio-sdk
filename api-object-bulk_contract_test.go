package minio

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/soulteary/otterio-sdk/v7/pkg/credentials"
)

type localRequestTransport func(*http.Request) (*http.Response, error)

func (f localRequestTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func newGCSBulkRemoveClient(t *testing.T, calls *[]string) *Client {
	t.Helper()
	transport := localRequestTransport(func(r *http.Request) (*http.Response, error) {
		key := strings.TrimPrefix(r.URL.Path, "/"+settingsBucket+"/")
		*calls = append(*calls, key)
		if r.Method != http.MethodDelete || r.URL.Query().Get("versionId") != key+"-version" ||
			r.Header.Get(amzBypassGovernance) != "true" {
			t.Errorf("single delete request = %s %s, bypass = %q", r.Method, r.URL, r.Header.Get(amzBypassGovernance))
		}
		response := &http.Response{StatusCode: http.StatusNoContent, Header: make(http.Header), Body: http.NoBody}
		switch key {
		case "missing":
			response.StatusCode = http.StatusNotFound
			response.Body = io.NopCloser(strings.NewReader("<Error><Code>NoSuchVersion</Code></Error>"))
		case "denied":
			response.StatusCode = http.StatusForbidden
			response.Body = io.NopCloser(strings.NewReader("<Error><Code>AccessDenied</Code></Error>"))
		case "marker":
			response.Header.Set("X-Amz-Delete-Marker", "true")
			response.Header.Set("X-Amz-Version-Id", "marker-version-new")
		}
		return response, nil
	})
	client, err := New("storage.googleapis.com", &Options{
		Creds: credentials.NewStaticV4("test-id", "test-secret", ""), Region: "us-east-1", Secure: true,
		Transport: transport, BucketLookup: BucketLookupPath, MaxRetries: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func TestBulkRemoveUsesSingleRequestsWhenMultiDeleteUnsupported(t *testing.T) {
	keys := []ObjectInfo{
		{Key: "missing", VersionID: "missing-version"},
		{Key: "denied", VersionID: "denied-version"},
		{Key: "marker", VersionID: "marker-version"},
	}
	for _, iterator := range []bool{false, true} {
		t.Run(fmt.Sprintf("iterator=%t", iterator), func(t *testing.T) {
			var calls []string
			client := newGCSBulkRemoveClient(t, &calls)
			opts := RemoveObjectsOptions{GovernanceBypass: true}
			var outputs []RemoveObjectResult
			if iterator {
				results, err := client.RemoveObjectsWithIter(t.Context(), settingsBucket, slices.Values(keys), opts)
				if err != nil {
					t.Fatal(err)
				}
				outputs = slices.Collect(results)
			} else {
				for result := range client.RemoveObjectsWithResult(t.Context(), settingsBucket, objectRemoveStream(keys), opts) {
					outputs = append(outputs, result)
				}
			}
			if !slices.Equal(calls, []string{"missing", "denied", "marker"}) || len(outputs) != 2 {
				t.Fatalf("delete calls = %v, results = %+v", calls, outputs)
			}
			if ToErrorResponse(outputs[0].Err).Code != "AccessDenied" ||
				outputs[1].ObjectName != "marker" || !outputs[1].DeleteMarker || outputs[1].DeleteMarkerVersionID != "marker-version-new" {
				t.Fatalf("delete results = %+v", outputs)
			}
		})
	}
}

func TestBulkRemoveIteratorDoesNotIssueMoreRequestsAfterStop(t *testing.T) {
	var calls []string
	client := newGCSBulkRemoveClient(t, &calls)
	keys := []ObjectInfo{
		{Key: "marker", VersionID: "marker-version"},
		{Key: "denied", VersionID: "denied-version"},
	}
	opts := RemoveObjectsOptions{GovernanceBypass: true}
	seq, err := client.RemoveObjectsWithIter(t.Context(), settingsBucket, slices.Values(keys), opts)
	if err != nil {
		t.Fatal(err)
	}
	seq(func(result RemoveObjectResult) bool {
		if result.ObjectName != "marker" || result.Err != nil {
			t.Errorf("unexpected first result = %+v", result)
		}
		return false
	})
	if !slices.Equal(calls, []string{"marker"}) {
		t.Errorf("requests after early stop = %v", calls)
	}
}

func TestListObjectsUsesOpaqueV2ContinuationAndDecodesKeys(t *testing.T) {
	client := newTestStatClient(t, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		for name, want := range map[string]string{
			"list-type": "2", "metadata": "true", "unsorted": "true", "max-keys": "2",
			"prefix": "archive/", "delimiter": "/", "encoding-type": "url", "fetch-owner": "",
		} {
			if q.Get(name) != want {
				t.Errorf("list query %s = %q, want %q", name, q.Get(name), want)
			}
		}
		switch token := q.Get("continuation-token"); token {
		case "":
			io.WriteString(w, "<ListBucketResult><EncodingType>url</EncodingType><IsTruncated>true</IsTruncated>"+
				"<Contents><Key>archive%2Fdoc%2B1</Key><ETag>\"first\"</ETag><Size>5</Size></Contents>"+
				"<CommonPrefixes><Prefix>archive%2Fimages%2F</Prefix></CommonPrefixes>"+
				"<NextContinuationToken>opaque+cursor/=</NextContinuationToken></ListBucketResult>")
		case "opaque+cursor/=":
			io.WriteString(w, "<ListBucketResult><EncodingType>url</EncodingType>"+
				"<Contents><Key>archive%2Fdoc%202</Key><ETag>\"second\"</ETag><Size>8</Size></Contents></ListBucketResult>")
		default:
			t.Errorf("wrong continuation token = %q", token)
			w.WriteHeader(http.StatusBadRequest)
		}
	})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	objects := client.ListObjects(ctx, settingsBucket, ListObjectsOptions{
		Prefix: "archive/", WithMetadata: true, Unsorted: true, MaxKeys: 2, FetchOwner: new(false),
	})
	var keys []string
	for object := range objects {
		if object.Err != nil {
			t.Fatal(object.Err)
		}
		if strings.Contains(object.ETag, "\"") {
			t.Errorf("quoted ETag = %q", object.ETag)
		}
		keys = append(keys, object.Key)
	}
	if !slices.Equal(keys, []string{"archive/doc+1", "archive/images/", "archive/doc 2"}) {
		t.Errorf("listed objects = %v", keys)
	}
}

func TestV2ListReturnsMalformedNamesInsteadOfYieldingPartialMetadata(t *testing.T) {
	for _, data := range []string{
		"<Contents><Key>malformed%xx</Key></Contents>",
		"<CommonPrefixes><Prefix>malformed%xx</Prefix></CommonPrefixes>",
	} {
		t.Run(data, func(t *testing.T) {
			client := newTestStatClient(t, func(w http.ResponseWriter, _ *http.Request) {
				io.WriteString(w, "<ListBucketResult><EncodingType>url</EncodingType>"+data+"</ListBucketResult>")
			})
			got := <-client.ListObjects(t.Context(), settingsBucket, ListObjectsOptions{})
			if got.Key != "" || got.Err == nil {
				t.Errorf("malformed list returned %+v", got)
			}
		})
	}
}
