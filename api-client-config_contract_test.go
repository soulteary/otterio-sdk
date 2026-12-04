package minio

import (
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/soulteary/otterio-sdk/v7/pkg/credentials"
)

type clientConfigTransport func(*http.Request) (*http.Response, error)

func (f clientConfigTransport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestClientCustomBucketLookupRegionAndUserAgent(t *testing.T) {
	var selected []string
	transport := clientConfigTransport(func(r *http.Request) (*http.Response, error) {
		if got := r.Header.Get("User-Agent"); !strings.HasSuffix(got, " archive-app/2.0") {
			t.Errorf("User-Agent = %q", got)
		}
		if !strings.Contains(r.Header.Get("Authorization"), "/fixture-region/s3/aws4_request,") {
			t.Error("request did not use the configured region")
		}
		selected = append(selected, r.Host+r.URL.Path)
		return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody, Header: make(http.Header)}, nil
	})
	client, err := New("storage.example.invalid", &Options{
		Creds: credentials.NewStaticV4("test-id", "test-secret", ""), Secure: true, Transport: transport,
		CustomRegionViaURL: func(endpoint url.URL) string {
			if endpoint.Hostname() != "storage.example.invalid" {
				t.Errorf("region selector endpoint = %s", endpoint.String())
			}
			return "fixture-region"
		},
		BucketLookupViaURL: func(_ url.URL, bucket string) BucketLookupType {
			switch bucket {
			case "virtual-bucket":
				return BucketLookupDNS
			case "path-bucket":
				return BucketLookupPath
			default:
				return BucketLookupAuto
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	client.SetAppInfo("archive-app", "2.0")
	client.SetAppInfo("", "invalid")
	local := client.EndpointURL()
	local.Host = "changed.example.invalid"
	for _, bucket := range []string{"virtual-bucket", "path-bucket", "auto-bucket"} {
		if found, err := client.BucketExists(t.Context(), bucket); err != nil || !found {
			t.Errorf("bucket %q exists = %t, error = %v", bucket, found, err)
		}
	}
	want := []string{
		"virtual-bucket.storage.example.invalid/", "storage.example.invalid/path-bucket/",
		"storage.example.invalid/auto-bucket/",
	}
	if strings.Join(selected, ",") != strings.Join(want, ",") {
		t.Errorf("request targets = %q, want %q", selected, want)
	}
}

func TestClientDoesNotFollowUnexpectedRedirects(t *testing.T) {
	client := newTestStatClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			t.Errorf("client followed unexpected redirect to %s", r.URL)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Location", "/should-not-follow")
		w.WriteHeader(http.StatusPermanentRedirect)
		io.WriteString(w, "<Error><Code>PermanentRedirect</Code><Message>different endpoint</Message></Error>")
	})
	if _, err := client.ListBuckets(t.Context()); ToErrorResponse(err).Code != "PermanentRedirect" {
		t.Errorf("redirect error = %v", err)
	}
}

func TestClientCredentialAndPresignEdgeCases(t *testing.T) {
	if _, err := New("storage.example.invalid", nil); err == nil {
		t.Error("nil client options accepted")
	}
	client, err := New("storage.example.invalid", &Options{Region: "test-region"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.GetCreds(); err == nil {
		t.Error("client without a provider returned credentials")
	}
	client.credsProvider = credentials.NewStaticV4("test-id", "test-secret", "")
	if got, err := client.GetCreds(); err != nil || got.AccessKeyID != "test-id" {
		t.Error("configured credentials were unavailable")
	}
	client.credsProvider = credentials.NewStaticV4("", "", "")
	if _, err := client.PresignedGetObject(t.Context(), settingsBucket, annotationObject, time.Minute, nil); err == nil {
		t.Error("anonymous client generated a signed URL")
	}
}

func TestPutObjectMD5UsesSelectedReaderBytes(t *testing.T) {
	data := "prefix-send only"
	const want = "send only"
	for _, withSeek := range []bool{true, false} {
		t.Run(fmt.Sprintf("seekable=%t", withSeek), func(t *testing.T) {
			reader := io.LimitReader(strings.NewReader(want), int64(len(want)))
			if withSeek {
				source := strings.NewReader(data)
				if _, err := source.Seek(int64(len("prefix-")), io.SeekStart); err != nil {
					t.Fatal(err)
				}
				reader = source
			}
			client := newTestStatClient(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Content-MD5") != sumMD5Base64([]byte(want)) {
					t.Error("wrong payload MD5")
				}
				body, err := io.ReadAll(r.Body)
				if err != nil || string(body) != want {
					t.Errorf("upload bytes = %q, error = %v", body, err)
				}
				w.Header().Set("ETag", "single-md5")
			})
			result, err := client.PutObject(t.Context(), settingsBucket, annotationObject, reader, int64(len(want)),
				PutObjectOptions{SendContentMd5: true, DisableContentSha256: true})
			if err != nil || result.ETag != "single-md5" || result.Size != int64(len(want)) {
				t.Errorf("single PUT result = %+v, error = %v", result, err)
			}
		})
	}
}
