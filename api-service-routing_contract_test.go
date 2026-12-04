package minio

import (
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/soulteary/otterio-sdk/v7/pkg/credentials"
)

func TestOutpostsAndExpressUploadsSelectTheirStreamingSigner(t *testing.T) {
	const data = "service routing data"
	for _, tc := range []struct {
		name, endpoint, bucket, signingService string
		secure, checksum                       bool
	}{
		{"Outposts signed chunks", "fixture.ap-1.s3-outposts.us-east-1.amazonaws.com", settingsBucket, "s3-outposts", false, false},
		{"Outposts TLS checksum", "fixture.ap-1.s3-outposts.us-east-1.amazonaws.com", settingsBucket, "s3-outposts", true, true},
		{"Express signed chunks", "s3express-control.us-east-1.amazonaws.com", "archive--use1-az4--x-s3", "s3express", false, false},
		{"Express TLS checksum", "s3express-control.us-east-1.amazonaws.com", "archive--use1-az4--x-s3", "s3express", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			transport := sessionTestResponse(func(r *http.Request) (*http.Response, error) {
				if r.Method != http.MethodPut || !strings.Contains(r.Header.Get("Authorization"), "/"+tc.signingService+"/aws4_request,") {
					t.Errorf("unexpected upload method or signing service")
				}
				body, err := io.ReadAll(r.Body)
				if err != nil {
					return nil, err
				}
				if !strings.Contains(string(body), data) ||
					(tc.checksum && !strings.Contains(string(body), "x-amz-checksum-crc32c:"+testCRC32CBase64([]byte(data)))) {
					t.Errorf("upload payload or checksum omitted: %q", body)
				}
				headers := http.Header{}
				headers.Set("ETag", "service-etag")
				return &http.Response{StatusCode: http.StatusOK, Header: headers, Body: http.NoBody}, nil
			})
			client, err := New(tc.endpoint, &Options{
				Region: "us-east-1", Secure: tc.secure, TrailingHeaders: tc.checksum, Transport: transport,
				Creds: credentials.NewStaticV4("test-id", "test-secret", ""),
			})
			if err != nil {
				t.Fatal(err)
			}
			if tc.signingService == "s3express" {
				client.bucketSessionCache.Set(tc.bucket, credentials.Value{
					AccessKeyID: "session-id", SecretAccessKey: "session-secret", SessionToken: "test-session",
					Expiration: time.Now().Add(time.Hour),
				})
			}
			opts := PutObjectOptions{}
			if tc.checksum {
				opts.Checksum = ChecksumCRC32C
			}
			upload, err := client.PutObject(t.Context(), tc.bucket, annotationObject, strings.NewReader(data), int64(len(data)), opts)
			if err != nil || upload.Size != int64(len(data)) || upload.ETag != "service-etag" {
				t.Errorf("service upload = %+v, error = %v", upload, err)
			}
		})
	}
}

func TestAnonymousUploadCanSendChecksumWithoutAuthorization(t *testing.T) {
	const data = "anonymous payload"
	transport := sessionTestResponse(func(r *http.Request) (*http.Response, error) {
		if r.Header.Get("Authorization") != "" || r.Header.Get("X-Amz-Trailer") != "x-amz-checksum-crc32c" {
			t.Error("anonymous checksum upload sent authentication or omitted the trailer declaration")
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			return nil, err
		}
		if !strings.Contains(string(body), "x-amz-checksum-crc32c:"+testCRC32CBase64([]byte(data))) {
			t.Errorf("anonymous upload trailer missing: %q", body)
		}
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: http.NoBody}, nil
	})
	client, err := New("storage.example.invalid", &Options{
		Region: "us-east-1", TrailingHeaders: true, Transport: transport, Creds: credentials.NewStaticV4("", "", ""),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.PutObject(t.Context(), settingsBucket, annotationObject, strings.NewReader(data), int64(len(data)),
		PutObjectOptions{Checksum: ChecksumCRC32C, DisableContentSha256: true}); err != nil {
		t.Fatal(err)
	}
}

func TestOutpostsPresigningUsesOutpostsCredentialScope(t *testing.T) {
	client, err := New("fixture.ap-1.s3-outposts.us-east-1.amazonaws.com", &Options{
		Region: "us-east-1", Secure: true, Creds: credentials.NewStaticV4("test-id", "test-secret", "test-session"),
	})
	if err != nil {
		t.Fatal(err)
	}
	u, err := client.PresignedGetObject(t.Context(), settingsBucket, annotationObject, time.Minute, nil)
	if err != nil {
		t.Fatal(err)
	}
	query := u.Query()
	if !strings.Contains(query.Get("X-Amz-Credential"), "/us-east-1/s3-outposts/aws4_request") ||
		query.Get("X-Amz-Security-Token") != "test-session" {
		t.Errorf("Outposts presign query omitted credential scope or token")
	}
}

func TestBucketLocationFallbacksIncludeProviderSpecificDefaults(t *testing.T) {
	for _, tc := range []struct {
		name, body, server, want string
		status                   int
	}{
		{"Snowball", "<Error><Code>NotImplemented</Code></Error>", "AmazonSnowball", "snowball", http.StatusNotImplemented},
		{"Cloudflare", "<Error><Code>NotImplemented</Code></Error>", "cloudflare", "us-east-1", http.StatusNotImplemented},
		{"anonymous", "<Error><Code>AccessDenied</Code></Error>", "", "us-east-1", http.StatusForbidden},
		{"invalid cached region", "<Error><Code>InvalidRegion</Code><Region>eu-central-1</Region></Error>", "", "eu-central-1", http.StatusBadRequest},
		{"malformed body", "<LocationConstraint>", "", "", http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := newTestStatClient(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || !r.URL.Query().Has("location") {
					t.Errorf("unexpected location request = %s %s", r.Method, r.URL)
				}
				if tc.server != "" {
					w.Header().Set("Server", tc.server)
				}
				w.WriteHeader(tc.status)
				io.WriteString(w, tc.body)
			})
			client.region = ""
			switch tc.name {
			case "anonymous":
				client.credsProvider = credentials.NewStaticV4("", "", "")
			case "invalid cached region":
				client.credsProvider = credentials.NewStaticV2("test-id", "test-secret", "")
			}
			got, err := client.GetBucketLocation(t.Context(), settingsBucket)
			if got != tc.want || (err != nil) != (tc.want == "") {
				t.Errorf("bucket location = %q, error = %v, want %q", got, err, tc.want)
			}
		})
	}
}
