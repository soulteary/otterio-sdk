package minio

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/soulteary/otterio-sdk/v7/pkg/credentials"
	"github.com/soulteary/otterio-sdk/v7/pkg/encrypt"
)

func localPresignClient(t *testing.T, creds *credentials.Credentials) *Client {
	t.Helper()
	client, err := New("storage.example.invalid", &Options{Creds: creds, Region: "us-west-2", Secure: true})
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func TestPresignObjectURLsPreserveEscapedKeysAndRequestOptions(t *testing.T) {
	client := localPresignClient(t, credentials.NewStaticV4("access-key", "secret-key", "session-token"))
	const key = "archive name/file+name.txt"
	params := url.Values{"response-content-type": {"text/plain; charset=utf-8"}}
	for _, tc := range []struct {
		name, signedHeaders string
		sign                func(context.Context) (*url.URL, error)
	}{
		{"get", "host", func(ctx context.Context) (*url.URL, error) {
			return client.PresignedGetObject(ctx, settingsBucket, key, time.Minute, params)
		}},
		{"head", "host", func(ctx context.Context) (*url.URL, error) {
			return client.PresignedHeadObject(ctx, settingsBucket, key, time.Minute, params)
		}},
		{"put", "host", func(ctx context.Context) (*url.URL, error) {
			return client.PresignedPutObject(ctx, settingsBucket, key, time.Minute)
		}},
		{"put with headers", "content-type;host", func(ctx context.Context) (*url.URL, error) {
			return client.PresignHeader(ctx, http.MethodPut, settingsBucket, key, time.Minute, params,
				http.Header{"Content-Type": {"text/plain"}})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			signed, err := tc.sign(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if signed.Host != "storage.example.invalid" || signed.Scheme != "https" ||
				signed.Path != "/"+settingsBucket+"/"+key || !strings.Contains(signed.EscapedPath(), "archive%20name/") {
				t.Errorf("signed URL = %s", signed)
			}
			query := signed.Query()
			for name, expected := range map[string]string{
				"X-Amz-Expires": "60", "X-Amz-Security-Token": "session-token", "X-Amz-SignedHeaders": tc.signedHeaders,
			} {
				if got := query.Get(name); got != expected {
					t.Errorf("%s = %q, want %q", name, got, expected)
				}
			}
			if tc.name != "put" && query.Get("response-content-type") != params.Get("response-content-type") {
				t.Errorf("response content type = %q", query.Get("response-content-type"))
			}
			signature, err := hex.DecodeString(query.Get("X-Amz-Signature"))
			if err != nil || len(signature) != 32 {
				t.Errorf("invalid signature = %x, %v", signature, err)
			}
		})
	}
}

func TestPresignRejectsInvalidRequests(t *testing.T) {
	client := localPresignClient(t, credentials.NewStaticV4("access-key", "secret-key", ""))
	for _, tc := range []struct {
		name, method, bucket string
		expires              time.Duration
	}{
		{"empty method", "", settingsBucket, time.Second},
		{"invalid bucket", http.MethodGet, "bad bucket", time.Second},
		{"too short", http.MethodGet, settingsBucket, time.Millisecond},
		{"too long", http.MethodGet, settingsBucket, 7*24*time.Hour + time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if signed, err := client.Presign(t.Context(), tc.method, tc.bucket, annotationObject, tc.expires, nil); err == nil || signed != nil {
				t.Fatalf("signed URL = %v, error = %v", signed, err)
			}
		})
	}
	for _, method := range []string{http.MethodGet, http.MethodHead, http.MethodPut} {
		ctx := t.Context()
		switch method {
		case http.MethodGet:
			_, err := client.PresignedGetObject(ctx, settingsBucket, "", time.Minute, nil)
			if err == nil {
				t.Error("GET accepted an empty object key")
			}
		case http.MethodHead:
			_, err := client.PresignedHeadObject(ctx, settingsBucket, "", time.Minute, nil)
			if err == nil {
				t.Error("HEAD accepted an empty object key")
			}
		case http.MethodPut:
			_, err := client.PresignedPutObject(ctx, settingsBucket, "", time.Minute)
			if err == nil {
				t.Error("PUT accepted an empty object key")
			}
		}
	}
}

func signedContractPolicy(t *testing.T) (*PostPolicy, time.Time) {
	t.Helper()
	policy := NewPostPolicy()
	expires := time.Now().UTC().Add(time.Hour).Truncate(time.Second)
	for _, err := range []error{
		policy.SetExpires(expires),
		policy.SetBucket(settingsBucket),
		policy.SetKeyStartsWith("archive/"),
		policy.SetContentLengthRange(1, 2048),
		policy.SetContentTypeStartsWith("image/"),
		policy.SetContentDisposition("attachment"),
		policy.SetContentEncoding("gzip"),
		policy.SetUserMetadata("team", "storage"),
		policy.SetUserMetadataStartsWith("tenant", ""),
		policy.SetUserData("website-redirect-location", "/done"),
		policy.SetSuccessActionRedirect("https://browser.example.invalid/done"),
		policy.SetSuccessStatusAction("201"),
		policy.SetTagging("<Tagging><TagSet><Tag><Key>team</Key><Value>storage</Value></Tag></TagSet></Tagging>"),
		policy.SetChecksum(NewChecksumString(ChecksumCRC32C, "Nks/tw==")),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	policy.SetEncryption(encrypt.NewSSE())
	return policy, expires
}

func TestPresignedPostPolicyIncludesSignedConditionsAndSessionToken(t *testing.T) {
	client := localPresignClient(t, credentials.NewStaticV4("access-key", "secret-key", "session-token"))
	policy, expires := signedContractPolicy(t)
	signed, form, err := client.PresignedPostPolicy(t.Context(), policy)
	if err != nil {
		t.Fatal(err)
	}
	if signed.Host != "storage.example.invalid" || strings.TrimSuffix(signed.Path, "/") != "/"+settingsBucket {
		t.Errorf("policy URL = %s", signed)
	}
	checkPostPolicyForm(t, form)
	encoded, err := base64.StdEncoding.DecodeString(form["policy"])
	if err != nil {
		t.Fatal(err)
	}
	var decoded struct {
		Expiration time.Time
		Conditions [][]any
	}
	if err = json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatalf("invalid policy JSON: %s, %v", encoded, err)
	}
	if !decoded.Expiration.Equal(expires) {
		t.Errorf("policy expiration = %s, want %s", decoded.Expiration, expires)
	}
	for _, want := range [][]any{
		{"starts-with", "$key", "archive/"},
		{"starts-with", "$x-amz-meta-tenant", ""},
		{"content-length-range", float64(1), float64(2048)},
		{"eq", "$tagging", form["tagging"]},
		{"eq", "$x-amz-security-token", "session-token"},
		{"eq", "$" + ChecksumCRC32C.Key(), form[ChecksumCRC32C.Key()]},
	} {
		if !slices.ContainsFunc(decoded.Conditions, func(got []any) bool { return reflect.DeepEqual(got, want) }) {
			t.Errorf("missing policy condition %v in %s", want, encoded)
		}
	}
}

func checkPostPolicyForm(t *testing.T, form map[string]string) {
	t.Helper()
	for key, want := range map[string]string{
		"bucket":                          settingsBucket,
		"key":                             "archive/",
		"Content-Type":                    "image/",
		"Content-Disposition":             "attachment",
		"Content-Encoding":                "gzip",
		"x-amz-meta-team":                 "storage",
		"x-amz-website-redirect-location": "/done",
		"success_action_status":           "201",
		"success_action_redirect":         "https://browser.example.invalid/done",
		"X-Amz-Server-Side-Encryption":    "AES256",
		"x-amz-security-token":            "session-token",
		ChecksumCRC32C.Key():              "Nks/tw==",
	} {
		if got := form[key]; got != want {
			t.Errorf("form %s = %q, want %q", key, got, want)
		}
	}
	if signature, err := hex.DecodeString(form["x-amz-signature"]); err != nil || len(signature) != 32 {
		t.Errorf("invalid signing value = %x, %v", signature, err)
	}
}

func TestPresignedPostPolicySupportsVersion2AndRejectsAnonymous(t *testing.T) {
	for _, tc := range []struct {
		name      string
		creds     *credentials.Credentials
		anonymous bool
	}{
		{"version 2", credentials.NewStaticV2("access-key", "secret-key", ""), false},
		{"anonymous", credentials.NewStaticV4("", "", ""), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := localPresignClient(t, tc.creds)
			policy, _ := signedContractPolicy(t)
			signed, form, err := client.PresignedPostPolicy(t.Context(), policy)
			if tc.anonymous {
				if signed != nil || form != nil || err == nil {
					t.Fatalf("anonymous result = %v, %v, %v", signed, form, err)
				}
				return
			}
			if err != nil || signed == nil || form["AWSAccessKeyId"] != "access-key" || form["signature"] == "" || form["policy"] == "" {
				t.Fatalf("version 2 result = %v, %v, %v", signed, form, err)
			}
		})
	}
}

func TestPostPolicyRejectsInvalidConditions(t *testing.T) {
	p := NewPostPolicy()
	for name, err := range map[string]error{
		"blank condition":                 p.SetCondition("eq", "X-Amz-Date", ""),
		"unsupported condition":           p.SetCondition("eq", "Unsupported", "value"),
		"missing match type":              p.SetCondition("", "X-Amz-Date", "value"),
		"blank tagging":                   p.SetTagging(" "),
		"broken tagging":                  p.SetTagging("<Tagging>"),
		"blank content type":              p.SetContentType(" "),
		"blank content disposition":       p.SetContentDisposition(" "),
		"blank content encoding":          p.SetContentEncoding(" "),
		"invalid content length bounds":   p.SetContentLengthRange(2, 1),
		"negative minimum content length": p.SetContentLengthRange(-1, 1),
		"zero maximum content length":     p.SetContentLengthRange(0, 0),
		"blank redirect":                  p.SetSuccessActionRedirect(" "),
		"blank success status":            p.SetSuccessStatusAction(" "),
		"blank metadata name":             p.SetUserMetadata(" ", "value"),
		"blank metadata value":            p.SetUserMetadata("key", " "),
		"blank metadata prefix name":      p.SetUserMetadataStartsWith(" ", "prefix"),
		"empty userdata name":             p.SetUserData("", "value"),
		"empty userdata value":            p.SetUserData("key", ""),
	} {
		if err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}
