package minio

import (
	"context"
	"encoding/xml"
	"errors"
	"net/http"
	"testing"

	"github.com/soulteary/otterio-sdk/v7/pkg/cors"
	"github.com/soulteary/otterio-sdk/v7/pkg/credentials"
	"github.com/soulteary/otterio-sdk/v7/pkg/notification"
	"github.com/soulteary/otterio-sdk/v7/pkg/tags"
)

const unexpectedBucketResponse = "<Error><Code>InvalidRequest</Code><Message>configuration was not applied</Message></Error>"

func TestBucketConfigurationWritesRejectAcceptedWithoutCompletion(t *testing.T) {
	tagSet, err := tags.NewTags(map[string]string{"team": "storage"}, false)
	if err != nil {
		t.Fatal(err)
	}
	writes := append(bucketSettingWrites(t, tagSet),
		bucketSettingsWrite{
			"set cors",
			settingsRequest{method: http.MethodPut, query: "cors", want: "<AllowedMethod>GET</AllowedMethod>"},
			func(ctx context.Context, c *Client, bucket string) error {
				return c.SetBucketCors(ctx, bucket, cors.NewConfig([]cors.Rule{{AllowedMethod: []string{"GET"}}}))
			},
		},
		bucketSettingsWrite{
			"remove cors",
			settingsRequest{method: http.MethodDelete, query: "cors"},
			func(ctx context.Context, c *Client, bucket string) error { return c.SetBucketCors(ctx, bucket, nil) },
		},
	)
	for _, tc := range writes {
		if tc.request.query == "qos" || tc.name == "remove lifecycle" {
			continue
		}
		t.Run(tc.name, func(t *testing.T) {
			tc.request.status = http.StatusAccepted
			tc.request.body = unexpectedBucketResponse
			client := bucketSettingsClient(t, tc.request)
			assertUnexpectedBucketResponse(t, tc.apply(t.Context(), client, settingsBucket))
		})
	}
}

func TestBucketConfigurationReadsRejectAcceptedWithoutResults(t *testing.T) {
	reads := append(settingsReaders(), settingsReading{
		name: "cors", query: "cors",
		read: func(ctx context.Context, c *Client, bucket string) (string, error) {
			_, err := c.GetBucketCors(ctx, bucket)
			return "", err
		},
	})
	for _, tc := range reads {
		if tc.query == "qos" {
			continue
		}
		t.Run(tc.name, func(t *testing.T) {
			client := bucketSettingsClient(t, settingsRequest{
				method: http.MethodGet, query: tc.query, status: http.StatusAccepted, body: unexpectedBucketResponse,
			})
			_, err := tc.read(t.Context(), client, settingsBucket)
			assertUnexpectedBucketResponse(t, err)
		})
	}
}

func assertUnexpectedBucketResponse(t *testing.T, err error) {
	t.Helper()
	response := ToErrorResponse(err)
	if response.Code != "InvalidRequest" || response.StatusCode != http.StatusAccepted || response.Message != "configuration was not applied" {
		t.Fatalf("unexpected response = %+v (%v)", response, err)
	}
}

func TestBucketConfigurationReadsRejectMalformedXML(t *testing.T) {
	for _, tc := range settingsReaders() {
		switch tc.query {
		case "versioning", "encryption", "tagging", "notification":
		default:
			continue
		}
		t.Run(tc.name, func(t *testing.T) {
			client := bucketSettingsClient(t, settingsRequest{
				method: http.MethodGet, query: tc.query, status: http.StatusOK, body: "<configuration",
			})
			var syntaxErr *xml.SyntaxError
			if _, err := tc.read(t.Context(), client, settingsBucket); !errors.As(err, &syntaxErr) {
				t.Fatalf("incomplete XML = %v, want XML syntax error", err)
			}
		})
	}
}

func TestBucketConfigurationRejectsMissingRequiredValues(t *testing.T) {
	client := newTestStatClient(t, func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("invalid configuration sent an HTTP request: %s %s", r.Method, r.URL)
		w.WriteHeader(http.StatusBadRequest)
	})
	cases := map[string]func() error{
		"nil tag set":                 func() error { return client.SetBucketTagging(t.Context(), settingsBucket, nil) },
		"nil encryption":              func() error { return client.SetBucketEncryption(t.Context(), settingsBucket, nil) },
		"invalid tag bucket":          func() error { return client.SetBucketTagging(t.Context(), "!", nil) },
		"invalid version bucket":      func() error { return client.EnableVersioning(t.Context(), "!") },
		"invalid lifecycle bucket":    func() error { return client.SetBucketLifecycle(t.Context(), "!", nil) },
		"invalid notification bucket": func() error { return client.SetBucketNotification(t.Context(), "!", notification.Configuration{}) },
	}
	for name, call := range cases {
		t.Run(name, func(t *testing.T) {
			if err := call(); err == nil {
				t.Fatal("invalid configuration was accepted")
			}
		})
	}
}

func TestBucketNotificationStreamRejectsUnsupportedEndpoints(t *testing.T) {
	for _, endpoint := range []string{"s3.amazonaws.com", "storage.googleapis.com"} {
		t.Run(endpoint, func(t *testing.T) {
			client, err := New(endpoint, &Options{
				Creds: credentials.NewStaticV4("test-access", "test-secret", ""), Region: "us-east-1",
				Transport: localRequestTransport(func(r *http.Request) (*http.Response, error) {
					t.Errorf("notification stream attempted a network request: %s", r.URL)
					return nil, errors.New("unexpected request")
				}),
			})
			if err != nil {
				t.Fatal(err)
			}
			assertNotificationStreamError(t, client.ListenBucketNotification(t.Context(), settingsBucket, "", "", nil), "APINotSupported")
		})
	}
}

func TestBucketNotificationStreamRejectsUnexpectedStatus(t *testing.T) {
	client := newTestStatClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Query().Get("ping") != "10" {
			t.Errorf("notification request = %s %s", r.Method, r.URL)
		}
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte(unexpectedBucketResponse))
	})
	assertNotificationStreamError(t, client.ListenBucketNotification(t.Context(), settingsBucket, "", "", nil), "InvalidRequest")
}

func assertNotificationStreamError(t *testing.T, events <-chan notification.Info, code string) {
	t.Helper()
	event, ok := <-events
	if !ok || ToErrorResponse(event.Err).Code != code {
		t.Fatalf("notification event = %+v (open: %t), want %s", event, ok, code)
	}
	if event, ok := <-events; ok {
		t.Fatalf("notification stream should finish after error, received %+v", event)
	}
}
