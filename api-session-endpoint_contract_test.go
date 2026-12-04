package minio

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/soulteary/otterio-sdk/v7/pkg/credentials"
)

type sessionTestResponse func(*http.Request) (*http.Response, error)

func (f sessionTestResponse) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestCreateSessionSendsReadOnlyModeAndCachesTemporaryCredentials(t *testing.T) {
	const bucket = "archive--use1-az4--x-s3"
	expiry := time.Now().UTC().Add(time.Hour).Truncate(time.Second)
	calls := 0
	transport := sessionTestResponse(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.Method != http.MethodGet || !r.URL.Query().Has("session") ||
			r.Header.Get("X-Amz-Create-Session-Mode") != "ReadOnly" ||
			!strings.HasPrefix(r.Host, bucket+".s3express-") {
			t.Errorf("session request = %s %s", r.Method, r.URL)
		}
		if !strings.Contains(r.Header.Get("Authorization"), "/s3express/aws4_request,") {
			t.Error("session used the wrong credential scope")
		}
		body := fmt.Sprintf(`<CreateSessionResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/"><Credentials><AccessKeyId>session-id</AccessKeyId><SecretAccessKey>session-secret</SecretAccessKey><SessionToken>fixture-token</SessionToken><Expiration>%s</Expiration></Credentials></CreateSessionResult>`,
			expiry.Format(time.RFC3339))
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	client, err := New("s3.us-east-1.amazonaws.com", &Options{
		Region: "us-east-1", Secure: true,
		Creds: credentials.NewStaticV4("test-id", "test-secret", ""), Transport: transport,
	})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		got, err := client.CreateSession(t.Context(), bucket, SessionReadOnly)
		if err != nil || got.AccessKeyID != "session-id" || got.SessionToken != "fixture-token" ||
			!got.Expiration.Equal(expiry) {
			t.Errorf("session %d did not return the fixture credentials, error = %v", i, err)
		}
	}
	if calls != 1 {
		t.Errorf("session requests = %d, want 1", calls)
	}
}

func TestCreateSessionRejectsUnsupportedCredentialsAndMalformedResponses(t *testing.T) {
	const bucket = "archive--use1-az4--x-s3"
	for _, tc := range []struct {
		name, body string
		status     int
		creds      *credentials.Credentials
		code       string
	}{
		{"anonymous", "", 0, credentials.NewStaticV4("", "", ""), ""},
		{"legacy signing", "", 0, credentials.NewStaticV2("test-id", "test-secret", ""), ""},
		{"denied", "<Error><Code>AccessDenied</Code></Error>", http.StatusForbidden, credentials.NewStaticV4("test-id", "test-secret", ""), "AccessDenied"},
		{"malformed XML", "<CreateSessionResult>", http.StatusOK, credentials.NewStaticV4("test-id", "test-secret", ""), ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			transport := sessionTestResponse(func(r *http.Request) (*http.Response, error) {
				if tc.status == 0 {
					t.Error("unsupported signer sent a session request")
					return nil, fmt.Errorf("test refused session request")
				}
				if !strings.HasPrefix(r.URL.Path, "/"+bucket+"/") {
					t.Errorf("path style session = %s", r.URL)
				}
				return &http.Response{StatusCode: tc.status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(tc.body))}, nil
			})
			client, err := New("storage.example.invalid", &Options{
				Region: "us-east-1", Creds: tc.creds, Transport: transport, BucketLookup: BucketLookupPath,
			})
			if err != nil {
				t.Fatal(err)
			}
			_, err = client.CreateSession(t.Context(), bucket, SessionReadWrite)
			if err == nil || tc.code != "" && ToErrorResponse(err).Code != tc.code {
				t.Errorf("session error = %v, want %q", err, tc.code)
			}
		})
	}
}

func TestPresignedS3URLUsesSelectedAddressingAndAcceleration(t *testing.T) {
	client, err := New("s3.amazonaws.com", &Options{
		Creds: credentials.NewStaticV4("test-id", "test-secret", ""), Secure: true, Region: "us-west-2",
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	key := "archive/object+1"
	for _, tc := range []struct {
		name, accelerated, want string
		dualstack               bool
	}{
		{"dualstack", "", "contract-bucket.s3.dualstack.us-west-2.amazonaws.com", true},
		{"regional", "", "contract-bucket.s3.us-west-2.amazonaws.com", false},
		{"accelerated", "s3-accelerate.amazonaws.com", "contract-bucket.s3-accelerate.amazonaws.com", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client.SetS3EnableDualstack(tc.dualstack)
			client.SetS3TransferAccelerate(tc.accelerated)
			u, err := client.PresignedGetObject(ctx, settingsBucket, key, time.Minute, nil)
			if err != nil || u.Host != tc.want || u.Path != "/"+key {
				t.Errorf("signed endpoint = %v, error = %v, want %q", u, err, tc.want)
			}
		})
	}
	if _, err := client.PresignedGetObject(ctx, "bucket.with.dots", key, time.Minute, nil); err == nil {
		t.Error("transfer acceleration accepted a dotted bucket")
	}
}

func TestPresignedVersion2ReturnsLegacyQueryAndRejectsExtraHeaders(t *testing.T) {
	client, err := New("storage.example.invalid:443", &Options{
		Creds: credentials.NewStaticV2("test-id", "test-secret", ""), Secure: true, Region: "us-west-2",
	})
	if err != nil {
		t.Fatal(err)
	}
	u, err := client.PresignedGetObject(t.Context(), settingsBucket, annotationObject, time.Minute, nil)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	if u.Host != "storage.example.invalid" || q.Get("AWSAccessKeyId") != "test-id" ||
		q.Get("Signature") == "" || q.Get("Expires") == "" {
		t.Errorf("legacy presigned URL = %s", u)
	}
	_, err = client.PresignHeader(t.Context(), http.MethodGet, settingsBucket, annotationObject, time.Minute,
		nil, http.Header{"Accept": {"application/json"}})
	if err == nil {
		t.Error("legacy presigning accepted extra signed headers")
	}
}
