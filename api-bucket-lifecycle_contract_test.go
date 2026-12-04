package minio

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestMakeBucketRetriesAdvertisedRegionAndCachesIt(t *testing.T) {
	var attempts atomic.Int32
	client := newTestStatClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut || strings.TrimSuffix(r.URL.Path, "/") != "/"+settingsBucket {
			t.Errorf("create request = %s %s", r.Method, r.URL)
		}
		for _, header := range []string{"X-Amz-Bucket-Object-Lock-Enabled", "X-Minio-Force-Create"} {
			if got := r.Header.Get(header); got != "true" {
				t.Errorf("%s = %q", header, got)
			}
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		switch attempts.Add(1) {
		case 1:
			if len(body) != 0 {
				t.Errorf("default-region payload = %q", body)
			}
			w.WriteHeader(http.StatusBadRequest)
			io.WriteString(w, "<Error><Code>AuthorizationHeaderMalformed</Code><Region>eu-west-2</Region></Error>")
		case 2:
			if !strings.Contains(string(body), "<LocationConstraint>eu-west-2</LocationConstraint>") {
				t.Errorf("retry payload = %q", body)
			}
		default:
			t.Error("unexpected extra create attempt")
			w.WriteHeader(http.StatusConflict)
		}
	})
	err := client.MakeBucket(t.Context(), settingsBucket, MakeBucketOptions{ObjectLocking: true, ForceCreate: true})
	if err != nil {
		t.Fatal(err)
	}
	if gotRegion, ok := client.bucketLocCache.Get(settingsBucket); !ok || gotRegion != "eu-west-2" || attempts.Load() != 2 {
		t.Fatalf("cached location = %q, %t; attempts = %d", gotRegion, ok, attempts.Load())
	}
}

func TestBucketRemovalKeepsCacheUntilServerAcceptsDelete(t *testing.T) {
	type removeBucketFunc func(context.Context, *Client) error
	for _, tc := range []struct {
		name  string
		force bool
		run   removeBucketFunc
	}{
		{"regular", false, func(ctx context.Context, c *Client) error {
			return c.RemoveBucket(ctx, settingsBucket)
		}},
		{"forced", true, func(ctx context.Context, c *Client) error {
			return c.RemoveBucketWithOptions(ctx, settingsBucket, RemoveBucketOptions{ForceDelete: true})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var attempts atomic.Int32
			client := newTestStatClient(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodDelete || strings.TrimSuffix(r.URL.Path, "/") != "/"+settingsBucket {
					t.Errorf("remove request = %s %s", r.Method, r.URL)
				}
				if (r.Header.Get(minIOForceDelete) == "true") != tc.force {
					t.Errorf("force delete header = %q, expected enabled %t", r.Header.Get(minIOForceDelete), tc.force)
				}
				if attempts.Add(1) == 1 {
					w.WriteHeader(http.StatusConflict)
					io.WriteString(w, "<Error><Code>BucketNotEmpty</Code></Error>")
					return
				}
				w.WriteHeader(http.StatusNoContent)
			})
			client.bucketLocCache.Set(settingsBucket, "us-east-1")
			if err := tc.run(t.Context(), client); ToErrorResponse(err).Code != "BucketNotEmpty" {
				t.Fatalf("first removal error = %v", err)
			}
			if _, ok := client.bucketLocCache.Get(settingsBucket); !ok {
				t.Fatal("failed bucket removal evicted the location")
			}
			if err := tc.run(t.Context(), client); err != nil {
				t.Fatal(err)
			}
			if _, ok := client.bucketLocCache.Get(settingsBucket); ok {
				t.Fatal("successful bucket removal retained the location")
			}
		})
	}
}

func TestListBucketsReturnsNamesAndCreationTimes(t *testing.T) {
	const body = "<ListAllMyBucketsResult><Buckets>" +
		"<Bucket><Name>first-bucket</Name><CreationDate>2025-07-16T02:03:04Z</CreationDate></Bucket>" +
		"<Bucket><Name>second-bucket</Name><CreationDate>2025-07-17T02:03:04Z</CreationDate></Bucket>" +
		"</Buckets></ListAllMyBucketsResult>"
	client := newTestStatClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/" || r.URL.RawQuery != "" {
			t.Errorf("list request = %s %s", r.Method, r.URL)
		}
		io.WriteString(w, body)
	})
	buckets, err := client.ListBuckets(t.Context())
	if err != nil || len(buckets) != 2 {
		t.Fatalf("buckets = %+v, error = %v", buckets, err)
	}
	for i, name := range []string{"first-bucket", "second-bucket"} {
		created := time.Date(2025, time.July, 16+i, 2, 3, 4, 0, time.UTC)
		if buckets[i].Name != name || !buckets[i].CreationDate.Equal(created) {
			t.Errorf("bucket %d = %+v, want %s created %s", i, buckets[i], name, created)
		}
	}
}

func TestBucketListOperationsPropagateInvalidAndDeniedResponses(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
	}{
		{"invalid XML", http.StatusOK, "<Buckets>"},
		{"permission denied", http.StatusForbidden, "<Error><Code>AccessDenied</Code></Error>"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := newTestStatClient(t, func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
				io.WriteString(w, tc.body)
			})
			assertBucketListError(t, tc.status, func() error {
				_, err := client.ListBuckets(t.Context())
				return err
			}())
			buckets, err := client.ListDirectoryBuckets(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			count := 0
			for bucket, err := range buckets {
				count++
				if bucket.Name != "" {
					t.Errorf("unexpected bucket = %+v", bucket)
				}
				assertBucketListError(t, tc.status, err)
			}
			if count != 1 {
				t.Errorf("directory list yielded %d items, want one error", count)
			}
		})
	}
}

func assertBucketListError(t *testing.T, status int, err error) {
	t.Helper()
	switch status {
	case http.StatusForbidden:
		if ToErrorResponse(err).Code != "AccessDenied" {
			t.Errorf("list error = %v, want AccessDenied", err)
		}
	default:
		if err == nil {
			t.Error("invalid list XML accepted")
		}
	}
}

func TestBucketQoSMetricsRequestCanSelectNode(t *testing.T) {
	const node = "zone+one/node-1"
	for _, name := range []string{"", node} {
		t.Run(fmt.Sprintf("node=%s", name), func(t *testing.T) {
			client := newTestStatClient(t, func(w http.ResponseWriter, r *http.Request) {
				q := r.URL.Query()
				if r.Method != http.MethodGet || !q.Has("qos-metrics") || q.Get("node") != name || q.Has("node") != (name != "") {
					t.Errorf("metrics request = %s %s", r.Method, r.URL)
				}
				io.WriteString(w, `[{"node":"zone+one/node-1","stats":[]}]`)
			})
			got, err := client.GetBucketQOSMetrics(t.Context(), settingsBucket, name)
			if err != nil || len(got) != 1 || got[0].NodeName != node || len(got[0].Stats) != 0 {
				t.Fatalf("QoS metrics = %+v, error = %v", got, err)
			}
		})
	}
}
