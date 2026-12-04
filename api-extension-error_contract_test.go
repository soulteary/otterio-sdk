package minio

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

type inventoryCall func(context.Context, *Client, string, string) error

func TestInventoryOperationsRejectInvalidNamesAndSurfaceStrictStatuses(t *testing.T) {
	for name, call := range map[string]inventoryCall{
		"generate": func(ctx context.Context, c *Client, b, id string) error {
			_, err := c.GenerateInventoryConfigYAML(ctx, b, id)
			return err
		},
		"put": func(ctx context.Context, c *Client, b, id string) error {
			return c.PutBucketInventoryConfiguration(ctx, b, id, "version: v1")
		},
		"get": func(ctx context.Context, c *Client, b, id string) error {
			_, err := c.GetBucketInventoryConfiguration(ctx, b, id)
			return err
		},
		"delete": func(ctx context.Context, c *Client, b, id string) error {
			return c.DeleteBucketInventoryConfiguration(ctx, b, id)
		},
		"job status": func(ctx context.Context, c *Client, b, id string) error {
			_, err := c.GetBucketInventoryJobStatus(ctx, b, id)
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			client := newTestStatClient(t, func(w http.ResponseWriter, r *http.Request) {
				q := r.URL.Query()
				if !q.Has("minio-inventory") || q.Get("id") != "daily" {
					t.Errorf("unexpected inventory request = %s %s", r.Method, r.URL)
				}
				w.WriteHeader(http.StatusAccepted)
				io.WriteString(w, "<Error><Code>AccessDenied</Code><Message>operation not completed</Message></Error>")
			})
			for _, input := range [][2]string{{"invalid bucket", "daily"}, {settingsBucket, ""}} {
				if err := call(t.Context(), client, input[0], input[1]); err == nil {
					t.Errorf("invalid inventory input %q accepted", input)
				}
			}
			if err := call(t.Context(), client, settingsBucket, "daily"); ToErrorResponse(err).Code != "AccessDenied" {
				t.Errorf("unsupported success status returned %v", err)
			}
		})
	}
}

func TestInventoryIteratorYieldsErrorsWithoutPartialResults(t *testing.T) {
	for _, tc := range []struct {
		status        int
		body, message string
	}{
		{http.StatusOK, "{", "unexpected EOF"},
		{http.StatusForbidden, "<Error><Code>AccessDenied</Code><Message>test denial</Message></Error>", "test denial"},
	} {
		client := newTestStatClient(t, func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(tc.status)
			io.WriteString(w, tc.body)
		})
		count := 0
		for _, err := range client.ListBucketInventoryConfigurationsIterator(t.Context(), settingsBucket) {
			count++
			if err == nil || !strings.Contains(err.Error(), tc.message) {
				t.Errorf("inventory iterator error = %v, want %q", err, tc.message)
			}
		}
		if count != 1 {
			t.Errorf("failed iterator yielded %d values", count)
		}
	}
}

func TestBucketQoSErrorsAreReturnedWithoutEmptyConfiguration(t *testing.T) {
	for _, tc := range []struct {
		name, body, message string
		status              int
	}{
		{"configuration denied", "<Error><Code>AccessDenied</Code><Message>QoS denied</Message></Error>", "QoS denied", http.StatusForbidden},
		{"invalid payload", "rules: [", "yaml:", http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := bucketSettingsClient(t, settingsRequest{method: http.MethodGet, query: "qos", body: tc.body, status: tc.status})
			cfg, err := client.GetBucketQOS(t.Context(), settingsBucket)
			if cfg != nil || err == nil || !strings.Contains(err.Error(), tc.message) {
				t.Errorf("configuration = %+v, error = %v", cfg, err)
			}
		})
	}
}

func TestPostPolicyRejectsMissingRequiredFields(t *testing.T) {
	client := newTestStatClient(t, func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("invalid upload policy sent %s %s", r.Method, r.URL)
		w.WriteHeader(http.StatusBadRequest)
	})
	policy := NewPostPolicy()
	for _, tc := range []struct {
		want string
		add  func() error
	}{
		{"Expiration time must be specified", func() error { return policy.SetExpires(time.Now().Add(time.Hour)) }},
		{"object key must be specified", func() error { return policy.SetKey("archive/object") }},
		{"bucket name must be specified", func() error { return policy.SetBucket(settingsBucket) }},
	} {
		u, form, err := client.PresignedPostPolicy(t.Context(), policy)
		if err == nil || u != nil || form != nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("incomplete policy = %v, %v, %v; want %s", u, form, err, tc.want)
		}
		if err := tc.add(); err != nil {
			t.Fatal(err)
		}
	}
	if err := policy.SetContentType("application/json"); err != nil {
		t.Fatal(err)
	}
	if _, fields, err := client.PresignedPostPolicy(t.Context(), policy); err != nil || fields["Content-Type"] != "application/json" {
		t.Errorf("policy field Content-Type = %q, error = %v", fields["Content-Type"], err)
	}
}
