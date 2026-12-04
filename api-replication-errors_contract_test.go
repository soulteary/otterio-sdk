package minio

import (
	"context"
	"io"
	"net/http"
	"testing"
	"time"
)

func TestReplicationReadReturnsEmptyConfigOnlyForMissingConfiguration(t *testing.T) {
	for _, tc := range []struct {
		name, body, code string
		status           int
	}{
		{"missing", "<Error><Code>ReplicationConfigurationNotFoundError</Code></Error>", "", http.StatusNotFound},
		{"denied", "<Error><Code>AccessDenied</Code></Error>", "AccessDenied", http.StatusForbidden},
		{"malformed XML", "<ReplicationConfiguration>", "", http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := bucketSettingsClient(t, settingsRequest{method: http.MethodGet, query: "replication", status: tc.status, body: tc.body})
			config, err := client.GetBucketReplication(t.Context(), settingsBucket)
			if !config.Empty() {
				t.Errorf("replication configuration = %+v, want no rules", config)
			}
			switch tc.name {
			case "missing":
				if err != nil {
					t.Errorf("missing configuration returned %v", err)
				}
			case "denied":
				if ToErrorResponse(err).Code != tc.code {
					t.Errorf("denied configuration returned %v", err)
				}
			default:
				if err == nil {
					t.Error("malformed configuration decoded")
				}
			}
		})
	}
}

func TestReplicationEndpointsSurfaceDeniedAndMalformedResults(t *testing.T) {
	type operation func(context.Context, *Client) error
	for _, tc := range []struct {
		name string
		call operation
	}{
		{"v1 metrics", func(ctx context.Context, c *Client) error {
			_, err := c.GetBucketReplicationMetrics(ctx, settingsBucket)
			return err
		}},
		{"v2 metrics", func(ctx context.Context, c *Client) error {
			_, err := c.GetBucketReplicationMetricsV2(ctx, settingsBucket)
			return err
		}},
		{"resync details", func(ctx context.Context, c *Client) error {
			_, err := c.GetBucketReplicationResyncStatus(ctx, settingsBucket, "target")
			return err
		}},
		{"reset target", func(ctx context.Context, c *Client) error {
			_, err := c.ResetBucketReplicationOnTarget(ctx, settingsBucket, time.Hour, "target")
			return err
		}},
		{"cancel reset", func(ctx context.Context, c *Client) error {
			_, err := c.CancelBucketReplicationResync(ctx, settingsBucket, "target")
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			blocked := newTestStatClient(t, func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusForbidden)
				io.WriteString(w, "<Error><Code>AccessDenied</Code></Error>")
			})
			if err := tc.call(t.Context(), blocked); ToErrorResponse(err).Code != "AccessDenied" {
				t.Errorf("denial returned %v", err)
			}
			if tc.name == "cancel reset" {
				return
			}
			malformed := newTestStatClient(t, func(w http.ResponseWriter, _ *http.Request) {
				io.WriteString(w, `{"not valid"`)
			})
			if err := tc.call(t.Context(), malformed); err == nil {
				t.Error("malformed response decoded")
			}
		})
	}
}
