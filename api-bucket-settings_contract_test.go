package minio

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/soulteary/otterio-sdk/v7/pkg/lifecycle"
	"github.com/soulteary/otterio-sdk/v7/pkg/notification"
	"github.com/soulteary/otterio-sdk/v7/pkg/policy"
	"github.com/soulteary/otterio-sdk/v7/pkg/sse"
	"github.com/soulteary/otterio-sdk/v7/pkg/tags"
)

const settingsBucket = "contract-bucket"

type settingsRequest struct {
	method string
	query  string
	status int
	body   string
	want   string
	header http.Header
}

func bucketSettingsClient(t *testing.T, want settingsRequest) *Client {
	t.Helper()
	var calls atomic.Int32
	t.Cleanup(func() {
		if got := calls.Load(); got != 1 {
			t.Errorf("request count = %d, want one %s %s request", got, want.method, want.query)
		}
	})
	return newTestStatClient(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if q := r.URL.Query(); !q.Has(want.query) || r.Method != want.method || strings.TrimSuffix(r.URL.Path, "/") != "/"+settingsBucket {
			t.Errorf("request = %s %s; want %s /%s with %q", r.Method, r.URL, want.method, settingsBucket, want.query)
		}
		if want.want != "" {
			body, err := io.ReadAll(r.Body)
			if err != nil || !strings.Contains(string(body), want.want) {
				t.Errorf("request body = %q, %v; want %q", body, err, want.want)
			}
			if r.ContentLength != int64(len(body)) {
				t.Errorf("content length = %d, want %d", r.ContentLength, len(body))
			}
		}
		for key, values := range want.header {
			w.Header()[key] = values
		}
		w.WriteHeader(want.status)
		_, _ = io.WriteString(w, want.body)
	})
}

func TestBucketSettingsWriteRequests(t *testing.T) {
	tagSet, err := tags.NewTags(map[string]string{"team": "storage"}, false)
	if err != nil {
		t.Fatal(err)
	}
	caseInputs := bucketSettingWrites(t, tagSet)
	for _, tc := range caseInputs {
		t.Run(tc.name, func(t *testing.T) {
			client := bucketSettingsClient(t, tc.request)
			if err := tc.apply(t.Context(), client, settingsBucket); err != nil {
				t.Fatal(err)
			}
		})
	}
}

type bucketSettingsWrite struct {
	name    string
	request settingsRequest
	apply   func(context.Context, *Client, string) error
}

func bucketSettingWrites(t *testing.T, tagSet *tags.Tags) []bucketSettingsWrite {
	t.Helper()
	return []bucketSettingsWrite{
		{
			"enable versioning",
			settingsRequest{method: "PUT", query: "versioning", status: 200, want: "<Status>Enabled</Status>"},
			func(ctx context.Context, c *Client, b string) error { return c.EnableVersioning(ctx, b) },
		},
		{
			"suspend versioning",
			settingsRequest{method: "PUT", query: "versioning", status: 200, want: "<Status>Suspended</Status>"},
			func(ctx context.Context, c *Client, b string) error { return c.SuspendVersioning(ctx, b) },
		},
		{
			"set encryption",
			settingsRequest{method: "PUT", query: "encryption", status: 200, want: "<SSEAlgorithm>AES256</SSEAlgorithm>"},
			func(ctx context.Context, c *Client, b string) error {
				return c.SetBucketEncryption(ctx, b, sse.NewConfigurationSSES3())
			},
		},
		{
			"remove encryption",
			settingsRequest{method: "DELETE", query: "encryption", status: 204},
			func(ctx context.Context, c *Client, b string) error { return c.RemoveBucketEncryption(ctx, b) },
		},
		{
			"set tags",
			settingsRequest{method: "PUT", query: "tagging", status: 204, want: "<Key>team</Key><Value>storage</Value>"},
			func(ctx context.Context, c *Client, b string) error { return c.SetBucketTagging(ctx, b, tagSet) },
		},
		{
			"remove tags",
			settingsRequest{method: "DELETE", query: "tagging", status: 204},
			func(ctx context.Context, c *Client, b string) error { return c.RemoveBucketTagging(ctx, b) },
		},
		{
			"set lifecycle",
			settingsRequest{method: "PUT", query: "lifecycle", status: 200, want: "<Days>30</Days>"},
			func(ctx context.Context, c *Client, b string) error {
				rule := lifecycle.Rule{ID: "delete-archive", Status: "Enabled", Expiration: lifecycle.Expiration{Days: 30}}
				return c.SetBucketLifecycle(ctx, b, &lifecycle.Configuration{Rules: []lifecycle.Rule{rule}})
			},
		},
		{
			"remove lifecycle",
			settingsRequest{method: "DELETE", query: "lifecycle", status: 204},
			func(ctx context.Context, c *Client, b string) error { return c.SetBucketLifecycle(ctx, b, nil) },
		},
		{
			"set policy",
			settingsRequest{method: "PUT", query: "policy", status: 204, want: "s3:GetObject"},
			func(ctx context.Context, c *Client, b string) error {
				return c.SetCannedBucketPolicy(ctx, b, policy.BucketPolicyReadOnly)
			},
		},
		{
			"remove policy",
			settingsRequest{method: "DELETE", query: "policy", status: 204},
			func(ctx context.Context, c *Client, b string) error {
				return c.SetCannedBucketPolicy(ctx, b, policy.BucketPolicyNone)
			},
		},
		{
			"set notifications",
			settingsRequest{method: "PUT", query: "notification", status: 200, want: "<Queue>arn:minio:sqs::queue:webhook</Queue>"},
			func(ctx context.Context, c *Client, b string) error {
				cfg := notification.Configuration{QueueConfigs: []notification.QueueConfig{{Queue: "arn:minio:sqs::queue:webhook"}}}
				return c.SetBucketNotification(ctx, b, cfg)
			},
		},
		{
			"remove notifications",
			settingsRequest{method: "PUT", query: "notification", status: 200, want: "<NotificationConfiguration></NotificationConfiguration>"},
			func(ctx context.Context, c *Client, b string) error { return c.RemoveAllBucketNotification(ctx, b) },
		},
		{
			"set qos",
			settingsRequest{method: "PUT", query: "qos", status: 204, want: "objectPrefix: archive/"},
			func(ctx context.Context, c *Client, b string) error {
				cfg := NewQOSConfig()
				cfg.Rules = append(cfg.Rules, QOSRule{ID: "archive-limit", ObjectPrefix: "archive/", API: "getobject", Rate: 12, Limit: "rps"})
				return c.SetBucketQOS(ctx, b, cfg)
			},
		},
	}
}

type settingsReading struct {
	name, query, response string
	read                  func(context.Context, *Client, string) (string, error)
	want                  string
}

func settingsReaders() []settingsReading {
	return []settingsReading{
		{"versioning", "versioning", "<VersioningConfiguration><Status>Suspended</Status></VersioningConfiguration>", func(ctx context.Context, c *Client, b string) (string, error) {
			x, e := c.GetBucketVersioning(ctx, b)
			return fmt.Sprintf("%t %t", x.Enabled(), x.Suspended()), e
		}, "false true"},
		{"encryption", "encryption", "<ServerSideEncryptionConfiguration><Rule><ApplyServerSideEncryptionByDefault><SSEAlgorithm>AES256</SSEAlgorithm></ApplyServerSideEncryptionByDefault></Rule></ServerSideEncryptionConfiguration>", func(ctx context.Context, c *Client, b string) (string, error) {
			x, e := c.GetBucketEncryption(ctx, b)
			if e != nil {
				return "", e
			}
			p, e := json.Marshal(x)
			if e != nil {
				return "", e
			}
			if !strings.Contains(string(p), "AES256") {
				return string(p), nil
			}
			return "AES256", nil
		}, "AES256"},
		{"tagging", "tagging", "<Tagging><TagSet><Tag><Key>team</Key><Value>storage</Value></Tag></TagSet></Tagging>", func(ctx context.Context, c *Client, b string) (string, error) {
			x, e := c.GetBucketTagging(ctx, b)
			if e != nil {
				return "", e
			}
			return x.ToMap()["team"], nil
		}, "storage"},
		{"lifecycle", "lifecycle", "<LifecycleConfiguration><Rule><ID>archive</ID><Status>Enabled</Status></Rule></LifecycleConfiguration>", func(ctx context.Context, c *Client, b string) (string, error) {
			x, e := c.GetBucketLifecycle(ctx, b)
			if e != nil {
				return "", e
			}
			if len(x.Rules) != 1 {
				return "", fmt.Errorf("rules = %d, want one", len(x.Rules))
			}
			return x.Rules[0].ID, nil
		}, "archive"},
		{"notification", "notification", "<NotificationConfiguration><QueueConfiguration><Queue>urn:test:queue</Queue></QueueConfiguration></NotificationConfiguration>", func(ctx context.Context, c *Client, b string) (string, error) {
			x, e := c.GetBucketNotification(ctx, b)
			if e != nil {
				return "", e
			}
			if len(x.QueueConfigs) != 1 {
				return "", fmt.Errorf("queue configurations = %d, want one", len(x.QueueConfigs))
			}
			return x.QueueConfigs[0].Queue, nil
		}, "urn:test:queue"},
		{"qos", "qos", "version: v1\nrules:\n- id: archive-limit\n  rate: 12\n", func(ctx context.Context, c *Client, b string) (string, error) {
			x, e := c.GetBucketQOS(ctx, b)
			if e != nil {
				return "", e
			}
			if len(x.Rules) != 1 {
				return "", fmt.Errorf("rules = %d, want one", len(x.Rules))
			}
			return fmt.Sprintf("%s %s %d", x.Version, x.Rules[0].ID, x.Rules[0].Rate), nil
		}, "v1 archive-limit 12"},
		{"policy", "policy", `{"Version":"2012-10-17","Statement":[]}`, func(ctx context.Context, c *Client, b string) (string, error) { return c.GetBucketPolicy(ctx, b) }, `{"Version":"2012-10-17","Statement":[]}`},
	}
}

func TestBucketSettingsReadResponses(t *testing.T) {
	for _, tc := range settingsReaders() {
		t.Run(tc.name, func(t *testing.T) {
			c := bucketSettingsClient(t, settingsRequest{method: "GET", query: tc.query, status: 200, body: tc.response})
			got, err := tc.read(t.Context(), c, settingsBucket)
			if err != nil || got != tc.want {
				t.Fatalf("read = %q, %v; want %q", got, err, tc.want)
			}
		})
	}
}

func TestBucketSettingsPreserveServiceErrors(t *testing.T) {
	const response = "<Error><Code>AccessDenied</Code><Message>denied</Message></Error>"
	for _, tc := range settingsReaders() {
		t.Run(tc.name, func(t *testing.T) {
			c := bucketSettingsClient(t, settingsRequest{method: "GET", query: tc.query, status: 403, body: response})
			_, err := tc.read(t.Context(), c, settingsBucket)
			if got := ToErrorResponse(err); got.Code != "AccessDenied" || got.StatusCode != http.StatusForbidden {
				t.Fatalf("error response = %+v, want HTTP 403 AccessDenied", got)
			}
		})
	}
}

func TestBucketLifecycleUpdatedAtAndMalformedPayload(t *testing.T) {
	t.Run("valid timestamp", func(t *testing.T) {
		want := time.Date(2026, 7, 15, 12, 0, 0, 0, time.UTC)
		c := bucketSettingsClient(t, settingsRequest{
			method: "GET", query: "lifecycle", status: 200,
			body: "<LifecycleConfiguration/>", header: http.Header{"X-Minio-Lifecycleconfig-Updatedat": {want.Format(iso8601DateFormat)}},
		})
		got, updated, err := c.GetBucketLifecycleWithInfo(t.Context(), settingsBucket)
		if err != nil || got == nil || !got.Empty() || !updated.Equal(want) {
			t.Fatalf("get lifecycle = %+v, %v, %v; want empty policy at %v", got, updated, err, want)
		}
	})
	t.Run("malformed XML", func(t *testing.T) {
		c := bucketSettingsClient(t, settingsRequest{method: "GET", query: "lifecycle", status: 200, body: "<LifecycleConfiguration"})
		got, updated, err := c.GetBucketLifecycleWithInfo(t.Context(), settingsBucket)
		if err == nil || got != nil || !updated.IsZero() {
			t.Fatalf("malformed XML accepted as %+v, %v, %v", got, updated, err)
		}
	})
}

func TestGetBucketPolicyReturnsEmptyForMissingPolicy(t *testing.T) {
	c := bucketSettingsClient(t, settingsRequest{
		method: "GET", query: "policy", status: 404,
		body: "<Error><Code>NoSuchBucketPolicy</Code><Message>no policy</Message></Error>",
	})
	if got, err := c.GetBucketPolicy(t.Context(), settingsBucket); got != "" || err != nil {
		t.Fatalf("missing policy = %q, %v", got, err)
	}
}
